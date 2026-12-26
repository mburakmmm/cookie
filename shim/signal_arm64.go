package shim

import (
	"unsafe"

	"cookie/arch"
)

const (
	fpsimdMagic = 0x46508001
	esrMagic    = 0x45535201

	// struct rt_sigframe layout (arch/arm64/kernel/signal.c, uapi sigcontext.h)
	sfInfo      = 0
	sfUC        = 128
	ucFlags     = 0
	ucLink      = 8
	ucStack     = 16
	ucSigmask   = 40
	ucMcontext  = 176
	mcFaultAddr = 0
	mcRegs      = 8
	mcSP        = 256
	mcPC        = 264
	mcPstate    = 272
	mcReserved  = 288
	reservedLen = 4096
	fpsimdSize  = 528
	esrSize     = 16
	termSize    = 16
	sfReserved  = sfUC + ucMcontext + mcReserved // 592

	// PSTATE bits the runtime domain may set through rt_sigreturn: NZCV.
	// Mode, DAIF and every other bit are forced to the runtime-domain value.
	pstateUserMask = 0xf0000000
	runtimeSPSR    = 0x344

	minSigStkSz = 5120
)

// Implemented in entry_arm64.s: the rt_sigreturn syscall, for a handler
// without SA_RESTORER (in place of the Linux vDSO trampoline).
func sigreturnTramp()
func sigreturnTrampPC() uintptr

// faultCode is what the exception says about its cause.
//
//go:nosplit
func faultCode(ctx uintptr) uint64 { return ctxField(ctx, ctxESR) }

// setupFrame writes the rt_sigframe for sig on t's stack and redirects t to
// the handler; false: no room for it. fault carries esr for an esr_context
// record. (Two functions: accessOK is the deepest nosplit path.)
//
//go:nosplit
func setupFrame(t *thread, sig int64, code int32, addr, esr uint64, fault bool) bool {
	sp, _ := sigStack(t, sigAct(sig), ctxField(uintptr(unsafe.Pointer(t)), ctxSP))
	frec, frame := framePlace(sp, fault)
	if frame > sp || !accessOK(uintptr(frame), uintptr(frec+16-frame), true) {
		return false
	}
	writeFrame(t, sig, code, addr, esr, fault)
	return true
}

// framePlace returns the addresses of the frame record and the sigframe
// below it for a stack that ends at sp.
//
//go:nosplit
func framePlace(sp uint64, fault bool) (frec, frame uint64) {
	size := uint64(sfReserved + fpsimdSize + termSize)
	if fault {
		size += esrSize
	}
	frec = (sp - 16) &^ 15
	return frec, frec - (size+15)&^15
}

//go:nosplit
func writeFrame(t *thread, sig int64, code int32, addr, esr uint64, fault bool) {
	ctx := uintptr(unsafe.Pointer(t))
	act := sigAct(sig)
	sp, switched := sigStack(t, act, ctxField(ctx, ctxSP))
	frec, frame := framePlace(sp, fault)
	// Frame record (fp, lr) above the sigframe, as Linux.
	put64(frec, ctxReg(ctx, 29))
	put64(frec+8, ctxReg(ctx, 30))
	zero(frame, sfReserved)
	uc := frame + sfUC
	putSigInfo(t, frame+sfInfo, uc, sig, code, addr, ctxField(ctx, ctxSP), fault)
	mc := uc + ucMcontext
	if fault {
		put64(mc+mcFaultAddr, addr)
	}
	for r := 0; r < 31; r++ {
		put64(mc+mcRegs+uint64(r)*8, ctxReg(ctx, r))
	}
	put64(mc+mcSP, ctxField(ctx, ctxSP))
	put64(mc+mcPC, ctxField(ctx, ctxPC))
	put64(mc+mcPstate, ctxField(ctx, ctxFlags))
	rec := mc + mcReserved
	put32(rec, fpsimdMagic)
	put32(rec+4, fpsimdSize)
	put32(rec+8, uint32(ctxField(ctx, ctxFPSR)))
	put32(rec+12, uint32(ctxField(ctx, ctxFPCR)))
	for q := uint64(0); q < 64; q++ {
		put64(rec+16+q*8, ctxField(ctx, ctxQ0+uintptr(q)*8))
	}
	rec += fpsimdSize
	if fault {
		put32(rec, esrMagic)
		put32(rec+4, esrSize)
		put64(rec+8, esr)
		rec += esrSize
	}
	put64(rec, 0) // terminator
	put64(rec+8, 0)

	// Redirect to the handler (Linux setup_return).
	ctxSetReg(ctx, 0, uint64(sig))
	ctxSetReg(ctx, 1, frame+sfInfo)
	ctxSetReg(ctx, 2, uc)
	ctxSetReg(ctx, 29, frec)
	ret := uint64(sigreturnTrampPC())
	if act.flags&saRestorer != 0 {
		ret = act.restorer
	}
	ctxSetReg(ctx, 30, ret)
	ctxSetField(ctx, ctxSP, frame)
	ctxSetField(ctx, ctxPC, act.handler)

	handlerEntered(t, act, sig, switched)
}

// sysRtSigreturnImpl restores the context saved by setupFrame. It returns ""
// or why the frame does not parse; the caller then forces SIGSEGV (kept out
// of this function to bound the nosplit stack depth).
//
//go:nosplit
func sysRtSigreturnImpl(ctx uintptr) string {
	t := th(cur)
	frame := ctxField(ctx, ctxSP)
	sigreturns++
	// Only the fixed part is required up front; the __reserved records are
	// validated one by one (Linux parse_user_sigframe). A delivered frame
	// uses only the records it holds, so the full 4096-byte __reserved area
	// may extend past the top of the stack it was written on.
	if frame&15 != 0 || !accessOK(uintptr(frame), sfReserved, false) {
		return "rt_sigreturn: unreadable signal frame"
	}
	uc := frame + sfUC
	mc := uc + ucMcontext
	// Parse the __reserved records: exactly one fpsimd_context is required.
	rec := mc + mcReserved
	end := rec + reservedLen
	var fp uint64
	for rec+8 <= end {
		if !accessOK(uintptr(rec), 8, false) {
			return "rt_sigreturn: unreadable context record"
		}
		magic, sz := get32(rec), uint64(get32(rec+4))
		if magic == 0 && sz == 0 {
			break
		}
		if sz < 8 || sz&15 != 0 || rec+sz > end || !accessOK(uintptr(rec), uintptr(sz), false) {
			fp = 0
			break
		}
		switch magic {
		case fpsimdMagic:
			if sz != fpsimdSize || fp != 0 {
				return "rt_sigreturn: bad fpsimd_context"
			}
			fp = rec
		case esrMagic: // informational, ignored on return (as Linux)
		default:
			return "rt_sigreturn: unknown context record"
		}
		rec += sz
	}
	if fp == 0 {
		return "rt_sigreturn: missing fpsimd_context"
	}
	for r := 0; r < 31; r++ {
		ctxSetReg(ctx, r, get64(mc+mcRegs+uint64(r)*8))
	}
	ctxSetField(ctx, ctxSP, get64(mc+mcSP))
	ctxSetField(ctx, ctxPC, get64(mc+mcPC))
	ctxSetField(ctx, ctxFlags, get64(mc+mcPstate)&pstateUserMask|runtimeSPSRv)
	ctxSetField(ctx, ctxFPSR, uint64(get32(fp+8)))
	ctxSetField(ctx, ctxFPCR, uint64(get32(fp+12)))
	for q := uint64(0); q < 64; q++ {
		ctxSetField(ctx, ctxQ0+uintptr(q)*8, get64(fp+16+q*8))
	}
	restoreMask(t, frame, uc)
	return ""
}

// signalSyscallFault maps a synchronous exception of the runtime domain to
// its Linux signal (arch/arm64/mm/fault.c, traps.c).
//
//go:nosplit
func faultSignal(ctx uintptr, esr uint64) {
	if efiInCall(uintptr(ctxField(ctx, ctxSP))) {
		fatalCtx("exception in a UEFI runtime service", ctx) // firmware state unknown: no recovery
	}
	ec := (esr >> 26) & 0x3f
	far := ctxField(ctx, ctxFAR)
	switch ec {
	case arch.ECDAbortCur, arch.ECIAbortCur:
		fsc := esr & 0x3f
		switch {
		case fsc == 0x21: // alignment fault
			forceSignal(sigBUS, busAdraln, far, "SIGBUS: alignment fault in runtime domain")
		case fsc >= 0x0c && fsc <= 0x0f: // permission fault
			forceSignal(sigSEGV, segvAccerr, far, "SIGSEGV: permission fault in runtime domain")
		case findVMA(uintptr(far)) >= 0: // mapped, but the access is not allowed
			forceSignal(sigSEGV, segvAccerr, far, "SIGSEGV: access not permitted by the mapping")
		default:
			forceSignal(sigSEGV, segvMaperr, far, "SIGSEGV: invalid memory access in runtime domain")
		}
	case arch.ECPCAlign:
		forceSignal(sigBUS, busAdraln, ctxField(ctx, ctxPC), "SIGBUS: PC alignment fault in runtime domain")
	case arch.ECSPAlign:
		forceSignal(sigBUS, busAdraln, ctxField(ctx, ctxSP), "SIGBUS: SP alignment fault in runtime domain")
	case arch.ECBRK:
		forceSignal(sigTRAP, trapBrkpt, ctxField(ctx, ctxPC), "SIGTRAP: BRK in runtime domain")
	case 0: // unknown / undefined instruction
		forceSignal(sigILL, illIllopc, ctxField(ctx, ctxPC), "SIGILL: undefined instruction in runtime domain")
	default:
		fatalCtx("unhandled synchronous exception class", ctx)
	}
}
