package shim

import "unsafe"

const (
	// struct rt_sigframe (arch/x86/include/asm/sigframe.h, uapi
	// sigcontext.h): the return address, ucontext, siginfo; the vector state
	// lies above it.
	sfUC      = 8
	ucFlags   = 0
	ucStack   = 16
	ucMC      = 40
	ucSigmask = 296
	sfInfo    = 312
	sfSize    = 440

	// struct sigcontext
	mcR8    = 0
	mcDI    = 64
	mcSI    = 72
	mcBP    = 80
	mcBX    = 88
	mcDX    = 96
	mcAX    = 104
	mcCX    = 112
	mcSP    = 120
	mcPC    = 128
	mcFlags = 136
	mcCS    = 144
	mcErr   = 152
	mcTrap  = 160
	mcMask  = 168
	mcCR2   = 176
	mcFP    = 184

	// The vector state is in XSAVE's format, announced by two marks.
	fxSW       = 464
	fxMagic1   = 0x46505853
	fxMagic2   = 0x46505845
	ucFPXstate = 1
	ucSS       = 2 | 4

	redZone     = 128
	minSigStkSz = 2048

	sigFPE    = 8
	illIllopn = 2
	fpeIntdiv = 1
	fpeFltinv = 7
)

// faultCode is what the exception says about its cause.
//
//go:nosplit
func faultCode(ctx uintptr) uint64 { return ctxField(ctx, ctxErr) }

// framePlace returns the addresses of the vector state and of the sigframe
// below it for a stack that ends at sp.
//
//go:nosplit
func framePlace(sp uint64, switched bool) (fp, frame uint64) {
	if !switched {
		sp -= redZone // code may use it without moving its stack pointer
	}
	fp = (sp - fxSize - 4) &^ 63
	return fp, (fp-sfSize)&^15 - 8
}

// setupFrame writes the rt_sigframe for sig on t's stack and redirects t to
// the handler; false: no room for it, or no SA_RESTORER (there is no other
// way back on x86-64, as in Linux). (Two functions: accessOK is the deepest
// nosplit path.)
//
//go:nosplit
func setupFrame(t *thread, sig int64, code int32, addr, err uint64, fault bool) bool {
	act := sigAct(sig)
	sp, switched := sigStack(t, act, ctxField(uintptr(unsafe.Pointer(t)), ctxSP))
	_, frame := framePlace(sp, switched)
	if act.flags&saRestorer == 0 || frame > sp || !accessOK(uintptr(frame), uintptr(sp-frame), true) {
		return false
	}
	writeFrame(t, sig, code, addr, err, fault)
	return true
}

//go:nosplit
func writeFrame(t *thread, sig int64, code int32, addr, err uint64, fault bool) {
	ctx := uintptr(unsafe.Pointer(t))
	act := sigAct(sig)
	sp, switched := sigStack(t, act, ctxField(ctx, ctxSP))
	fp, frame := framePlace(sp, switched)
	zero(frame, sfSize)
	uc := frame + sfUC
	putSigInfo(t, frame+sfInfo, uc, sig, code, addr, ctxField(ctx, ctxSP), fault)
	put64(frame, act.restorer)
	put64(uc+ucFlags, ucFPXstate|ucSS)
	mc := uc + ucMC
	for r := uint64(0); r < 8; r++ {
		put64(mc+mcR8+r*8, ctxField(ctx, ctxR8+uintptr(r)*8))
	}
	put64(mc+mcDI, ctxField(ctx, ctxDI))
	put64(mc+mcSI, ctxField(ctx, ctxSI))
	put64(mc+mcBP, ctxField(ctx, ctxBP))
	put64(mc+mcBX, ctxField(ctx, ctxBX))
	put64(mc+mcDX, ctxField(ctx, ctxDX))
	put64(mc+mcAX, ctxField(ctx, ctxAX))
	put64(mc+mcCX, ctxField(ctx, ctxCX))
	put64(mc+mcSP, ctxField(ctx, ctxSP))
	put64(mc+mcPC, ctxField(ctx, ctxPC))
	put64(mc+mcFlags, ctxField(ctx, ctxFlags))
	put64(mc+mcCS, selKCode|selKData<<48)
	if fault {
		put64(mc+mcErr, err)
		put64(mc+mcTrap, ctxField(ctx, ctxVec))
		put64(mc+mcCR2, ctxField(ctx, ctxCR2))
	}
	put64(mc+mcMask, get64(uc+ucSigmask))
	put64(mc+mcFP, fp)
	fx := uint64(fxArea(ctx))
	for off := uint64(0); off < fxSize; off += 8 {
		put64(fp+off, get64(fx+off))
	}
	put32(fp+fxSW, fxMagic1)
	put32(fp+fxSW+4, fxSize+4)
	put64(fp+fxSW+8, xcr0)
	put32(fp+fxSW+16, fxSize)
	put32(fp+fxSize, fxMagic2)

	ctxSetField(ctx, ctxDI, uint64(sig))
	ctxSetField(ctx, ctxSI, frame+sfInfo)
	ctxSetField(ctx, ctxDX, uc)
	ctxSetField(ctx, ctxAX, 0)
	ctxSetField(ctx, ctxSP, frame)
	ctxSetField(ctx, ctxPC, act.handler)
	ctxSetField(ctx, ctxFlags, runtimeFlags)

	handlerEntered(t, act, sig, switched)
}

// fxSanitize removes what XRSTOR refuses from a vector state that did not
// come from XSAVE.
//
//go:nosplit
func fxSanitize(fx uintptr) {
	*(*uint32)(unsafe.Pointer(fx + fxMXCSR)) &= 0xffff
	ctxSetField(fx, 512, ctxField(fx, 512)&xcr0)
	for off := uintptr(520); off < 576; off += 8 {
		ctxSetField(fx, off, 0)
	}
}

// sysRtSigreturnImpl restores the context saved by setupFrame. It returns ""
// or why the frame does not parse; the caller then forces SIGSEGV (kept out
// of this function to bound the nosplit stack depth).
//
//go:nosplit
func sysRtSigreturnImpl(ctx uintptr) string {
	t := th(cur)
	frame := ctxField(ctx, ctxSP) - 8 // the handler's RET took the return address
	sigreturns++
	if !accessOK(uintptr(frame), sfSize, false) {
		return "rt_sigreturn: unreadable signal frame"
	}
	uc := frame + sfUC
	mc := uc + ucMC
	fp := get64(mc + mcFP)
	if fp != 0 {
		if fp&63 != 0 || !accessOK(uintptr(fp), fxSize+4, false) {
			return "rt_sigreturn: unreadable vector state"
		}
		if get32(fp+fxSW) != fxMagic1 || get32(fp+fxSW+16) != fxSize || get32(fp+fxSize) != fxMagic2 {
			return "rt_sigreturn: vector state of another format"
		}
	}
	for r := uint64(0); r < 8; r++ {
		ctxSetField(ctx, ctxR8+uintptr(r)*8, get64(mc+mcR8+r*8))
	}
	ctxSetField(ctx, ctxDI, get64(mc+mcDI))
	ctxSetField(ctx, ctxSI, get64(mc+mcSI))
	ctxSetField(ctx, ctxBP, get64(mc+mcBP))
	ctxSetField(ctx, ctxBX, get64(mc+mcBX))
	ctxSetField(ctx, ctxDX, get64(mc+mcDX))
	ctxSetField(ctx, ctxAX, get64(mc+mcAX))
	ctxSetField(ctx, ctxCX, get64(mc+mcCX))
	ctxSetField(ctx, ctxSP, get64(mc+mcSP))
	ctxSetField(ctx, ctxPC, get64(mc+mcPC))
	ctxSetField(ctx, ctxFlags, get64(mc+mcFlags)&userFlags|runtimeFlags)
	if fp == 0 {
		fxInit(ctx)
	} else {
		fx := uint64(fxArea(ctx))
		for off := uint64(0); off < fxSize; off += 8 {
			put64(fx+off, get64(fp+off))
		}
		fxSanitize(uintptr(fx))
	}
	restoreMask(t, frame, uc)
	return ""
}

// faultSignal maps an exception of the runtime domain to its Linux signal
// (arch/x86/mm/fault.c, kernel/traps.c).
//
//go:nosplit
func faultSignal(ctx uintptr) {
	if efiInCall(uintptr(ctxField(ctx, ctxSP))) {
		fatalCtx("exception in a UEFI runtime service", ctx) // firmware state unknown: no recovery
	}
	pc, cr2 := ctxField(ctx, ctxPC), ctxField(ctx, ctxCR2)
	switch ctxField(ctx, ctxVec) {
	case vecPF:
		switch {
		case ctxField(ctx, ctxErr)&pfRsvd != 0:
			fatalCtx("reserved bit set in a page table", ctx)
		case ctxField(ctx, ctxErr)&pfPresent != 0:
			forceSignal(sigSEGV, segvAccerr, cr2, "SIGSEGV: permission fault in runtime domain")
		case findVMA(uintptr(cr2)) >= 0:
			forceSignal(sigSEGV, segvAccerr, cr2, "SIGSEGV: access not permitted by the mapping")
		default:
			forceSignal(sigSEGV, segvMaperr, cr2, "SIGSEGV: invalid memory access in runtime domain")
		}
	case vecGP:
		forceSignal(sigSEGV, siKernel, 0, "SIGSEGV: general protection fault in runtime domain")
	case vecUD:
		forceSignal(sigILL, illIllopn, pc, "SIGILL: undefined instruction in runtime domain")
	case vecBP:
		forceSignal(sigTRAP, siKernel, 0, "SIGTRAP: INT3 in runtime domain")
	case vecDB:
		forceSignal(sigTRAP, trapBrkpt, pc, "SIGTRAP: debug exception in runtime domain")
	case vecDE:
		forceSignal(sigFPE, fpeIntdiv, pc, "SIGFPE: division error in runtime domain")
	case vecMF, vecXM:
		forceSignal(sigFPE, fpeFltinv, pc, "SIGFPE: floating point error in runtime domain")
	case vecSS:
		forceSignal(sigBUS, siKernel, 0, "SIGBUS: stack address not canonical in runtime domain")
	case vecAC:
		forceSignal(sigBUS, busAdraln, 0, "SIGBUS: alignment check in runtime domain")
	default:
		fatalCtx("unhandled exception vector", ctx)
	}
}
