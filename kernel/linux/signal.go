package linux

// Linux signals for processes: generation with permission checks,
// thread/process pending sets, default actions (terminate, core, ignore,
// stop, continue), handlers with the Linux rt_sigframe, rt_sigreturn,
// sigaltstack and forced fault signals. The frame's layout and registers
// are the architecture's (signal_<arch>.go).

const (
	sigHUP, sigINT, sigQUIT, sigILL, sigTRAP, sigABRT, sigBUS, sigFPE, sigKILL = 1, 2, 3, 4, 5, 6, 7, 8, 9
	sigUSR1, sigSEGV, sigUSR2, sigPIPE, sigALRM, sigTERM                       = 10, 11, 12, 13, 14, 15
	sigCHLD, sigCONT, sigSTOP, sigTSTP, sigTTIN, sigTTOU, sigURG               = 17, 18, 19, 20, 21, 22, 23
	sigXCPU, sigXFSZ, sigWINCH, sigSYS                                         = 24, 25, 28, 31
	sigRTMIN                                                                   = 32
	rtSigPendingMax                                                            = 1024 // RLIMIT_SIGPENDING
	nsig                                                                       = 64

	sigDFL, sigIGN = 0, 1

	saSiginfo, saRestorer, saOnstack, saRestart, saNodefer, saResethand = 0x4, 0x04000000, 0x08000000, 0x10000000, 0x40000000, 0x80000000

	ssOnstack, ssDisable, ssAutodisarm = 1, 2, 1 << 31

	siUser, siKernel, siTkill                                 = 0, 0x80, -6
	cldExited, cldKilled, cldDumped, cldStopped, cldContinued = 1, 2, 3, 5, 6
	segvMaperr, segvAccerr                                    = 1, 2
	busAdraln, busObjerr                                      = 1, 3
	busAdrerr                                                 = 2
	illIllopc, illPrvopc                                      = 1, 5
	trapBrkpt, trapTrace                                      = 1, 2

	unblockable = 1<<(sigKILL-1) | 1<<(sigSTOP-1)
	kernelOnly  = unblockable
)

// sigInfo is what a pending standard signal carries into its siginfo.
type sigInfo struct {
	code   int
	pid    int
	uid    uint32
	status int
	val    uint64     // si_value (sigqueue, timers)
	tm     *ptimer    // the timer it comes from
	sys    *sigSys    // SIGSYS of seccomp
	said   bool       // pid and uid are what the sender wrote
	raw    *[128]byte // all of it, as a tracer wrote it
}

// sigSys is what SIGSYS says besides the address.
type sigSys struct {
	errno int
	nr    uint32
}

type sigaction struct {
	handler, flags, restorer, mask uint64
}

type sigHand struct {
	act [nsig + 1]sigaction
}

type altStack struct {
	sp, size uint64
	flags    uint32
}

func bit(sig int) uint64 { return 1 << uint(sig-1) }

func sigDefaultIgnore(sig int) bool {
	return sig == sigCHLD || sig == sigCONT || sig == sigURG || sig == sigWINCH
}

func sigStop(sig int) bool {
	return sig == sigSTOP || sig == sigTSTP || sig == sigTTIN || sig == sigTTOU
}

func sigCore(sig int) bool {
	switch sig {
	case sigQUIT, sigILL, sigTRAP, sigABRT, sigBUS, sigFPE, sigSEGV, sigXCPU, sigXFSZ, sigSYS:
		return true
	}
	return false
}

// ignoredLocked: generation would be discarded (Linux sig_ignored).
func (p *Process) ignoredLocked(sig int, mask uint64, above bool) bool {
	h := p.sig.act[sig].handler
	if mask&bit(sig) != 0 {
		return false // blocked signals are never discarded (sigtimedwait may take them)
	}
	if p.isInit() && h == sigDFL && !(above && (sig == sigKILL || sig == sigSTOP)) {
		// init is SIGNAL_UNKILLABLE: signals it has no handler for are
		// dropped, SIGKILL and SIGSTOP included (faults are forced).
		return true
	}
	return h == sigIGN || h == sigDFL && sigDefaultIgnore(sig)
}

// sendProcessSignalLocked generates a process-directed signal.
func (k *Kernel) sendProcessSignalLocked(p *Process, sig int, info sigInfo) int64 {
	if p.exiting || p.zombie {
		if sig == sigKILL && len(k.traced) > 0 { // one that stopped on its way out
			p.pending |= bit(sig)
			k.waitq.Broadcast()
		}
		return 0
	}
	above := info.forTarget(p)
	if sig == sigCONT || sig == sigKILL {
		k.continueLocked(p)
	}
	if sig == sigKILL && p.cg != nil {
		defer k.changedLocked() // (it ends being frozen: iceLocked)
	}
	if sigStop(sig) || sig == sigCONT {
		p.pending &^= bit(sigSTOP) | bit(sigTSTP) | bit(sigTTIN) | bit(sigTTOU) | bit(sigCONT)
		for _, t := range p.threads {
			t.pending &^= bit(sigCONT)
		}
	}
	var leader *Thread
	for _, t := range p.threads {
		if leader == nil || t.tid == p.pid {
			leader = t
		}
	}
	if leader == nil || leader.pt.tr == nil && p.ignoredLocked(sig, leader.mask, above) {
		return 0
	}
	if sig >= sigRTMIN {
		if !k.rtQueueLocked(&p.rtq[sig], info) {
			return -EAGAIN
		}
	} else if p.pending&bit(sig) == 0 {
		p.info[sig] = info // standard signals coalesce: the first one's info stays
	}
	p.pending |= bit(sig)
	for _, t := range p.threads {
		t.wakeSigWaiters()
	}
	k.signalQueuedLocked(p, sig)
	for _, t := range p.threads { // complete_signal: a thread that does not block it
		if t.mask&bit(sig) == 0 || sig == sigKILL {
			k.notifyLocked(t)
			break
		}
	}
	return 0
}

// rtQueueLocked queues one instance of a real-time signal (each keeps its
// own siginfo); false when RLIMIT_SIGPENDING is reached.
func (k *Kernel) rtQueueLocked(q *[]sigInfo, info sigInfo) bool {
	if k.rtQueued >= rtSigPendingMax {
		return false
	}
	*q = append(*q, info)
	k.rtQueued++
	return true
}

// sendThreadSignalLocked generates a thread-directed signal.
func (k *Kernel) sendThreadSignalLocked(t *Thread, sig int, info sigInfo) int64 {
	p := t.p
	if p.exiting || p.zombie {
		return 0
	}
	above := info.forTarget(p)
	if sig == sigCONT || sig == sigKILL {
		k.continueLocked(p)
	}
	if sig == sigKILL && p.cg != nil {
		defer k.changedLocked() // (it ends being frozen: iceLocked)
	}
	if t.pt.tr == nil && p.ignoredLocked(sig, t.mask, above) {
		return 0
	}
	if sig >= sigRTMIN {
		if !k.rtQueueLocked(&t.rtq[sig], info) {
			return -EAGAIN
		}
	} else if t.pending&bit(sig) == 0 {
		t.info[sig] = info
	}
	t.pending |= bit(sig)
	t.wakeSigWaiters()
	k.signalQueuedLocked(p, sig)
	k.notifyLocked(t)
	return 0
}

func (t *Thread) wakeSigWaiters() {
	for _, c := range t.sigWaiters {
		close(c)
	}
	t.sigWaiters = nil
}

func (k *Kernel) continueLocked(p *Process) {
	if p.stopped {
		p.stopped = false
		p.contRep = true
		k.changedLocked()
	}
}

// forceSignalLocked delivers a synchronous fault signal to t. A blocked or
// ignored fault signal is reset to SIG_DFL and unblocked (force_sig_fault),
// so an unhandled fault always terminates the process.
func (k *Kernel) forceSignalLocked(t *Thread, sig, code int, addr uint64, why string) {
	k.forceInfoLocked(t, sig, sigInfo{code: code}, addr, why)
}

func (k *Kernel) forceInfoLocked(t *Thread, sig int, info sigInfo, addr uint64, why string) {
	a := &t.p.sig.act[sig]
	if t.mask&bit(sig) != 0 || a.handler == sigIGN {
		a.handler = sigDFL
		t.mask &^= bit(sig)
	}
	if t.pt.tr != nil {
		switch n := k.signalStop(t, sig, &info, addr, true); {
		case n == 0 || t.exit || t.p.exiting:
			return
		case n != sig:
			k.sendThreadSignalLocked(t, n, info)
			return
		}
		a = &t.p.sig.act[sig]
	}
	if a.handler == sigDFL {
		k.terminateLocked(t.p, sig, why)
		return
	}
	if !k.setupFrameLocked(t, sig, info, addr, true) {
		k.terminateLocked(t.p, sigSEGV, "signal frame could not be written")
	}
	k.stepHandler(t)
}

// stepHandler: a step into a handler stops before its first instruction.
func (k *Kernel) stepHandler(t *Thread) {
	if t.pt.tr != nil && t.pt.step && !t.p.exiting {
		k.traceStop(t, sigTRAP, 0, (&sigInfo{code: sigTRAP, pid: t.p.pidNS.local(t.tid), uid: t.cred.UID}).full(sigTRAP, 0, false))
	}
}

func (k *Kernel) terminateLocked(p *Process, sig int, why string) {
	k.exitGroupLocked(p, Status{Signal: sig, Core: sigCore(sig), Detail: why})
}

// deliverSignalsLocked runs on the way back to EL0: one frame per return,
// default actions applied inline.
func (k *Kernel) deliverSignalsLocked(t *Thread) {
	p := t.p
	for !p.exiting {
		avail := (t.pending | p.pending) &^ t.mask
		if t.pending&bit(sigKILL) != 0 || p.pending&bit(sigKILL) != 0 {
			avail |= bit(sigKILL)
		}
		if avail == 0 {
			if t.savedMask != nil { // epoll_pwait's temporary mask ends here
				t.mask, t.savedMask = *t.savedMask, nil
			}
			return
		}
		sig := 1
		for avail&1 == 0 {
			avail >>= 1
			sig++
		}
		var info sigInfo
		if t.pending&bit(sig) != 0 {
			info = k.dequeueLocked(&t.pending, &t.rtq, &t.info, sig)
		} else {
			info = k.dequeueLocked(&p.pending, &p.rtq, &p.info, sig)
		}
		if t.pt.tr != nil && sig != sigKILL {
			if sig = k.signalStop(t, sig, &info, 0, false); sig == 0 || t.exit {
				if t.exit {
					return
				}
				continue
			}
		}
		a := p.sig.act[sig]
		switch {
		case sig == sigKILL:
			k.terminateLocked(p, sig, "SIGKILL")
			return
		case a.handler == sigIGN:
			continue
		case a.handler == sigDFL:
			switch {
			case sigDefaultIgnore(sig), p.isInit() && sig != sigSTOP:
				continue
			case sigStop(sig):
				p.stopped, p.stopSig, p.lastStop, p.contRep = true, sig, sig, false
				p.stopGen++
				for _, o := range p.threads { // (all of them stop)
					if o != t {
						k.notifyLocked(o)
					}
				}
				if p.parent != nil && !p.leaderTracedBy(p.parent) {
					k.sendProcessSignalLocked(p.parent, sigCHLD, sigInfo{code: cldStopped, pid: p.pid, uid: p.cred.UID, status: sig})
				}
				k.changedLocked()
				k.pauseLocked(t)
				if t.exit {
					return
				}
				continue
			default:
				k.terminateLocked(p, sig, "default action")
				return
			}
		}
		if !k.setupFrameLocked(t, sig, info, 0, false) {
			k.terminateLocked(p, sigSEGV, "signal frame could not be written")
		}
		k.stepHandler(t)
		return
	}
}

// dequeueLocked takes one instance of sig from a pending set: a standard
// signal clears its bit; a real-time one pops its oldest queued siginfo and
// stays pending while more are queued.
func (k *Kernel) dequeueLocked(pending *uint64, rtq *[nsig + 1][]sigInfo, infos *[nsig + 1]sigInfo, sig int) sigInfo {
	info := k.dequeueRaw(pending, rtq, infos, sig)
	if tm := info.tm; tm != nil { // si_overrun: the expiries since it was queued
		info.uid, tm.last = uint32(min(tm.over, 1<<31-1)), tm.over
		tm.queued, tm.over = false, 0
	}
	return info
}

func (k *Kernel) dequeueRaw(pending *uint64, rtq *[nsig + 1][]sigInfo, infos *[nsig + 1]sigInfo, sig int) sigInfo {
	if sig < sigRTMIN || len(rtq[sig]) == 0 {
		*pending &^= bit(sig)
		return infos[sig]
	}
	info := rtq[sig][0]
	rtq[sig] = rtq[sig][1:]
	k.rtQueued--
	if len(rtq[sig]) == 0 {
		*pending &^= bit(sig)
	}
	return info
}

func (t *Thread) onAltStack(sp uint64) bool {
	return t.alt.size != 0 && sp > t.alt.sp && sp-t.alt.sp <= t.alt.size
}

// setupFrameLocked writes the rt_sigframe on t's (alternate) stack and
// redirects t to the handler (Linux setup_rt_frame / setup_return).
func (k *Kernel) setupFrameLocked(t *Thread, sig int, info sigInfo, addr uint64, fault bool) bool {
	r := &t.regs
	a := &t.p.sig.act[sig]
	t.redo.handled(t, a.flags)
	sp := r.SP
	onAlt := t.onAltStack(sp)
	switched := false
	if a.flags&saOnstack != 0 && t.alt.size != 0 && t.alt.flags&ssDisable == 0 && !onAlt {
		sp = t.alt.sp + t.alt.size
		switched = true
	}
	frame, end := framePlace(sp, fault, switched)
	if frame > sp {
		return false
	}
	b := make([]byte, end-frame)
	copy(b[sfInfo:], info.full(sig, addr, fault)[:])
	uc := b[sfUC:]
	put64(uc[ucStack:], t.alt.sp)
	f := uint32(0)
	if t.alt.size == 0 || t.alt.flags&ssDisable != 0 {
		f = ssDisable
	} else if onAlt {
		f = ssOnstack
	}
	put32(uc[ucStack+8:], f|t.alt.flags&ssAutodisarm)
	put64(uc[ucStack+16:], t.alt.size)
	mask := t.mask
	if t.savedMask != nil { // the handler returns to the original mask
		mask, t.savedMask = *t.savedMask, nil
	}
	put64(uc[ucSigmask:], mask)
	putFrameRegs(b, r, a, frame, addr, fault)
	if !frameHandler(a) || k.copyOutLocked(t.p, frame, b) != nil {
		return false
	}
	enterHandler(t, a, sig, frame, end)
	t.mask |= a.mask
	if a.flags&saNodefer == 0 {
		t.mask |= bit(sig)
	}
	t.mask &^= unblockable
	if a.flags&saResethand != 0 {
		a.handler = sigDFL
		a.flags &^= saSiginfo
	}
	if switched && t.alt.flags&ssAutodisarm != 0 {
		t.alt = altStack{flags: ssDisable}
	}
	return true
}

// full is the whole struct siginfo.
func (i *sigInfo) full(sig int, addr uint64, fault bool) *[128]byte {
	si := new([128]byte)
	if !fault || i.raw != nil {
		i.encode(si[:], sig)
		return si
	}
	put32(si[0:], uint32(sig))
	put32(si[8:], uint32(int32(i.code)))
	put64(si[16:], addr) // si_addr
	if s := i.sys; s != nil {
		put32(si[4:], uint32(s.errno))
		put32(si[24:], s.nr)
		put32(si[28:], auditArch)
	}
	return si
}

// sysRtSigreturn restores the context saved by setupFrameLocked.
func (k *Kernel) sysRtSigreturn(t *Thread) {
	frame, uc, ok := k.restoreFrame(t)
	if !ok {
		k.forceSignalLocked(t, sigSEGV, siKernel, 0, "rt_sigreturn: bad frame")
		return
	}
	t.mask = le64(uc[ucSigmask:]) &^ unblockable
	if !t.onAltStack(frame) {
		ssp, sfl, ssz := le64(uc[ucStack:]), le32(uc[ucStack+8:]), le64(uc[ucStack+16:])
		if sfl&ssDisable != 0 {
			t.alt = altStack{flags: ssDisable}
		} else if sfl&^(ssOnstack|ssAutodisarm) == 0 && ssz >= minSigStkSz {
			t.alt = altStack{sp: ssp, size: ssz, flags: sfl & ssAutodisarm}
		}
	}
}

func (k *Kernel) sysRtSigaction(t *Thread, sig int, act, oact, size uint64) int64 {
	if size != 8 || sig < 1 || sig > nsig {
		return -EINVAL
	}
	if act != 0 && (sig == sigKILL || sig == sigSTOP) {
		return -EINVAL
	}
	a := &t.p.sig.act[sig]
	old := *a
	if act != 0 {
		var b [32]byte
		if k.copyInLocked(t.p, act, b[:]) != nil {
			return -EFAULT
		}
		*a = sigaction{le64(b[:]), le64(b[8:]), le64(b[16:]), le64(b[24:]) &^ unblockable}
		if h := a.handler; h == sigIGN || h == sigDFL && sigDefaultIgnore(sig) {
			t.p.pending &^= bit(sig)
			for _, tm := range t.p.ptimers {
				tm.queued = tm.queued && tm.sig != sig
			}
			k.rtQueued -= len(t.p.rtq[sig])
			t.p.rtq[sig] = nil
			for _, o := range t.p.threads {
				o.pending &^= bit(sig)
				k.rtQueued -= len(o.rtq[sig])
				o.rtq[sig] = nil
			}
		}
	}
	if oact != 0 {
		var b [32]byte
		put64(b[:], old.handler)
		put64(b[8:], old.flags)
		put64(b[16:], old.restorer)
		put64(b[24:], old.mask)
		if k.copyOutLocked(t.p, oact, b[:]) != nil {
			return -EFAULT
		}
	}
	return 0
}

func (k *Kernel) sysRtSigprocmask(t *Thread, how int, set, oset, size uint64) int64 {
	if size != 8 {
		return -EINVAL
	}
	old := t.mask
	if set != 0 {
		v, err := k.readU64(t.p, set)
		if err != nil {
			return -EFAULT
		}
		switch how {
		case 0:
			t.mask |= v
		case 1:
			t.mask &^= v
		case 2:
			t.mask = v
		default:
			return -EINVAL
		}
		t.mask &^= unblockable
	}
	if oset != 0 {
		var b [8]byte
		put64(b[:], old)
		if k.copyOutLocked(t.p, oset, b[:]) != nil {
			return -EFAULT
		}
	}
	return 0
}

func (k *Kernel) sysSigaltstack(t *Thread, ss, oss uint64) int64 {
	old := t.alt
	if ss != 0 {
		var b [24]byte
		if k.copyInLocked(t.p, ss, b[:]) != nil {
			return -EFAULT
		}
		if t.onAltStack(t.regs.SP) {
			return -EPERM
		}
		sp, fl, sz := le64(b[:]), le32(b[8:]), le64(b[16:])
		if fl&^(ssDisable|ssAutodisarm|ssOnstack) != 0 {
			return -EINVAL
		}
		if fl&ssDisable != 0 {
			t.alt = altStack{flags: ssDisable}
		} else {
			if sz < minSigStkSz {
				return -ENOMEM
			}
			t.alt = altStack{sp: sp, size: sz, flags: fl & ssAutodisarm}
		}
	}
	if oss != 0 {
		var b [24]byte
		f := old.flags
		if old.size == 0 || old.flags&ssDisable != 0 {
			f = ssDisable
		} else if t.onAltStack(t.regs.SP) {
			f |= ssOnstack
		}
		put64(b[:], old.sp)
		put32(b[8:], f)
		put64(b[16:], old.size)
		if k.copyOutLocked(t.p, oss, b[:]) != nil {
			return -EFAULT
		}
	}
	return 0
}

// sysKill: pid > 0 one process, 0 the caller's group, -1 every process the
// caller may signal except init and itself, < -1 a process group.
func (k *Kernel) sysKill(t *Thread, pid int, sig int) int64 {
	if sig < 0 || sig > nsig {
		return -EINVAL
	}
	var targets []*Process
	switch {
	case pid > 0:
		if pid == 1 && k.procs[1] == nil {
			// No user init: PID 1 is the runtime domain, which takes no
			// user signals.
			if !t.cred.can(capKill) {
				return -EPERM
			}
			return 0
		}
		// A zombie is a target until it is reaped (permission checked,
		// signal discarded), as on Linux.
		if p := k.procs[pid]; p != nil && !p.reaped {
			targets = append(targets, p)
		}
	case pid == -1:
		for _, p := range k.procs {
			if p != t.p && !p.reaped && t.showPid(p.pid) > 1 {
				targets = append(targets, p)
			}
		}
	default:
		g := -pid
		if pid == 0 {
			g = t.p.pgid
		}
		for _, p := range k.procs {
			if p.pgid == g && !p.reaped {
				targets = append(targets, p)
			}
		}
	}
	if len(targets) == 0 {
		return -ESRCH
	}
	sent, denied := 0, 0
	for _, p := range targets {
		if !mayKill(t.cred, p.cred) || p != t.p && t.ll.scopedFrom(p.domain(), llSignal) {
			denied++
			continue
		}
		sent++
		if sig != 0 {
			if e := k.sendProcessSignalLocked(p, sig, sigInfo{code: siUser, pid: t.p.pid, uid: t.cred.UID}); e != 0 {
				return e
			}
		}
	}
	if sent == 0 && denied > 0 {
		return -EPERM
	}
	return 0
}

func (k *Kernel) threadByTID(tid int) *Thread {
	for _, p := range k.procs {
		if t := p.threads[tid]; t != nil {
			return t
		}
	}
	return nil
}

func (k *Kernel) sysTgkill(t *Thread, tgid, tid, sig int) int64 {
	if tgid <= 0 && tgid != -1 || tid <= 0 || sig < 0 || sig > nsig {
		return -EINVAL
	}
	o := k.threadByTID(tid)
	if o == nil || tgid != -1 && o.p.pid != tgid {
		return -ESRCH
	}
	if o.p != t.p && (!mayKill(t.cred, o.cred) || t.ll.scopedFrom(o.ll, llSignal)) {
		return -EPERM
	}
	if sig != 0 {
		return k.sendThreadSignalLocked(o, sig, sigInfo{code: siTkill, pid: t.p.pid, uid: t.cred.UID})
	}
	return 0
}

// fault turns a user mode exception into demand paging or a signal.
func (k *Kernel) fault(t *Thread) {
	if t.regs.Stepped() && t.pt.armed && !t.pt.step {
		return // whoever wanted it has gone
	}
	addr, write, exec, present, ok := t.regs.PageFault()
	switch {
	case !ok:
		k.trap(t)
	case addr >= userLimit:
		k.forceSignalLocked(t, sigSEGV, segvKernel, addr, "access to kernel address")
	case present && !write:
		k.forceSignalLocked(t, sigSEGV, segvAccerr, addr, "permission fault")
	default:
		if !present {
			k.swapInAhead(t.p.mm, uintptr(addr))
			k.prefetchFaultLocked(t.p.mm, uintptr(addr)) // file pages: the disk read without k.mu (pageio.go)
		}
		var sig, code int
		if present { // copy-on-write, if the shim had no frame for the copy
			sig, code = k.writeFaultLocked(t.p.mm, uintptr(addr))
		} else {
			sig, code = k.faultInLocked(t.p.mm, uintptr(addr), write, exec)
		}
		switch sig {
		case 0:
			return // retry the instruction
		case sigKILL:
			k.terminateLocked(t.p, sigKILL, "out of memory")
		default:
			k.forceSignalLocked(t, sig, code, addr, "invalid memory access")
		}
	}
}

// forTarget turns sender and child numbers into those p knows; it says
// whether the signal comes from outside of p's PID namespace.
func (i *sigInfo) forTarget(p *Process) (above bool) {
	if p.pidNS == nil && p.cred.ns == nil {
		return false
	}
	switch {
	case i.code == siKernel:
		return true
	case i.code == siUser, i.code == siTkill, i.code > 0 && i.pid > 0 && !i.said:
		from := p.pidNS.local(i.pid)
		above = from == 0
		if !i.said {
			i.pid, i.uid = from, p.cred.ns.show(i.uid, false)
		}
	}
	return above
}
