package linux

import (
	"errors"
	"sort"
	"sync"
	"sync/atomic"
	"unsafe"

	"cookie/shim"
)

// Process address-space layout (ADR-0004: the lower 47 bits; userLimit is
// the architecture's TASK_SIZE).
const (
	pageSize   = 4096
	minAddr    = 0x10000 // vm.mmap_min_addr
	stackTop   = 0x0000_7fff_ffff_0000
	stackSize  = 8 << 20 // RLIMIT_STACK; the whole range is a lazily backed VMA
	stackGuard = 1 << 20
	sigTrampVA = stackTop // one page above the stack: sigreturn trampoline
	mmapTop    = stackTop - stackSize - stackGuard - (1 << 30)
	dynBase    = 0x0000_5555_5555_0000 // ET_DYN (static-pie) load bias
	brkLimit   = 1 << 30
)

type vmaKind int

const (
	vmaAnon vmaKind = iota
	vmaImage
	vmaVDSO // the kernel's own frames (vdso.go)
	vmaHeap
	vmaStack
)

type vma struct {
	start, end uintptr
	prot       int
	kind       vmaKind
	file       *inode  // MAP_PRIVATE file mapping (nil: anonymous)
	off        uint64  // file offset of start
	name       string  // what /proc/<pid>/maps shows for loader-mapped images
	shared     bool    // MAP_SHARED file mapping (page-cache frames)
	shm        *shmObj // MAP_SHARED|MAP_ANONYMOUS: the shared frames (off: offset in it)
	mayWrite   bool    // the file was open for writing (mprotect PROT_WRITE)
	locked     bool    // mlock: its pages stay in memory
	mnt        *mount  // the mount a shared mapping's file was opened through
}

// sub returns the part [s, e) of v, keeping the file offset consistent.
func (v vma) sub(s, e uintptr) vma {
	w := v
	if w.file != nil || w.shm != nil {
		w.off += uint64(s - v.start)
	}
	w.start, w.end = s, e
	return w
}

// addrSpace is the kernel-side view of a process address space: VMAs plus
// the shim mm that holds its page tables.
type addrSpace struct {
	// mu excludes the fast fault path (fastfault.go), which runs without
	// k.mu, from every change to the VMAs or the page tables other than a
	// page install: whoever changes vmas, unmaps, reprotects, copies (fork)
	// or frees the space holds k.mu and then mu. Readers holding k.mu need
	// no mu (the fast path only adds pages and bumps pagesMapped).
	mu               sync.Mutex
	id               int
	vmas             []vma // sorted, non-overlapping
	brkStart, brkCur uintptr
	freed            bool
	k                *Kernel          // (set with grp)
	grp              int              // the control group that pages are charged to
	users            int              // processes sharing it (vfork: parent and child)
	pagesMapped      atomic.Uint64    // resident pages (the fast fault path adds without k.mu)
	maxPages         uint64           // resident page quota (0: none)
	shm              map[*shmObj]bool // shared anonymous objects its VMAs map (shm.go)
	lay              layout           // randomized placement (aslr.go)
	lockFuture       bool             // mlockall(MCL_FUTURE)
	none             bool             // a range became PROT_NONE after use (userCopy)
	swap             swapTable        // pages in swap space, or on their way (swap.go)
	membarrier       uint32           // registered membarrier(2) commands (membarrier.go)
}

var errNoMM = errors.New("no free address space")

func newAddrSpace() (*addrSpace, error) {
	id := shim.NewMM()
	if id == 0 {
		return nil, errNoMM
	}
	return &addrSpace{id: id, users: 1, lay: fixedLayout()}, nil
}

func (m *addrSpace) free() {
	if m != nil && !m.freed {
		if m.users--; m.users > 0 {
			return // still used by a vfork parent or child
		}
		m.mu.Lock()
		m.forget(0, userLimit)
		m.freed = true
		shim.FreeMM(m.id)
		m.vmas = nil
		m.mu.Unlock()
		m.syncShm() // after the page tables are gone
	}
}

func pageDown(v uintptr) uintptr { return v &^ (pageSize - 1) }
func pageUp(v uintptr) (uintptr, bool) {
	r := (v + pageSize - 1) &^ (pageSize - 1)
	return r, r >= v
}

// find returns the index of the VMA containing va or -1.
func (m *addrSpace) find(va uintptr) int {
	i := sort.Search(len(m.vmas), func(i int) bool { return m.vmas[i].end > va })
	if i < len(m.vmas) && m.vmas[i].start <= va {
		return i
	}
	return -1
}

// free reports whether [start, end) intersects no VMA.
func (m *addrSpace) rangeFree(start, end uintptr) bool {
	if start < minAddr || end > userLimit || end <= start {
		return false
	}
	i := sort.Search(len(m.vmas), func(i int) bool { return m.vmas[i].end > start })
	return i == len(m.vmas) || m.vmas[i].start >= end
}

func (m *addrSpace) insert(v vma) {
	v.locked = v.locked || m.lockFuture
	i := sort.Search(len(m.vmas), func(i int) bool { return m.vmas[i].start >= v.start })
	m.vmas = append(m.vmas, vma{})
	copy(m.vmas[i+1:], m.vmas[i:])
	m.vmas[i] = v
	if v.shm != nil {
		m.syncShm()
	}
}

// carve removes [start, end) from the VMAs (splitting them) and unmaps it.
func (m *addrSpace) carve(start, end uintptr) {
	var out []vma
	for _, v := range m.vmas {
		if v.end <= start || v.start >= end {
			out = append(out, v)
			continue
		}
		if v.start < start {
			out = append(out, v.sub(v.start, start))
		}
		if v.end > end {
			out = append(out, v.sub(end, v.end))
		}
	}
	m.vmas = out
	m.unmap(start, end-start)
	if len(m.shm) > 0 {
		m.syncShm()
	}
}

// unmap drops the pages of a range from the page tables and the count.
func (m *addrSpace) unmap(start, n uintptr) {
	m.pagesMapped.Add(-shim.Unmap(m.id, start, n))
	m.forget(start, n)
}

// findGap returns a free, page-aligned range of n bytes, top-down below top.
func (m *addrSpace) findGap(n, top uintptr) (uintptr, bool) {
	hi := top
	for i := len(m.vmas) - 1; i >= -1; i-- {
		lo := uintptr(minAddr)
		if i >= 0 {
			lo = m.vmas[i].end
		}
		if i >= 0 && m.vmas[i].start >= hi {
			continue
		}
		if hi > lo && hi-lo >= n {
			return hi - n, true
		}
		if i >= 0 {
			hi = min(hi, m.vmas[i].start)
		}
	}
	return 0, false
}

// faultIn backs the page containing va if a VMA allows the access.
// It returns 0, or the signal to raise: SIGSEGV (no VMA / no permission)
// or SIGKILL (out of memory).
func (m *addrSpace) faultIn(va uintptr, write, exec bool) (sig int, code int) {
	i := m.find(va)
	if i < 0 {
		return sigSEGV, segvMaperr
	}
	v := m.vmas[i]
	if write && v.prot&shim.ProtWrite == 0 || exec && v.prot&shim.ProtExec == 0 ||
		!write && !exec && v.prot&(shim.ProtRead|shim.ProtWrite|shim.ProtExec) == 0 {
		return sigSEGV, segvAccerr
	}
	if h := m.swap.get(pageDown(va)); h != 0 {
		return m.giveBack(&v, pageDown(va), h)
	}
	if write {
		switch ok, oom := shim.BreakCOW(m.id, va); {
		case ok:
			return 0, 0 // present: a frame shared after fork or with the page cache
		case oom:
			return sigKILL, 0
		}
	}
	if m.maxPages != 0 && m.pagesMapped.Load() >= m.maxPages {
		return sigKILL, 0 // quota exhausted: the process is OOM-killed
	}
	if v.shm != nil { // shared anonymous page: the object's frame itself
		o := uint64(pageDown(va)-v.start) + v.off
		if o >= (v.shm.size+pageSize-1)&^(pageSize-1) {
			return sigBUS, busAdrerr // the whole page lies past the end
		}
		if v.shm.pages[int64(o/pageSize)] == 0 && !v.shm.inodeRef && shim.GroupFull(m.grp) != 0 {
			return sigKILL, 0
		}
		pa, fresh := v.shm.frame(int64(o / pageSize)) // the object's, not counted as the process's own
		if fresh && !v.shm.inodeRef && m.grp != 0 {   // (a file of tmpfs is charged by its size)
			shim.ChargeFrame(pa, m.grp)
			v.shm.k = m.k
			m.k.cgShared(pa, 1)
		}
		if pa == 0 {
			return sigKILL, 0 // no frame left outside the kernel's reserve: OOM
		}
		switch shim.MapFrame(m.id, pageDown(va), pa, v.prot) {
		case 0, 2:
			return 0, 0
		case 3:
			return sigKILL, 0
		}
		return sigSEGV, segvMaperr
	}
	var src unsafe.Pointer
	var n uintptr
	if v.file != nil { // file page
		fo := v.off + uint64(pageDown(va)-v.start)
		size := uint64(inodeSize(v.file))
		if fo >= (size+pageSize-1)&^(pageSize-1) {
			return sigBUS, busAdrerr // the whole page lies beyond EOF
		}
		var page [pageSize]byte
		if x := v.file.x; x != nil {
			c, err := x.fs.page(x, int64(fo/pageSize))
			if err != nil {
				return sigBUS, busObjerr // the page could not be read (I/O error)
			}
			if v.shared { // MAP_SHARED: the page-cache frame itself
				switch shim.MapFrame(m.id, pageDown(va), c.pa, v.prot) {
				case 0, 2:
					return 0, 0
				case 3:
					return sigKILL, 0
				}
				return sigSEGV, segvMaperr
			}
			if !write && size-fo >= pageSize {
				return m.mapCached(v, pageDown(va), c.pa)
			}
			copy(page[:], pageBytes(c)[:min(size-fo, pageSize)])
		} else if v.file.mem != nil {
			copy(page[:], v.file.mem.read(int64(fo), pageSize))
		} else {
			copy(page[:], v.file.data[fo:min(size, fo+pageSize)])
		}
		src, n = unsafe.Pointer(&page[0]), pageSize
	}
	switch shim.Map(m.id, pageDown(va), v.prot, src, n) {
	case 0:
		m.pagesMapped.Add(1)
	case 2: // mapped meanwhile (another thread)
	case 3:
		return sigKILL, 0
	default:
		return sigSEGV, segvMaperr
	}
	if v.file != nil && v.file.x == nil && !write {
		m.faultAround(v, pageDown(va))
	}
	return 0, 0
}

// faultAroundPages is the window a read fault on a private file mapping
// also backs, as Linux's fault_around_bytes (64 KiB, aligned).
const faultAroundPages = 16

var faultAroundMapped atomic.Uint64 // pages backed by faultAround ([perf])

// mapCached backs the page va of the private file mapping v, whose data is in
// the page-cache frame pa, and the other pages of the aligned window around it
// as Linux's filemap_map_pages: only pages already in the page cache (no
// I/O), only inside v and wholly before EOF, never past the resident quota,
// and never over a page that is already mapped. The process reads the cache's
// frames; a page of its own comes with the first write (shim, cow.go).
func (m *addrSpace) mapCached(v vma, va, pa uintptr) (sig, code int) {
	const win = faultAroundPages * pageSize
	at := va &^ (win - 1)
	var pas [shim.MaxMapCached]uintptr
	want := int((va - at) / pageSize)
	pas[want] = pa
	room := uint64(faultAroundPages)
	if m.maxPages != 0 {
		room = m.maxPages - min(m.maxPages, m.pagesMapped.Load())
	}
	size := uint64(inodeSize(v.file))
	for i := range pas {
		p := at + uintptr(i)*pageSize
		if i == want || p < v.start || p >= v.end || room <= 1 || m.swap.get(p) != 0 {
			continue
		}
		fo := v.off + uint64(p-v.start)
		if fo >= size || size-fo < pageSize {
			break // what lies past the end reads as zeros: a page of its own (faultIn)
		}
		if c := v.file.x.pages[int64(fo/pageSize)]; c != nil {
			pas[i] = c.pa
			room--
		}
	}
	mapped, r := shim.MapCached(m.id, at, &pas, want, v.prot)
	m.pagesMapped.Add(uint64(mapped))
	if mapped > 1 {
		faultAroundMapped.Add(uint64(mapped - 1))
	}
	switch r {
	case 0, 2:
		return 0, 0
	case 3:
		return sigKILL, 0
	}
	return sigSEGV, segvMaperr
}

// faultAround does the same for a file that is not in the page cache (the
// initramfs, tmpfs): each page is a private copy with v's protection.
func (m *addrSpace) faultAround(v vma, va uintptr) {
	win := uintptr(faultAroundPages * pageSize)
	lo, hi := max(va&^(win-1), v.start), min(va&^(win-1)+win, v.end)
	size := uint64(inodeSize(v.file))
	for p := lo; p < hi; p += pageSize {
		if p == va || m.swap.get(p) != 0 {
			continue
		}
		if m.maxPages != 0 && m.pagesMapped.Load() >= m.maxPages {
			return
		}
		fo := v.off + uint64(p-v.start)
		if fo >= size {
			return
		}
		var page [pageSize]byte
		if v.file.mem != nil {
			copy(page[:], v.file.mem.read(int64(fo), pageSize))
		} else {
			copy(page[:], v.file.data[fo:min(size, fo+pageSize)])
		}
		switch shim.Map(m.id, p, v.prot, unsafe.Pointer(&page[0]), pageSize) {
		case 0:
			m.pagesMapped.Add(1)
			faultAroundMapped.Add(1)
		case 2: // already mapped: keep it (it may hold private writes)
		default:
			return // out of frames or no mm: the real fault reports it
		}
	}
}

// copyIn copies len(dst) bytes from user va, backing absent pages that the
// VMAs allow. EFAULT for any unmapped, forbidden or kernel address.
func (k *Kernel) copyInLocked(p *Process, va uint64, dst []byte) error {
	return k.userCopy(p, va, dst, false)
}

func (k *Kernel) copyOutLocked(p *Process, va uint64, src []byte) error {
	return k.userCopy(p, va, src, true)
}

var errFault = errors.New("EFAULT")

// touchesNone reports whether part of [va, va+n) is mapped PROT_NONE. Its
// pages may be present, and on amd64 nothing but this keeps the kernel from
// reading them.
func (m *addrSpace) touchesNone(va, n uintptr) bool {
	i := sort.Search(len(m.vmas), func(i int) bool { return m.vmas[i].end > va })
	for ; i < len(m.vmas) && m.vmas[i].start < va+n; i++ {
		if m.vmas[i].prot&(shim.ProtRead|shim.ProtWrite|shim.ProtExec) == 0 {
			return true
		}
	}
	return false
}

func (k *Kernel) userCopy(p *Process, va uint64, buf []byte, out bool) error {
	n := uintptr(len(buf))
	if n == 0 {
		return nil
	}
	if va >= userLimit || uint64(n) > userLimit-va {
		return errFault
	}
	if p.mm.none && p.mm.touchesNone(uintptr(va), n) {
		return errFault
	}
	done := uintptr(0)
	for tries := 0; done < n; tries++ {
		var c uintptr
		if out {
			c = shim.CopyOut(p.mm.id, uintptr(va)+done, unsafe.Pointer(&buf[done]), n-done)
		} else {
			c = shim.CopyIn(p.mm.id, unsafe.Pointer(&buf[done]), uintptr(va)+done, n-done)
		}
		done += c
		if done == n {
			return nil
		}
		if c == 0 && tries > 0 {
			// Second failure at the same address after faulting it in: the
			// page exists but forbids the access (e.g. a write to text).
			return errFault
		}
		if sig, _ := k.faultInLocked(p.mm, uintptr(va)+done, out, false); sig != 0 {
			return errFault
		}
		if c != 0 {
			tries = 0
		}
	}
	return nil
}

func (k *Kernel) readU64(p *Process, va uint64) (uint64, error) {
	var b [8]byte
	if err := k.copyInLocked(p, va, b[:]); err != nil {
		return 0, err
	}
	return le64(b[:]), nil
}

func (k *Kernel) readString(p *Process, va uint64, max int) (string, error) {
	var out []byte
	var b [1]byte
	for len(out) < max {
		if err := k.copyInLocked(p, va+uint64(len(out)), b[:]); err != nil {
			return "", err
		}
		if b[0] == 0 {
			return string(out), nil
		}
		out = append(out, b[0])
	}
	return "", errNameTooLong
}

var errNameTooLong = errors.New("ENAMETOOLONG")

func le64(b []byte) uint64 {
	return uint64(b[0]) | uint64(b[1])<<8 | uint64(b[2])<<16 | uint64(b[3])<<24 |
		uint64(b[4])<<32 | uint64(b[5])<<40 | uint64(b[6])<<48 | uint64(b[7])<<56
}

func le32(b []byte) uint32 {
	return uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24
}

func put64(b []byte, v uint64) {
	for i := 0; i < 8; i++ {
		b[i] = byte(v >> (8 * i))
	}
}

func put32(b []byte, v uint32) {
	for i := 0; i < 4; i++ {
		b[i] = byte(v >> (8 * i))
	}
}

// ---------------------------------------------------------------------------
// mmap / munmap / mprotect / brk / madvise
// ---------------------------------------------------------------------------

const (
	mapShared         = 0x01
	mapPrivate        = 0x02
	mapSharedValidate = 0x03
	mapFixed          = 0x10
	mapAnonymous      = 0x20
	mapNoreserve      = 0x4000
	mapPopulate       = 0x8000
	mapGrowsdown      = 0x0100
	mapDenywrite      = 0x0800
	mapExecutable     = 0x1000
	mapLocked         = 0x2000
	mapNonblock       = 0x10000
	mapStack          = 0x20000
	mapFixedNoreplace = 0x100000
	mapKnown          = mapShared | mapPrivate | mapFixed | mapAnonymous | mapNoreserve | mapPopulate |
		mapGrowsdown | mapDenywrite | mapExecutable | mapLocked | mapNonblock | mapStack | mapFixedNoreplace
)

func (k *Kernel) sysMmap(t *Thread, addr, length uint64, prot, flags int, fd int64, off uint64) int64 {
	m := t.p.mm
	if length == 0 || off&(pageSize-1) != 0 || prot&^(shim.ProtRead|shim.ProtWrite|shim.ProtExec) != 0 {
		return -EINVAL
	}
	n, ok := pageUp(uintptr(length))
	if !ok || n > userLimit {
		return -ENOMEM
	}
	var file *inode
	var devMem *shmObj // a display buffer (drm.go)
	if flags&mapAnonymous == 0 {
		e := t.p.fds.fd[int(fd)]
		if e == nil || e.f.pathOnly {
			return -EBADF
		}
		df, drm := e.f.dev.(*drmFile)
		if pf, ring := e.f.dev.(interface {
			mapFor(off, n uint64) (*shmObj, uint64, int64)
		}); (drm || ring) && e.f.kind == fileDevice {
			if !e.f.readable() || !e.f.writable() && prot&shim.ProtWrite != 0 {
				return -EACCES
			}
			if flags&mapShared == 0 || prot&shim.ProtExec != 0 {
				return -EINVAL
			}
			var r int64
			if ring {
				devMem, off, r = pf.mapFor(off, uint64(n))
			} else if devMem, r = df.mapFor(off, uint64(n)); r == 0 {
				off = 0
			}
			if r != 0 {
				return r
			}
		} else if e.f.kind != fileInode || !e.f.ino.isReg() || e.f.ino.mq != nil {
			return -ENODEV // pipes, devices, directories: no mmap
		}
		if !e.f.readable() {
			return -EACCES
		}
		if devMem == nil {
			file = e.f.ino
		}
	}
	shared, mayWrite := false, false
	switch flags & mapSharedValidate {
	case mapPrivate:
	case mapShared, mapSharedValidate:
		// Shared file mappings use page-cache frames (ext2) or move a tmpfs
		// file's content into frames (shm.go); anonymous ones get an shmObj.
		if file == nil {
			shared = true
			break
		}
		if file.x == nil && (file.gen != nil || file.synth) {
			return -ENODEV // generated procfs/sysfs content
		}
		e := t.p.fds.fd[int(fd)]
		if file.fz != nil {
			if e.f.writable() {
				return -ENODEV // (what is written there would not reach the program)
			}
			if prot&shim.ProtWrite != 0 {
				return -EACCES
			}
			break
		}
		mayWrite = e.f.writable() && !roAt(nil, file)
		if prot&shim.ProtExec != 0 && e.f.mnt != nil && e.f.mnt.flags&msNoexec != 0 {
			return -EPERM // path_noexec
		}
		if prot&shim.ProtWrite != 0 && !mayWrite {
			return -EACCES
		}
		if file.seals&(sealWrite|sealFuture) != 0 {
			if prot&shim.ProtWrite != 0 {
				return -EPERM
			}
			mayWrite = false
		}
		if file.x == nil {
			if r := k.toFrames(file); r != 0 {
				return r
			}
		} else {
			file.x.shared = true
		}
		shared = true
	default:
		return -EINVAL
	}
	if flags&mapSharedValidate == mapSharedValidate && flags&^mapKnown != 0 {
		return -EOPNOTSUPP
	}
	if prot&shim.ProtWrite != 0 && prot&shim.ProtExec != 0 {
		// SCTLR_EL1.WXN: a writable page is never executable. Refused
		// openly instead of silently mapping it non-executable.
		return -EACCES
	}
	if t.p.vmOver(uint64(n), file == nil && !shared && prot&shim.ProtWrite != 0) {
		return -ENOMEM // RLIMIT_AS, RLIMIT_DATA
	}
	var at uintptr
	switch {
	case flags&(mapFixed|mapFixedNoreplace) != 0:
		at = uintptr(addr)
		if at&(pageSize-1) != 0 {
			return -EINVAL
		}
		if at < minAddr || at+n > userLimit || at+n < at {
			return -ENOMEM
		}
		if !m.rangeFree(at, at+n) {
			if flags&mapFixedNoreplace != 0 {
				return -EEXIST
			}
			m.carve(at, at+n)
		}
	default:
		hint := pageDown(uintptr(addr))
		if hint != 0 && m.rangeFree(hint, hint+n) {
			at = hint
		} else if g, ok := m.findGap(n, m.lay.mmapTop); ok {
			at = g
		} else {
			return -ENOMEM
		}
	}
	nv := vma{start: at, end: at + n, prot: prot, kind: vmaAnon, file: file, off: off, shared: shared, mayWrite: mayWrite, locked: flags&mapLocked != 0}
	if e := t.p.fds.fd[int(fd)]; shared && file != nil && e != nil {
		nv.mnt = e.f.mnt
	}
	switch {
	case devMem != nil:
		nv.shm, nv.off, nv.shared, nv.mayWrite = devMem, off, false, t.p.fds.fd[int(fd)].f.writable()
	case shared && file == nil:
		nv.shm, nv.off, nv.shared, nv.mayWrite = newShm(uint64(n)), 0, false, true
	case shared && file.x == nil:
		nv.shm = file.mem // the tmpfs file's frames (off: the file offset)
	}
	m.insert(nv)
	if nv.shared && nv.mayWrite && file != nil && file.x != nil {
		file.x.wshared = true // (after insert: settleShared looks for the mapping)
	}
	if (m.lockFuture || nv.locked) && prot != 0 {
		k.populate(m, at, at+n) // (what is behind the end of the file cannot be, and is no error)
	}
	if flags&mapPopulate != 0 && prot != 0 {
		for p := at; p < at+n; p += pageSize {
			if sig, _ := k.faultInLocked(m, p, false, false); sig != 0 {
				break // MAP_POPULATE is best effort, as on Linux
			}
		}
	}
	return int64(at)
}

func (k *Kernel) sysMunmap(t *Thread, addr, length uint64) int64 {
	a := uintptr(addr)
	if a&(pageSize-1) != 0 || length == 0 {
		return -EINVAL
	}
	n, ok := pageUp(uintptr(length))
	if !ok || a >= userLimit || n > userLimit-a {
		return -EINVAL
	}
	t.p.mm.carve(a, a+n)
	return 0
}

func (k *Kernel) sysMprotect(t *Thread, addr, length uint64, prot int) int64 {
	m := t.p.mm
	a := uintptr(addr)
	if a&(pageSize-1) != 0 || prot&^(shim.ProtRead|shim.ProtWrite|shim.ProtExec) != 0 {
		return -EINVAL
	}
	n, ok := pageUp(uintptr(length))
	if !ok || a+n < a {
		return -ENOMEM
	}
	if n == 0 {
		return 0
	}
	if prot&shim.ProtWrite != 0 && prot&shim.ProtExec != 0 {
		return -EACCES // WXN, see sysMmap
	}
	// Every page must be mapped (Linux: ENOMEM otherwise).
	for p := a; p < a+n; {
		i := m.find(p)
		if i < 0 {
			return -ENOMEM
		}
		if v := m.vmas[i]; (v.shared || v.shm != nil || v.kind == vmaVDSO) && !v.mayWrite && prot&shim.ProtWrite != 0 {
			return -EACCES
		}
		p = m.vmas[i].end
	}
	var out []vma
	for _, v := range m.vmas {
		if v.end <= a || v.start >= a+n {
			out = append(out, v)
			continue
		}
		if v.start < a {
			out = append(out, v.sub(v.start, a))
		}
		mid := v.sub(max(v.start, a), min(v.end, a+n))
		mid.prot = prot
		out = append(out, mid)
		if v.end > a+n {
			out = append(out, v.sub(a+n, v.end))
		}
	}
	m.vmas = out
	if prot == 0 {
		m.none = true
	}
	shim.Protect(m.id, a, n, prot)
	return 0
}

func (k *Kernel) sysBrk(t *Thread, want uint64) int64 {
	m := t.p.mm
	cur := m.brkCur
	w := uintptr(want)
	if w < m.brkStart || w > m.brkStart+brkLimit {
		return int64(cur)
	}
	oldEnd, _ := pageUp(cur)
	newEnd, ok := pageUp(w)
	if !ok {
		return int64(cur)
	}
	switch {
	case newEnd > oldEnd:
		if !m.rangeFree(oldEnd, newEnd) || t.p.vmOver(uint64(newEnd-oldEnd), true) {
			return int64(cur)
		}
		if i := m.find(oldEnd - 1); i >= 0 && m.vmas[i].kind == vmaHeap {
			m.vmas[i].end = newEnd
		} else {
			m.insert(vma{start: oldEnd, end: newEnd, prot: shim.ProtRead | shim.ProtWrite, kind: vmaHeap})
		}
	case newEnd < oldEnd:
		m.carve(newEnd, oldEnd)
	}
	m.brkCur = w
	return int64(w)
}

const (
	madvNormal, madvRandom, madvSequential, madvWillneed = 0, 1, 2, 3
	madvDontneed                                         = 4
	madvFree                                             = 8
	madvDontdump, madvDodump                             = 16, 17
)

func (k *Kernel) sysMadvise(t *Thread, addr, length uint64, advice int) int64 {
	a := uintptr(addr)
	if a&(pageSize-1) != 0 {
		return -EINVAL
	}
	n, ok := pageUp(uintptr(length))
	if !ok || a+n < a {
		return -EINVAL
	}
	m := t.p.mm
	switch advice {
	case madvNormal, madvRandom, madvSequential, madvWillneed:
		return 0
	case madvDontdump, madvDodump:
		// Only what a core dump would contain; no core dumps are written
		// here, so this is the range check alone (ENOMEM on a hole, as Linux).
		for p := a; p < a+n; {
			i := m.find(p)
			if i < 0 {
				return -ENOMEM
			}
			p = m.vmas[i].end
		}
		return 0
	case madvDontneed, madvFree:
		for p := a; p < a+n; {
			i := m.find(p)
			if i < 0 {
				return -ENOMEM
			}
			if m.vmas[i].kind == vmaVDSO {
				return -EINVAL
			}
			p = m.vmas[i].end
		}
		m.unmap(a, n) // VMAs stay: the next touch gets a zero page
		return 0
	}
	return -EINVAL
}

func ptr(b *byte) unsafe.Pointer { return unsafe.Pointer(b) }

// msync: write back shared file mappings in [addr, addr+len).
func (k *Kernel) sysMsync(t *Thread, addr, length uint64, flags int) int64 {
	const msAsync, msInvalidate, msSync = 1, 2, 4
	a := uintptr(addr)
	if a&(pageSize-1) != 0 || flags&^(msAsync|msInvalidate|msSync) != 0 || flags&(msAsync|msSync) == msAsync|msSync {
		return -EINVAL
	}
	n, ok := pageUp(uintptr(length))
	if !ok || a+n < a {
		return -ENOMEM
	}
	m := t.p.mm
	seen := map[*inode]bool{}
	for p := a; p < a+n; {
		i := m.find(p)
		if i < 0 {
			return -ENOMEM
		}
		v := m.vmas[i]
		if v.shared && v.file != nil && v.file.x != nil && !seen[v.file] {
			seen[v.file] = true
			if e := ext2Errno(v.file.x.fs.fsync(v.file)); e != 0 {
				return e
			}
		}
		p = v.end
	}
	return 0
}
