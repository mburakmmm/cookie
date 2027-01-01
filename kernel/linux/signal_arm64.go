package linux

import "cookie/shim"

// Signals: what is arm64's own. The frame layout is the one ADR-0003
// documents for the runtime domain (same uapi).

const (
	minSigStkSz = 5120
	segvKernel  = segvAccerr // si_code of an access to a kernel address

	sfInfo = 0
	// rt_sigframe layout (uapi asm/sigcontext.h, arch/arm64/kernel/signal.c)
	sfUC, ucStack, ucSigmask, ucMcontext = 128, 16, 40, 176
	mcRegs, mcSP, mcPC, mcPstate, mcRes  = 8, 256, 264, 272, 288
	sfReserved                           = sfUC + ucMcontext + mcRes // 592
	fpsimdMagic, fpsimdSize              = 0x46508001, 528
	esrMagic, esrSize, termSize          = 0x45535201, 16, 16
	reservedLen                          = 4096
	pstateUser                           = 0xf0000000 // NZCV
)

// framePlace returns where the frame goes on a stack that ends at sp, and
// the end of it with the frame record (fp, lr) above.
func framePlace(sp uint64, fault, _ bool) (frame, end uint64) {
	size := uint64(sfReserved + fpsimdSize + termSize)
	if fault {
		size += esrSize
	}
	frec := (sp - 16) &^ 15
	return frec - (size+15)&^15, frec + 16
}

func frameHandler(*sigaction) bool { return true }

func putFrameRegs(b []byte, r *shim.UserRegs, _ *sigaction, _, addr uint64, fault bool) {
	n := len(b)
	put64(b[n-16:], r.X[29])
	put64(b[n-8:], r.X[30])
	mc := b[sfUC+ucMcontext:]
	if fault {
		put64(mc, addr)
	}
	for i := 0; i < 31; i++ {
		put64(mc[mcRegs+i*8:], r.X[i])
	}
	put64(mc[mcSP:], r.SP)
	put64(mc[mcPC:], r.PC)
	put64(mc[mcPstate:], r.PSTATE)
	rec := mc[mcRes:]
	put32(rec, fpsimdMagic)
	put32(rec[4:], fpsimdSize)
	put32(rec[8:], uint32(r.FPSR))
	put32(rec[12:], uint32(r.FPCR))
	for q := 0; q < 64; q++ {
		put64(rec[16+q*8:], r.V[q])
	}
	rec = rec[fpsimdSize:]
	if fault {
		put32(rec, esrMagic)
		put32(rec[4:], esrSize)
		put64(rec[8:], r.ESR)
	}
}

func enterHandler(t *Thread, a *sigaction, sig int, frame, end uint64) {
	r := &t.regs
	r.X[0], r.X[1], r.X[2] = uint64(sig), frame, frame+sfUC
	r.X[29] = end - 16
	r.X[30] = a.restorer
	if a.flags&saRestorer == 0 {
		r.X[30] = uint64(t.p.mm.lay.sigTramp + vdso.sigreturn)
	}
	r.SP, r.PC = frame, a.handler
}

// restoreFrame loads the registers rt_sigreturn finds on the stack; uc is
// the ucontext. PSTATE is reduced to NZCV (the shim enforces EL0t with
// interrupts unmasked too).
func (k *Kernel) restoreFrame(t *Thread) (frame uint64, uc []byte, ok bool) {
	r := &t.regs
	frame = r.SP
	if frame&15 != 0 {
		return
	}
	b := make([]byte, sfReserved)
	if k.copyInLocked(t.p, frame, b) != nil {
		return
	}
	uc = b[sfUC:]
	mc := uc[ucMcontext:]
	var fp []byte
	recVA := frame + sfReserved
	for off := uint64(0); off+8 <= reservedLen; {
		var h [8]byte
		if k.copyInLocked(t.p, recVA+off, h[:]) != nil {
			return
		}
		magic, sz := le32(h[:]), uint64(le32(h[4:]))
		if magic == 0 && sz == 0 {
			break
		}
		if sz < 8 || sz&15 != 0 || off+sz > reservedLen {
			return
		}
		switch magic {
		case fpsimdMagic:
			if sz != fpsimdSize || fp != nil {
				return
			}
			fp = make([]byte, fpsimdSize)
			if k.copyInLocked(t.p, recVA+off, fp) != nil {
				return
			}
		case esrMagic:
		default:
			return
		}
		off += sz
	}
	if fp == nil {
		return
	}
	pst := le64(mc[mcPstate:])
	if pst&0x1f != 0 || pst&0x3c0 != 0 {
		// Not EL0t AArch64 with D/A/I/F clear: Linux valid_user_regs fails
		// and restore_sigframe takes the badframe path.
		return
	}
	for i := 0; i < 31; i++ {
		r.X[i] = le64(mc[mcRegs+i*8:])
	}
	r.SP, r.PC = le64(mc[mcSP:]), le64(mc[mcPC:])
	r.PSTATE = pst & pstateUser
	r.FPSR, r.FPCR = uint64(le32(fp[8:])), uint64(le32(fp[12:]))
	for q := 0; q < 64; q++ {
		r.V[q] = le64(fp[16+q*8:])
	}
	return frame, uc, true
}

// trap turns an exception that is no page fault into a signal
// (arch/arm64/mm/fault.c, kernel/traps.c).
func (k *Kernel) trap(t *Thread) {
	r := &t.regs
	switch (r.ESR >> 26) & 0x3f {
	case 0x24, 0x20:
		if r.ESR&0x3f == 0x21 {
			k.forceSignalLocked(t, sigBUS, busAdraln, r.FAR, "alignment fault")
		} else {
			k.forceSignalLocked(t, sigSEGV, segvMaperr, r.FAR, "unhandled abort")
		}
	case 0x22:
		k.forceSignalLocked(t, sigBUS, busAdraln, r.PC, "PC alignment fault")
	case 0x26:
		k.forceSignalLocked(t, sigBUS, busAdraln, r.SP, "SP alignment fault")
	case 0x3c:
		k.forceSignalLocked(t, sigTRAP, trapBrkpt, r.PC, "BRK")
	case 0x32:
		k.forceSignalLocked(t, sigTRAP, trapTrace, r.PC, "single step")
	case 0x18: // trapped MSR/MRS/system instruction
		k.forceSignalLocked(t, sigILL, illPrvopc, r.PC, "privileged system register access")
	default: // 0x00: undefined instruction (incl. HVC/SMC/privileged ops at EL0)
		k.forceSignalLocked(t, sigILL, illIllopc, r.PC, "undefined instruction")
	}
}

// rollback puts the registers back as they were before the system call.
func rollback(r *shim.UserRegs) {}
