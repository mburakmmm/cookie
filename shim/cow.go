package shim

import (
	"sync/atomic"
	"unsafe"

	"cookie/arch"
)

// ---------------------------------------------------------------------------
// Copy-on-write (M13). A frame may back pages of several processes, and be a
// page of the kernel's page cache at the same time:
//   - frameRefs counts a frame's owners beyond the first. freeFrame gives up
//     one owner; the last one returns the frame to the allocator.
//   - While a frame has more than one owner, no process maps it writable. A
//     page its process may write to (Map's or Protect's prot) carries pteCOW
//     then, and the first write gives the process a frame of its own, or this
//     one if the others are gone by then.
// All of it changes with bigLock held. Frames that are meant to be shared
// (pteShared: MAP_SHARED) are not counted: their owner is the kernel.
// ---------------------------------------------------------------------------

// pteCOW is a software bit (ignored by the MMU): the page is mapped
// read-only because its frame is shared, but the process may write to it.
const pteCOW = 1 << 56

var (
	frameRefs                       uintptr // VA of a uint32 for each frame from spanBase on
	cowShared, cowCopies, cowReuses uint64  // pages shared by fork; writes that copied, and that did not have to
	cachedMaps                      uint64  // page-cache frames mapped by MapCached
)

// What breakCOW did.
const (
	cowDone = iota // the page is writable now
	cowNone        // not a page the process may write to
	cowOOM         // no frame left outside the kernel's reserve
)

// cowInit takes the counters' memory, contiguous, from the untouched part of
// RAM. Boot only.
//
//go:nosplit
func cowInit() bool {
	n := ((spanEnd-spanBase)>>arch.PageShift*4 + arch.PageSize - 1) &^ (arch.PageSize - 1)
	if n > memEnd-bumpNext {
		return false
	}
	at := bumpNext
	bumpNext += n
	framesUsed += uint64(n >> arch.PageShift)
	framesPeak = max(framesPeak, framesUsed)
	for p := at; p < bumpNext; p += arch.PageSize {
		arch.ZeroPage(p2v(p))
	}
	frameRefs = p2v(at)
	return true
}

// frameRef is the counter of the frame pa (in RAM).
//
//go:nosplit
func frameRef(pa uintptr) *uint32 {
	return (*uint32)(unsafe.Pointer(frameRefs + (pa-spanBase)>>arch.PageShift*4))
}

// FrameMapped reports whether a frame from DMAAlloc has other owners: some
// process maps it (MapCached). Freeing it would not give back memory.
//
//go:nosplit
func FrameMapped(pa uintptr) bool {
	return isRAM(pa) && atomic.LoadUint32(frameRef(pa)) != 0
}

// userPTE is the descriptor of a private page of a process: read-only for
// the time being if it may be written to but others own the frame too.
//
//go:nosplit
func userPTE(pa uintptr, prot int) uint64 {
	if prot&ProtWrite != 0 && *frameRef(pa) != 0 {
		return uint64(pa) | protPTE(prot&^ProtWrite|ProtRead) | pteCOW
	}
	return uint64(pa) | protPTE(prot)
}

// writeProt is what the process of the page d may do with it, if that is to
// write at least. Memory may be writable and executable (ADR-0012): that has
// to outlive a fork and the copy after it.
//
//go:nosplit
func writeProt(d uint64) int {
	if arch.PTEUserExec(d) {
		return ProtRead | ProtWrite | ProtExec
	}
	return ProtRead | ProtWrite
}

// protPTE is what prot allows a process, as descriptor bits.
//
//go:nosplit
func protPTE(prot int) uint64 {
	if prot&(ProtRead|ProtWrite|ProtExec) == 0 {
		return arch.PTENone
	}
	return arch.PTEUser(prot&ProtWrite != 0, prot&ProtExec != 0)
}

// breakCOW makes the page at va of id writable if its process may write to
// it (lock held).
//
//go:nosplit
func breakCOW(id int, va uintptr) int {
	if id <= 0 || id >= maxMMs || va >= userVATop || !mmAt(id).used {
		return cowNone
	}
	va &^= arch.PageSize - 1
	slot, ok, _ := walk(mmAt(id).root, va, false)
	if !ok || *slot&arch.PTEValid == 0 {
		return cowNone
	}
	if *slot&pteCOW == 0 {
		if arch.PTEUserWritable(*slot) {
			return cowDone // another thread was first
		}
		return cowNone
	}
	pa := uintptr(*slot & arch.PTEAddrMask)
	ref := frameRef(pa)
	if *ref == 0 { // the others are gone
		*slot = userPTE(pa, writeProt(*slot))
		arch.PTEStoreBarrier()
		relaxedMMVA(id, va)
		cowReuses++
		return cowDone
	}
	if framesTotal-framesUsed < userReserveFrames {
		return cowOOM
	}
	if groupFull(mmAt(id).grp) {
		return cowOOM
	}
	npa := allocFrameRaw()
	if npa == 0 {
		return cowOOM
	}
	chargeFrame(npa, mmAt(id).grp)
	arch.CopyPage(p2v(npa), p2v(pa)) // nobody can write to pa
	prot := writeProt(*slot)
	replacePTE(slot, id, va)
	if prot&ProtExec != 0 {
		arch.CleanCode(uint64(p2v(npa)), arch.PageSize)
	}
	*slot = userPTE(npa, prot)
	arch.PTEStoreBarrier()
	if prot&ProtExec != 0 {
		arch.SyncCode()
	}
	atomic.StoreUint32(ref, *ref-1)
	cowCopies++
	return cowDone
}

// BreakCOW prepares the page at va of mm for a write by the kernel or the
// process. ok: it is writable now; oom: there was no frame for a copy.
// Neither: it is absent, or the process may not write to it.
//
//go:nosplit
func BreakCOW(id int, va uintptr) (ok, oom bool) {
	d := apiLock()
	r := breakCOW(id, va)
	if r == cowOOM {
		userOOM++
	}
	apiUnlock(d)
	return r == cowDone, r == cowOOM
}

// forkTables gives dm every present page of the process below root: the same
// frames, copy-on-write from now on on both sides (MAP_SHARED pages stay as
// they are). lost reports whether root's process lost write access to a page:
// its translations must be flushed, even if there was no memory for all of
// the tables (!ok).
//
//go:nosplit
func forkTables(dm *mmState, root uintptr) (ok, lost bool) {
	for i0 := uintptr(0); i0 < 256; i0++ {
		d0 := *pteAt(root, i0)
		if d0&arch.PTEValid == 0 {
			continue
		}
		t1 := uintptr(d0 & arch.PTEAddrMask)
		for i1 := uintptr(0); i1 < 512; i1++ {
			d1 := *pteAt(t1, i1)
			if d1&arch.PTEValid == 0 {
				continue
			}
			t2 := uintptr(d1 & arch.PTEAddrMask)
			for i2 := uintptr(0); i2 < 512; i2++ {
				d2 := *pteAt(t2, i2)
				if d2&arch.PTEValid == 0 {
					continue
				}
				if framesTotal-framesUsed < userReserveFrames {
					userOOM++
					return false, lost
				}
				to, got, _ := walk(dm.root, i0<<39|i1<<30|i2<<21, true)
				if !got {
					return false, lost
				}
				n, l := forkTable(uintptr(unsafe.Pointer(to)), p2v(uintptr(d2&arch.PTEAddrMask)))
				lost = lost || l
				dm.pages += n
				userPages += n
				cowShared += n
			}
		}
	}
	arch.PTEStoreBarrier()
	return true, lost
}

// forkTable does it for one last-level table (VAs). n counts private pages.
//
//go:nosplit
func forkTable(to, from uintptr) (n uint64, lost bool) {
	for i := uintptr(0); i < arch.PageSize; i += 8 {
		slot := (*uint64)(unsafe.Pointer(from + i))
		d := *slot
		if d&arch.PTEValid == 0 {
			continue
		}
		if d&pteShared == 0 {
			pa := uintptr(d & arch.PTEAddrMask)
			ref := frameRef(pa)
			atomic.StoreUint32(ref, *ref+1)
			if arch.PTEUserWritable(d) {
				d = userPTE(pa, writeProt(d)) // read-only, pteCOW
				*slot = d
				lost = true
			}
			n++
		}
		*(*uint64)(unsafe.Pointer(to + i)) = d
	}
	return n, lost
}

// MaxMapCached bounds one MapCached.
const MaxMapCached = 16

// MapCached maps frames of the page cache (from DMAAlloc; 0: none here) at
// the pages from at on, for a private mapping: the process reads the cache's
// frame, and gets its own with the first write. Pages mapped already stay as
// they are. mapped counts the new ones; r is what Map would return for
// at+want*4096, which is mapped first.
//
//go:nosplit
func MapCached(id int, at uintptr, pas *[MaxMapCached]uintptr, want, prot int) (mapped, r int) {
	if at&(arch.PageSize-1) != 0 || at < arch.PageSize || at >= userVATop || userVATop-at < MaxMapCached*arch.PageSize ||
		id <= 0 || id >= maxMMs || want < 0 || want >= MaxMapCached {
		return 0, 1
	}
	touch(unsafe.Pointer(pas), unsafe.Sizeof(*pas), false)
	d := apiLock()
	r = mapCachedPage(id, at+uintptr(want)*arch.PageSize, pas[want&(MaxMapCached-1)], prot)
	if r == 0 {
		mapped = 1
	}
	for i := 0; i < MaxMapCached && (r == 0 || r == 2); i++ {
		if pa := pas[i]; pa != 0 && i != want {
			if q := mapCachedPage(id, at+uintptr(i)*arch.PageSize, pa, prot); q == 0 {
				mapped++
			} else if q != 2 {
				break
			}
		}
	}
	if mapped != 0 {
		arch.PTEStoreBarrier()
		if prot&ProtExec != 0 {
			arch.SyncCode()
		}
	}
	apiUnlock(d)
	return mapped, r
}

//go:nosplit
func mapCachedPage(id int, va, pa uintptr, prot int) int {
	m := mmAt(id)
	if !m.used || !isRAM(pa) || pa&(arch.PageSize-1) != 0 {
		return 1
	}
	if framesTotal-framesUsed < userReserveFrames {
		userOOM++
		return 3 // (for its tables)
	}
	slot, ok, _ := walk(m.root, va, true)
	if !ok {
		return 3
	}
	if *slot&arch.PTEValid != 0 {
		return 2
	}
	if prot&ProtExec != 0 {
		arch.CleanCode(uint64(p2v(pa)), arch.PageSize)
	}
	ref := frameRef(pa)
	atomic.StoreUint32(ref, *ref+1)
	*slot = userPTE(pa, prot)
	m.pages++
	userPages++
	cachedMaps++
	return 0
}

// MovePages moves the present pages of [from, from+n) of mm to the same place
// from to on, where nothing is mapped (mremap). false: there was no memory
// for the tables, and nothing moved.
//
//go:nosplit
func MovePages(id int, from, to, n uintptr) bool {
	if (from|to|n)&(arch.PageSize-1) != 0 || id <= 0 || id >= maxMMs || to < arch.PageSize ||
		from >= userVATop || n > userVATop-from || to >= userVATop || n > userVATop-to {
		return false
	}
	d := apiLock()
	ok := mmAt(id).used
	root := mmAt(id).root
	for pass := 0; pass < 2 && ok; pass++ { // the tables first: then nothing can fail
		for off := uintptr(0); off < n && ok; off += arch.PageSize {
			slot, found, _ := walk(root, from+off, false)
			if !found || *slot&arch.PTEValid == 0 {
				continue
			}
			if pass == 0 && framesTotal-framesUsed < userReserveFrames {
				ok = false
				break
			}
			dst, got, _ := walk(root, to+off, pass == 0)
			if !got || *dst&arch.PTEValid != 0 {
				ok = false
				break
			}
			if pass == 1 {
				desc := *slot
				*slot = 0
				flushMMVA(id, from+off)
				*dst = desc
			}
		}
	}
	arch.PTEStoreBarrier()
	flushDone()
	apiUnlock(d)
	return ok
}
