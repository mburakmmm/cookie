package shim

import (
	"sync/atomic"
	"unsafe"

	"cookie/arch"
)

// What a debugger does to a process (kernel/linux/ptrace.go): write where the
// process itself may not, and run it one instruction at a time.

// Poke writes n bytes at va, all in one page, into a private page of mm
// whatever the process may do there: a breakpoint in its code. A frame that
// others own too (the page cache, a relative) is not changed: the process
// gets one of its own first. What the process may do with the page stays as
// it is. ok is false for a page that is absent or shared on purpose.
//
//go:nosplit
func Poke(id int, va uintptr, src unsafe.Pointer, n uintptr) (ok, oom bool) {
	touch(src, n, false)
	d := apiLock()
	ok, oom = poke(id, va, uintptr(src), n)
	apiUnlock(d)
	return ok, oom
}

//go:nosplit
func poke(id int, va, src, n uintptr) (ok, oom bool) {
	at := va & (arch.PageSize - 1)
	if id <= 0 || id >= maxMMs || va >= userVATop || !mmAt(id).used || n > arch.PageSize-at {
		return false, false
	}
	va -= at
	slot, there, _ := walk(mmAt(id).root, va, false)
	if !there || *slot&arch.PTEValid == 0 || *slot&pteShared != 0 {
		return false, false
	}
	pa := uintptr(*slot & arch.PTEAddrMask)
	if !isRAM(pa) {
		return false, false
	}
	if ref := frameRef(pa); *ref != 0 {
		if framesTotal-framesUsed < userReserveFrames || groupFull(mmAt(id).grp) {
			return false, true
		}
		npa := allocFrameRaw()
		if npa == 0 {
			return false, true
		}
		chargeFrame(npa, mmAt(id).grp)
		arch.CopyPage(p2v(npa), p2v(pa))
		memmoveBytes(p2v(npa)+at, src, n)
		arch.CleanCode(uint64(p2v(npa)), arch.PageSize)
		desc := *slot&^uint64(arch.PTEAddrMask) | uint64(npa)
		if desc&pteCOW != 0 {
			desc = userPTE(npa, writeProt(desc))
		}
		replacePTE(slot, id, va)
		*slot = desc
		arch.PTEStoreBarrier()
		atomic.StoreUint32(ref, *ref-1)
		cowCopies++
	} else {
		memmoveBytes(p2v(pa)+at, src, n)
		arch.CleanCode(uint64(p2v(pa)), arch.PageSize)
	}
	arch.SyncCode()
	return true, false
}

// SetStep has a waiting task trap (UpFault) after one instruction, or no
// more. Each step needs its own call. (arch: PSTATE.SS, EFLAGS.TF)
//
//go:nosplit
func SetStep(task int, on bool) {
	d := apiLock()
	if t := userTask(task, tsUpcall, tsStopped); t != nil {
		setStep(t, on)
	}
	apiUnlock(d)
}
