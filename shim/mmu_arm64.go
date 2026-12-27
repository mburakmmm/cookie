package shim

import "cookie/arch"

// TLB maintenance. On arm64 every operation is broadcast by the hardware
// and complete when it returns; flushDone, which on amd64 waits for the
// other CPUs, has nothing left to do.

// rootValue is the TTBR0 value of address space id (0: the runtime domain).
//
//go:nosplit
func rootValue(id int) uint64 {
	if id == 0 {
		return uint64(rtRoot)
	}
	return uint64(mmAt(id).root) | uint64(id)<<48
}

// flushVA drops a page of the runtime domain, flushAll everything, flushMM
// a process's address space and flushMMVA one page of it.
//
//go:nosplit
func flushVA(va uintptr) { arch.TLBIVA(uint64(va)) }

//go:nosplit
func flushAll() { arch.TLBIAll() }

//go:nosplit
func flushMM(id int) { arch.TLBIASID(uint64(id)) }

//go:nosplit
func flushMMVA(id int, va uintptr) { arch.TLBIVAASID(uint64(va), uint64(id)) }

//go:nosplit
func flushDone() {}

// replacePTE prepares *slot, the present mapping of va in id, for another
// descriptor (break-before-make).
//
//go:nosplit
func replacePTE(slot *uint64, id int, va uintptr) {
	*slot = 0
	arch.TLBIVAASID(uint64(va), uint64(id))
}

// relaxedMMVA: the present mapping of va in id got more rights. A CPU that
// keeps the old one takes a fault too many (breakCOW: cowDone).
//
//go:nosplit
func relaxedMMVA(id int, va uintptr) { flushMMVA(id, va) }
