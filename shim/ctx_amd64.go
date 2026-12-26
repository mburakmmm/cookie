package shim

import "unsafe"

// Context layout (mirror of ctx_amd64.h; verified by layout_amd64_test.go).
const (
	ctxAX     = 0
	ctxBX     = 8
	ctxCX     = 16
	ctxDX     = 24
	ctxSI     = 32
	ctxDI     = 40
	ctxBP     = 48
	ctxR8     = 56
	ctxR9     = 64
	ctxR10    = 72
	ctxR11    = 80
	ctxR12    = 88
	ctxR13    = 96
	ctxR14    = 104
	ctxR15    = 112
	ctxSP     = 120
	ctxPC     = 128
	ctxFlags  = 136
	ctxTLS    = 144
	ctxGSBase = 152
	ctxErr    = 160
	ctxCR2    = 168
	ctxVec    = 176
	ctxOrigAX = 184
	ctxRing   = 192
	ctxFX     = 200
	ctxSize   = 1152

	vecSyscall = 0x100

	fxSize  = 832 // x87 and SSE state, XSAVE header, AVX state
	fxMXCSR = 24

	// Exception kinds passed to trapDispatch: from the runtime domain ...
	kindSync      = 0
	kindIRQ       = 1
	kindFIQ       = 2 // (no such exception here)
	kindSError    = 3 // (nor this)
	kindNested    = 4
	kindUserSync  = 8  // exception or system call from ring 3
	kindUserIRQ   = 9  // interrupt taken while ring 3 ran
	kindUserOther = 10 // (none)
	kindBad       = 11 // (none)

	emergStackSize = 16384
	nestedCtxSlot  = 2048 // >= ctxSize
)

// fxArea is the 64-byte aligned XSAVE area of a saved context.
//
//go:nosplit
func fxArea(ctx uintptr) uintptr { return (ctx + ctxFX + 63) &^ 63 }

// fxInit makes a context's vector state the CPU's initial one: an XSAVE
// header of zeros says so for everything but MXCSR.
//
//go:nosplit
func fxInit(ctx uintptr) {
	fx := fxArea(ctx)
	for i := uintptr(0); i < fxSize; i += 8 {
		*(*uint64)(unsafe.Pointer(fx + i)) = 0
	}
	*(*uint32)(unsafe.Pointer(fx + fxMXCSR)) = 0x1f80
}

// Linux/x86-64 syscall numbers (arch/x86/entry/syscalls/syscall_64.tbl)
// serviced by the shim.
const (
	sysRead             = 0
	sysWrite            = 1
	sysClose            = 3
	sysMmap             = 9
	sysMprotect         = 10
	sysMunmap           = 11
	sysRtSigaction      = 13
	sysRtSigprocmask    = 14
	sysRtSigreturn      = 15
	sysSchedYield       = 24
	sysMadvise          = 28
	sysNanosleep        = 35
	sysGetpid           = 39
	sysCloneNR          = 56
	sysExit             = 60
	sysKill             = 62
	sysFcntl            = 72
	sysSigaltstack      = 131
	sysPrctl            = 157
	sysArchPrctl        = 158
	sysGettid           = 186
	sysFutexNR          = 202
	sysSchedGetaffinity = 204
	sysClockGettime     = 228
	sysExitGroup        = 231
	sysEpollCtl         = 233
	sysTgkill           = 234
	sysOpenat           = 257
	sysEpollPwait       = 281
	sysEventfd2         = 290
	sysEpollCreate1     = 291
	sysGetrandom        = 318
)

const (
	cloneArgTLS  = 4 // clone(flags, sp, ptid, ctid, tls)
	cloneArgCTID = 3

	epollEventSize = 12 // struct epoll_event is packed
	epollEventData = 4
)

// arg is syscall argument n of a saved context.
//
//go:nosplit
func arg(ctx uintptr, n int) uint64 {
	switch n {
	case 0:
		return ctxField(ctx, ctxDI)
	case 1:
		return ctxField(ctx, ctxSI)
	case 2:
		return ctxField(ctx, ctxDX)
	case 3:
		return ctxField(ctx, ctxR10)
	case 4:
		return ctxField(ctx, ctxR8)
	}
	return ctxField(ctx, ctxR9)
}

//go:nosplit
func sysNr(ctx uintptr) uint64 { return ctxField(ctx, ctxOrigAX) }

//go:nosplit
func setRet(ctx uintptr, v uint64) { ctxSetField(ctx, ctxAX, v) }

//go:nosplit
func getRet(ctx uintptr) uint64 { return ctxField(ctx, ctxAX) }

// sysSave is what restartSyscall needs of the state at syscall entry: the
// number, which the result overwrites.
//
//go:nosplit
func sysSave(ctx uintptr) uint64 { return ctxField(ctx, ctxOrigAX) }

// restartSyscall makes t issue its syscall again when it runs (SYSCALL is
// two bytes long).
//
//go:nosplit
func restartSyscall(t *thread) {
	ctx := uintptr(unsafe.Pointer(t))
	ctxSetField(ctx, ctxAX, t.sysArg0)
	ctxSetField(ctx, ctxPC, ctxField(ctx, ctxPC)-2)
}

// ctxCopy copies parent's saved state to child. (The vector state apart: its
// place in a context depends on the context's address.)
//
//go:nosplit
func ctxCopy(child, parent *thread) {
	c, p := uintptr(unsafe.Pointer(child)), uintptr(unsafe.Pointer(parent))
	for off := uintptr(0); off < ctxFX; off += 8 {
		ctxSetField(c, off, ctxField(p, off))
	}
	c, p = fxArea(c), fxArea(p)
	for off := uintptr(0); off < fxSize; off += 8 {
		ctxSetField(c, off, ctxField(p, off))
	}
}

// isSyscall: the exception was a SYSCALL instruction.
//
//go:nosplit
func isSyscall(ctx uintptr) bool { return ctxField(ctx, ctxVec) == vecSyscall }

// tlsReady makes the thread-local word below a runtime thread's FS base
// present: the shim's compiled code loads g from there (and does not use
// it) while the thread is in a system call.
//
//go:nosplit
func tlsReady(tls uint64) bool { return accessOK(uintptr(tls)-8, 8, true) }

// sysArch serves the system calls only this architecture has.
//
//go:nosplit
func sysArch(ctx uintptr, nr uint64) bool {
	const archSetFS = 0x1002
	if nr != sysArchPrctl {
		return false
	}
	switch a := arg(ctx, 1); {
	case arg(ctx, 0) != archSetFS:
		setRet(ctx, negErrno(EINVAL))
	case !tlsReady(a):
		setRet(ctx, negErrno(EPERM))
	default:
		ctxSetField(ctx, ctxTLS, a)
		setRet(ctx, 0)
	}
	return true
}
