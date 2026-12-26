package shim

import (
	"unsafe"

	"cookie/arch"
)

// Context layout (mirror of ctx_arm64.h; verified by layout_test.go).
const (
	ctxX0    = 0
	ctxX30   = 240
	ctxSP    = 248
	ctxPC    = 256
	ctxFlags = 264
	ctxTLS   = 272
	ctxFPSR  = 280
	ctxFPCR  = 288
	ctxESR   = 296
	ctxFAR   = 304
	ctxQ0    = 320
	ctxSize  = 832

	// Exception kinds passed to trapDispatch: from the runtime domain ...
	kindSync      = 0
	kindIRQ       = 1
	kindFIQ       = 2
	kindSError    = 3
	kindNested    = 4
	kindUserSync  = 8  // synchronous exception from EL0 (AArch64)
	kindUserIRQ   = 9  // IRQ taken while EL0 ran
	kindUserOther = 10 // FIQ/SError from EL0
	kindBad       = 11 // AArch32 EL0 (never entered): fatal

	emergStackSize = 16384 // 1<<14: entry_arm64.s indexes with a shift
	nestedCtxSlot  = 1024  // 1<<10, >= ctxSize
)

// ctxReg returns x[n] of a saved context.
//
//go:nosplit
func ctxReg(ctx uintptr, n int) uint64 {
	return *(*uint64)(unsafe.Pointer(ctx + uintptr(n&31)*8))
}

//go:nosplit
func ctxSetReg(ctx uintptr, n int, v uint64) {
	*(*uint64)(unsafe.Pointer(ctx + uintptr(n&31)*8)) = v
}

// Linux/arm64 syscall numbers (asm-generic/unistd.h) serviced by the shim.
const (
	sysEventfd2         = 19
	sysEpollCreate1     = 20
	sysEpollCtl         = 21
	sysEpollPwait       = 22
	sysFcntl            = 25
	sysOpenat           = 56
	sysClose            = 57
	sysRead             = 63
	sysWrite            = 64
	sysExit             = 93
	sysExitGroup        = 94
	sysFutexNR          = 98
	sysNanosleep        = 101
	sysClockGettime     = 113
	sysSchedGetaffinity = 123
	sysSchedYield       = 124
	sysKill             = 129
	sysTgkill           = 131
	sysSigaltstack      = 132
	sysRtSigaction      = 134
	sysRtSigprocmask    = 135
	sysRtSigreturn      = 139
	sysPrctl            = 167
	sysGetpid           = 172
	sysGettid           = 178
	sysMunmap           = 215
	sysCloneNR          = 220
	sysMmap             = 222
	sysMprotect         = 226
	sysMadvise          = 233
	sysGetrandom        = 278
)

const (
	cloneArgTLS  = 3 // clone(flags, sp, ptid, tls, ctid)
	cloneArgCTID = 4

	epollEventSize = 16 // struct epoll_event {u32 events; u64 data}
	epollEventData = 8
)

// arg is syscall argument n of a saved context.
//
//go:nosplit
func arg(ctx uintptr, n int) uint64 { return ctxReg(ctx, n) }

//go:nosplit
func sysNr(ctx uintptr) uint64 { return ctxReg(ctx, 8) }

//go:nosplit
func setRet(ctx uintptr, v uint64) { ctxSetReg(ctx, 0, v) }

//go:nosplit
func getRet(ctx uintptr) uint64 { return ctxReg(ctx, 0) }

// sysSave is what restartSyscall needs of the state at syscall entry: x0,
// which the result overwrites.
//
//go:nosplit
func sysSave(ctx uintptr) uint64 { return ctxReg(ctx, 0) }

// restartSyscall makes t issue its syscall again when it runs.
//
//go:nosplit
func restartSyscall(t *thread) {
	ctx := uintptr(unsafe.Pointer(t))
	ctxSetReg(ctx, 0, t.sysArg0)
	ctxSetField(ctx, ctxPC, ctxField(ctx, ctxPC)-4)
}

// ctxCopy copies parent's saved state to child.
//
//go:nosplit
func ctxCopy(child, parent *thread) { child.ctx = parent.ctx }

// tlsReady: the shim does not use the thread's TLS register.
//
//go:nosplit
func tlsReady(tls uint64) bool { return true }

// sysArch serves the system calls only this architecture has: none.
//
//go:nosplit
func sysArch(ctx uintptr, nr uint64) bool { return false }

// isSyscall: the exception was an SVC.
//
//go:nosplit
func isSyscall(ctx uintptr) bool { return (ctxField(ctx, ctxESR)>>26)&0x3f == arch.ECSVC64 }
