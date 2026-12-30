package linux

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"cookie/shim"
)

// Swap space (M18.2): swapon and swapoff of partitions, disks and files, and
// the way of pages out of memory and back.
//
// What goes out are the private pages of processes: heap, stacks, anonymous
// memory, and written copies of file pages. Not those that a process still
// shares with its parent or child after a fork (until one of them writes),
// shared memory, tmpfs, or what mlock holds.
//
// A page goes in two steps, so that no accessed bits are needed. First it is
// taken: unmapped, its frame kept, at the end of a queue. If the process
// touches it, it gets it back at once and the page has shown that it is in
// use. The first in the queue were not touched for the longest time: those are
// written, 32 at a time to places that follow one another, and their frames
// freed. A page of zeros is not written, only remembered as one.
//
// What is written is encrypted (AES-256-GCM) with a key that is made at
// swapon and never leaves memory: the disk says nothing about what processes
// had in memory, also not after the machine lost power. A page that comes back
// changed is an I/O error (SIGBUS), not wrong memory.
//
// Where a page is stands in addrSpace.swap, four bytes for each (swapTable):
//
//	0                         not here: mapped, or never touched
//	swapZero                  zeros
//	swapHeld | n              taken: swapper.held[n]
//	area << swapSlotBits | n  place n of an area; several processes may point
//	                          to it after a fork, slot.refs counts them
//
// Everything here is under k.mu. The table of an address space changes with
// swapTable.mu held as well, because the fast fault path looks into it
// (faultAnon); pages are only taken with addrSpace.mu held, which that path
// has.

const (
	swapHeld     = 1 << 31
	swapZero     = swapHeld - 1
	swapSlotBits = 26 // 256 GiB for each area
	swapAreas    = 31
	swapBatch    = shim.MaxTaken
	swapChunk    = 1024 // places whose slots are allocated together

	swapFlagPrefer  = 0x8000
	swapFlagDiscard = 0x10000 | 0x20000 | 0x40000 // hints: nothing is discarded

	// The swapper works while fewer frames than swapLow are free, until there
	// are swapHigh: early, so that hardly anybody has to wait for the disk.
	swapLow  = shim.UserReserveFrames + 4096
	swapHigh = shim.UserReserveFrames + 8192
)

type swapTable struct {
	mu   sync.Mutex
	dirs map[uintptr]*swapDir // by address >> 21
	n    atomic.Int64         // entries
	out  int64                // of them not in memory (VmSwap)
}

type swapDir struct {
	e [512]uint32
	n int
}

type swapSlot struct {
	nonce uint64
	refs  uint32
	tag   [16]byte
	grp   uint16 // the control group it is charged to
}

type swapExtent struct { // n places from the one numbered at, at the byte off of the disk
	at, n uint32
	off   int64
}

type swapArea struct {
	id      int
	name    string // as given to swapon
	prio    int
	dev     BlockDevice
	blk     *blockDev // a partition or disk
	ino     *inode    // a file
	extents []swapExtent
	pages   uint32 // places, the header (0) included
	usable  uint32 // without header and bad ones
	used    uint32
	next    uint32 // where to look for a free one
	full    []uint64
	slots   [][]swapSlot
	aead    cipher.AEAD
	nonce   uint64
	scratch [pageSize + 16]byte // seal's
	leaving bool                // swapoff: nothing goes in any more
	errs    int
}

type heldPage struct {
	m   *addrSpace // nil: free
	va  uintptr
	pa  uintptr
	seq uint32
}

type heldRef struct{ i, seq uint32 }

type swapper struct {
	areas   [swapAreas]*swapArea
	held    []heldPage
	free    []uint32  // of held
	queue   []heldRef // oldest first
	head    int
	nHeld   int
	pid     int     // the clock's hand: whose pages were taken last,
	va      uintptr // and up to where
	in, out uint64  // pages read and written (pswpin, pswpout)
	kick    chan struct{}
	started bool
	buf     []byte
	busy    bool // buf is in use
}

var (
	swapOn       atomic.Bool // there is an area: the fast fault path tells the swapper when memory gets short
	swapPasses   atomic.Uint64
	swapWakeFast chan struct{}
	swappiness   = 60
	swapoffWait  = 10 * time.Millisecond
	errSwapSum   = errors.New("swap: a page has changed on the disk")
)

// ---------------------------------------------------------------------------
// The table of an address space
// ---------------------------------------------------------------------------

func (s *swapTable) get(va uintptr) uint32 {
	if s.n.Load() == 0 {
		return 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if d := s.dirs[va>>21]; d != nil {
		return d.e[va>>12&511]
	}
	return 0
}

func isOut(h uint32) bool { return h != 0 && h&swapHeld == 0 }

func (s *swapTable) set(va uintptr, h uint32) {
	s.mu.Lock()
	defer s.mu.Unlock()
	d := s.dirs[va>>21]
	if d == nil {
		if h == 0 {
			return
		}
		if s.dirs == nil {
			s.dirs = map[uintptr]*swapDir{}
		}
		d = &swapDir{}
		s.dirs[va>>21] = d
	}
	e := &d.e[va>>12&511]
	s.out += int64(b2i(isOut(h))) - int64(b2i(isOut(*e)))
	switch was := *e; {
	case was == 0 && h != 0:
		d.n++
		s.n.Add(1)
	case was != 0 && h == 0:
		s.n.Add(-1)
		if d.n--; d.n == 0 {
			delete(s.dirs, va>>21)
		}
	}
	*e = h
}

type swapEntry struct {
	va uintptr
	h  uint32
}

// list returns the entries of [at, at+n), in order.
func (s *swapTable) list(at, n uintptr) (l []swapEntry) {
	if s.n.Load() == 0 || n == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var keys []uintptr
	for k := range s.dirs {
		if k >= at>>21 && k <= (at+n-1)>>21 {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	for _, k := range keys {
		for i, h := range &s.dirs[k].e {
			if va := k<<21 | uintptr(i)<<12; h != 0 && va >= at && va < at+n {
				l = append(l, swapEntry{va, h})
			}
		}
	}
	return l
}

// has reports whether one of the pages is not mapped because it was taken.
func (s *swapTable) has(at uintptr, pages int) bool {
	if s.n.Load() == 0 {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range uintptr(pages) {
		if d := s.dirs[(at+i*pageSize)>>21]; d != nil && d.e[(at+i*pageSize)>>12&511] != 0 {
			return true
		}
	}
	return false
}

// ---------------------------------------------------------------------------
// Areas
// ---------------------------------------------------------------------------

func (a *swapArea) slot(n uint32) *swapSlot { return &a.slots[n/swapChunk][n%swapChunk] }

func (a *swapArea) isFull(n uint32) bool { return a.full[n/64]>>(n%64)&1 != 0 }

// alloc finds a free place, after the last one if it can.
func (a *swapArea) alloc() (uint32, bool) {
	if a.used >= a.usable || a.leaving {
		return 0, false
	}
	for i := uint32(0); i < a.pages; {
		n := (a.next + i) % a.pages
		if n%64 == 0 && a.full[n/64] == ^uint64(0) {
			i += min(64, a.pages-n) // (the last word may be a short one)
			continue
		}
		if !a.isFull(n) {
			a.full[n/64] |= 1 << (n % 64)
			a.used++
			a.next = n + 1
			if a.slots[n/swapChunk] == nil {
				a.slots[n/swapChunk] = make([]swapSlot, swapChunk)
			}
			return n, true
		}
		i++
	}
	return 0, false
}

func (a *swapArea) release(n uint32) {
	*a.slot(n) = swapSlot{}
	a.full[n/64] &^= 1 << (n % 64)
	a.used--
}

// where returns the byte of the disk at which place n begins, and how many
// follow it there.
func (a *swapArea) where(n uint32) (off int64, run uint32) {
	i, _ := slices.BinarySearchFunc(a.extents, n, func(e swapExtent, n uint32) int {
		if e.at+e.n <= n {
			return -1
		}
		return 1
	})
	e := a.extents[i]
	return e.off + int64(n-e.at)*pageSize, e.n - (n - e.at)
}

// seal encrypts the page in place; slot n can open it.
func (a *swapArea) seal(n uint32, p []byte) {
	a.nonce++
	var iv [12]byte
	binary.LittleEndian.PutUint64(iv[:], a.nonce)
	s := a.slot(n)
	s.nonce = a.nonce
	var ad [4]byte
	put32(ad[:], n)
	b := a.aead.Seal(a.scratch[:0], iv[:], p, ad[:])
	copy(p, b[:pageSize])
	copy(s.tag[:], b[pageSize:])
}

func (a *swapArea) open(n uint32, s swapSlot, p []byte) error {
	var iv [12]byte
	binary.LittleEndian.PutUint64(iv[:], s.nonce)
	var ad [4]byte
	put32(ad[:], n)
	b := make([]byte, pageSize+16)
	copy(b, p)
	copy(b[pageSize:], s.tag[:])
	if _, err := a.aead.Open(b[:0], iv[:], b, ad[:]); err != nil {
		return errSwapSum
	}
	copy(p, b[:pageSize])
	return nil
}

// do reads or writes places that follow one another.
func (a *swapArea) do(n uint32, p []byte, write bool) error {
	for len(p) > 0 {
		off, run := a.where(n)
		c := min(len(p), int(run)*pageSize)
		var err error
		if write {
			err = a.dev.WriteAt(p[:c], off)
		} else {
			err = a.dev.ReadAt(p[:c], off)
		}
		if err != nil {
			return err
		}
		p = p[c:]
		n += uint32(c / pageSize)
	}
	return nil
}

// ranked are the areas in the order in which they are filled.
func (w *swapper) ranked() (l []*swapArea) {
	for _, a := range &w.areas {
		if a != nil {
			l = append(l, a)
		}
	}
	slices.SortStableFunc(l, func(a, b *swapArea) int { return b.prio - a.prio })
	return l
}

func (w *swapper) total() (total, free uint64) {
	for _, a := range &w.areas {
		if a != nil {
			total += uint64(a.usable)
			free += uint64(a.usable - a.used)
		}
	}
	return
}

// allocSlot takes a place for a page of the group grp.
func (k *Kernel) allocSlot(grp int) (uint32, *swapArea) {
	if !k.cgSwapRoom(grp) {
		return 0, nil
	}
	for _, a := range k.sw.ranked() {
		if n, ok := a.alloc(); ok {
			s := a.slot(n)
			s.refs, s.grp = 1, uint16(grp)
			k.cgSwapped(grp, 1)
			return uint32(a.id)<<swapSlotBits | n, a
		}
	}
	return 0, nil
}

func (k *Kernel) areaOf(h uint32) (*swapArea, uint32) {
	return k.sw.areas[h>>swapSlotBits], h & (1<<swapSlotBits - 1)
}

// putSlot: one less points to the place.
func (k *Kernel) putSlot(h uint32) {
	a, n := k.areaOf(h)
	s := a.slot(n)
	if s.refs--; s.refs == 0 {
		k.cgSwapped(int(s.grp), -1)
		a.release(n)
	}
}

// regroup: the group with the number from is gone; its pages are to's.
func (w *swapper) regroup(from, to int) {
	for _, a := range &w.areas {
		if a == nil || from == 0 {
			continue
		}
		for _, c := range a.slots {
			for i := range c {
				if c[i].refs != 0 && int(c[i].grp) == from {
					c[i].grp = uint16(to)
				}
			}
		}
	}
}

// ---------------------------------------------------------------------------
// Out
// ---------------------------------------------------------------------------

func (v *vma) swappable() bool {
	return !v.shared && v.shm == nil && v.kind != vmaVDSO && !v.locked
}

func (w *swapper) hold(m *addrSpace, va, pa uintptr) {
	var i uint32
	if n := len(w.free); n > 0 {
		i, w.free = w.free[n-1], w.free[:n-1]
	} else {
		i = uint32(len(w.held))
		w.held = append(w.held, heldPage{})
	}
	h := &w.held[i]
	h.m, h.va, h.pa = m, va, pa
	w.nHeld++
	w.queue = append(w.queue, heldRef{i, h.seq})
	m.swap.set(va, swapHeld|i)
}

// unhold forgets a taken page, whose frame somebody else has now.
func (w *swapper) unhold(i uint32) {
	h := &w.held[i]
	*h = heldPage{seq: h.seq + 1}
	w.free = append(w.free, i)
	w.nHeld--
}

// spaces are the address spaces of all processes, each once, beginning with
// the one after that whose pages were taken last.
func (k *Kernel) spaces(only func(*addrSpace) bool) (l []*addrSpace, pids []int) {
	seen := map[*addrSpace]bool{}
	for pid, p := range k.procs {
		if m := p.mm; m != nil && !m.freed && !p.zombie && !seen[m] && (only == nil || only(m)) {
			seen[m] = true
			pids = append(pids, pid)
		}
	}
	slices.Sort(pids)
	i, _ := slices.BinarySearch(pids, k.sw.pid)
	pids = append(pids[i:len(pids):len(pids)], pids[:i]...)
	for _, pid := range pids {
		l = append(l, k.procs[pid].mm)
	}
	return l, pids
}

// takePages takes about n pages from processes, wherever the hand stands.
func (k *Kernel) takePages(n int, only func(*addrSpace) bool) (got int) {
	w := &k.sw
	l, pids := k.spaces(only)
	for i := 0; i <= len(l) && len(l) > 0 && got < n; i++ { // (the first one again at the end: what was before the hand)
		m, pid := l[i%len(l)], pids[i%len(l)]
		at := uintptr(0)
		if pid == w.pid && i == 0 {
			at = w.va
		}
		w.pid, w.va = pid, 0
		if !m.mu.TryLock() {
			continue // it is being changed, maybe by who needs the memory
		}
		m.k = k
		var out [shim.MaxTaken]shim.Taken
		for j := range m.vmas {
			v := &m.vmas[j]
			if v.end <= at || !v.swappable() {
				continue
			}
			for p := max(v.start, at); p < v.end && got < n; {
				c, next := shim.TakePages(m.id, p, v.end, &out)
				for _, t := range out[:c] {
					w.hold(m, t.VA, t.PA)
				}
				got += c
				p = next
				w.va = p
			}
			if got >= n {
				break
			}
		}
		m.mu.Unlock()
	}
	if got < n {
		w.va = 0
	}
	return got
}

// next is the oldest taken page that is still held and wanted by only.
func (w *swapper) next(only func(*addrSpace) bool) (heldRef, bool) {
	for i := w.head; i < len(w.queue); i++ {
		r := w.queue[i]
		if r.seq == ^uint32(0) || w.held[r.i].seq != r.seq || w.held[r.i].m == nil {
			w.queue[i].seq = ^uint32(0)
			if i == w.head {
				w.head++
			}
			continue
		}
		if only != nil && !only(w.held[r.i].m) {
			continue
		}
		w.queue[i].seq = ^uint32(0)
		if i == w.head {
			w.head++
		}
		return r, true
	}
	return heldRef{}, false
}

func (w *swapper) tidy() {
	if w.head < 1024 || w.head < len(w.queue)/2 {
		return
	}
	w.queue = w.queue[:copy(w.queue, w.queue[w.head:])]
	w.head = 0
}

func takenBytes(pa uintptr) []byte {
	return unsafe.Slice((*byte)(unsafe.Pointer(shim.PhysToVirt(pa))), pageSize)
}

func onlyZeros(p []byte) bool {
	for i := 0; i+8 <= len(p); i += 8 {
		if binary.NativeEndian.Uint64(p[i:]) != 0 {
			return false
		}
	}
	return true
}

// writeOut writes up to swapBatch of the pages taken first, and frees their
// frames; k.mu is given up while the disk works if away is set. It returns how
// many frames that were, and whether there was anything to write.
func (k *Kernel) writeOut(only func(*addrSpace) bool, away bool) (freed int, some bool) {
	w := &k.sw
	buf := w.buf
	if w.busy || buf == nil {
		buf = make([]byte, swapBatch*pageSize)
	} else {
		w.busy = true
		defer func() { w.busy = false }()
	}
	type going struct {
		heldRef
		h uint32
		a *swapArea
	}
	var l []going
	for len(l) < swapBatch && freed < swapBatch {
		r, ok := w.next(only)
		if !ok {
			break
		}
		some = true
		p := w.held[r.i]
		b := takenBytes(p.pa)
		if onlyZeros(b) {
			k.gone(r, swapZero)
			freed++
			continue
		}
		h, a := k.allocSlot(p.m.grp)
		if a == nil { // no place: it stays, at the queue's end
			w.queue = append(w.queue, r)
			some = false
			break
		}
		c := buf[len(l)*pageSize:][:pageSize]
		copy(c, b)
		_, n := k.areaOf(h)
		a.seal(n, c)
		l = append(l, going{r, h, a})
	}
	w.tidy()
	if len(l) == 0 {
		return freed, some
	}
	if away {
		k.mu.Unlock()
	}
	errs := make([]error, len(l))
	for s := 0; s < len(l); {
		e := s + 1
		for e < len(l) && l[e].h == l[e-1].h+1 && l[e].a == l[s].a {
			e++
		}
		err := l[s].a.do(l[s].h&(1<<swapSlotBits-1), buf[s*pageSize:e*pageSize], true)
		for ; s < e; s++ {
			errs[s] = err
		}
	}
	if away {
		k.mu.Lock()
	}
	for i, g := range l {
		switch still := w.held[g.i].seq == g.seq; {
		case still && errs[i] == nil:
			k.gone(g.heldRef, g.h)
			w.out++
			freed++
		case still:
			k.swapFailed(g.a, errs[i])
			w.queue = append(w.queue, g.heldRef)
			k.putSlot(g.h)
		default: // the process wanted it back in the meantime
			k.putSlot(g.h)
		}
	}
	return freed, some
}

// gone: the content of a taken page is where h says; its frame is free.
func (k *Kernel) gone(r heldRef, h uint32) {
	p := k.sw.held[r.i]
	p.m.swap.set(p.va, h)
	p.m.pagesMapped.Add(^uint64(0))
	shim.TakenFree(p.pa)
	k.sw.unhold(r.i)
}

func (k *Kernel) swapFailed(a *swapArea, err error) {
	if a.errs++; a.errs <= 8 {
		fmt.Fprintf(k.log, "[linux] swap: %s: %v\n", a.name, err)
	}
	if a.errs == 8 {
		fmt.Fprintf(k.log, "[linux] swap: nothing more is written to %s\n", a.name)
		a.leaving = true
	}
}

// swapOutLocked makes n frames free by writing pages of processes (of those
// that only takes) to swap space. It returns how many it could.
func (k *Kernel) swapOutLocked(n int, only func(*addrSpace) bool, away bool) (freed int) {
	if !swapOn.Load() {
		return 0
	}
	w := &k.sw
	for idle := 0; freed < n && idle < 3; {
		// Enough of them wait their time that a page in use is asked for again
		// before it is its turn: 1/64 of memory.
		target := int(min(max(shim.Snapshot().FramesTotal/64, 256), 16384))
		if only != nil {
			target = 2 * swapBatch
		}
		have := w.nHeld
		if only != nil {
			have = 0 // (not known: as many again)
		}
		took := 0
		if have < target {
			took = k.takePages(min(target-have, 8*swapBatch), only)
		}
		f, some := k.writeOut(only, away)
		if freed += f; f == 0 {
			idle++
		} else {
			idle = 0
		}
		if !some && took == 0 {
			break
		}
	}
	return freed
}

// swapRoom makes room in swap space's favour for a page that m could not get:
// of its own pages if it has as many as it may, else of anybody's.
func (k *Kernel) swapRoom(m *addrSpace) bool {
	if m.maxPages != 0 && m.pagesMapped.Load() >= m.maxPages {
		return k.swapOutLocked(2*swapBatch, func(o *addrSpace) bool { return o == m }, false) > 0
	}
	return k.swapOutLocked(4*swapBatch, nil, false) > 0
}

// swapWake tells the swapper that memory gets short (any path, no locks).
func swapWake() {
	if swapOn.Load() && shim.FreeFrames() < swapLow {
		select {
		case swapWakeFast <- struct{}{}:
		default:
		}
	}
}

// swapDaemon is the swapper: it works before anybody has to wait.
func (k *Kernel) swapDaemon() {
	for range k.sw.kick {
		k.mu.Lock()
		for swapOn.Load() && shim.FreeFrames() < swapHigh {
			swapPasses.Add(1)
			need := int(swapHigh - shim.FreeFrames())
			if k.relieve(min(need, 4*swapBatch), true) == 0 {
				break
			}
			k.mu.Unlock() // (others have their turn)
			k.mu.Lock()
		}
		k.mu.Unlock()
	}
}

// relieve frees up to n frames: file pages while there are many of them, or
// swapping is not wanted; then pages of processes; then file pages.
func (k *Kernel) relieve(n int, away bool) int {
	total := int(shim.Snapshot().FramesTotal)
	freed := 0
	if few := total * (100 - min(swappiness, 100)) / 100 / 16; k.pc.pages > max(few, total/50) {
		freed = k.sweepLocked(n)
	}
	if freed < n {
		freed += k.swapOutLocked(n-freed, nil, away)
	}
	if freed < n {
		freed += k.reclaimLocked(n - freed)
	}
	return freed
}

// ---------------------------------------------------------------------------
// Back
// ---------------------------------------------------------------------------

// giveBack maps the page va of v, which the table says is at h. It returns
// what faultIn does.
func (m *addrSpace) giveBack(v *vma, va uintptr, h uint32) (sig, code int) {
	k := m.k
	w := &k.sw
	if h != swapZero && h&swapHeld != 0 {
		i := h &^ swapHeld
		switch shim.GivePage(m.id, va, w.held[i].pa, v.prot) {
		case 0:
			m.swap.set(va, 0)
			w.unhold(i)
			return 0, 0
		case 3:
			return sigKILL, 0
		}
		return sigSEGV, segvMaperr // (cannot be)
	}
	if m.maxPages != 0 && m.pagesMapped.Load() >= m.maxPages {
		return sigKILL, 0
	}
	pa := shim.TakenAlloc(m.id)
	if pa == 0 {
		return sigKILL, 0
	}
	b := takenBytes(pa)
	if h == swapZero {
		clear(b)
	} else {
		a, n := k.areaOf(h)
		err := a.do(n, b, false)
		if err == nil {
			err = a.open(n, *a.slot(n), b)
		}
		if err != nil {
			shim.TakenFree(pa)
			fmt.Fprintf(k.log, "[linux] swap: %s: %v\n", a.name, err)
			return sigBUS, busAdrerr
		}
		w.in++
	}
	return m.install(v, va, h, pa)
}

// install maps the frame pa, which has the content of h, at va.
func (m *addrSpace) install(v *vma, va uintptr, h uint32, pa uintptr) (sig, code int) {
	switch shim.GivePage(m.id, va, pa, v.prot) {
	case 0:
		m.pagesMapped.Add(1)
		m.swap.set(va, 0)
		if h != swapZero {
			m.k.putSlot(h)
		}
		return 0, 0
	case 3:
		shim.TakenFree(pa)
		return sigKILL, 0
	}
	shim.TakenFree(pa)
	return sigSEGV, segvMaperr
}

// swapInAhead reads the page va of m, if it is in swap space, and those of its
// neighbours that lie next to it there, with k.mu given up while the disk
// works. It is only a help: what it does not do, faultIn does.
func (k *Kernel) swapInAhead(m *addrSpace, va uintptr) {
	const win = 8
	va = pageDown(va)
	h := m.swap.get(va)
	if !isOut(h) || h == swapZero {
		return
	}
	i := m.find(va)
	if i < 0 || m.vmas[i].prot == 0 {
		return
	}
	a, n := k.areaOf(h)
	lo, hi := va, va+pageSize
	for hi < min(va&^(win*pageSize-1)+win*pageSize, m.vmas[i].end) && m.swap.get(hi) == h+uint32((hi-va)/pageSize) {
		hi += pageSize
	}
	for lo > max(va&^(win*pageSize-1), m.vmas[i].start) && uint32((va-lo)/pageSize)+1 < n && m.swap.get(lo-pageSize) == h-uint32((va-lo)/pageSize)-1 {
		lo -= pageSize
	}
	first := n - uint32((va-lo)/pageSize)
	pas := make([]uintptr, 0, win)
	for p := lo; p < hi; p += pageSize {
		pa := shim.TakenAlloc(m.id)
		if pa == 0 {
			break
		}
		pas = append(pas, pa)
	}
	if lo+uintptr(len(pas))*pageSize <= va { // not even the one that is wanted
		for _, pa := range pas {
			shim.TakenFree(pa)
		}
		return
	}
	slots := make([]swapSlot, len(pas))
	for j := range slots {
		s := a.slot(first + uint32(j))
		s.refs++ // it stays where it is
		slots[j] = *s
	}
	base := h - uint32((va-lo)/pageSize)
	k.mu.Unlock()
	buf := make([]byte, len(pas)*pageSize)
	err := a.do(first, buf, false)
	good := 0
	for ; err == nil && good < len(pas); good++ {
		p := buf[good*pageSize:][:pageSize]
		if err = a.open(first+uint32(good), slots[good], p); err != nil {
			break
		}
		copy(takenBytes(pas[good]), p)
	}
	k.mu.Lock()
	for j, pa := range pas {
		p, hj := lo+uintptr(j)*pageSize, base+uint32(j)
		x := -1
		if j < good && !m.freed && m.swap.get(p) == hj {
			x = m.find(p)
		}
		if x < 0 || m.maxPages != 0 && m.pagesMapped.Load() >= m.maxPages {
			shim.TakenFree(pa)
		} else if m.install(&m.vmas[x], p, hj, pa); p == va || m.swap.get(p) == 0 {
			k.sw.in++
		}
		k.putSlot(hj)
	}
}

// forget drops what was taken of [at, at+n): nobody wants it any more.
func (m *addrSpace) forget(at, n uintptr) {
	for _, e := range m.swap.list(at, n) {
		m.swap.set(e.va, 0)
		switch {
		case e.h == swapZero:
		case e.h&swapHeld != 0:
			i := e.h &^ swapHeld
			shim.TakenFree(m.k.sw.held[i].pa)
			m.k.sw.unhold(i)
			m.pagesMapped.Add(^uint64(0))
		default:
			m.k.putSlot(e.h)
		}
	}
}

// settle maps the taken pages of m again that are still in memory, before a
// fork: parent and child share frames, not the queue. false: no memory.
func (m *addrSpace) settle() bool {
	for _, e := range m.swap.list(0, userLimit) {
		if e.h != swapZero && e.h&swapHeld != 0 {
			i := m.find(e.va)
			if i < 0 {
				continue
			}
			if sig, _ := m.giveBack(&m.vmas[i], e.va, e.h); sig != 0 {
				return false
			}
		}
	}
	return true
}

// shareSwap gives the child of a fork what m has in swap space.
func (m *addrSpace) shareSwap(child *addrSpace) {
	child.k = m.k
	for _, e := range m.swap.list(0, userLimit) {
		if e.h != swapZero {
			a, n := m.k.areaOf(e.h)
			a.slot(n).refs++
		}
		child.swap.set(e.va, e.h)
	}
}

// moveSwap: the pages of [from, from+n) are at to now (mremap).
func (m *addrSpace) moveSwap(from, to, n uintptr) {
	for _, e := range m.swap.list(from, n) {
		m.swap.set(e.va, 0)
		m.swap.set(e.va-from+to, e.h)
		if e.h != swapZero && e.h&swapHeld != 0 {
			m.k.sw.held[e.h&^swapHeld].va = e.va - from + to
		}
	}
}

// lock is mlock and munlock for [a, end): whether the pages may be taken.
func (m *addrSpace) lock(a, end uintptr, on bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []vma
	for _, v := range m.vmas {
		if v.end <= a || v.start >= end || v.locked == on {
			out = append(out, v)
			continue
		}
		if v.start < a {
			out = append(out, v.sub(v.start, a))
		}
		mid := v.sub(max(v.start, a), min(v.end, end))
		mid.locked = on
		out = append(out, mid)
		if v.end > end {
			out = append(out, v.sub(end, v.end))
		}
	}
	m.vmas = out
}

func (m *addrSpace) lockedKB() (n uint64) {
	for i := range m.vmas {
		if v := &m.vmas[i]; v.locked {
			n += uint64(v.end-v.start) / 1024
		}
	}
	return
}

// ---------------------------------------------------------------------------
// swapon, swapoff, /proc/swaps
// ---------------------------------------------------------------------------

// swapHeader reads the first page of an area (mkswap): how many pages it has,
// and which of them are bad.
func swapHeader(p []byte) (pages uint32, bad []uint32, ok bool) {
	if len(p) != pageSize || string(p[pageSize-10:]) != "SWAPSPACE2" || le32(p[1024:]) != 1 {
		return 0, nil, false // (also what a machine with the other byte order made)
	}
	last, n := le32(p[1028:]), le32(p[1032:])
	if last == 0 || last >= 1<<swapSlotBits || n > (pageSize-10-1536)/4 {
		return 0, nil, false
	}
	for i := range n {
		b := le32(p[1536+4*i:])
		if b == 0 || b > last {
			return 0, nil, false
		}
		bad = append(bad, b)
	}
	return last + 1, bad, true
}

func newSwapArea(pages uint32, bad []uint32) (*swapArea, error) {
	a := &swapArea{pages: pages, usable: pages - 1, next: 1, full: make([]uint64, (pages+63)/64), slots: make([][]swapSlot, (pages+swapChunk-1)/swapChunk)}
	a.full[0] = 1
	for _, b := range bad {
		if !a.isFull(b) {
			a.full[b/64] |= 1 << (b % 64)
			a.usable--
		}
	}
	if pages%64 != 0 {
		a.full[pages/64] |= ^uint64(0) << (pages % 64)
	}
	if a.usable == 0 {
		return nil, errnoError(-EINVAL)
	}
	var key [32]byte
	rand.Read(key[:])
	c, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	a.aead, err = cipher.NewGCM(c)
	return a, err
}

func (k *Kernel) swapPath(t *Thread, pathVA uint64) (string, *inode, *mount, int64) {
	path, e := k.pathArg(t, pathVA)
	if e != 0 {
		return "", nil, nil, e
	}
	res, e := k.lookupLocked(t, lookupReq{dirfd: atFDCWD, path: path, follow: true})
	if e != 0 {
		return "", nil, nil, e
	}
	name := path
	if d, ok := k.pathOf(t.fsys(), res.mnt, res.at); ok && res.at != nil {
		name = strings.TrimSuffix(d, "/") + "/" + res.name
	}
	return name, res.ino, res.mnt, 0
}

func (k *Kernel) sysSwapon(t *Thread, pathVA uint64, flags int) int64 {
	if flags&^(swapFlagPrefer|0x7fff|swapFlagDiscard) != 0 {
		return -EINVAL
	}
	if !t.cred.can(capSysAdmin) {
		return -EPERM
	}
	w := &k.sw
	id := slices.Index(w.areas[:], nil)
	if id < 0 {
		return -EPERM
	}
	name, ino, mnt, e := k.swapPath(t, pathVA)
	if e != 0 {
		return e
	}
	for _, a := range &w.areas {
		if a != nil && (a.ino == ino || a.blk != nil && ino.mode&sIFMT == sIFBLK && a.blk == k.blockByRdev(ino.rdev)) {
			return -EBUSY
		}
	}
	var dev BlockDevice
	var blk *blockDev
	var size int64
	switch ino.mode & sIFMT {
	case sIFBLK:
		if blk = k.blockByRdev(ino.rdev); blk == nil {
			return -ENXIO
		}
		if k.blockBusy(blk.dev) {
			return -EBUSY
		}
		if readOnlyDev(blk.dev) {
			return -EACCES
		}
		dev, size = blk.dev, blk.dev.Size()
	case sIFREG:
		x := ino.x
		if x == nil || x.fs.bs != pageSize {
			return -EINVAL // not on a disk (tmpfs), or its blocks are smaller than pages
		}
		if roAt(mnt, ino) {
			return -EROFS
		}
		if e := ext2Errno(x.fs.fsync(ino)); e != 0 {
			return e
		}
		dev, size = x.fs.dev, x.size
	case sIFDIR:
		return -EISDIR
	default:
		return -EINVAL
	}
	if size < 2*pageSize {
		return -EINVAL
	}
	head := make([]byte, pageSize)
	extents := []swapExtent{{0, uint32(min(size/pageSize, 1<<swapSlotBits-1)), 0}}
	if blk == nil {
		var ok bool
		if extents, ok = swapExtents(ino.x); !ok {
			return -EINVAL
		}
	}
	if err := dev.ReadAt(head, extents[0].off); err != nil {
		return -EIO
	}
	pages, bad, ok := swapHeader(head)
	if !ok || int64(pages) > size/pageSize {
		return -EINVAL
	}
	a, err := newSwapArea(pages, bad)
	if err != nil {
		return ext2Errno(err)
	}
	a.id, a.name, a.dev, a.blk, a.extents = id, name, dev, blk, extents
	if flags&swapFlagPrefer != 0 {
		a.prio = flags & 0x7fff
	} else {
		a.prio = -2 // (the next below the least)
		for _, o := range &w.areas {
			if o != nil {
				a.prio = min(a.prio, o.prio-1)
			}
		}
	}
	if blk != nil {
		if e := k.blkOpenLocked(blk, true, true); e != 0 {
			return e
		}
	} else {
		a.ino = ino
		ino.openCount++
		ino.x.swap = true
	}
	w.areas[id] = a
	if !w.started {
		w.started = true
		w.kick, w.buf = make(chan struct{}, 1), make([]byte, swapBatch*pageSize)
		swapWakeFast = w.kick
		go k.swapDaemon()
	}
	swapOn.Store(true)
	fmt.Fprintf(k.log, "[linux] swap: %d MiB in %s, encrypted, priority %d\n", a.usable/256, a.name, a.prio)
	return 0
}

// swapExtents are the places of a file on its disk; !ok: it has holes.
// Blocks that were never written (fallocate) will do.
func swapExtents(x *extInode) (l []swapExtent, ok bool) {
	pages := x.size / pageSize
	if pages >= 1<<swapSlotBits {
		return nil, false
	}
	for pg := int64(0); pg < pages; pg++ {
		b, err := x.fs.bmap(x, pg, false)
		if err != nil {
			return nil, false
		}
		if b == 0 {
			if b = x.reserved(uint32(pg)); b == 0 {
				return nil, false
			}
		}
		if n := len(l); n > 0 && l[n-1].off+int64(l[n-1].n)*pageSize == int64(b)*pageSize {
			l[n-1].n++
		} else {
			l = append(l, swapExtent{uint32(pg), 1, int64(b) * pageSize})
		}
	}
	return l, len(l) > 0
}

// reserved is the block of an extent that was never written.
func (x *extInode) reserved(pg uint32) uint32 {
	for _, e := range x.ext {
		if e.unwritten && pg >= e.lblk && pg < e.lblk+e.len {
			return e.pblk + pg - e.lblk
		}
	}
	return 0
}

func (k *Kernel) sysSwapoff(t *Thread, pathVA uint64) int64 {
	if !t.cred.can(capSysAdmin) {
		return -EPERM
	}
	_, ino, _, e := k.swapPath(t, pathVA)
	if e != 0 {
		return e
	}
	var a *swapArea
	for _, x := range &k.sw.areas {
		if x != nil && (x.ino != nil && x.ino == ino || x.blk != nil && ino.mode&sIFMT == sIFBLK && x.blk == k.blockByRdev(ino.rdev)) {
			a = x
		}
	}
	if a == nil {
		return -EINVAL
	}
	if a.leaving && a.errs < 8 {
		return -EBUSY // another swapoff
	}
	a.leaving = true
	for round := 0; a.used > 0; round++ {
		if e := k.emptyArea(t, a); e != 0 {
			a.leaving = a.errs >= 8
			return e
		}
		if a.used > 0 { // what is being written, or read ahead, just now
			k.blockLocked(t, nil, swapoffWait)
			if t.p.exiting || t.exit || k.signalPendingLocked(t) {
				a.leaving = a.errs >= 8
				return -EINTR
			}
		}
	}
	k.sw.areas[a.id] = nil
	if a.blk != nil {
		a.blk.closed(true, true)
	} else {
		a.ino.x.swap = false
		if a.ino.openCount--; a.ino.openCount == 0 {
			k.fileClosed(a.ino)
		}
	}
	if total, _ := k.sw.total(); total == 0 {
		swapOn.Store(false)
		for { // the taken pages go home
			r, ok := k.sw.next(nil)
			if !ok {
				break
			}
			p := k.sw.held[r.i]
			if i := p.m.find(p.va); i >= 0 {
				p.m.giveBack(&p.m.vmas[i], p.va, swapHeld|r.i)
			}
		}
		k.sw.tidy()
	}
	return 0
}

// emptyArea brings back all pages that are in a.
func (k *Kernel) emptyArea(t *Thread, a *swapArea) int64 {
	l, _ := k.spaces(nil)
	n := 0
	for _, m := range l {
		for _, e := range m.swap.list(0, userLimit) {
			if m.freed {
				break
			}
			if !isOut(e.h) || e.h == swapZero || int(e.h>>swapSlotBits) != a.id || m.swap.get(e.va) != e.h {
				continue
			}
			i := m.find(e.va)
			if i < 0 {
				continue
			}
			sig, _ := m.giveBack(&m.vmas[i], e.va, e.h)
			for try := 0; sig == sigKILL && try < 4 && (k.relieve(4*swapBatch, false) > 0); try++ {
				sig, _ = m.giveBack(&m.vmas[i], e.va, e.h)
			}
			switch sig {
			case 0:
			case sigKILL:
				return -ENOMEM
			default:
				return -EIO
			}
			if n++; n%64 == 0 {
				k.mu.Unlock()
				k.mu.Lock()
				if t.p.exiting || t.exit || k.signalPendingLocked(t) {
					return -EINTR
				}
			}
		}
	}
	return 0
}

func procSwaps(k *Kernel, _ *Process) string {
	var b strings.Builder
	b.WriteString("Filename\t\t\t\tType\t\tSize\t\tUsed\t\tPriority\n")
	tab := func(kb uint32) string {
		if kb < 10000000 {
			return "\t"
		}
		return ""
	}
	for _, a := range &k.sw.areas {
		if a == nil {
			continue
		}
		typ, name := "file\t", strings.NewReplacer(" ", `\040`, "\t", `\011`, "\n", `\012`, `\`, `\134`).Replace(a.name)
		if a.blk != nil {
			typ = "partition"
		}
		size, used := a.usable*4, a.used*4
		fmt.Fprintf(&b, "%s%*s%s\t%d\t%s%d\t%s%d\n", name, max(40-len(name), 1), " ", typ, size, tab(size), used, tab(used), a.prio)
	}
	return b.String()
}
