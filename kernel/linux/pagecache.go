package linux

import "cookie/shim"

// Page-cache reclaim. ext2 file pages live in frames taken from the shared
// physical pool; without reclaim a large read would grow the cache into
// the runtime domain's reserve. Frames are taken through cacheAlloc,
// which keeps free memory above a low watermark by evicting cached pages
// with the CLOCK (second chance) algorithm: a page used since the hand
// last passed it is spared once. A page is evicted only when it is clean
// (its data is on disk) and its inode has never been mapped MAP_SHARED
// (those frames may be in a user page table: Cookie has no reverse map
// to unmap them, so they stay until the inode goes, as before). Dirty
// pages become evictable after writeback (5 s, or at once when nothing
// clean is left). A user allocation that finds no frame reclaims before
// the process is OOM-killed (faultInLocked).

const (
	cacheLowSlack  = 2048 // frames above the user reserve: below this, reclaim (8 MiB)
	cacheHighSlack = 4096 // reclaim until this much is free (16 MiB)
)

type pageRef struct {
	x  *extInode
	pg int64
	c  *cpage
}

type pageCache struct {
	ring    []pageRef
	hand    int
	only    *cgroup                 // reclaim: what this one is charged for
	pages   int                     // frames held by the cache
	evicted uint64                  // pages reclaimed ([res] report)
	freeFn  func(pa uintptr)        // shim.DMAFree; host tests replace it
	allocFn func() (pa, va uintptr) // host tests: frames from the Go heap
}

func (k *Kernel) cacheLow() uint64  { return shim.UserReserveFrames + cacheLowSlack }
func (k *Kernel) cacheHigh() uint64 { return shim.UserReserveFrames + cacheHighSlack }

// cacheAlloc returns a zeroed frame for a page-cache page of x, reclaiming
// first when free memory is under the low watermark. The page cache does
// not take frames from the reserve: it fails (and the read reports it)
// rather than starve the runtime domain.
func (k *Kernel) cacheAlloc() (pa, va uintptr) {
	if k.pc.allocFn != nil {
		pa, va = k.pc.allocFn()
		k.pc.pages++
		return pa, va
	}
	if free := shim.FreeFrames(); free < k.cacheLow() {
		if n := int(k.cacheHigh() - free); k.reclaimLocked(n) < n/2 {
			k.swapOutLocked(n/2, nil, false)
		}
		if shim.FreeFrames() <= shim.UserReserveFrames {
			return 0, 0
		}
	}
	if c := k.cgByID[shim.GroupFull(k.charge)]; c != nil && c.parent != nil {
		c.memEvent(func(e *cgMemEvents) { e.max++ })
		k.reclaimGroup(c, 32) // (if there was nothing: the next page of the process itself is refused)
	}
	pa, va = shim.DMAAlloc()
	if pa != 0 {
		k.pc.pages++
		k.cgCached(pa, 1)
	}
	return pa, va
}

// cacheAdd records a page just inserted in x.pages.
func (k *Kernel) cacheAdd(x *extInode, pg int64, c *cpage) {
	pc := &k.pc
	if len(pc.ring) > 2*pc.pages+64 { // mostly pages freed elsewhere: compact
		live := pc.ring[:0]
		for _, r := range pc.ring {
			if r.x.pages[r.pg] == r.c {
				live = append(live, r)
			}
		}
		clear(pc.ring[len(live):])
		pc.ring, pc.hand = live, 0
	}
	pc.ring = append(pc.ring, pageRef{x, pg, c})
}

// cacheFree returns the frame of a page leaving the cache.
func (k *Kernel) cacheFree(c *cpage) {
	k.cgCached(c.pa, -1)
	if k.pc.freeFn != nil {
		k.pc.freeFn(c.pa)
	} else {
		shim.DMAFree(c.pa)
	}
	k.pc.pages--
}

// reclaimLocked evicts up to n cached pages; it returns how many it freed.
// Two sweeps of the clock: the first clears reference bits, the second
// takes those still unused. When no clean page could be taken, dirty data
// is written back once and the sweep repeated.
func (k *Kernel) reclaimLocked(n int) int {
	freed := k.sweepLocked(n)
	if freed < n && k.pc.dirtyCandidates() {
		k.syncAll()
		freed += k.sweepLocked(n - freed)
	}
	return freed
}

func (pc *pageCache) dirtyCandidates() bool {
	for _, r := range pc.ring {
		if r.c.dirty && !r.x.shared && r.x.pages[r.pg] == r.c {
			return true
		}
	}
	return false
}

func (k *Kernel) sweepLocked(n int) int {
	pc := &k.pc
	freed := 0
	for steps := 2 * len(pc.ring); freed < n && steps > 0 && len(pc.ring) > 0; steps-- {
		if pc.hand >= len(pc.ring) {
			pc.hand = 0
		}
		r := pc.ring[pc.hand]
		switch {
		case r.x.pages[r.pg] != r.c: // already gone (truncate, release, unmount)
			pc.drop()
			continue
		case r.x.shared || r.c.dirty || pc.mapped(r.c):
		case pc.only != nil && !k.cgByID[shim.FrameGroup(r.c.pa)].under(pc.only):
		case r.c.ref:
			r.c.ref = false
		default:
			delete(r.x.pages, r.pg)
			k.cacheFree(r.c)
			pc.evicted++
			freed++
			pc.drop()
			continue
		}
		pc.hand++
	}
	return freed
}

// drop removes the entry under the hand (order is kept: the clock moves on).
func (pc *pageCache) drop() {
	last := len(pc.ring) - 1
	pc.ring[pc.hand] = pc.ring[last]
	pc.ring[last] = pageRef{}
	pc.ring = pc.ring[:last]
}

// reclaimable counts the cached pages reclaim could take now (MemAvailable).
func (pc *pageCache) reclaimable() int {
	n := 0
	for _, r := range pc.ring {
		if r.x.pages[r.pg] == r.c && !r.x.shared && !r.c.dirty && !pc.mapped(r.c) {
			n++
		}
	}
	return n
}

// faultInLocked is m.faultIn with reclaim: a fault that found no frame
// (SIGKILL: out of memory) is retried once after evicting cache pages.
func (k *Kernel) faultInLocked(m *addrSpace, va uintptr, write, exec bool) (int, int) {
	sig, code := m.faultIn(va, write, exec)
	for n := 0; sig == sigKILL && m.grp != 0 && n < 8 && k.cgRoom(m); n++ {
		sig, code = m.faultIn(va, write, exec)
	}
	if sig == sigKILL && k.reclaimLocked(cacheHighSlack) > 0 {
		sig, code = m.faultIn(va, write, exec)
	}
	for n := 0; sig == sigKILL && n < 8 && k.swapRoom(m); n++ {
		sig, code = m.faultIn(va, write, exec)
	}
	swapWake()
	return sig, code
}

// writeFaultLocked handles a write to a present page that is mapped
// read-only: copy-on-write, with reclaim if there was no frame for the copy,
// or a page the process may not write to.
func (k *Kernel) writeFaultLocked(m *addrSpace, va uintptr) (sig, code int) {
	ok, oom := shim.BreakCOW(m.id, va)
	for n := 0; oom && m.grp != 0 && n < 8 && k.cgRoom(m); n++ {
		ok, oom = shim.BreakCOW(m.id, va)
	}
	if oom && k.reclaimLocked(cacheHighSlack) > 0 {
		ok, oom = shim.BreakCOW(m.id, va)
	}
	for n := 0; oom && n < 8 && k.swapRoom(m); n++ {
		ok, oom = shim.BreakCOW(m.id, va)
	}
	switch {
	case ok:
		return 0, 0
	case oom:
		return sigKILL, 0
	case m.swap.get(pageDown(va)) != 0: // it was taken since (swap.go)
		return k.faultInLocked(m, va, true, false)
	}
	return sigSEGV, segvAccerr
}

// mapped reports whether some process maps the page (mapCached): evicting it
// would free no memory.
func (pc *pageCache) mapped(c *cpage) bool { return pc.freeFn == nil && shim.FrameMapped(c.pa) }
