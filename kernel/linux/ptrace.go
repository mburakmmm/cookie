package linux

import (
	"cmp"
	"time"
	"unsafe"

	"cookie/shim"
)

// ptrace(2): a thread watches and controls others (gdb, delve, strace,
// crash reporters). A traced thread stops, with its registers in t.regs, in
// its own servicing goroutine (traceStop) until its tracer lets it go on;
// wait4 and waitid tell the tracer about it (sigfd.go). What may trace whom
// is mayTrace (cred.go), as for everything else that looks into a process.
//
// Not provided: hardware breakpoints and watchpoints (there are none, says
// the register set), PTRACE_PEEKSIGINFO, PTRACE_SECCOMP_GET_FILTER and
// _GET_METADATA, PTRACE_SINGLEBLOCK, PTRACE_O_SUSPEND_SECCOMP, CLONE_PTRACE.

const (
	ptTraceme, ptPeekText, ptPeekData, ptPokeText, ptPokeData           = 0, 1, 2, 4, 5
	ptCont, ptKill, ptSingleStep, ptAttach, ptDetach, ptSyscall         = 7, 8, 9, 16, 17, 24
	ptSetOptions, ptGetEventMsg, ptGetSigInfo, ptSetSigInfo             = 0x4200, 0x4201, 0x4202, 0x4203
	ptGetRegSet, ptSetRegSet, ptSeize, ptInterrupt, ptListen            = 0x4204, 0x4205, 0x4206, 0x4207, 0x4208
	ptGetSigMask, ptSetSigMask, ptSyscallInfo                           = 0x420a, 0x420b, 0x420e
	evFork, evVfork, evClone, evExec, evVforkDone, evExit, evSeccomp    = 1, 2, 3, 4, 5, 6, 7
	evStop                                                              = 128
	poSysGood, poExitKill                                               = 1, 1 << 20
	poAll                                                               = 0xff | poExitKill
	cldTrapped                                                          = 4
	saNocldstop                                                         = 1
	eRestartNoHand                                                      = 514
	ntPrstatus, ntFpregset, ntArmTLS, ntArmBreak, ntArmWatch, ntArmCall = 1, 2, 0x401, 0x402, 0x403, 0x404
)

// ptrace is a thread's side of being traced.
type ptrace struct {
	tr     *Thread // who traces it (nil: nobody)
	seized bool    // PTRACE_SEIZE
	opts   uint64
	sys    bool // it stops at system calls
	step   bool // and after each instruction
	armed  bool // the shim was told so
	trap   bool // it is to stop (PTRACE_INTERRUPT)
	stop   bool // it has stopped
	told   bool // and wait has said so
	listen bool // PTRACE_LISTEN: it stays, but may be told about again
	code   int  // what wait says: the signal, and an event << 8
	msg    uint64
	si     *[128]byte // its siginfo (nil: a group stop has none)
	siSet  bool       // changed by the tracer
	data   int        // the signal it goes on with
	group  uint64     // the group stop (Process.stopGen) that it has reported
	at     byte       // the system call it stopped at: 1 entry, 2 exit, 3 seccomp
	nr     uint64     // its number there
	scData uint32     // of the filter
}

// redo is a system call that a signal interrupted in a traced thread.
// Whether it is executed again is settled when the thread goes on: its
// tracer may have taken the signal away.
type redo struct {
	on     bool
	always bool   // -ERESTARTSYS: a handler with SA_RESTART has it executed again too
	arg    uint64 // its first argument
	pc     uint64 // where it is executed again
	cont   uint64 // what follows it
	again  bool   // this is the second time
	until  time.Time
}

// ghost is a traced thread that has ended, until its tracer has waited for it.
type ghost struct {
	tr     *Thread
	tid    int // as tr knows it
	p      *Process
	ws     int32
	leader bool // the whole process, which its parent hears of afterwards
}

// --- stops -----------------------------------------------------------------

// traceStop stops t until its tracer lets it go on, and returns the signal
// that it gave. Everything about t may be another by then.
func (k *Kernel) traceStop(t *Thread, code int, msg uint64, si *[128]byte) int {
	p, pt := t.p, &t.pt
	if pt.tr == nil {
		return 0
	}
	pt.stop, pt.told, pt.listen, pt.siSet = true, false, false, false
	pt.code, pt.msg, pt.si, pt.data = code, msg, si, 0
	gen, was := p.stopGen, p.stopped
	k.tellTracer(t, cldTrapped, code&0x7f)
	for pt.stop && pt.tr != nil {
		if (t.pending|p.pending)&bit(sigKILL) != 0 || t.endWS == sigKILL || code>>8 != evExit && (t.exit || p.exiting) {
			break
		}
		if pt.listen && (pt.trap || p.stopped != was || p.stopGen != gen) {
			pt.trap = true // it is told about once more
			break
		}
		k.waitq.Wait()
	}
	pt.stop, pt.listen = false, false
	return pt.data
}

// tellTracer: something happened that the tracer of t may wait for.
func (k *Kernel) tellTracer(t *Thread, code, status int) {
	p := t.pt.tr.p
	if a := p.sig.act[sigCHLD]; a.handler != sigIGN && a.flags&saNocldstop == 0 {
		k.sendProcessSignalLocked(p, sigCHLD, sigInfo{code: code, pid: t.tid, uid: t.cred.UID, status: status})
	}
	k.changedLocked()
}

// pauseLocked has t wait while its process is stopped, or its tracer wants it to.
func (k *Kernel) pauseLocked(t *Thread) {
	p, pt := t.p, &t.pt
	for !t.exit && !p.exiting {
		switch {
		case pt.tr != nil && (pt.trap || p.stopped && pt.group != p.stopGen):
			pt.trap = false
			sig := sigTRAP
			if p.stopped {
				sig, pt.group = p.lastStop, p.stopGen
			} else if !pt.seized {
				continue
			}
			code, si := sig, (*[128]byte)(nil)
			if pt.seized {
				code |= evStop << 8
				si = (&sigInfo{code: code, pid: t.p.pidNS.local(t.tid), uid: t.p.cred.UID}).full(sig, 0, false)
			}
			k.traceStop(t, code, 0, si)
		case p.stopped && pt.tr == nil, k.held(t):
			k.waitq.Wait()
		default:
			return
		}
	}
}

// signalStop asks the tracer of t about a signal: what it gets instead (0: nothing).
func (k *Kernel) signalStop(t *Thread, sig int, info *sigInfo, addr uint64, fault bool) int {
	pt, tr := &t.pt, t.pt.tr
	si := info.full(sig, addr, fault)
	n := k.traceStop(t, sig, 0, si)
	switch {
	case n == 0:
		return 0
	case n != sig:
		*info = sigInfo{code: siUser, pid: t.p.pidNS.local(tr.p.pid), uid: tr.cred.UID, said: true}
	case pt.siSet:
		info.raw = si
	}
	if t.mask&bit(n) != 0 && n != sigKILL {
		k.sendThreadSignalLocked(t, n, *info)
		return 0
	}
	return n
}

// eventStop is PTRACE_EVENT_*, if the tracer asked for it.
func (k *Kernel) eventStop(t *Thread, event int, msg uint64) bool {
	if t.pt.tr == nil || t.pt.opts&(1<<event) == 0 || (t.exit || t.p.exiting) && event != evExit || t.endWS == sigKILL {
		return false
	}
	code := sigTRAP | event<<8
	k.traceStop(t, code, msg, (&sigInfo{code: code, pid: t.p.pidNS.local(t.tid), uid: t.cred.UID}).full(sigTRAP, 0, false))
	return true
}

// traceExec: t, which was thread was, runs another program now.
func (k *Kernel) traceExec(t *Thread, was int) {
	pt := &t.pt
	if pt.tr == nil {
		return
	}
	if id := pt.tr.showPid(was); !k.eventStop(t, evExec, uint64(cmp.Or(id, was))) && !pt.seized {
		k.sendThreadSignalLocked(t, sigTRAP, sigInfo{code: siUser, pid: t.p.pid, uid: t.cred.UID})
	}
}

// callStop is the stop at a system call: what is 1 before it, 2 after it.
func (k *Kernel) callStop(t *Thread, what byte) {
	pt := &t.pt
	code := sigTRAP
	if pt.opts&poSysGood != 0 {
		code |= 0x80
	}
	pt.at = what
	tr := pt.tr
	back := callMark(t, what == 1)
	n := k.traceStop(t, code, 0, (&sigInfo{code: code, pid: t.p.pidNS.local(t.tid), uid: t.cred.UID}).full(sigTRAP, 0, false))
	back()
	pt.at = 0
	if n != 0 {
		k.sendThreadSignalLocked(t, n, sigInfo{code: siUser, pid: tr.p.pid, uid: tr.cred.UID})
	}
}

// callEnter: the tracer sees the call before it is made, and may have it be
// another. False: none is to be made.
func (k *Kernel) callEnter(t *Thread, nr *uint64, a *[6]uint64) bool {
	t.pt.nr = *nr
	if t.pt.sys {
		k.callStop(t, 1)
		if t.exit || t.p.exiting || (t.pending|t.p.pending)&bit(sigKILL) != 0 {
			return false
		}
	}
	return t.pt.changed(t, nr, a)
}

// changed looks at what the tracer left of a call.
func (pt *ptrace) changed(t *Thread, nr *uint64, a *[6]uint64) bool {
	_, *a = t.regs.Syscall()
	*nr = pt.nr
	return int32(pt.nr) != -1
}

// callLeave is what comes after a system call of a traced thread, or of one
// that was traced.
func (k *Kernel) callLeave(t *Thread) {
	pt, r := &t.pt, &t.redo
	on := func() bool { return pt.tr != nil && !t.exit && !t.p.exiting }
	step := on() && pt.step
	if on() && pt.sys {
		k.callStop(t, 2)
	}
	if v := t.regs.Result(); r.on && (int64(v) == -ERESTARTSYS || int64(v) == -eRestartNoHand) {
		r.cont = t.regs.PC
		t.regs.Again(r.arg)
		r.pc = t.regs.PC
	} else {
		r.on = false // (or the tracer gave it a result)
	}
	if step && on() {
		k.forceSignalLocked(t, sigTRAP, trapTrace, t.regs.PC, "single step")
	}
}

// interrupted leaves open what becomes of a call that returns v, -EINTR or
// -ERESTARTSYS.
func (k *Kernel) interrupted(t *Thread, v int64) {
	t.redo.on, t.redo.always = true, v == -ERESTARTSYS
	if !t.redo.always {
		v = -eRestartNoHand
	}
	t.regs.SetResult(uint64(v))
}

// handled: a handler with these flags runs now; the call that the signal
// interrupted ends with EINTR unless they have it executed again.
func (r *redo) handled(t *Thread, flags uint64) {
	if r.on && t.regs.PC == r.pc && !(r.always && flags&saRestart != 0) {
		t.regs.PC = r.cont
		t.regs.SetResult(^uint64(EINTR - 1))
		*r = redo{}
	}
	r.on = false
}

// deadline: a wait of d that was interrupted is not longer the second time.
func (r *redo) deadline(d time.Duration) time.Duration {
	if d >= 0 && r.again && !r.until.IsZero() {
		d = min(d, max(0, time.Until(r.until)))
	}
	return d
}

// --- who traces whom -------------------------------------------------------

func (k *Kernel) trace(t, tr *Thread, seized bool, opts uint64) {
	t.pt = ptrace{tr: tr, seized: seized, opts: opts, armed: t.pt.armed}
	k.traced[t] = true
}

// untrace: nobody traces t any more; it goes on, with sig.
func (k *Kernel) untrace(t *Thread, sig int) {
	t.pt = ptrace{armed: t.pt.armed, data: sig, group: t.pt.group}
	delete(k.traced, t)
	k.notifyLocked(t) // (an armed step is given up)
	k.changedLocked()
}

// traceChild: the child c that t makes with event is traced too, if t's
// tracer wants that.
func (k *Kernel) traceChild(t, c *Thread, event int) {
	if pt := &t.pt; event != 0 && pt.tr != nil && pt.opts&(1<<event) != 0 {
		k.trace(c, pt.tr, pt.seized, pt.opts)
		if pt.seized {
			c.pt.trap = true
		} else {
			c.pending |= bit(sigSTOP)
			c.info[sigSTOP] = sigInfo{code: siUser}
		}
	}
}

// cloneEvent is what a clone with these flags is called.
func cloneEvent(flags uint64, exitSig int) int {
	switch {
	case flags&cloneUntraced != 0:
		return 0
	case flags&cloneVfork != 0:
		return evVfork
	case exitSig != sigCHLD:
		return evClone
	}
	return evFork
}

// traceEnds: t ends. Whom it traces is free, or dies with it; its own
// tracer hears of it.
func (k *Kernel) traceEnds(t *Thread) {
	if len(k.traced) > 0 {
		for o := range k.traced {
			if o.pt.tr == t {
				kill := o.pt.opts&poExitKill != 0
				k.untrace(o, 0)
				if kill {
					k.sendProcessSignalLocked(o.p, sigKILL, sigInfo{code: siKernel})
				}
			}
		}
	}
	for i := 0; i < len(k.ghosts); i++ {
		if g := k.ghosts[i]; g.tr == t {
			k.ghosts = append(k.ghosts[:i], k.ghosts[i+1:]...)
			i--
			k.ghostGone(g)
		}
	}
	tr := t.pt.tr
	if tr == nil {
		return
	}
	delete(k.traced, t)
	if t.tid == t.p.pid {
		t.p.tracer = tr // it is told when the process has ended
		return
	}
	k.ghosts = append(k.ghosts, &ghost{tr: tr, tid: tr.showPid(t.tid), p: t.p, ws: t.endStatus()})
	k.tellTracer(t, cldExited, int(t.endStatus()>>8&0xff))
}

// endStatus is how t ended, as wait says it.
func (t *Thread) endStatus() int32 {
	if t.p.exiting {
		return t.p.status.waitStatus()
	}
	return t.endWS
}

// ghostGone: nobody waits for g any more.
func (k *Kernel) ghostGone(g *ghost) {
	if g.leader && g.p.tracer == g.tr {
		g.p.tracer = nil
		k.tellParentLocked(g.p)
	}
}

// traceWait looks for something to tell t about the threads that it, or
// another of its process, traces. any: there are some that match.
func (k *Kernel) traceWait(t *Thread, match func(id int, c *Process) bool, options int) (r waitResult, any, found bool) {
	ours := func(tr *Thread) bool { return tr == t || tr.p == t.p && options&wNothread == 0 }
	for o := range k.traced {
		pt := &o.pt
		if !ours(pt.tr) || !match(o.tid, o.p) {
			continue
		}
		any = true
		if pt.stop && !pt.told && !pt.listen {
			if options&wNowait == 0 {
				pt.told = true
			}
			return waitResult{pid: t.showPid(o.tid), uid: o.cred.UID, code: cldTrapped, st: pt.code, ws: int32(pt.code)<<8 | 0x7f}, true, true
		}
	}
	for i, g := range k.ghosts {
		if !ours(g.tr) || !match(t.pidArg(g.tid), g.p) {
			continue
		}
		any = true
		if options&wExited != 0 {
			r = waitResult{pid: g.tid, uid: g.p.cred.UID, code: cldExited, st: int(g.ws >> 8 & 0xff), ws: g.ws}
			if g.ws&0x7f != 0 {
				r.code, r.st = cldKilled, int(g.ws&0x7f)
			}
			if options&wNowait == 0 {
				k.ghosts = append(k.ghosts[:i:i], k.ghosts[i+1:]...)
				k.ghostGone(g)
			}
			return r, true, true
		}
	}
	return r, any, false
}

// --- the system call -------------------------------------------------------

func (k *Kernel) sysPtrace(t *Thread, req int64, pid int, addr, data uint64) int64 {
	if req == ptTraceme {
		tr := t.p.maker
		if t.pt.tr != nil || t.p.parent == nil {
			return -EPERM
		}
		if tr == nil || tr.exited || tr.p != t.p.parent {
			for _, o := range t.p.parent.threads {
				if tr == nil || tr.exited || tr.p != t.p.parent || o.tid == o.p.pid {
					tr = o
				}
			}
		}
		if tr == nil || tr.exited || !t.cred.subset(tr.cred) && !tr.cred.capIn(t.cred.ns, capSysPtrace) {
			return -EPERM
		}
		k.trace(t, tr, false, 0)
		return 0
	}
	o := k.threadByTID(t.pidArg(pid))
	if pid <= 0 || o == nil {
		return -ESRCH
	}
	if req == ptAttach || req == ptSeize {
		switch {
		case req == ptSeize && (addr != 0 || data&^poAll != 0):
			return -EIO
		case o.p == t.p, !t.mayTrace(o.p, false), o.pt.tr != nil, o.exit || o.p.exiting:
			return -EPERM
		}
		if req == ptSeize {
			k.trace(o, t, true, data)
		} else {
			k.trace(o, t, false, 0)
			k.sendThreadSignalLocked(o, sigSTOP, sigInfo{code: siKernel})
		}
		if o.p.stopped { // it is reported at once
			k.notifyLocked(o)
			k.changedLocked()
		}
		return 0
	}
	pt := &o.pt
	if pt.tr != t {
		return -ESRCH
	}
	switch req {
	case ptInterrupt:
		if !pt.seized {
			return -EIO
		}
		pt.trap = true
		k.notifyLocked(o)
		k.waitq.Broadcast() // (one that listens)
		return 0
	case ptKill:
		k.sendProcessSignalLocked(o.p, sigKILL, sigInfo{code: siKernel})
		return 0
	}
	if !pt.stop || pt.listen {
		return -ESRCH
	}
	goOn := func() {
		pt.stop = false
		k.waitq.Broadcast()
	}
	switch req {
	case ptPeekText, ptPeekData:
		var b [8]byte
		if e := k.peek(t, o, addr, b[:]); e != 0 {
			return e
		}
		return k.give(t, data, b[:])
	case ptPokeText, ptPokeData:
		var b [8]byte
		put64(b[:], data)
		if !t.mayReach(o) || k.pokeLocked(o.p, addr, b[:]) != len(b) {
			return -EIO
		}
	case ptCont, ptSyscall, ptSingleStep:
		if data > nsig {
			return -EIO
		}
		pt.sys, pt.step, pt.data = req == ptSyscall, req == ptSingleStep, int(data)
		goOn()
	case ptDetach:
		if data > nsig {
			return -EIO
		}
		k.untrace(o, int(data))
	case ptListen:
		if !pt.seized || pt.code>>8 != evStop {
			return -EIO
		}
		pt.listen = true
		k.waitq.Broadcast() // (it may have been continued since it stopped)
	case ptSetOptions:
		if data&^poAll != 0 {
			return -EINVAL
		}
		pt.opts = data
	case ptGetEventMsg:
		var b [8]byte
		put64(b[:], pt.msg)
		return k.give(t, data, b[:])
	case ptGetSigInfo:
		if pt.si == nil {
			return -EINVAL
		}
		return k.give(t, data, pt.si[:])
	case ptSetSigInfo:
		if pt.si == nil {
			return -EINVAL
		}
		var b [128]byte
		if k.copyInLocked(t.p, data, b[:]) != nil {
			return -EFAULT
		}
		*pt.si, pt.siSet = b, true
	case ptGetSigMask, ptSetSigMask:
		if addr != 8 {
			return -EINVAL
		}
		var b [8]byte
		if req == ptGetSigMask {
			m := o.mask
			if o.savedMask != nil {
				m = *o.savedMask
			}
			put64(b[:], m)
			return k.give(t, data, b[:])
		}
		if k.copyInLocked(t.p, data, b[:]) != nil {
			return -EFAULT
		}
		o.mask, o.savedMask = le64(b[:])&^unblockable, nil
	case ptGetRegSet, ptSetRegSet:
		return k.regset(t, o, req == ptSetRegSet, addr, data)
	case ptSyscallInfo:
		return k.callInfo(t, o, addr, data)
	default:
		if r, ok := k.ptraceArch(t, o, req, addr, data); ok {
			return r
		}
		return -EIO
	}
	return 0
}

// give writes b to the tracer.
func (k *Kernel) give(t *Thread, va uint64, b []byte) int64 {
	if k.copyOutLocked(t.p, va, b) != nil {
		return -EFAULT
	}
	return 0
}

// regset is PTRACE_GETREGSET and SETREGSET: as much of it as there is room.
func (k *Kernel) regset(t, o *Thread, set bool, kind, iov uint64) int64 {
	var v [16]byte
	if k.copyInLocked(t.p, iov, v[:]) != nil {
		return -EFAULT
	}
	b, unit, put := regsOf(o, kind)
	if b == nil {
		return -EINVAL
	}
	n := le64(v[8:])
	if n%unit != 0 {
		return -EINVAL
	}
	n = min(n, uint64(len(b)))
	if set {
		if k.copyInLocked(t.p, le64(v[:]), b[:n]) != nil {
			return -EFAULT
		}
		if e := put(b[:n]); e != 0 {
			return e
		}
	} else if e := k.give(t, le64(v[:]), b[:n]); e != 0 {
		return e
	}
	put64(v[8:], n)
	return k.give(t, iov, v[:])
}

// callInfo is PTRACE_GET_SYSCALL_INFO.
func (k *Kernel) callInfo(t, o *Thread, size, va uint64) int64 {
	b := make([]byte, 24, 88)
	b[0] = o.pt.at
	put32(b[4:], auditArch)
	put64(b[8:], o.regs.PC)
	put64(b[16:], o.regs.SP)
	switch o.pt.at {
	case 1, 3:
		b = b[:80]
		put64(b[24:], o.pt.nr)
		_, a := o.regs.Syscall()
		for i, v := range a {
			put64(b[32+8*i:], v)
		}
		if o.pt.at == 3 {
			b = b[:84]
			put32(b[80:], o.pt.scData)
		}
	case 2:
		b = b[:33]
		v := int64(o.regs.Result())
		put64(b[24:], uint64(v))
		b[32] = byte(b2i(v < 0 && v >= -4095))
	}
	if e := k.give(t, va, b[:min(size, uint64(len(b)))]); e != 0 {
		return e
	}
	return int64(len(b))
}

// --- another's memory ------------------------------------------------------

// mayReach: what a program may not be looked into for, its tracer may not
// either (a program file that the tracer may not read).
func (t *Thread) mayReach(o *Thread) bool {
	return !o.p.undumpable || t.cred.capIn(o.p.cred.ns, capSysPtrace)
}

func (k *Kernel) peek(t, o *Thread, va uint64, b []byte) int64 {
	if !t.mayReach(o) || k.copyInLocked(o.p, va, b) != nil {
		return -EIO
	}
	return 0
}

// pokeLocked writes b into the memory of p, also where p itself may only
// read: a private page becomes its own (a breakpoint in a program's text).
// It returns how much was written.
func (k *Kernel) pokeLocked(p *Process, va uint64, b []byte) (done int) {
	for done < len(b) {
		at := va + uint64(done)
		if at < va || at >= userLimit {
			break
		}
		n := min(len(b)-done, pageSize-int(at%pageSize))
		i := p.mm.find(uintptr(at))
		if i < 0 {
			break
		}
		v := p.mm.vmas[i]
		part := b[done : done+n]
		switch {
		case v.prot&shim.ProtWrite != 0 && v.prot&shim.ProtExec == 0:
			if k.copyOutLocked(p, at, part) != nil {
				return done
			}
		case v.shared || v.shm != nil || v.kind == vmaVDSO || v.prot&(shim.ProtRead|shim.ProtWrite|shim.ProtExec) == 0:
			return done
		default:
			ok := false
			for try := 0; try < 3 && !ok; try++ {
				var oom bool
				if ok, oom = shim.Poke(p.mm.id, uintptr(at), unsafe.Pointer(&part[0]), uintptr(n)); oom {
					return done
				}
				if !ok {
					if sig, _ := k.faultInLocked(p.mm, uintptr(at), false, false); sig != 0 {
						return done
					}
				}
			}
			if !ok {
				return done
			}
		}
		done += n
	}
	return done
}

// procMem is /proc/PID/mem while it is open: the memory that the process
// had then.
type procMem struct {
	p  *Process
	mm *addrSpace
}

func (k *Kernel) procMemIO(t *Thread, m *procMem, off int64, buf, n uint64, write bool) int64 {
	if m.p.mm != m.mm || m.p.zombie {
		return 0
	}
	done := uint64(0)
	b := make([]byte, min(n, 16*pageSize))
	for done < n {
		at := uint64(off) + done
		part := b[:min(uint64(len(b)), n-done, pageSize-at%pageSize)]
		if write {
			if k.copyInLocked(t.p, buf+done, part) != nil {
				return partial(done, -EFAULT)
			}
			w := k.pokeLocked(m.p, at, part)
			if done += uint64(w); w < len(part) {
				return partial(done, -EIO)
			}
			continue
		}
		if k.copyInLocked(m.p, at, part) != nil {
			return partial(done, -EIO)
		}
		if k.copyOutLocked(t.p, buf+done, part) != nil {
			return partial(done, -EFAULT)
		}
		done += uint64(len(part))
	}
	return int64(done)
}

func partial(done uint64, e int64) int64 {
	if done > 0 {
		return int64(done)
	}
	return e
}

// sysProcessVM is process_vm_readv and process_vm_writev.
func (k *Kernel) sysProcessVM(t *Thread, pid int, liov, lcnt, riov, rcnt, flags uint64, write bool) int64 {
	if flags != 0 || lcnt > 1024 || rcnt > 1024 {
		return -EINVAL
	}
	here, e := k.readIovec(t, liov, int(lcnt))
	if e != 0 {
		return e
	}
	there, e := k.readIovec(t, riov, int(rcnt))
	if e != 0 {
		return e
	}
	o := k.threadByTID(t.pidArg(pid))
	if pid <= 0 || o == nil {
		return -ESRCH
	}
	if o.p != t.p && !t.mayTrace(o.p, false) {
		return -EPERM
	}
	from, to, src, dst := there, here, o.p, t.p
	if write {
		from, to, src, dst = here, there, t.p, o.p
	}
	done := uint64(0)
	b := make([]byte, pageSize)
	for len(from) > 0 && len(to) > 0 {
		f, d := &from[0], &to[0]
		if f.len == 0 {
			from = from[1:]
			continue
		}
		if d.len == 0 {
			to = to[1:]
			continue
		}
		n := min(f.len, d.len, pageSize-f.base%pageSize, pageSize-d.base%pageSize)
		if k.copyInLocked(src, f.base, b[:n]) != nil || k.copyOutLocked(dst, d.base, b[:n]) != nil {
			return partial(done, -EFAULT)
		}
		f.base, f.len, d.base, d.len = f.base+n, f.len-n, d.base+n, d.len-n
		done += n
	}
	return int64(done)
}
