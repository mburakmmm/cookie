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

	cwd, root  *inode
	cwdM       *mount // the mounts cwd and root are reached through
	rootM      *mount
	umask      int
	sid        int
	ctty       *tty
	rlim       rlimits
	secure     bool // AT_SECURE: started through a set-user/group-ID image
	execed     bool // has called execve (setpgid by the parent: EACCES)
	execTime   time.Time
	startTime  time.Time
	reader     *Thread // the thread looking a path up last (/proc/thread-self)
	undumpable bool    // credentials changed (or set-id exec): /proc entries owned by root
	persona    uint32  // personality(2) (aslr.go)
	argv       []string
	envp       []string
	exePath    string
	exeMnt     *mount        // that exe was found through
	deadCPU    time.Duration // CPU time of exited threads
	childCPU   time.Duration // of reaped children

	exiting  bool
	zombie   bool
	reaped   bool
	stopped  bool
	stopSig  int // reported once by wait4(WUNTRACED)
	contRep  bool
	status   Status
	done     chan struct{} // closed when the process becomes a zombie
	vforkers []chan struct{}
	syscalls uint64
	itReal   itimer          // setitimer(ITIMER_REAL), itimer.go
	ptimers  map[int]*ptimer // timer_create, ktimer.go
	exe      *inode          // the program file (execve): not writable meanwhile
	exitSig  int             // sent to the parent at exit (clone; 0: none)
}

// Thread is one Linux thread: a shim EL0 task plus its servicing goroutine.
type Thread struct {
	scmOut     []*openFile // SCM_RIGHTS being sent (sendmsg -> unixSend)
	scmIn      []*openFile // SCM_RIGHTS received (unixRecv -> recvmsg)
	execName   string      // execve: base name of the file asked for (the new comm)
	lockWait   any         // F_SETLKW: the lock owner this thread waits for (deadlock detection)
	tid        int
	task       int
	p          *Process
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
	affinity   uint64 // CPUs allowed (0: all), sched.go
	exit       bool   // thread leaves after the current kernel entry
	name       [16]byte
	sigWaiters []chan struct{} // rt_sigtimedwait sleepers (woken on any new signal)
	inSys      int64           // syscall being served (-1: none), for DumpProcs
	exited     bool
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
	p.argv, p.envp, p.exePath = argv, envp, "/"+name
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
	var r shim.UserRegs
	r.PC, r.SP = entry, sp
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
	p.cwd, p.root, p.umask, p.sid = k.fs.root, k.fs.root, 022, p.pid
	p.cwdM, p.rootM = k.rootMnt, k.rootMnt
	if k.initRoot != nil { // root=: init starts in the mounted root (boot.go)
		p.cwd, p.root = k.initRoot.root, k.initRoot.root
		p.cwdM, p.rootM = k.initRoot, k.initRoot
	}
	p.rlim = defaultRlimits()
	if parent != nil {
		p.cwd, p.root, p.umask, p.sid, p.ctty = parent.cwd, parent.root, parent.umask, parent.sid, parent.ctty
		p.cwdM, p.rootM = parent.cwdM, parent.rootM
		p.rlim = parent.rlim
		p.undumpable = parent.undumpable // mm flags are inherited by fork
		p.persona = parent.persona
	}
	k.procs[p.pid] = p
	return p
}

func (k *Kernel) dropProcessLocked(p *Process) {
	delete(k.procs, p.pid)
	if p.parent != nil {
		delete(p.parent.children, p.pid)
	}
}

func (k *Kernel) newThreadLocked(p *Process, r *shim.UserRegs) (*Thread, error) {
	task := shim.NewTask(p.mm.id, r)
	if task < 0 {
		return nil, errNoTask
	}
	t := &Thread{task: task, p: p, ev: make(chan struct{}, 1), intr: make(chan struct{}, 1), inSys: -1}
	if len(p.threads) == 0 {
		t.tid = p.pid
	} else {
		t.tid = k.nextPID
		k.nextPID++
	}
	p.threads[t.tid] = t
	k.byTask[task&(shim.MaxTasks-1)].Store(t)
	return t, nil
}

func (k *Kernel) startThreadLocked(t *Thread) {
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

// serve is the kernel side of one thread: it waits for upcalls of the task,
// services them and resumes the task.
func (k *Kernel) serve(t *Thread) {
	for range t.ev {
		if s := t.sentAt.Swap(0); s != 0 {
			k.perf.handNs.Add(time.Now().UnixNano() - s)
			k.perf.hands.Add(1)
		}
		if !shim.GetRegs(t.task, &t.regs) {
			fmt.Fprintf(k.log, "[linux] tid %d: task %d not waiting\n", t.tid, t.task)
			continue
		}
		if t.regs.Kind == shim.UpFault && k.fastFault(t) {
			k.faults.Add(1)
			shim.Resume(t.task) // registers unchanged: the instruction retries
			if len(t.intr) > 0 {
				shim.Kick(t.task) // notified meanwhile: trap into the k.mu path (fastfault.go)
			}
			continue
		}
		t0 := time.Now()
		k.mu.Lock()
		t1 := time.Now()
		k.perf.lockWait += t1.Sub(t0)
		if t1.Sub(t0) > 20*time.Microsecond {
			k.perf.lockWaits++
		}
		switch t.regs.Kind {
		case shim.UpSyscall:
			k.syscalls.Add(1)
			t.p.syscalls++
			nr, _ := t.regs.Syscall()
			k.syscall(t)
			if k.perf.nr == nil {
				k.perf.nr = map[uint64]*perfCount{}
			}
			c := k.perf.nr[nr]
			if c == nil {
				c = &perfCount{}
				k.perf.nr[nr] = c
			}
			c.add(time.Since(t1))
		case shim.UpFault:
			k.faults.Add(1)
			k.fault(t)
			k.perf.fault.add(time.Since(t1))
		case shim.UpAsync:
			k.forceSignalLocked(t, sigBUS, busObjerr, 0, "SError from EL0")
		case shim.UpInterrupt:
		}
		// Return to EL0: exit, stop, then signal delivery.
		for !t.exit && !t.p.exiting && t.p.stopped {
			k.waitq.Wait()
		}
		if !t.exit && !t.p.exiting {
			k.deliverSignalsLocked(t)
		}
		if t.exit || t.p.exiting {
			k.threadExitLocked(t)
			k.mu.Unlock()
			return
		}
		k.perf.service += time.Since(t1)
		k.mu.Unlock()
		shim.SetRegs(t.task, &t.regs)
		shim.Resume(t.task)
	}
}

// notifyLocked makes t look at its signals soon: a running task traps
// (UpInterrupt), a goroutine blocked in a syscall wakes.
func (k *Kernel) notifyLocked(t *Thread) {
	select {
	case t.intr <- struct{}{}:
	default:
	}
	shim.Kick(t.task)
}

// threadExitLocked retires t; the last thread takes the process down.
func (k *Kernel) threadExitLocked(t *Thread) {
	p := t.p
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
	t.exited = true
	k.changedLocked() // execve's de_thread waits for this
	if len(p.threads) == 0 {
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
	init := k.procs[1]
	if init == p || init != nil && (init.zombie || init.exiting) {
		init = nil
	}
	for _, c := range p.children { // reparent to init (the PID 1 process, else the kernel)
		c.ppid, c.exitSig = 1, sigCHLD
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
	k.anyChangedLocked() // pidfds become readable
	close(p.done)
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
	return s.EUID == 0 || s.EUID == t.UID || s.EUID == t.SUID || s.UID == t.UID || s.UID == t.SUID
}

func (k *Kernel) sysSetuid(t *Thread, uid uint32) int64 {
	c := &t.p.cred
	switch {
	case c.EUID == 0:
		c.UID, c.EUID, c.SUID = uid, uid, uid
	case uid == c.UID || uid == c.SUID:
		c.EUID = uid
	default:
		return -EPERM
	}
	c.fsSyncUID()
	return 0
}

func (k *Kernel) sysSetgid(t *Thread, gid uint32) int64 {
	c := &t.p.cred
	switch {
	case c.EUID == 0:
		c.GID, c.EGID, c.SGID = gid, gid, gid
	case gid == c.GID || gid == c.SGID:
		c.EGID = gid
	default:
		return -EPERM
	}
	c.fsSyncGID()
	return 0
}
