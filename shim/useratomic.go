package shim

import (
	"sync/atomic"
	"unsafe"

	"cookie/arch/arm64"
)

// UserAtomic operations (FUTEX_WAKE_OP's encoding).
const (
	UserSet = iota
	UserAdd
	UserOr
	UserAndNot
	UserXor
)

// UserAtomic applies op with arg to the 32-bit word at va of mm in one
// atomic step and returns the old value. ok is false when the page is not
// mapped writable for EL0 (absent, read-only, copy-on-write): the caller
// faults it in and tries again. The word is changed through the kernel's
// own mapping of the frame; the table cannot change meanwhile, since every
// change of a PTE holds the API lock.
//
//go:nosplit
func UserAtomic(id int, va uintptr, op int, arg uint32) (old uint32, ok bool) {
	if id <= 0 || id >= maxMMs || va&3 != 0 || va >= rtVABase {
		return 0, false
	}
	d := apiLock()
	if m := mmAt(id); m.used {
		slot, found, _ := walk(m.root, va, false)
		if found && *slot&(arm64.PTEValid|arm64.PTEAPUser|arm64.PTEAPRO) == arm64.PTEValid|arm64.PTEAPUser {
			p := (*uint32)(unsafe.Pointer(p2v(uintptr(*slot&arm64.PTEAddrMask)) + va&(arm64.PageSize-1)))
			for !ok {
				old = atomic.LoadUint32(p)
				ok = atomic.CompareAndSwapUint32(p, old, userOp(op, old, arg))
			}
		}
	}
	apiUnlock(d)
	return old, ok
}

//go:nosplit
func userOp(op int, old, arg uint32) uint32 {
	switch op {
	case UserAdd:
		return old + arg
	case UserOr:
		return old | arg
	case UserAndNot:
		return old &^ arg
	case UserXor:
		return old ^ arg
	}
	return arg
}

// UserCompareAndSwap stores new in the 32-bit word at va of mm if it holds
// old, in one atomic step, and returns what the word held. ok is false when
// the page is not mapped writable for EL0, as in UserAtomic.
//
//go:nosplit
func UserCompareAndSwap(id int, va uintptr, old, new uint32) (was uint32, ok bool) {
	if id <= 0 || id >= maxMMs || va&3 != 0 || va >= rtVABase {
		return 0, false
	}
	d := apiLock()
	if m := mmAt(id); m.used {
		slot, found, _ := walk(m.root, va, false)
		if found && *slot&(arm64.PTEValid|arm64.PTEAPUser|arm64.PTEAPRO) == arm64.PTEValid|arm64.PTEAPUser {
			p := (*uint32)(unsafe.Pointer(p2v(uintptr(*slot&arm64.PTEAddrMask)) + va&(arm64.PageSize-1)))
			for {
				if was = atomic.LoadUint32(p); was != old || atomic.CompareAndSwapUint32(p, old, new) {
					break
				}
			}
			ok = true
		}
	}
	apiUnlock(d)
	return was, ok
}
