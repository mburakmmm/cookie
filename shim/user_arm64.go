package shim

import (
	"unsafe"

	"cookie/arch"
)

// runtimeSPSRv is the saved PSTATE of runtime threads (entry_arm64.s).
var runtimeSPSRv uint64 = runtimeSPSR

const userSPSR = 0 // EL0t, D/A/I/F unmasked

var copyFromBytesPC, copyToBytesPC uintptr

// copyFaultFixup redirects a fault of an LDTR or STTR inside the user-copy
// routines: from the wide loops to the byte loops, from those to their fault
// exit. Called from handleDataAbort.
//
//go:nosplit
func copyFaultFixup(ctx uintptr) bool {
	elr := uintptr(ctxField(ctx, ctxPC))
	wide := elr-copyFromPC < 160 || elr-copyToPC < 160
	bytes := elr-copyFromBytesPC < 64 || elr-copyToBytesPC < 64
	if copyFromPC == 0 || !wide && !bytes {
		return false
	}
	to := copyFaultPC
	switch insn := *(*uint32)(unsafe.Pointer(elr)) & arch.InsnLDTRBMask; insn {
	case arch.InsnLDTR:
		to = copyFromBytesPC
	case arch.InsnLDTRB:
	case arch.InsnSTTR, arch.InsnSTTRB:
		if ctxField(ctx, ctxESR)&0x3c == 0x0c && breakCOW(th(cur).copyMM, uintptr(ctxField(ctx, ctxFAR))) == cowDone {
			return true // (a permission fault) once more
		}
		if insn == arch.InsnSTTR {
			to = copyToBytesPC
		}
	default:
		return false // e.g. the kernel-side store demand-faulting: normal path
	}
	if to == copyFaultPC {
		userCopyFaults++
	}
	ctxSetField(ctx, ctxPC, uint64(to))
	return true
}

const spsrSS = 1 << 21 // software step: the instruction is yet to be executed

var stepOn [maxCPUs]bool // MDSCR_EL1.SS

// stepMode prepares this CPU for what it resumes: in a task that steps, the
// instruction after the next one traps.
//
//go:nosplit
func stepMode(t *thread) {
	if on := &stepOn[cpuIndex()&(maxCPUs-1)]; t.user && t.step != *on {
		*on = t.step
		v := uint64(0)
		if t.step {
			v = 1
		}
		arch.SetMDSCR(v)
	}
}

//go:nosplit
func setStep(t *thread, on bool) {
	ctx := uintptr(unsafe.Pointer(t))
	f := ctxField(ctx, ctxFlags) &^ spsrSS
	if on {
		f |= spsrSS
	}
	t.step = on
	ctxSetField(ctx, ctxFlags, f)
}

// Stepped: one instruction was executed (SetStep).
func (r *UserRegs) Stepped() bool { return r.ESR>>26&0x3f == 0x32 }

// userInit runs on each CPU once the MMU is up: PAN when available.
//
//go:nosplit
func userInit(boot bool) {
	if boot {
		copyFromPC, copyToPC, copyFromBytesPC, copyToBytesPC, copyFaultPC = arch.CopyUserPCs()
	}
	arch.EnableEL0Access()
	stepOn[cpuIndex()&(maxCPUs-1)] = false
	if (arch.ReadIDAA64MMFR1()>>20)&0xf != 0 {
		arch.EnablePAN()
		if boot {
			panEnabled = true
			runtimeSPSRv = runtimeSPSR | 1<<22 // PSTATE.PAN in every runtime thread
		}
	}
}

//go:nosplit
func putRegs(t *thread, r *UserRegs) {
	ctx := uintptr(unsafe.Pointer(t))
	for i := 0; i < 31; i++ {
		ctxSetReg(ctx, i, r.X[i])
	}
	ctxSetField(ctx, ctxSP, r.SP)
	ctxSetField(ctx, ctxPC, r.PC)
	// Only NZCV: EL0t, unmasked. Whether the instruction at hand still is to
	// be executed in a step is not for the kernel's copy to say.
	ctxSetField(ctx, ctxFlags, r.PSTATE&pstateUserMask|userSPSR|ctxField(ctx, ctxFlags)&spsrSS)
	ctxSetField(ctx, ctxTLS, r.TPIDR)
	ctxSetField(ctx, ctxFPSR, r.FPSR)
	ctxSetField(ctx, ctxFPCR, r.FPCR)
	for q := 0; q < 64; q++ {
		ctxSetField(ctx, ctxQ0+uintptr(q)*8, r.V[q])
	}
}

// UserRegs is the saved EL0 context of a task (mirror of the shim context).
type UserRegs struct {
	X              [31]uint64
	SP, PC, PSTATE uint64
	TPIDR          uint64
	FPSR, FPCR     uint64
	V              [64]uint64 // Q0..Q31 as low/high doublewords
	ESR, FAR       uint64
	Kind           uint32 // upcall kind (read only)
	_              uint32
}

// NewUserRegs is the context a program starts with.
func NewUserRegs(pc, sp uint64) UserRegs { return UserRegs{PC: pc, SP: sp} }

//go:nosplit
func getRegs(ctx uintptr, r *UserRegs) {
	for i := 0; i < 31; i++ {
		r.X[i] = ctxReg(ctx, i)
	}
	r.SP, r.PC, r.PSTATE = ctxField(ctx, ctxSP), ctxField(ctx, ctxPC), ctxField(ctx, ctxFlags)
	r.TPIDR, r.FPSR, r.FPCR = ctxField(ctx, ctxTLS), ctxField(ctx, ctxFPSR), ctxField(ctx, ctxFPCR)
	for q := 0; q < 64; q++ {
		r.V[q] = ctxField(ctx, ctxQ0+uintptr(q)*8)
	}
	r.ESR, r.FAR = ctxField(ctx, ctxESR), ctxField(ctx, ctxFAR)
}

// Syscall is the number and the arguments of the system call r was saved at.
func (r *UserRegs) Syscall() (nr uint64, args [6]uint64) { return r.X[8], [6]uint64(r.X[:6]) }

func (r *UserRegs) SetResult(v uint64) { r.X[0] = v }

// Restart has the system call executed again. (Its result was not set.)
func (r *UserRegs) Restart() { r.PC -= 4 }

// Result is what SetResult set.
func (r *UserRegs) Result() uint64 { return r.X[0] }

// Again is Restart after a result was set: arg is the first argument.
func (r *UserRegs) Again(arg uint64) { r.X[0] = arg; r.PC -= 4 }

func (r *UserRegs) SetTLS(v uint64) { r.TPIDR = v }

// PageFault decodes an UpFault: an access to addr for which there is no
// translation, or (present) one the mapping does not permit. ok is false
// for every other exception.
func (r *UserRegs) PageFault() (addr uint64, write, exec, present, ok bool) {
	ec, fsc := r.ESR>>26&0x3f, r.ESR&0x3f
	if ec != 0x24 && ec != 0x20 || fsc&^3 != 0x04 && fsc&^3 != 0x0c {
		return
	}
	exec = ec == 0x20
	write = !exec && r.ESR&(1<<6) != 0 && r.ESR&(1<<8) == 0
	return r.FAR, write, exec, fsc&^3 == 0x0c, true
}

// userWriteFault: a program wrote to a page that is mapped, but read-only.
//
//go:nosplit
func userWriteFault(ctx uintptr) bool {
	const wnr, cm = 1 << 6, 1 << 8
	esr := ctxField(ctx, ctxESR)
	return esr>>26&0x3f == 0x24 && esr&0x3c == 0x0c && esr&(wnr|cm) == wnr
}

//go:nosplit
func faultAddr(ctx uintptr) uint64 { return ctxField(ctx, ctxFAR) }
