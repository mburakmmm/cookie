package shim

import (
	"unsafe"

	"cookie/arch"
)

const (
	runtimeFlags = flagIF | 2

	// RFLAGS bits a user task or a signal frame may set: the arithmetic
	// flags, TF, DF, RF, AC and ID, as Linux (FIX_EFLAGS).
	userFlags = 0x001 | 0x004 | 0x010 | 0x040 | 0x080 | 0x100 | 0x400 | 0x800 | 1<<16 | flagAC | 1<<21
)

// copyFaultFixup sends a fault of the user side of a user copy to the
// copy's exit. A page of the runtime domain that its other side touches for
// the first time is served as any demand fault.
//
//go:nosplit
func copyFaultFixup(ctx uintptr) bool {
	pc := uintptr(ctxField(ctx, ctxPC))
	if copyFromPC == 0 || pc != copyFromPC && pc != copyToPC {
		return false
	}
	if ctxField(ctx, ctxVec) == vecPF && ctxField(ctx, ctxCR2) >= userVATop {
		return false
	}
	if pc == copyToPC && ctxField(ctx, ctxVec) == vecPF && ctxField(ctx, ctxErr)&(pfPresent|pfWrite|pfRsvd) == pfPresent|pfWrite &&
		breakCOW(th(cur).copyMM, uintptr(ctxField(ctx, ctxCR2))) == cowDone {
		return true // once more
	}
	ctxSetField(ctx, ctxPC, uint64(copyFaultPC))
	userCopyFaults++
	return true
}

// userInit records what user copies need; SMAP is on already (cpuInit).
//
//go:nosplit
func userInit(boot bool) {
	copyFromPC, copyToPC, copyFaultPC = arch.CopyUserPCs()
	if cpuCR4&arch.CR4SMAP != 0 {
		arch.SetSMAP()
		panEnabled = true
	}
}

// UserRegs is the saved ring 3 context of a task (mirror of the shim
// context).
type UserRegs struct {
	AX, BX, CX, DX, SI, DI, BP           uint64
	R8, R9, R10, R11, R12, R13, R14, R15 uint64
	SP, PC, Flags                        uint64
	FSBase, GSBase                       uint64
	Err, CR2, Vec                        uint64
	OrigAX                               uint64 // the system call's number; ^0: not in one
	FX                                   [fxSize / 8]uint64
	Kind                                 uint32 // upcall kind (read only)
	_                                    uint32
}

const flagTF = 1 << 8

//go:nosplit
func stepMode(t *thread) {}

//go:nosplit
func setStep(t *thread, on bool) {
	ctx := uintptr(unsafe.Pointer(t))
	f := ctxField(ctx, ctxFlags)
	if on {
		f |= flagTF
	} else if t.step {
		f &^= flagTF
	}
	t.step = on
	ctxSetField(ctx, ctxFlags, f)
}

// Stepped: one instruction was executed (SetStep, or the program's own flag).
func (r *UserRegs) Stepped() bool { return r.Vec == 1 }

//go:nosplit
func putRegs(t *thread, r *UserRegs) {
	ctx, p := uintptr(unsafe.Pointer(t)), uintptr(unsafe.Pointer(r))
	for off := uintptr(0); off <= ctxOrigAX; off += 8 {
		ctxSetField(ctx, off, ctxField(p, off))
	}
	f := r.Flags&userFlags | flagIF | 2
	if t.step {
		f |= flagTF
	}
	ctxSetField(ctx, ctxFlags, f)
	ctxSetField(ctx, ctxRing, 3)
	// IRETQ would fault, in ring 0, on addresses that are not canonical; the
	// first one after the user half is not mapped either.
	if r.PC >= userVATop {
		ctxSetField(ctx, ctxPC, userVATop)
	}
	if int64(r.FSBase) < 0 || r.FSBase >= userVATop {
		ctxSetField(ctx, ctxTLS, 0)
	}
	if int64(r.GSBase) < 0 || r.GSBase >= userVATop {
		ctxSetField(ctx, ctxGSBase, 0)
	}
	fx := fxArea(ctx)
	for i := range r.FX {
		ctxSetField(fx, uintptr(i)*8, r.FX[i])
	}
	fxSanitize(fx)
}

// NewUserRegs is the context a program starts with.
func NewUserRegs(pc, sp uint64) UserRegs {
	r := UserRegs{PC: pc, SP: sp, OrigAX: ^uint64(0)}
	r.FX[fxMXCSR/8] = 0x1f80 // the rest is the initial state (XSAVE header 0)
	return r
}

// UserXFeatures is what XCR0 enables for programs.
func UserXFeatures() uint64 { return xcr0 }

//go:nosplit
func getRegs(ctx uintptr, r *UserRegs) {
	p := uintptr(unsafe.Pointer(r))
	for off := uintptr(0); off <= ctxOrigAX; off += 8 {
		ctxSetField(p, off, ctxField(ctx, off))
	}
	if (*thread)(unsafe.Pointer(ctx)).step {
		r.Flags &^= flagTF // (a debugger's, not the program's)
	}
	if ctxField(ctx, ctxVec) != vecSyscall {
		r.OrigAX = ^uint64(0)
	}
	fx := fxArea(ctx)
	for i := range r.FX {
		r.FX[i] = ctxField(fx, uintptr(i)*8)
	}
}

// Syscall is the number and the arguments of the system call r was saved at.
func (r *UserRegs) Syscall() (nr uint64, args [6]uint64) {
	return r.OrigAX, [6]uint64{r.DI, r.SI, r.DX, r.R10, r.R8, r.R9}
}

func (r *UserRegs) SetResult(v uint64) { r.AX = v }

// Restart has the system call executed again.
func (r *UserRegs) Restart() { r.AX = r.OrigAX; r.PC -= 2 }

// Result is what SetResult set.
func (r *UserRegs) Result() uint64 { return r.AX }

// Again is Restart after a result was set: arg is the first argument.
func (r *UserRegs) Again(arg uint64) { r.Restart() }

func (r *UserRegs) SetTLS(v uint64) { r.FSBase = v }

// PageFault decodes an UpFault: an access to addr for which there is no
// translation, or (present) one the mapping does not permit. ok is false
// for every other exception.
func (r *UserRegs) PageFault() (addr uint64, write, exec, present, ok bool) {
	if r.Vec != vecPF {
		return
	}
	return r.CR2, r.Err&pfWrite != 0, r.Err&pfExec != 0, r.Err&pfPresent != 0, true
}

// userWriteFault: a program wrote to a page that is mapped, but read-only.
//
//go:nosplit
func userWriteFault(ctx uintptr) bool {
	return ctxField(ctx, ctxVec) == vecPF && ctxField(ctx, ctxErr)&(pfPresent|pfWrite|pfRsvd) == pfPresent|pfWrite
}

//go:nosplit
func faultAddr(ctx uintptr) uint64 { return ctxField(ctx, ctxCR2) }
