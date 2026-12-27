package shim

import (
	"unsafe"

	"cookie/arch"
)

// runtimeSPSRv is the saved PSTATE of runtime threads (entry_arm64.s).
var runtimeSPSRv uint64 = runtimeSPSR

const userSPSR = 0 // EL0t, D/A/I/F unmasked

// copyFaultFixup redirects a fault of an LDTRB/STTRB inside the user-copy
// routines to their fault exit. Called from handleDataAbort.
//
//go:nosplit
func copyFaultFixup(ctx uintptr) bool {
	elr := uintptr(ctxField(ctx, ctxPC))
	inFrom := elr >= copyFromPC && elr < copyFromPC+64
	inTo := elr >= copyToPC && elr < copyToPC+64
	if copyFromPC == 0 || !inFrom && !inTo {
		return false
	}
	insn := *(*uint32)(unsafe.Pointer(elr))
	if insn&arch.InsnLDTRBMask != arch.InsnLDTRB && insn&arch.InsnLDTRBMask != arch.InsnSTTRB {
		return false // e.g. the kernel-side store demand-faulting: normal path
	}
	if inTo && ctxField(ctx, ctxESR)&0x3c == 0x0c && breakCOW(th(cur).copyMM, uintptr(ctxField(ctx, ctxFAR))) == cowDone {
		return true // (a permission fault) once more
	}
	ctxSetField(ctx, ctxPC, uint64(copyFaultPC))
	userCopyFaults++
	return true
}

// userInit runs on each CPU once the MMU is up: PAN when available.
//
//go:nosplit
func userInit(boot bool) {
	if boot {
		copyFromPC, copyToPC, copyFaultPC = arch.CopyUserPCs()
	}
	arch.EnableEL0Access()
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
	ctxSetField(ctx, ctxFlags, r.PSTATE&pstateUserMask|userSPSR) // only NZCV: EL0t, unmasked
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
