package shim

import (
	"unsafe"

	"cookie/arch"
)

// ---------------------------------------------------------------------------
// Signals (M02): Linux signal generation, delivery and rt_sigreturn for
// the runtime domain. The Go runtime uses them for async goroutine preemption
// (SIGURG via tgkill), for turning memory faults into panics (SIGSEGV/SIGBUS)
// and for its own exit paths (raise of SIGTERM/SIGABRT after SIG_DFL).
//
// Model, following Linux 6.12:
//   - thread-directed (tgkill, faults) and process-directed (kill) pending
//     sets; standard signals coalesce. Real-time signals (32..64) can be
//     pending once per target; a second send while pending fails with EAGAIN
//     (the RLIMIT_SIGPENDING error), never silently merged.
//   - delivery on return to the runtime domain (trap exit), lowest number
//     first, one frame per return; the frame is the Linux rt_sigframe
//     (siginfo + ucontext with sigcontext, fpsimd_context, esr_context for
//     faults, terminator) plus the AArch64 frame record above it.
//   - sa_mask / SA_NODEFER / SA_RESETHAND / SA_ONSTACK / SA_RESTART /
//     SA_SIGINFO / SA_RESTORER; sigaltstack incl. SS_ONSTACK and SS_AUTODISARM.
//   - blocked syscalls are interrupted: futex (no timeout), console read and
//     eventfd read restart under SA_RESTART (ERESTARTSYS); nanosleep (writes
//     *rem), timed futex and epoll_pwait fail with EINTR.
//   - the runtime domain is PID 1: like Linux init (SIGNAL_UNKILLABLE), a
//     signal whose action is SIG_DFL is discarded at generation unless it is
//     a forced fault signal. A forced signal that is blocked, ignored or has
//     no handler terminates the runtime domain (controlled stop with dump).
//   - not implemented: rt_sigsuspend, rt_sigtimedwait, rt_sigqueueinfo,
//     rt_sigpending, signalfd, job-control stops (no process-level stop
//     state exists before M03); those syscalls fail with ENOSYS.
// ---------------------------------------------------------------------------

const (
	sigILL  = 4
	sigTRAP = 5
	sigBUS  = 7
	sigKILL = 9
	sigSEGV = 11
	sigSTOP = 19

	sigDFL = 0
	sigIGN = 1

	saSiginfo   = 0x00000004
	saRestorer  = 0x04000000
	saOnstack   = 0x08000000
	saRestart   = 0x10000000
	saNodefer   = 0x40000000
	saResethand = 0x80000000

	ssOnstack    = 1
	ssDisable    = 2
	ssAutodisarm = 1 << 31

	siUser   = 0
	siKernel = 0x80
	siTkill  = -6

	segvMaperr = 1
	segvAccerr = 2
	busAdraln  = 1
	illIllopc  = 1
	trapBrkpt  = 1
	sigRTMin   = 32
)

var (
	procPending    uint64 // process-directed (kill), bit sig-1
	signalsSent    uint64
	signalsDeliv   uint64
	signalsDropped uint64
	sigreturns     uint64
	sigRestarts    uint64
	sigEINTR       uint64
	faultSignals   uint64
	killSignal     uint64 // signal that terminated the runtime domain
)

//go:nosplit
func sigBit(sig int64) uint64 { return 1 << uint64((sig-1)&63) }

//go:nosplit
func sigAct(sig int64) *kSigaction { return &sigactions[uint64(sig)&127] }

// sigKernelIgnore: signals whose default action is "ignore".
//
//go:nosplit
func sigKernelIgnore(sig int64) bool { return sig == 17 || sig == 18 || sig == 23 || sig == 28 }

// handlerIgnored: Linux sig_handler_ignored (used to flush on sigaction).
//
//go:nosplit
func handlerIgnored(sig int64) bool {
	h := sigAct(sig).handler
	return h == sigIGN || h == sigDFL && sigKernelIgnore(sig)
}

// discardAtDelivery: SIG_IGN, or SIG_DFL in the unkillable init (Linux
// get_signal: SIGNAL_UNKILLABLE skips default actions of non-forced signals).
//
//go:nosplit
func discardAtDelivery(sig int64) bool {
	h := sigAct(sig).handler
	return h == sigIGN || h == sigDFL
}

// discardAtSend: Linux sig_ignored. A signal blocked by its target is never
// discarded at generation (its handler may change before it is unblocked).
//
//go:nosplit
func discardAtSend(mask uint64, sig int64) bool {
	if mask&sigBit(sig) != 0 {
		return false
	}
	return discardAtDelivery(sig)
}

// flushPending drops pending instances of sig after its action changed to
// one that ignores it (Linux do_sigaction).
//
//go:nosplit
func flushPending(sig int64) {
	b := sigBit(sig)
	procPending &^= b
	for i := 0; i < slotHi; i++ {
		th(i).sigPending &^= b
	}
}

// sendSignal generates sig for thread t (thread-directed) or for the process
// (t == nil). It returns 0 or a negative errno.
//
//go:nosplit
func sendSignal(t *thread, sig int64) uint64 {
	b := sigBit(sig)
	mask := th(cur).sigmask // process-directed: Linux checks the group leader
	if t != nil {
		mask = t.sigmask
	} else if l := threadByTID(runtimePID); l != nil {
		mask = l.sigmask
	}
	if discardAtSend(mask, sig) {
		signalsDropped++
		return 0
	}
	if t != nil {
		if sig >= sigRTMin && t.sigPending&b != 0 {
			return negErrno(EAGAIN)
		}
		t.sigPending |= b
		signalsSent++
		notifyTarget(t, sig)
		return 0
	}
	if sig >= sigRTMin && procPending&b != 0 {
		return negErrno(EAGAIN)
	}
	procPending |= b
	signalsSent++
	// Linux complete_signal: prefer the current thread, else any thread that
	// does not block it; if all block it, it stays pending.
	if th(cur).sigmask&b == 0 && th(cur).state == tsRunning {
		return 0
	}
	for k, hi, c := 1, slotHi, wrapStart(cur, slotHi); k <= hi; k++ {
		w := th(wrapSlot(c+k, hi))
		if w.state != tsFree && !w.user && w.sigmask&b == 0 {
			notifyTarget(w, sig)
			break
		}
	}
	return 0
}

// notifyTarget makes t act on a newly pending, unblocked signal: a thread
// running on another CPU is interrupted with an SGI (delivery happens at its
// trap exit), a blocked thread has its syscall interrupted.
//
//go:nosplit
func notifyTarget(t *thread, sig int64) {
	if t.sigmask&sigBit(sig) != 0 {
		return
	}
	switch t.state {
	case tsRunning:
		if t.cpu != thisCPU {
			wakeCPU(cpuAt(t.cpu))
			sigKicks++
		}
	case tsFutex, tsSleep, tsRead, tsEventfdRead, tsEpollWait:
		interruptSyscall(t, sig)
	}
}

var sigKicks uint64

// interruptSyscall ends t's blocking syscall because sig will be delivered:
// either it is restarted after the handler (ELR back to the SVC, x0 = the
// original first argument) or it returns -EINTR.
//
//go:nosplit
func interruptSyscall(t *thread, sig int64) {
	ctx := uintptr(unsafe.Pointer(t))
	restartable := t.state == tsRead || t.state == tsEventfdRead || (t.state == tsFutex && t.deadline == 0)
	if restartable && sigAct(sig).flags&saRestart != 0 {
		restartSyscall(t)
		sigRestarts++
	} else {
		if t.state == tsSleep {
			writeRemaining(t)
		}
		setRet(ctx, negErrno(EINTR))
		sigEINTR++
	}
	t.state = tsRunnable
	t.deadline = 0
	t.futex = 0
}

// writeRemaining stores the unslept time into nanosleep's rem argument.
//
//go:nosplit
func writeRemaining(t *thread) {
	ctx := uintptr(unsafe.Pointer(t))
	rem := uintptr(arg(ctx, 1))
	if rem == 0 || !accessOK(rem, 16, true) {
		return
	}
	var left uint64
	if now := monoTicks(); t.deadline > now {
		left = ticksToNs(t.deadline - now)
	}
	*(*int64)(unsafe.Pointer(rem)) = int64(left / 1000000000)
	*(*int64)(unsafe.Pointer(rem + 8)) = int64(left % 1000000000)
}

// deliverPending sets up a frame for the lowest-numbered pending, unblocked
// signal of the current thread, just before it resumes.
//
//go:nosplit
func deliverPending() {
	t := th(cur)
	if t.state != tsRunning || t.user {
		return
	}
	for {
		avail := (t.sigPending | procPending) &^ t.sigmask
		if avail == 0 {
			if t.hasSavedMask {
				t.sigmask, t.hasSavedMask = t.savedMask, false
			}
			return
		}
		sig := int64(1)
		for avail&1 == 0 {
			avail >>= 1
			sig++
		}
		b := sigBit(sig)
		code := int32(siTkill)
		if t.sigPending&b != 0 {
			t.sigPending &^= b
		} else {
			procPending &^= b
			code = siUser
		}
		if discardAtDelivery(sig) {
			signalsDropped++ // ignored, or SIG_DFL in the unkillable init
			continue
		}
		if !setupFrame(t, sig, code, 0, 0, false) {
			killBySignal(sigSEGV, "signal frame could not be written (bad or full stack)", uintptr(unsafe.Pointer(t)))
		}
		return
	}
}

// forceSignal delivers a synchronous fault signal to the current thread
// (Linux force_sig_fault). If it cannot be handled it terminates the domain.
//
//go:nosplit
func forceSignal(sig int64, code int32, addr uint64, why string) {
	t := th(cur)
	ctx := uintptr(unsafe.Pointer(t))
	faultSignals++
	act := sigAct(sig)
	if t.sigmask&sigBit(sig) != 0 || act.handler == sigIGN || act.handler == sigDFL {
		killBySignal(sig, why, ctx)
	}
	if !setupFrame(t, sig, code, addr, faultCode(ctx), true) {
		killBySignal(sig, "signal frame for a fault could not be written", ctx)
	}
}

// killBySignal terminates the runtime domain as a process killed by sig
// (default action "core"): register dump, statistics, power-off.
//
//go:nosplit
func killBySignal(sig int64, why string, ctx uintptr) {
	killSignal = uint64(sig)
	inFatal++
	if inFatal > 1 {
		arch.Halt()
	}
	finalIsFatal, finalHasVal, finalValue, finalCtx, finalCode = true, true, uint64(sig), ctx, 128+sig
	setWhy(why)
	finalSwitch()
}

// The rt_sigframe: what the architectures have in common (its layout and
// the register part are in signal_<arch>.go).

// sigStack returns where the frame for act goes: the interrupted stack or
// the alternate one, and whether that is a change.
//
//go:nosplit
func sigStack(t *thread, act *kSigaction, sp uint64) (top uint64, switched bool) {
	if act.flags&saOnstack != 0 && t.altSize != 0 && t.altFlags&ssDisable == 0 && !onAltStack(t, sp) {
		return t.altSP + t.altSize, true
	}
	return sp, false
}

// putSigInfo writes siginfo and the ucontext's stack and mask; sp is the
// interrupted stack pointer.
//
//go:nosplit
func putSigInfo(t *thread, info, uc uint64, sig int64, code int32, addr, sp uint64, fault bool) {
	put32(info, uint32(sig))
	put32(info+8, uint32(code))
	if fault {
		put64(info+16, addr) // si_addr
	} else {
		put32(info+16, runtimePID) // si_pid; si_uid = 0
	}
	put64(uc+ucStack, t.altSP)
	ssFlags := uint32(0)
	if t.altSize == 0 || t.altFlags&ssDisable != 0 {
		ssFlags = ssDisable
	} else if onAltStack(t, sp) {
		ssFlags = ssOnstack
	}
	put32(uc+ucStack+8, ssFlags|uint32(t.altFlags&ssAutodisarm))
	put64(uc+ucStack+16, t.altSize)
	mask := t.sigmask
	if t.hasSavedMask {
		mask, t.hasSavedMask = t.savedMask, false
	}
	put64(uc+ucSigmask, mask)
}

// handlerEntered updates mask, action and alternate stack once the frame is
// in place and t is about to run the handler.
//
//go:nosplit
func handlerEntered(t *thread, act *kSigaction, sig int64, switched bool) {
	t.sigmask |= act.mask
	if act.flags&saNodefer == 0 {
		t.sigmask |= sigBit(sig)
	}
	t.sigmask &^= unblockable
	if act.flags&saResethand != 0 {
		act.handler = sigDFL
		act.flags &^= saSiginfo
	}
	if switched && t.altFlags&ssAutodisarm != 0 {
		t.altSP, t.altSize, t.altFlags = 0, 0, ssDisable
	}
	signalsDeliv++
}

// restoreMask is rt_sigreturn's part for the mask and the alternate stack
// (the latter only when not running on it now).
//
//go:nosplit
func restoreMask(t *thread, frame, uc uint64) {
	t.sigmask = get64(uc+ucSigmask) &^ unblockable
	t.hasSavedMask = false
	if !onAltStack(t, frame) {
		ssp, sfl, ssz := get64(uc+ucStack), uint64(get32(uc+ucStack+8)), get64(uc+ucStack+16)
		if sfl&ssDisable != 0 {
			t.altSP, t.altSize, t.altFlags = 0, 0, ssDisable
		} else if sfl&^(ssOnstack|ssAutodisarm) == 0 && ssz >= minSigStkSz {
			t.altSP, t.altSize, t.altFlags = ssp, ssz, sfl&ssAutodisarm
		}
	}
}

// onAltStack reports whether sp lies on t's alternate signal stack.
//
//go:nosplit
func onAltStack(t *thread, sp uint64) bool {
	return t.altSize != 0 && sp-t.altSP <= t.altSize && sp > t.altSP
}

// Implemented in entry_<arch>.s: the rt_sigreturn syscall, for a handler
// without SA_RESTORER (arm64: in place of the Linux vDSO trampoline).
func sigreturnTramp()
func sigreturnTrampPC() uintptr

//go:nosplit
func put64(a, v uint64) { *(*uint64)(unsafe.Pointer(uintptr(a))) = v }

//go:nosplit
func put32(a uint64, v uint32) { *(*uint32)(unsafe.Pointer(uintptr(a))) = v }

//go:nosplit
func get64(a uint64) uint64 { return *(*uint64)(unsafe.Pointer(uintptr(a))) }

//go:nosplit
func get32(a uint64) uint32 { return *(*uint32)(unsafe.Pointer(uintptr(a))) }

//go:nosplit
func zero(a, n uint64) {
	for i := uint64(0); i < n; i += 8 {
		put64(a+i, 0)
	}
}
