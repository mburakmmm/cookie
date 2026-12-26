package shim

import (
	"cookie/arch"
	"cookie/platform/qemuvirt"
)

//go:nosplit
func handleSync(ctx uintptr) {
	esr := ctxField(ctx, ctxESR)
	switch (esr >> 26) & 0x3f {
	case arch.ECSVC64:
		handleSyscall(ctx)
	case arch.ECDAbortCur:
		handleDataAbort(ctx, esr)
	case arch.ECIAbortCur:
		if fsc := esr & 0x3f; fsc >= 0x04 && fsc <= 0x07 {
			if ok, oom := faultIn(uintptr(ctxField(ctx, ctxFAR)), false); ok {
				return
			} else if oom {
				fatalCtx("out of physical memory while demand-paging the runtime domain", ctx)
			}
		}
		faultSignal(ctx, esr)
	default:
		faultSignal(ctx, esr) // SIGBUS / SIGTRAP / SIGILL or fatal (signal.go)
	}
}

//go:nosplit
func handleDataAbort(ctx uintptr, esr uint64) {
	if copyFaultFixup(ctx) {
		return // CopyIn/CopyOut hit a bad or absent user address: EFAULT path
	}
	far := uintptr(ctxField(ctx, ctxFAR))
	dfsc := esr & 0x3f
	write := esr&(1<<6) != 0
	if esr&(1<<10) != 0 { // FnV: FAR not valid
		fatalCtx("data abort with invalid FAR", ctx)
	}
	if dfsc >= 0x04 && dfsc <= 0x07 { // translation fault, level 0..3
		ok, oom := faultIn(far, write)
		if ok {
			return
		}
		if oom {
			fatalCtx("out of physical memory while demand-paging the runtime domain", ctx)
		}
	}
	faultSignal(ctx, esr) // SIGSEGV / SIGBUS (signal.go)
}

// lockedDemandFault services a runtime-domain translation fault taken with
// bigLock held by this CPU (M06: shim APIs touching an untouched goroutine
// stack page). False if it is anything else.
//
//go:nosplit
func lockedDemandFault(ctx uintptr) bool {
	esr := ctxField(ctx, ctxESR)
	if (esr>>26)&0x3f != arch.ECDAbortCur || esr&(1<<10) != 0 {
		return false
	}
	if dfsc := esr & 0x3f; dfsc < 0x04 || dfsc > 0x07 {
		return false
	}
	ok, _ := faultIn(uintptr(ctxField(ctx, ctxFAR)), esr&(1<<6) != 0)
	if ok {
		lockedFaults++
	}
	return ok
}

//go:nosplit
func dumpCtx(ctx uintptr) {
	puts("[shim]   tid=")
	putDec(uint64(th(cur).tid))
	puts(" ESR=")
	putHex(ctxField(ctx, ctxESR))
	puts(" ELR=")
	putHex(ctxField(ctx, ctxPC))
	puts(" FAR=")
	putHex(ctxField(ctx, ctxFAR))
	puts("\n[shim]   SPSR=")
	putHex(ctxField(ctx, ctxFlags))
	puts(" SP_EL0=")
	putHex(ctxField(ctx, ctxSP))
	puts(" TPIDR_EL0=")
	putHex(ctxField(ctx, ctxTLS))
	for r := 0; r < 31; r++ {
		if r%4 == 0 {
			puts("\n[shim]  ")
		}
		puts(" x")
		putDec(uint64(r))
		putc('=')
		putHex(ctxReg(ctx, r))
	}
	putc('\n')
}

//go:nosplit
func powerOff() {
	if resetRequested {
		puts("[shim] RESET\n")
		qemuvirt.PSCISystemReset(psciSMC)
		arch.Halt()
	}
	puts("[shim] POWEROFF\n")
	qemuvirt.PSCISystemOff(psciSMC)
	arch.Halt()
}
