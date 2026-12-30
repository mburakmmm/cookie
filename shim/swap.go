package shim

import (
	"unsafe"

	"cookie/arch"
)

// ---------------------------------------------------------------------------
// Pages on their way to swap space (M18.2). The kernel takes pages from a
// process's address space, keeps them for a while, and gives them back when
// the process wants them, or writes them out and frees their frames. A page
// that is taken is not mapped by anybody, so its content stays as it is.
// ---------------------------------------------------------------------------

// MaxTaken bounds one TakePages.
const MaxTaken = 32

// Taken is a page that was taken.
type Taken struct{ VA, PA uintptr }

var takenPages uint64 // frames that are held for processes and not mapped

// TakePages unmaps up to MaxTaken present pages of [at, end) that nobody but
// the process has: no shared frames, none that is copy-on-write with another
// process or the page cache. It returns how many, and where to go on (end:
// the range is through).
//
//go:nosplit
func TakePages(id int, at, end uintptr, out *[MaxTaken]Taken) (n int, next uintptr) {
	if (at|end)&(arch.PageSize-1) != 0 || at < arch.PageSize || at >= end || end > userVATop || id <= 0 || id >= maxMMs {
		return 0, end
	}
	touch(unsafe.Pointer(out), unsafe.Sizeof(*out), true)
	d := apiLock()
	m := mmAt(id)
	if !m.used {
		apiUnlock(d)
		return 0, end
	}
	p := at
	for steps := 0; p < end && n < MaxTaken && steps < 1024; steps++ { // (the lock is not held for long)
		slot, ok, _ := walk(m.root, p, false)
		if !ok { // no table: nothing up to the next 2 MiB boundary
			p = p&^(2<<20-1) + 2<<20
			continue
		}
		if desc := *slot; desc&arch.PTEValid != 0 && desc&pteShared == 0 && *frameRef(uintptr(desc & arch.PTEAddrMask)) == 0 {
			*slot = 0
			flushMMVA(id, p)
			out[n&(MaxTaken-1)] = Taken{p, uintptr(desc & arch.PTEAddrMask)}
			n++
		}
		p += arch.PageSize
	}
	if n > 0 {
		arch.PTEStoreBarrier()
		flushDone() // nobody writes to them any more
		m.pages -= uint64(n)
		userPages -= uint64(n)
		takenPages += uint64(n)
	}
	apiUnlock(d)
	return n, min(p, end)
}

// GivePage maps a frame of TakePages or TakenAlloc at va of a process, as its
// own. It returns what Map does; with 0 the frame is the process's.
//
//go:nosplit
func GivePage(id int, va, pa uintptr, prot int) int {
	if (va|pa)&(arch.PageSize-1) != 0 || va >= userVATop || va < arch.PageSize || id <= 0 || id >= maxMMs || !isRAM(pa) {
		return 1
	}
	d := apiLock()
	r := 0
	m := mmAt(id)
	if !m.used {
		r = 1
	} else if slot, ok, _ := walk(m.root, va, true); !ok { // (its table may be gone; that one may come from the reserve)
		r = 3
	} else if *slot&arch.PTEValid != 0 {
		r = 2
	} else {
		if prot&ProtExec != 0 {
			arch.CleanCode(uint64(p2v(pa)), arch.PageSize)
		}
		*slot = userPTE(pa, prot)
		arch.PTEStoreBarrier()
		if prot&ProtExec != 0 {
			arch.SyncCode()
		}
		m.pages++
		userPages++
		takenPages--
	}
	apiUnlock(d)
	return r
}

// TakenAlloc returns a frame to read a page of the process into; 0 if only
// the kernel's reserve is left, or its group is full. What is in it is
// anybody's: all of it must be written.
//
//go:nosplit
func TakenAlloc(id int) uintptr {
	d := apiLock()
	var pa uintptr
	if id <= 0 || id >= maxMMs || !mmAt(id).used {
	} else if framesTotal-framesUsed < userReserveFrames {
		userOOM++
	} else if g := mmAt(id).grp; !groupFull(g) {
		if pa = allocFrameRaw(); pa != 0 {
			chargeFrame(pa, g)
			takenPages++
		}
	}
	apiUnlock(d)
	return pa
}

// TakenFree frees such a frame.
//
//go:nosplit
func TakenFree(pa uintptr) {
	d := apiLock()
	freeFrame(pa)
	takenPages--
	apiUnlock(d)
}
