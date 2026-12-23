package shim

import (
	"unsafe"

	"cookie/arch/arm64"
	"cookie/platform/gicv3"
)

// ---------------------------------------------------------------------------
// Signals (M02): Linux/arm64 signal generation, delivery and rt_sigreturn for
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

	segvMaperr  = 1
	segvAccerr  = 2
	busAdraln   = 1
	illIllopc   = 1
	trapBrkpt   = 1
	sigRTMin    = 32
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
			c := cpuAt(t.cpu)
			arm64.SendSGI1R(gicv3.SGIValue(sgiWake, c.mpidr))
			c.sgis++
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
		ctxSetReg(ctx, 0, t.sysX0)
		ctxSetField(ctx, ctxELR, ctxField(ctx, ctxELR)-4)
		sigRestarts++
	} else {
		if t.state == tsSleep {
			writeRemaining(t)
		}
		ctxSetReg(ctx, 0, negErrno(EINTR))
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
	rem := uintptr(ctxReg(ctx, 1))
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
	if !setupFrame(t, sig, code, addr, ctxField(ctx, ctxESR), true) {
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
		arm64.Halt()
	}
	finalIsFatal, finalHasVal, finalValue, finalCtx, finalCode = true, true, uint64(sig), ctx, 128+sig
	setWhy(why)
	finalSwitch()
}

// onAltStack reports whether sp lies on t's alternate signal stack.
//
//go:nosplit
func onAltStack(t *thread, sp uint64) bool {
	return t.altSize != 0 && sp-t.altSP <= t.altSize && sp > t.altSP
}

// setupFrame writes the rt_sigframe for sig on t's stack and redirects t to
// the handler. fault carries esr for an esr_context record.
//
//go:nosplit
func setupFrame(t *thread, sig int64, code int32, addr, esr uint64, fault bool) bool {
	ctx := uintptr(unsafe.Pointer(t))
	act := sigAct(sig)
	sp := ctxField(ctx, ctxSP)
	onAlt := onAltStack(t, sp)
	switched := false
	if act.flags&saOnstack != 0 && t.altSize != 0 && t.altFlags&ssDisable == 0 && !onAlt {
		sp = t.altSP + t.altSize
		switched = true
	}
	size := uint64(sfReserved + fpsimdSize + termSize)
	if fault {
		size += esrSize
	}
	size = (size + 15) &^ 15
	frec := (sp - 16) &^ 15
	frame := frec - size
	if frame > sp || !accessOK(uintptr(frame), uintptr(frec+16-frame), true) {
		return false
	}
	// Frame record (fp, lr) above the sigframe, as Linux.
	put64(frec, ctxReg(ctx, 29))
	put64(frec+8, ctxReg(ctx, 30))
	zero(frame, sfReserved)
	// siginfo
	put32(frame+sfInfo, uint32(sig))
	put32(frame+sfInfo+8, uint32(code))
	if fault {
		put64(frame+sfInfo+16, addr) // si_addr
	} else {
		put32(frame+sfInfo+16, runtimePID) // si_pid; si_uid = 0
	}
	// ucontext
	uc := frame + sfUC
	put64(uc+ucStack, t.altSP)
	ssFlags := uint32(0)
	if t.altSize == 0 || t.altFlags&ssDisable != 0 {
		ssFlags = ssDisable
	} else if onAlt {
		ssFlags = ssOnstack
	}
	put32(uc+ucStack+8, ssFlags|uint32(t.altFlags&ssAutodisarm))
	put64(uc+ucStack+16, t.altSize)
	mask := t.sigmask
	if t.hasSavedMask {
		mask, t.hasSavedMask = t.savedMask, false
	}
	put64(uc+ucSigmask, mask)
	mc := uc + ucMcontext
	if fault {
		put64(mc+mcFaultAddr, addr)
	}
	for r := 0; r < 31; r++ {
		put64(mc+mcRegs+uint64(r)*8, ctxReg(ctx, r))
	}
	put64(mc+mcSP, ctxField(ctx, ctxSP))
	put64(mc+mcPC, ctxField(ctx, ctxELR))
	put64(mc+mcPstate, ctxField(ctx, ctxSPSR))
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
	ctxSetField(ctx, ctxELR, act.handler)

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
	return true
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
	ctxSetField(ctx, ctxELR, get64(mc+mcPC))
	ctxSetField(ctx, ctxSPSR, get64(mc+mcPstate)&pstateUserMask|runtimeSPSRv)
	ctxSetField(ctx, ctxFPSR, uint64(get32(fp+8)))
	ctxSetField(ctx, ctxFPCR, uint64(get32(fp+12)))
	for q := uint64(0); q < 64; q++ {
		ctxSetField(ctx, ctxQ0+uintptr(q)*8, get64(fp+16+q*8))
	}
	t.sigmask = get64(uc+ucSigmask) &^ unblockable
	t.hasSavedMask = false
	// restore_altstack: only when not running on the alternate stack now.
	if !onAltStack(t, frame) {
		ssp, sfl, ssz := get64(uc+ucStack), uint64(get32(uc+ucStack+8)), get64(uc+ucStack+16)
		if sfl&ssDisable != 0 {
			t.altSP, t.altSize, t.altFlags = 0, 0, ssDisable
		} else if sfl&^(ssOnstack|ssAutodisarm) == 0 && ssz >= minSigStkSz {
			t.altSP, t.altSize, t.altFlags = ssp, ssz, sfl&ssAutodisarm
		}
	}
	return ""
}

const minSigStkSz = 5120

// Implemented in entry_arm64.s: MOVD $139, R8; SVC (used when a handler has
// no SA_RESTORER, in place of the Linux vDSO trampoline).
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
	case arm64.ECDAbortCur, arm64.ECIAbortCur:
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
	case arm64.ECPCAlign:
		forceSignal(sigBUS, busAdraln, ctxField(ctx, ctxELR), "SIGBUS: PC alignment fault in runtime domain")
	case arm64.ECSPAlign:
		forceSignal(sigBUS, busAdraln, ctxField(ctx, ctxSP), "SIGBUS: SP alignment fault in runtime domain")
	case arm64.ECBRK:
		forceSignal(sigTRAP, trapBrkpt, ctxField(ctx, ctxELR), "SIGTRAP: BRK in runtime domain")
	case 0: // unknown / undefined instruction
		forceSignal(sigILL, illIllopc, ctxField(ctx, ctxELR), "SIGILL: undefined instruction in runtime domain")
	default:
		fatalCtx("unhandled synchronous exception class", ctx)
	}
}
