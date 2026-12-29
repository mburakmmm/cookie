package linux

import "cookie/shim"

// Signals: what is x86-64's own (arch/x86/kernel/signal_64.c, uapi
// asm/sigcontext.h).

const (
	minSigStkSz = 2048
	segvKernel  = segvMaperr // si_code of an access to a kernel address

	sfUC, ucFlags, ucStack, ucMcontext, ucSigmask = 8, 0, 16, 40, 296
	sfInfo, sfSize                                = 312, 440

	mcR8, mcDI, mcSI, mcBP, mcBX, mcDX, mcAX, mcCX = 0, 64, 72, 80, 88, 96, 104, 112
	mcSP, mcPC, mcFlags, mcSegs                    = 120, 128, 136, 144
	mcErr, mcTrap, mcMask, mcCR2, mcFP             = 152, 160, 168, 176, 184

	fxSize                        = len(shim.UserRegs{}.FX) * 8
	fxLegacy, fxMXCSR             = 512, 24
	fxSW                          = 464
	fxMagic1, fxMagic2            = 0x46505853, 0x46505845
	ucFPXstate, ucSS              = 1, 2 | 4
	redZone                       = 128
	userCS, userSS                = 0x33, 0x2b
	flagTF, flagDF, flagRF        = 1 << 8, 1 << 10, 1 << 16
	illIllopn                     = 2
	trapTrace                     = 2
	fpeIntdiv, fpeFltdiv          = 1, 3
	fpeFltovf, fpeFltund          = 4, 5
	fpeFltres, fpeFltinv          = 6, 7
	noSyscall              uint64 = 1<<64 - 1
)

// framePlace returns where the frame goes on a stack that ends at sp, and
// the end of the vector state above it.
func framePlace(sp uint64, _, switched bool) (frame, end uint64) {
	if !switched {
		sp -= redZone
	}
	fp := (sp - uint64(fxSize) - 4) &^ 63
	return (fp-sfSize)&^15 - 8, fp + uint64(fxSize) + 4
}

// frameHandler: x86-64 has no other way back than SA_RESTORER.
func frameHandler(a *sigaction) bool { return a.flags&saRestorer != 0 }

func putFrameRegs(b []byte, r *shim.UserRegs, a *sigaction, frame, addr uint64, fault bool) {
	put64(b, a.restorer)
	uc := b[sfUC:]
	put64(uc[ucFlags:], ucFPXstate|ucSS)
	mc := uc[ucMcontext:]
	for i, v := range []uint64{r.R8, r.R9, r.R10, r.R11, r.R12, r.R13, r.R14, r.R15, r.DI, r.SI, r.BP, r.BX, r.DX, r.AX, r.CX, r.SP, r.PC, r.Flags} {
		put64(mc[mcR8+i*8:], v)
	}
	put64(mc[mcSegs:], userCS|userSS<<48)
	if fault {
		put64(mc[mcErr:], r.Err)
		put64(mc[mcTrap:], r.Vec)
		put64(mc[mcCR2:], r.CR2)
	}
	put64(mc[mcMask:], le64(uc[ucSigmask:]))
	at := len(b) - fxSize - 4
	put64(mc[mcFP:], frame+uint64(at))
	fx := b[at:]
	for i, v := range r.FX {
		put64(fx[i*8:], v)
	}
	clear(fx[fxSW:fxLegacy])
	put32(fx[fxSW:], fxMagic1)
	put32(fx[fxSW+4:], uint32(fxSize+4))
	put64(fx[fxSW+8:], shim.UserXFeatures())
	put32(fx[fxSW+16:], uint32(fxSize))
	put32(fx[fxSize:], fxMagic2)
}

func enterHandler(t *Thread, a *sigaction, sig int, frame, _ uint64) {
	r := &t.regs
	r.DI, r.SI, r.DX, r.AX = uint64(sig), frame+sfInfo, frame+sfUC, 0
	r.SP, r.PC = frame, a.handler
	r.Flags &^= flagDF | flagRF | flagTF
	r.OrigAX = noSyscall
}

// restoreFrame loads the registers rt_sigreturn finds on the stack; uc is
// the ucontext. (The shim keeps RFLAGS to what a program may set.)
func (k *Kernel) restoreFrame(t *Thread) (frame uint64, uc []byte, ok bool) {
	r := &t.regs
	frame = r.SP - 8 // the handler's RET took the return address
	b := make([]byte, sfSize)
	if k.copyInLocked(t.p, frame, b) != nil {
		return
	}
	uc = b[sfUC:]
	mc := uc[ucMcontext:]
	if cs := le64(mc[mcSegs:]) & 0xffff; cs|3 != userCS {
		return // 32-bit code is not run
	}
	n := *r
	if fp := le64(mc[mcFP:]); fp == 0 {
		n.FX = shim.NewUserRegs(0, 0).FX
	} else {
		fx := make([]byte, fxSize+4)
		if k.copyInLocked(t.p, fp, fx[:fxLegacy]) != nil {
			return
		}
		sw := fx[fxSW:]
		if le32(sw) == fxMagic1 && le32(sw[16:]) == uint32(fxSize) {
			if k.copyInLocked(t.p, fp+fxLegacy, fx[fxLegacy:]) != nil {
				return
			}
			put64(fx[fxLegacy:], le64(fx[fxLegacy:])&le64(sw[8:]))
		}
		if le32(fx[fxSize:]) != fxMagic2 { // no extended part: x87 and SSE alone
			clear(fx[fxLegacy:])
			put64(fx[fxLegacy:], 3)
		}
		if le32(fx[fxMXCSR:])&^0xffff != 0 {
			return
		}
		for i := range n.FX {
			n.FX[i] = le64(fx[i*8:])
		}
	}
	for i, p := range []*uint64{&n.R8, &n.R9, &n.R10, &n.R11, &n.R12, &n.R13, &n.R14, &n.R15, &n.DI, &n.SI, &n.BP, &n.BX, &n.DX, &n.AX, &n.CX, &n.SP, &n.PC, &n.Flags} {
		*p = le64(mc[mcR8+i*8:])
	}
	n.OrigAX = noSyscall
	*r = n
	return frame, uc, true
}

// trap turns an exception that is no page fault into a signal
// (arch/x86/kernel/traps.c).
func (k *Kernel) trap(t *Thread) {
	r := &t.regs
	switch r.Vec {
	case 0:
		k.forceSignalLocked(t, sigFPE, fpeIntdiv, r.PC, "divide error")
	case 1:
		k.forceSignalLocked(t, sigTRAP, trapTrace, r.PC, "single step")
	case 3:
		k.forceSignalLocked(t, sigTRAP, siKernel, 0, "INT3")
	case 6:
		k.forceSignalLocked(t, sigILL, illIllopn, r.PC, "undefined instruction")
	case 11, 12:
		k.forceSignalLocked(t, sigBUS, siKernel, 0, "segment not present or stack address not canonical")
	case 16, 19: // x87: status without the masked bits; SSE: MXCSR
		cwd := r.FX[0]
		bits := uint32(cwd>>16) &^ uint32(cwd)
		if r.Vec == 19 {
			m := uint32(r.FX[fxMXCSR/8])
			bits = m &^ (m >> 7)
		}
		code := 0
		switch {
		case bits&0x01 != 0:
			code = fpeFltinv
		case bits&0x04 != 0:
			code = fpeFltdiv
		case bits&0x08 != 0:
			code = fpeFltovf
		case bits&0x12 != 0:
			code = fpeFltund
		case bits&0x20 != 0:
			code = fpeFltres
		default:
			return // nothing pending any more
		}
		k.forceSignalLocked(t, sigFPE, code, r.PC, "floating point exception")
	case 17:
		k.forceSignalLocked(t, sigBUS, busAdraln, 0, "alignment check")
	default: // #GP above all: privileged instructions, addresses not canonical
		k.forceSignalLocked(t, sigSEGV, siKernel, 0, "general protection fault")
	}
}

// rollback puts the registers back as they were before the system call.
func rollback(r *shim.UserRegs) { r.AX = r.OrigAX }
