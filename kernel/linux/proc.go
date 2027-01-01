package linux

import (
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"cookie/shim"
)

// Process is a Linux thread group with its own address space.
type Process struct {
	pid, ppid, pgid int
	name            string
	cred            Cred
	mm              *addrSpace
	mmFast          atomic.Pointer[addrSpace] // p.mm, for the fast fault path (fastfault.go)
	threads         map[int]*Thread
	fds             *fdTable
	sig             *sigHand
	pending         uint64 // process-directed signals, bit sig-1
	info            [nsig + 1]sigInfo
	rtq             [nsig + 1][]sigInfo // queued real-time instances
	parent          *Process            // nil: the kernel (init) is the parent
	children        map[int]*Process

	*fsState
	ns                *nsSet
	pidNS             *pidNS
	cg                *cgroup // nil: the root
	sid               int
	ctty              *tty
	rlim              rlimits
	secure            bool // AT_SECURE: started through a set-user/group-ID image
	execed            bool // has called execve (setpgid by the parent: EACCES)
	execTime          time.Time
	startTime         time.Time
	reader            *Thread // the thread looking a path up last (/proc/thread-self)
	deathSig          int     // PR_SET_PDEATHSIG
	subreaper         bool    // PR_SET_CHILD_SUBREAPER
	oomAdj, oomAdjMin int     // oom_score_adj, and the least that is had without a privilege
	undumpable        bool    // credentials changed (or set-id exec): /proc entries owned by root
	persona           uint32  // personality(2) (aslr.go)
	auxv              []byte  // as it lies on the first stack
	exePath           string
	exeMnt            *mount        // that exe was found through
	exeDent           *dent         // and as what
	deadCPU           time.Duration // CPU time of exited threads
	childCPU          time.Duration // of reaped children

	exiting  bool
	zombie   bool
	reaped   bool
	stopped  bool
	stopSig  int // reported once by wait4(WUNTRACED)
	lastStop int // the signal it stopped with
	stopGen  uint64
	tracer   *Thread // who traced its first thread, until told of the end (ptrace.go)
	maker    *Thread // the thread that forked it
	contRep  bool
	status   Status
	done     chan struct{} // closed when the process becomes a zombie
	vforkers []chan struct{}
	syscalls uint64
	itReal   itimer          // setitimer(ITIMER_REAL), itimer.go
	ptimers  map[int]*ptimer // timer_create, ktimer.go
	exe      *inode          // the program file (execve): not writable meanwhile
	uniq     uint64          // the inode of its pidfds
	exitSig  int             // sent to the parent at exit (clone; 0: none)
}

// Thread is one Linux thread: a shim EL0 task plus its servicing goroutine.
type Thread struct {
	scmOut     []*openFile // SCM_RIGHTS being sent (sendmsg -> unixSend)
	scmIn      []*openFile // SCM_RIGHTS received (unixRecv -> recvmsg)
	scmCred    ucred       // SCM_CREDENTIALS being sent
	scmFrom    scm         // what else came with what was received
	execName   string      // execve: base name of the file asked for (the new comm)
	execFD     bool        // it was asked for by descriptor alone
	lockWait   any         // F_SETLKW: the lock owner this thread waits for (deadlock detection)
	tid        int
	task       int
	p          *Process
	cred       Cred          // of this thread; the leader's is the process's as others see it
	ev         chan struct{} // upcall arrived
	sentAt     atomic.Int64  // dispatcher signalled ev (M07.5 latency)
	intr       chan struct{} // a signal may need attention (wakes blocking syscalls)
	regs       shim.UserRegs
	mask       uint64
	pending    uint64
	info       [nsig + 1]sigInfo
	rtq        [nsig + 1][]sigInfo
	alt        altStack
	clearTID   uint64
	robust     uint64 // set_robust_list head
	nice       int
	ioprio     int    // ioprio_set: class<<13 | level
	affinity   uint64 // CPUs allowed (0: all), sched.go
	fz         fuseState
	fs         *fsState // its own (unshare), else the process's
	ns         *nsSet
	noNewPrivs bool      // PR_SET_NO_NEW_PRIVS
	sc         *scFilter // seccomp.go
	scStrict   bool
	ll         *llDomain // landlock.go
	exit       bool      // thread leaves after the current kernel entry
	endWS      int32     // and ends with this, if its process goes on
	pt         ptrace
	redo       redo
	name       [16]byte
	sigWaiters []chan struct{} // rt_sigtimedwait sleepers (woken on any new signal)
	asleep     bool            // it waits in a system call
	iced       bool            // its control group is frozen, and it with it
	into       *cgroup         // clone3: CLONE_INTO_CGROUP
	inSys      int64           // syscall being served (-1: none), for DumpProcs
	exited     bool
	ended      bool    // set by the dispatcher before the last ev: serve returns
	savedMask  *uint64 // mask to restore after a temporary one (none in M03 syscalls)
}

var errNoTask = errors.New("no free task slot")

// Spawn starts a new process from a static ELF image, as a child of init.
func (k *Kernel) Spawn(name string, image []byte, argv, envp []string, cred Cred) (*Process, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	cred.fsSyncUID() // a new credential set: the fs ids are the effective ids
	cred.fsSyncGID()
	p := k.newProcessLocked(name, cred, nil)
	p.exePath = "/" + name
	mm, err := newAddrSpace()
	if err != nil {
		k.dropProcessLocked(p)
		return nil, err
	}
	p.setMM(mm)
	mm.maxPages = k.MaxProcessPages
	entry, sp, err := k.loadELF(p, elfSrc{data: image}, argv, envp)
	if err != nil {
		mm.free()
		k.dropProcessLocked(p)
		return nil, err
	}
	r := shim.NewUserRegs(entry, sp)
	t, err := k.newThreadLocked(p, &r)
	if err != nil {
		mm.free()
		k.dropProcessLocked(p)
		return nil, err
	}
	t.tid = p.pid // the leader's TID is the PID
	k.startThreadLocked(t)
	return p, nil
}

func (k *Kernel) newProcessLocked(name string, cred Cred, parent *Process) *Process {
	p := &Process{
		pid: k.nextPID, name: name, cred: cred, threads: map[int]*Thread{},
		children: map[int]*Process{}, done: make(chan struct{}), parent: parent, exitSig: sigCHLD,
	}
	k.nextPID++
	p.startTime = time.Now()
	p.pgid = p.pid
	p.ppid = 1
	if parent != nil {
		p.ppid = parent.pid
		p.pgid = parent.pgid
		parent.children[p.pid] = p
	}
	p.fds = newConsoleFDs(k)
	p.sig = &sigHand{}
	p.sid = p.pid
	p.fsState = &fsState{k.fs.root, k.fs.root, k.rootMnt, k.rootMnt, 022}
	if k.initRoot != nil { // root=: init starts in the mounted root (boot.go)
		p.cwd, p.root = k.initRoot.root, k.initRoot.root
		p.cwdM, p.rootM = k.initRoot, k.initRoot
	}
	p.rlim = defaultRlimits()
	if parent != nil {
		p.sid, p.ctty = parent.sid, parent.ctty
		p.rlim = parent.rlim
		p.oomAdj, p.oomAdjMin = parent.oomAdj, parent.oomAdjMin
		p.undumpable = parent.undumpable // mm flags are inherited by fork
		p.persona = parent.persona
	}
	k.procs[p.pid] = p
	return p
}

func (k *Kernel) dropProcessLocked(p *Process) {
	delete(k.procs, p.pid)
	k.forgetPid(p.pidNS, p.pid)
	if p.pidNS != nil && p.pidNS.init == p {
		p.pidNS.dead = true
	}
	if p.parent != nil {
		delete(p.parent.children, p.pid)
	}
}

func (k *Kernel) newThreadLocked(p *Process, r *shim.UserRegs) (*Thread, error) {
	task := shim.NewTask(p.mm.id, r)
	if task < 0 {
		return nil, errNoTask
	}
	t := &Thread{task: task, p: p, cred: p.cred, ev: make(chan struct{}, 1), intr: make(chan struct{}, 1), inSys: -1}
	if len(p.threads) == 0 {
		t.tid = p.pid
	} else {
		t.tid = k.nextPID
		k.nextPID++
		p.pidNS.enter(t.tid)
	}
	p.threads[t.tid] = t
	k.byTask[task&(shim.MaxTasks-1)].Store(t)
	if p.cg != nil {
		shim.SetTaskGroup(task, p.cg.id)
		p.cg.sawTasks()
	}
	return t, nil
}

func (k *Kernel) startThreadLocked(t *Thread) {
	if t.pt.tr != nil { // it stops before its first instruction
		go func() {
			k.mu.Lock()
			shim.GetRegs(t.task, &t.regs)
			if k.returnLocked(t, time.Now()) {
				k.serve(t)
			}
		}()
		return
	}
	go k.serve(t)
	shim.Resume(t.task)
}

// Wait blocks until p has exited (kernel-side parent) and reaps it.
func (k *Kernel) Wait(p *Process) Status {
	<-p.done
	k.mu.Lock()
	defer k.mu.Unlock()
	if !p.reaped {
		p.reaped = true
		delete(k.procs, p.pid)
	}
	st := p.status
	st.Syscalls = p.syscalls
	return st
}

// PID returns the process id.
func (p *Process) PID() int { return p.pid }

// serve is the kernel side of one thread: it waits for upcalls of the task
// that the dispatcher did not finish itself (serveNow), services them and
// resumes the task.
func (k *Kernel) serve(t *Thread) {
	for range t.ev {
		if t.ended {
			return
		}
		if s := t.sentAt.Swap(0); s != 0 {
			k.perf.handNs.Add(time.Now().UnixNano() - s)
			k.perf.hands.Add(1)
		}
		if !shim.GetRegs(t.task, &t.regs) {
			fmt.Fprintf(k.log, "[linux] tid %d: task %d not waiting\n", t.tid, t.task)
			continue
		}
		if t.regs.Kind == shim.UpFault && !k.asleep.Load() && k.fastFault(t) {
			k.fastResume(t)
			continue
		}
		t0 := time.Now()
		k.mu.Lock()
		t1 := time.Now()
		k.perf.lockWait += t1.Sub(t0)
		if t1.Sub(t0) > 20*time.Microsecond {
			k.perf.lockWaits++
		}
		if !k.serviceLocked(t, t1) {
			return
		}
	}
}

// serviceLocked services the upcall in t.regs and resumes the task. It is
// called with k.mu held and releases it. False: the thread has ended.
func (k *Kernel) serviceLocked(t *Thread, t1 time.Time) bool {
	k.charge = t.p.cgID()
	switch t.regs.Kind {
	case shim.UpSyscall:
		k.syscalls.Add(1)
		t.p.syscalls++
		nr, _ := t.regs.Syscall()
		k.syscall(t)
		if t.fz.redo {
			t.fz.redo = false
			k.mu.Unlock()
			return false
		}
		if k.perf.nr == nil {
			k.perf.nr = map[uint64]*perfCount{}
		}
		c := k.perf.nr[nr]
		if c == nil {
			c = &perfCount{}
			k.perf.nr[nr] = c
		}
		c.add(time.Since(t1))
		if t.pt.tr != nil || t.redo.on {
			k.callLeave(t)
		}
	case shim.UpFault:
		k.faults.Add(1)
		k.fault(t)
		k.perf.fault.add(time.Since(t1))
	case shim.UpAsync:
		k.forceSignalLocked(t, sigBUS, busObjerr, 0, "SError from EL0")
	case shim.UpInterrupt:
	}
	return k.returnLocked(t, t1)
}

// returnLocked is the way back to EL0: exit, stop, then signal delivery. It
// is called with k.mu held and releases it. False: the thread has ended.
func (k *Kernel) returnLocked(t *Thread, t1 time.Time) bool {
	k.pauseLocked(t)
	if t.p.cg != nil && !t.exit && !t.p.exiting {
		k.highWait(t)
		k.iceLocked(t)
	}
	if !t.exit && !t.p.exiting {
		k.deliverSignalsLocked(t)
	}
	if t.exit || t.p.exiting {
		k.threadExitLocked(t)
		k.mu.Unlock()
		return false
	}
	k.perf.service += time.Since(t1)
	t.redo.again = t.redo.on && !t.redo.always
	t.redo.on = false
	if t.pt.step || t.pt.armed {
		shim.SetStep(t.task, t.pt.step)
		t.pt.armed = t.pt.step
	}
	k.mu.Unlock()
	shim.SetRegs(t.task, &t.regs)
	shim.Resume(t.task)
	return true
}

// fastResume resumes t after fastFault.
func (k *Kernel) fastResume(t *Thread) {
	k.faults.Add(1)
	shim.Resume(t.task) // registers unchanged: the instruction retries
	if len(t.intr) > 0 {
		shim.Kick(t.task) // notified meanwhile: trap into the k.mu path (fastfault.go)
	}
}

// serveNow services t's upcall in the dispatcher if that cannot make the
// dispatcher wait: a fault on anonymous memory, or a system call that only
// looks at or changes memory of the kernel, with the locks free and nothing
// else to do for the thread. Waking t's goroutine costs several times what
// such a call does (M13). False: nothing has changed, the goroutine is to
// do it. The goroutine meanwhile waits for t.ev, so t.regs has one user.
func (k *Kernel) serveNow(t *Thread) bool {
	if len(t.ev) > 0 || k.asleep.Load() || !shim.GetRegs(t.task, &t.regs) {
		return false
	}
	switch t.regs.Kind {
	case shim.UpFault:
		if !k.fastFault(t) {
			return false
		}
		k.fastResume(t)
	case shim.UpSyscall:
		nr, a := t.regs.Syscall()
		if !k.mu.TryLock() {
			return false
		}
		if !k.promptLocked(t, nr, a) {
			k.mu.Unlock()
			return false
		}
		t.fz.prompt = true
		ok := k.serviceLocked(t, time.Now())
		t.fz.prompt = false
		if !ok && t.exited { // seccomp killed it: its task may be another thread's by now
			t.ended = true
			t.ev <- struct{}{} // (empty: checked above, and only the dispatcher sends)
			return true
		}
		if !ok {
			return false // it has to wait for a program (fuse.go); nothing has changed
		}
	default:
		return false
	}
	k.served.Add(1)
	return true
}

// promptLocked reports whether system call nr of t ends without waiting,
// device I/O or a signal to deliver.
func (k *Kernel) promptLocked(t *Thread, nr uint64, a [6]uint64) bool {
	p := t.p
	if p.cg != nil && p.cg.isFrozen() {
		return false
	}
	if t.pt.tr != nil || t.pt.armed || t.exit || p.exiting || p.stopped || len(t.intr) > 0 || t.savedMask != nil || (t.pending|p.pending)&^t.mask != 0 {
		return false
	}
	file := func() *openFile {
		if e := p.fds.fd[int(int32(a[0]))]; e != nil {
			return e.f
		}
		return nil
	}
	switch nr {
	case nrGetpid, nrGetppid, nrGettid, nrGetuid, nrGeteuid, nrGetgid, nrGetegid, nrUname, nrUmask,
		nrLseek, nrFstat, nrNewfstatat, nrStatx, nrFaccessat, nrFaccessat2, nrReadlinkat, nrGetcwd,
		nrRtSigaction, nrSigaltstack, nrBrk, nrMprotect, nrSetTIDAddr, nrSetRobustList, nrPrlimit64, nrDup, nrPipe2:
		return true
	case nrRtSigprocmask: // may unblock a pending signal
		return t.pending|p.pending == 0
	case nrFcntl:
		c := int(a[1])
		return c >= 0 && c <= 6 || c == fDupfdCloexec // F_SETLKW (7) waits
	case nrFutex:
		return a[1]&127 == futexWakeOp
	case nrMmap:
		return a[3]&mapFixed == 0 // (what a fixed one replaces may have to be written back)
	case nrClose:
		f := file()
		return f == nil || f.refs > 1 || f.kind == fileInode && f.blk == nil && f.ino.nlink > 0 && !f.ino.unlinked
	case nrRead, nrPread64:
		f := file()
		if f == nil {
			return true
		}
		switch f.kind {
		case filePipe:
			return nr == nrRead && len(f.pipe.buf) > 0 && !f.pipe.taken
		case fileInode: // from the page cache
			off := f.off
			if nr == nrPread64 {
				off = int64(a[3])
			}
			x := f.ino.x
			return x != nil && f.blk == nil && off >= 0 && a[2] <= pageSize && x.pages[off/pageSize] != nil &&
				(off%pageSize+int64(a[2]) <= pageSize || off/pageSize == inodeSize(f.ino)/pageSize)
		}
	}
	return false
}

// notifyLocked makes t look at its signals soon: a running task traps
// (UpInterrupt), a goroutine blocked in a syscall wakes.
func (k *Kernel) notifyLocked(t *Thread) {
	select {
	case t.intr <- struct{}{}:
	default:
	}
	shim.Kick(t.task)
	if t.pt.stop { // it waits for its tracer (traceStop)
		k.waitq.Broadcast()
	}
}

// threadExitLocked retires t; the last thread takes the process down.
func (k *Kernel) threadExitLocked(t *Thread) {
	p := t.p
	if t.pt.tr != nil && (!p.exiting || p.status.Exited || p.status.Signal != sigKILL) {
		k.eventStop(t, evExit, uint64(uint32(t.endStatus())))
	}
	k.futexExitLocked(t)
	if t.clearTID != 0 && (!p.exiting || p.mm.users > 1) {
		var zero [4]byte
		if k.copyOutLocked(p, t.clearTID, zero[:]) == nil {
			k.futexWakeLocked(p, t.clearTID, 1)
		}
	}
	p.deadCPU += time.Duration(shim.TaskCPUNs(t.task))
	shim.FreeTask(t.task)
	k.byTask[t.task&(shim.MaxTasks-1)].Store(nil)
	delete(p.threads, t.tid)
	k.seccompGone(t)
	t.exited = true
	k.traceEnds(t)
	if t.tid != p.pid {
		k.forgetPid(p.pidNS, t.tid)
	}
	k.changedLocked() // execve's de_thread waits for this
	if len(p.threads) == 0 {
		if p.pidNS != nil && p.pidNS.init == p {
			p.exiting = true
			k.zapPidNS(p)
		}
		k.processDeadLocked(p)
	}
}

// exitGroupLocked starts the termination of every thread of p.
func (k *Kernel) exitGroupLocked(p *Process, st Status) {
	if p.exiting {
		return
	}
	p.exiting = true
	p.status = st
	for _, o := range p.threads {
		k.notifyLocked(o)
	}
	k.changedLocked() // stopped threads and waits see exiting
}

func (k *Kernel) processDeadLocked(p *Process) {
	if !p.exiting {
		p.exiting = true
		p.status = Status{Exited: true}
	}
	p.mm.free()
	p.fds.closeAll()
	k.reapMapOrphansLocked()
	if p.ctty != nil && p.sid == p.pid { // the session leader is gone: hang up
		p.ctty.signalPgrp(sigHUP)
		p.ctty.signalPgrp(sigCONT)
		k.detachTTYLocked(p.ctty)
	}
	init := k.reaperOf(p)
	for _, c := range p.children { // reparent to the reaper (init, else the kernel)
		c.ppid, c.exitSig = 1, sigCHLD
		if init != nil {
			c.ppid = init.pid
		}
		if c.deathSig != 0 {
			k.sendProcessSignalLocked(c, c.deathSig, sigInfo{code: siUser, pid: p.pid, uid: p.cred.UID})
		}
		if init != nil {
			c.parent = init
			init.children[c.pid] = c
			if c.zombie {
				k.sendProcessSignalLocked(init, sigCHLD, sigInfo{code: cldExited, pid: c.pid, status: c.status.Code})
			}
			continue
		}
		c.parent = nil
		if c.zombie {
			c.reaped = true
			delete(k.procs, c.pid)
			k.forgetPid(c.pidNS, c.pid)
		}
	}
	p.children = map[int]*Process{}
	for _, v := range p.vforkers {
		close(v)
	}
	p.vforkers = nil
	k.stopTimersLocked(p)
	k.stopPtimersLocked(p)
	p.zombie = true
	k.nsGC()
	k.cgDied(p)
	k.anyChangedLocked() // pidfds become readable
	close(p.done)
	if tr := p.tracer; tr != nil && tr.p != p.parent { // its tracer first
		st := p.status.waitStatus()
		k.ghosts = append(k.ghosts, &ghost{tr: tr, tid: tr.showPid(p.pid), p: p, ws: st, leader: true})
		code, n := cldExited, p.status.Code
		if !p.status.Exited {
			code, n = cldKilled, p.status.Signal
		}
		k.sendProcessSignalLocked(tr.p, sigCHLD, sigInfo{code: code, pid: p.pid, uid: p.cred.UID, status: n})
		k.changedLocked()
		return
	}
	k.tellParentLocked(p)
}

// leaderTracedBy: a thread of q traces the first thread of p.
func (p *Process) leaderTracedBy(q *Process) bool {
	l := p.threads[p.pid]
	return l != nil && l.pt.tr != nil && l.pt.tr.p == q
}

// tellParentLocked: p has ended.
func (k *Kernel) tellParentLocked(p *Process) {
	if p.parent != nil {
		ci := sigInfo{code: cldExited, pid: p.pid, uid: p.cred.UID, status: p.status.Code}
		if !p.status.Exited {
			ci.code, ci.status = cldKilled, p.status.Signal
		}
		if p.exitSig != 0 {
			k.sendProcessSignalLocked(p.parent, p.exitSig, ci)
		}
	}
	k.changedLocked()
}

// ---------------------------------------------------------------------------
// Credentials and identity
// ---------------------------------------------------------------------------

// mayKill: Linux check_kill_permission without capabilities beyond root.
func mayKill(s, t Cred) bool {
	return s.capIn(t.ns, capKill) || s.EUID == t.UID || s.EUID == t.SUID || s.UID == t.UID || s.UID == t.SUID
}
