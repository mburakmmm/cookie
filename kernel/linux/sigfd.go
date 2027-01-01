package linux

import (
	"math"

	"time"
)

// signalfd (fs/signalfd.c), pidfd (kernel/pid.c, signal.c), waitid and the
// sending of queued signals.

const (
	fileTimerfd  = 31
	fileSignalfd = 32
	filePidfd    = 33

	cloneClearSighand = 1 << 32

	wStopped, wExited, wNowait = 2, 4, 0x01000000
)

// encode writes the part of struct siginfo after si_code that sig has.
func (i *sigInfo) encode(b []byte, sig int) {
	if i.raw != nil {
		copy(b, i.raw[:])
		return
	}
	put32(b[0:], uint32(sig))
	put32(b[8:], uint32(int32(i.code)))
	put32(b[16:], uint32(i.pid)) // si_pid, si_tid (timers)
	put32(b[20:], i.uid)         // si_uid, si_overrun
	if sig == sigCHLD && i.code > 0 {
		put32(b[24:], uint32(i.status))
	} else if i.code == siTimer || i.code == siQueue || i.val != 0 {
		put64(b[24:], i.val) // si_value
	}
}

type signalfd struct {
	p    *Process
	mask uint64
}

func (k *Kernel) sysSignalfd4(t *Thread, fd int, maskVA, size uint64, flags int) int64 {
	if size != 8 || flags&^(oCloexec|oNonblock) != 0 {
		return -EINVAL
	}
	m, err := k.readU64(t.p, maskVA)
	if err != nil {
		return -EFAULT
	}
	m &^= unblockable
	if fd != -1 {
		e := t.p.fds.fd[fd]
		if e == nil {
			return -EBADF
		}
		if e.f.kind != fileSignalfd {
			return -EINVAL
		}
		e.f.sfd.mask = m
		k.fileChangedLocked(e.f)
		return int64(fd)
	}
	f := &openFile{k: k, kind: fileSignalfd, flags: oRDWR | flags&oNonblock, sfd: &signalfd{p: t.p, mask: m}}
	r := t.p.fds.install(f, flags&oCloexec != 0)
	if r >= 0 {
		if k.sigfds == nil {
			k.sigfds = map[*openFile]bool{}
		}
		k.sigfds[f] = true
	}
	return r
}

// ready: a signal of the mask waits for the process that made f, or for
// one of its threads. (Linux asks for the thread that polls.)
func (s *signalfd) ready() uint32 {
	pend := s.p.pending
	for _, t := range s.p.threads {
		pend |= t.pending
	}
	if pend&s.mask != 0 {
		return epollIn
	}
	return 0
}

// signalQueuedLocked wakes the readers of signalfds.
func (k *Kernel) signalQueuedLocked(p *Process, sig int) {
	hit := false
	for f := range k.sigfds {
		if f.sfd.mask&bit(sig) != 0 {
			f.gen++
			hit = true
		}
	}
	if hit {
		k.anyChangedLocked()
	}
}

func (k *Kernel) signalfdRead(t *Thread, f *openFile, buf, n uint64) int64 {
	if n < 128 {
		return -EINVAL
	}
	done := uint64(0)
	for {
		for done+128 <= n && (t.pending|t.p.pending)&f.sfd.mask != 0 {
			sig, info := k.takeSignalLocked(t, f.sfd.mask)
			var b [128]byte // struct signalfd_siginfo
			put32(b[0:], uint32(sig))
			put32(b[8:], uint32(int32(info.code)))
			if info.code == siTimer {
				put32(b[24:], uint32(info.pid)) // ssi_tid
				put32(b[32:], info.uid)         // ssi_overrun
			} else {
				put32(b[12:], uint32(info.pid))
				put32(b[16:], info.uid)
			}
			if sig == sigCHLD && info.code > 0 {
				put32(b[40:], uint32(info.status))
			}
			put32(b[44:], uint32(info.val))
			put64(b[48:], info.val)
			if k.copyOutLocked(t.p, buf+done, b[:]) != nil {
				return -EFAULT
			}
			done += 128
		}
		if done > 0 {
			return int64(done)
		}
		if f.flags&oNonblock != 0 {
			return -EAGAIN
		}
		if woken, _ := k.blockLocked(t, k.fdChange, -1); !woken {
			return k.restartOrEINTR(t, true)
		}
	}
}

// takeSignalLocked dequeues the lowest pending signal of set (there is one).
func (k *Kernel) takeSignalLocked(t *Thread, set uint64) (int, sigInfo) {
	avail, sig := (t.pending|t.p.pending)&set, 1
	for avail&1 == 0 {
		avail >>= 1
		sig++
	}
	if t.pending&bit(sig) != 0 {
		return sig, k.dequeueLocked(&t.pending, &t.rtq, &t.info, sig)
	}
	return sig, k.dequeueLocked(&t.p.pending, &t.p.rtq, &t.p.info, sig)
}

// rt_sigqueueinfo (tid 0) and rt_tgsigqueueinfo: sigqueue(3), a signal
// with a value. Only the kernel may claim codes >= 0 or SI_TKILL.
func (k *Kernel) sysSigqueue(t *Thread, tgid, tid, sig int, va uint64, thread bool) int64 {
	var b [128]byte
	if k.copyInLocked(t.p, va, b[:]) != nil {
		return -EFAULT
	}
	info := sigInfo{code: int(int32(le32(b[8:]))), pid: int(int32(le32(b[16:]))), uid: le32(b[20:]), val: le64(b[24:])}
	info.said = true
	return k.queueSignal(t, tgid, tid, sig, info, thread)
}

func (k *Kernel) queueSignal(t *Thread, tgid, tid, sig int, info sigInfo, thread bool) int64 {
	if sig < 0 || sig > nsig || tgid <= 0 || thread && tid <= 0 {
		return -EINVAL
	}
	if (info.code >= 0 || info.code == siTkill) && tgid != t.p.pid {
		return -EPERM
	}
	p := k.procs[tgid]
	var o *Thread
	if thread && p != nil {
		if o = p.threads[tid]; o == nil {
			return -ESRCH
		}
	}
	if p == nil || p.reaped {
		return -ESRCH
	}
	if !mayKill(t.cred, p.cred) || p != t.p && t.ll.scopedFrom(p.domain(), llSignal) {
		return -EPERM
	}
	switch {
	case sig == 0:
		return 0
	case o != nil:
		return k.sendThreadSignalLocked(o, sig, info)
	}
	return k.sendProcessSignalLocked(p, sig, info)
}

// --- pidfd -----------------------------------------------------------------

func (k *Kernel) installPidfd(t *Thread, p *Process, nonblock int) int64 {
	if p.uniq == 0 {
		k.lastUniq++
		p.uniq = k.lastUniq
	}
	f := &openFile{k: k, kind: filePidfd, flags: oRDWR | nonblock, pidfd: p}
	return t.p.fds.install(f, true)
}

func (k *Kernel) sysPidfdOpen(t *Thread, pid int, flags int) int64 {
	if flags&^oNonblock != 0 || pid <= 0 {
		return -EINVAL
	}
	pid = t.pidArg(pid)
	p := k.procs[pid]
	if p == nil || p.reaped {
		if k.threadByTID(pid) != nil {
			return -EINVAL // a thread that leads no group (PIDFD_THREAD is not provided)
		}
		return -ESRCH
	}
	return k.installPidfd(t, p, flags)
}

func (k *Kernel) sysPidfdSendSignal(t *Thread, fd, sig int, infoVA uint64, flags uint32) int64 {
	if flags != 0 {
		return -EINVAL
	}
	e := t.p.fds.fd[fd]
	if e == nil || e.f.kind != filePidfd {
		return -EBADF
	}
	p := e.f.pidfd
	if p.reaped {
		return -ESRCH
	}
	if infoVA != 0 {
		var b [128]byte
		if k.copyInLocked(t.p, infoVA, b[:]) != nil {
			return -EFAULT
		}
		if int(int32(le32(b[:]))) != sig {
			return -EINVAL
		}
		return k.sysSigqueue(t, p.pid, 0, sig, infoVA, false)
	}
	return k.queueSignalUser(t, p, sig)
}

func (k *Kernel) queueSignalUser(t *Thread, p *Process, sig int) int64 {
	if sig < 0 || sig > nsig {
		return -EINVAL
	}
	if !mayKill(t.cred, p.cred) || p != t.p && t.ll.scopedFrom(p.domain(), llSignal) {
		return -EPERM
	}
	if sig == 0 {
		return 0
	}
	return k.sendProcessSignalLocked(p, sig, sigInfo{code: siUser, pid: t.p.pid, uid: t.cred.UID})
}

// --- wait4, waitid ---------------------------------------------------------

type waitResult struct {
	pid  int
	uid  uint32
	code int   // CLD_*
	st   int   // si_status
	ws   int32 // wait4's status word
	cpu  time.Duration
}

// waitFor finds (or waits for) a child of t's process that match accepts
// in one of the states of options (wExited, wStopped, wContinued).
func (k *Kernel) waitFor(t *Thread, match func(id int, c *Process) bool, options int) (r waitResult, e int64) {
	p := t.p
	for {
		r, any, found := k.traceWait(t, match, options)
		if found {
			return r, 0
		}
		for _, c := range p.children {
			if !match(c.pid, c) {
				continue
			}
			if special := c.exitSig != sigCHLD; options&wAll == 0 && special != (options&wClone != 0) {
				continue // a "clone child" (it does not signal SIGCHLD)
			}
			any = true
			r = waitResult{pid: t.showPid(c.pid), uid: c.cred.UID}
			if c.leaderTracedBy(p) { // (of its stops traceWait says)
				continue
			}
			switch {
			case c.zombie && c.tracer != nil && c.tracer.p != p:
				continue // its tracer comes first
			case c.zombie && options&wExited != 0:
				r.ws, r.code, r.st = c.status.waitStatus(), cldExited, c.status.Code
				if !c.status.Exited {
					r.code, r.st = cldKilled, c.status.Signal
				}
				u, cu := k.processCPU(c)
				r.cpu = u + cu
				if options&wNowait == 0 {
					p.childCPU += u + cu
					c.reaped = true
					delete(p.children, c.pid)
					delete(k.procs, c.pid)
					k.forgetPid(c.pidNS, c.pid)
					if c.pidNS != nil {
						k.waitq.Broadcast() // its namespace's end may wait for this
					}
				}
			case options&wStopped != 0 && c.stopped && c.stopSig != 0:
				r.ws, r.code, r.st = 0x7f|int32(c.stopSig)<<8, cldStopped, c.stopSig
				if options&wNowait == 0 {
					c.stopSig = 0
				}
			case options&wContinued != 0 && c.contRep:
				r.ws, r.code, r.st = 0xffff, cldContinued, sigCONT
				if options&wNowait == 0 {
					c.contRep = false
				}
			default:
				continue
			}
			return r, 0
		}
		if !any {
			return waitResult{}, -ECHILD
		}
		if options&wNohang != 0 {
			return waitResult{}, 0
		}
		// Sleep on the kernel's state-change condition, interruptible.
		ch := make(chan struct{})
		gen := k.gen
		go func() {
			k.mu.Lock()
			for k.gen == gen {
				k.waitq.Wait()
			}
			k.mu.Unlock()
			close(ch)
		}()
		if woken, _ := k.blockLocked(t, ch, -1); !woken {
			return waitResult{}, -EINTR
		}
	}
}

func rusageOf(cpu time.Duration) (b [144]byte) {
	put64(b[0:], uint64(cpu/time.Second))
	put64(b[8:], uint64(cpu%time.Second/time.Microsecond))
	return b
}

func (k *Kernel) sysWait4(t *Thread, pid int, status uint64, options int, rusage uint64) int64 {
	options = int(uint32(options)) // (__WCLONE is the int's sign bit)
	if options&^(wNohang|wUntraced|wContinued|wNothread|wAll|wClone) != 0 {
		return -EINVAL
	}
	p := t.p
	if pid != -1 {
		pid = t.pidArg(pid)
	}
	r, e := k.waitFor(t, func(id int, c *Process) bool {
		return !(pid > 0 && id != pid || pid == 0 && c.pgid != p.pgid || pid < -1 && c.pgid != -pid)
	}, options|wExited)
	if e == -EINTR {
		return k.restartOrEINTR(t, true)
	}
	if e != 0 || r.pid == 0 {
		return e
	}
	if status != 0 {
		var b [4]byte
		put32(b[:], uint32(r.ws))
		if k.copyOutLocked(p, status, b[:]) != nil {
			return -EFAULT
		}
	}
	if rusage != 0 {
		if b := rusageOf(r.cpu); k.copyOutLocked(p, rusage, b[:]) != nil {
			return -EFAULT
		}
	}
	return int64(r.pid)
}

func (k *Kernel) sysWaitid(t *Thread, which, id int, infoVA uint64, options int, rusage uint64) int64 {
	options = int(uint32(options)) // (__WCLONE is the int's sign bit)
	if options&^(wNohang|wNowait|wExited|wStopped|wContinued|wNothread|wAll|wClone) != 0 || options&(wExited|wStopped|wContinued) == 0 {
		return -EINVAL
	}
	p := t.p
	var match func(id int, c *Process) bool
	nonblock := false
	switch which {
	case 0: // P_ALL
		match = func(int, *Process) bool { return true }
	case 1: // P_PID
		if id <= 0 {
			return -EINVAL
		}
		id = t.pidArg(id)
		match = func(n int, _ *Process) bool { return n == id }
	case 2: // P_PGID
		if id < 0 {
			return -EINVAL
		}
		if id = t.pidArg(id); id == 0 {
			id = p.pgid
		}
		match = func(_ int, c *Process) bool { return c.pgid == id }
	case 3: // P_PIDFD
		e := p.fds.fd[id]
		if e == nil || e.f.kind != filePidfd {
			return -EBADF
		}
		o := e.f.pidfd
		match, nonblock = func(n int, c *Process) bool { return c == o && n == c.pid }, e.f.flags&oNonblock != 0
	default:
		return -EINVAL
	}
	if nonblock {
		options |= wNohang
	}
	r, e := k.waitFor(t, match, options)
	if e == -EINTR {
		return k.restartOrEINTR(t, true)
	}
	if e != 0 {
		return e
	}
	if r.pid == 0 && nonblock {
		return -EAGAIN
	}
	if rusage != 0 && r.pid != 0 {
		if b := rusageOf(r.cpu); k.copyOutLocked(p, rusage, b[:]) != nil {
			return -EFAULT
		}
	}
	if infoVA != 0 {
		b := make([]byte, 128)
		if r.pid != 0 {
			(&sigInfo{code: r.code, pid: r.pid, uid: t.cred.ns.show(r.uid, false), status: r.st}).encode(b, sigCHLD)
		}
		if k.copyOutLocked(p, infoVA, b[:28]) != nil { // the fields the kernel fills; the rest is the caller's
			return -EFAULT
		}
	}
	return 0
}

// clone3: clone with its arguments in a struct (and no flag bits shared
// with the exit signal).
const cloneIntoCgroup = 1 << 33

func (k *Kernel) sysClone3(t *Thread, va, size uint64) int64 {
	if size < 64 {
		return -EINVAL
	}
	if size > pageSize {
		return -E2BIG
	}
	b := make([]byte, max(size, 88))
	if k.copyInLocked(t.p, va, b[:size]) != nil {
		return -EFAULT
	}
	for _, x := range b[88:] {
		if x != 0 {
			return -E2BIG
		}
	}
	f := func(i int) uint64 { return le64(b[i*8:]) }
	flags, pidfd, ctid, ptid, exitSig, stack, stackSize, tls := f(0), f(1), f(2), f(3), f(4), f(5), f(6), f(7)
	if flags&(0xff|cloneDetached) != 0 || exitSig > nsig || flags&cloneThread != 0 && exitSig != 0 ||
		f(8) != 0 || f(9) != 0 || flags>>34 != 0 { // set_tid: not provided
		return -EINVAL
	}
	if (stack == 0) != (stackSize == 0) {
		return -EINVAL
	}
	if stack != 0 {
		stack += stackSize
	}
	if flags&cloneIntoCgroup != 0 {
		if size < 88 || flags&cloneThread != 0 || f(10) > math.MaxInt32 {
			return -EINVAL
		}
		e := t.p.fds.fd[int(f(10))]
		if e == nil || e.f.ino == nil || e.f.ino.cg == nil || !e.f.ino.isDir() {
			return -EBADF
		}
		c := e.f.ino.cg
		if c.dead {
			return -ENODEV
		}
		if e := c.mayAttach(t, k.cgOf(t.p), false); e != 0 {
			return e
		}
		t.into = c
		defer func() { t.into = nil }()
	}
	return k.clone(t, flags&^cloneIntoCgroup, int(exitSig), stack, ptid, tls, ctid, pidfd)
}
