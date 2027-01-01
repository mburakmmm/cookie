package linux

import (
	"cmp"

	"cookie/shim"
)

// ---------------------------------------------------------------------------
// clone: threads (CLONE_VM|CLONE_THREAD|CLONE_SIGHAND...) and processes
// (fork / vfork with an eagerly copied address space).
// ---------------------------------------------------------------------------

const (
	cloneVM, cloneFS, cloneFiles, cloneSighand = 0x100, 0x200, 0x400, 0x800
	clonePidfd, clonePtrace, cloneVfork        = 0x1000, 0x2000, 0x4000
	cloneParent, cloneThread, cloneNewNS       = 0x8000, 0x10000, 0x20000
	cloneSysvsem, cloneSettls                  = 0x40000, 0x80000
	cloneParentSettid, cloneChildCleartid      = 0x100000, 0x200000
	cloneDetached, cloneUntraced               = 0x400000, 0x800000
	cloneChildSettid                           = 0x1000000
	cloneThreadSet                             = cloneVM | cloneFS | cloneFiles | cloneSighand | cloneThread | cloneSysvsem |
		cloneSettls | cloneParentSettid | cloneChildCleartid | cloneChildSettid | cloneDetached
)

// sysClone(flags, newsp, parent_tid, tls, child_tid); the last two are the
// other way round on amd64 (sysno_amd64.go).
func (k *Kernel) sysClone(t *Thread, flags, newsp, ptid, tls, ctid uint64) int64 {
	if flags&clonePidfd != 0 && flags&cloneParentSettid != 0 {
		return -EINVAL // both would use parent_tid
	}
	flags &= 1<<32 - 1
	return k.clone(t, flags&^0xff, int(flags&0xff), newsp, ptid, tls, ctid, ptid)
}

// clone: pidfd is where CLONE_PIDFD stores the descriptor.
func (k *Kernel) clone(t *Thread, flags uint64, exitSig int, newsp, ptid, tls, ctid, pidfd uint64) int64 {
	if flags&cloneThread != 0 {
		if flags&cloneSighand == 0 || flags&cloneVM == 0 {
			return -EINVAL
		}
		if flags&^cloneThreadSet != 0 {
			return -EINVAL
		}
		if t.nss().children != t.p.pidNS {
			return -EINVAL // (no thread of a process in another PID namespace)
		}
		return k.cloneThread(t, flags, newsp, ptid, tls, ctid)
	}
	// A process may share its memory (vfork), directories and descriptors with
	// its maker; its signal handlers it may not (CLONE_SIGHAND alone).
	switch {
	case flags&^(cloneParentSettid|cloneChildSettid|cloneChildCleartid|cloneSettls|clonePidfd|cloneClearSighand|
		cloneVM|cloneVfork|cloneFS|cloneFiles|cloneParent|cloneSysvsem|cloneUntraced|cloneDetached|cloneIO|cloneNewAll) != 0,
		flags&(cloneNewNS|cloneFS) == cloneNewNS|cloneFS, flags&(cloneNewUser|cloneFS) == cloneNewUser|cloneFS,
		flags&(cloneNewIPC|cloneSysvsem) == cloneNewIPC|cloneSysvsem,
		flags&clonePidfd != 0 && flags&cloneDetached != 0,
		flags&cloneParent != 0 && t.p.isInit(),
		exitSig > nsig:
		return -EINVAL
	}
	return k.fork(t, flags, exitSig, newsp, ptid, tls, ctid, pidfd)
}

func (k *Kernel) cloneThread(t *Thread, flags, newsp, ptid, tls, ctid uint64) int64 {
	p := t.p
	r := t.regs
	r.SetResult(0)
	if newsp != 0 {
		r.SP = newsp
	}
	if flags&cloneSettls != 0 {
		r.SetTLS(tls)
	}
	if k.nprocOver(t) {
		return -EAGAIN // RLIMIT_NPROC
	}
	if !k.cgMayFork(p.cg) {
		return -EAGAIN
	}
	c, err := k.newThreadLocked(p, &r)
	if err != nil {
		return -EAGAIN
	}
	c.cred, c.noNewPrivs = t.cred, t.noNewPrivs
	c.sc, c.scStrict, c.ll = t.sc, t.scStrict, t.ll
	c.fs, c.ns = t.fs, t.ns
	c.mask = t.mask
	c.alt = altStack{flags: ssDisable}
	c.nice, c.ioprio, c.affinity = t.nice, t.ioprio, t.affinity
	copy(c.name[:15], t.comm())
	k.schedChanged(c)
	if flags&cloneChildCleartid != 0 {
		c.clearTID = ctid
	}
	var b [4]byte
	put32(b[:], uint32(c.vtid()))
	if flags&cloneParentSettid != 0 && k.copyOutLocked(p, ptid, b[:]) != nil ||
		flags&cloneChildSettid != 0 && k.copyOutLocked(p, ctid, b[:]) != nil {
		shim.FreeTask(c.task)
		delete(p.threads, c.tid)
		k.byTask[c.task&(shim.MaxTasks-1)].Store(nil)
		return -EFAULT
	}
	event := 0
	if flags&cloneUntraced == 0 {
		event = evClone
	}
	k.traceChild(t, c, event)
	k.startThreadLocked(c)
	n := int64(c.vtid()) // (it may end while t is stopped)
	if event != 0 && t.pt.tr != nil {
		k.eventStop(t, event, uint64(t.pt.tr.showPid(c.tid)))
	}
	return n
}

func (k *Kernel) fork(t *Thread, flags uint64, exitSig int, newsp, ptid, tls, ctid, pidfd uint64) int64 {
	p := t.p
	if k.nprocOver(t) {
		return -EAGAIN // RLIMIT_NPROC
	}
	if !k.cgMayFork(cmp.Or(t.into, p.cg)) {
		return -EAGAIN
	}
	if flags&clonePidfd != 0 && p.fds.full() {
		return -EMFILE
	}
	cred, fs := t.cred, t.fsys()
	if flags&cloneNewUser != 0 {
		if e := k.createUserNS(&cred, k.chrooted(t)); e != 0 {
			return e
		}
	}
	if flags&cloneFS == 0 {
		own := *fs
		fs = &own
	}
	ns, e := k.newNamespaces(t, flags, &cred, fs)
	if e != 0 {
		return e
	}
	born := ns.children
	if born != nil && (born.dead || born.begun && born.init == nil) {
		return -ENOMEM
	}
	done := false
	defer func() {
		if !done && flags&cloneNewAdmin != 0 {
			k.nsGC()
		}
	}()
	var mm *addrSpace
	if flags&cloneVM != 0 {
		// vfork / CLONE_VM process: the child runs in the parent's address
		// space (the parent sleeps until the child execs or exits).
		mm = p.mm
		mm.users++
	} else {
		var err error
		if mm, err = newAddrSpace(); err != nil {
			return -EAGAIN
		}
		// The parent's other threads may be in the fast fault path: its page
		// tables and resident count are copied with its mm lock (mmLock).
		p.mm.mu.Lock()
		ok := p.mm.settle() && shim.ForkMM(mm.id, p.mm.id)
		if !ok && swapOn.Load() { // (what was copied so far goes again)
			p.mm.mu.Unlock()
			mm.free()
			k.swapOutLocked(16*swapBatch, nil, false)
			if mm, err = newAddrSpace(); err != nil {
				return -EAGAIN
			}
			p.mm.mu.Lock()
			ok = p.mm.settle() && shim.ForkMM(mm.id, p.mm.id)
		}
		if !ok {
			p.mm.mu.Unlock()
			mm.free()
			return -ENOMEM
		}
		mm.vmas = append([]vma(nil), p.mm.vmas...)
		for i := range mm.vmas {
			mm.vmas[i].locked = false // (is not inherited)
		}
		p.mm.shareSwap(mm)
		mm.pagesMapped.Store(p.mm.pagesMapped.Load())
		p.mm.mu.Unlock()
		mm.syncShm() // the child's page tables share the parent's shared frames
		mm.maxPages = p.mm.maxPages
		mm.brkStart, mm.brkCur = p.mm.brkStart, p.mm.brkCur
		mm.lay, mm.none = p.mm.lay, p.mm.none
		mm.membarrier = p.mm.membarrier // registrations survive fork (not exec), as Linux
	}
	in := p.cg
	if t.into != nil {
		in = t.into
	}
	parent := p
	if flags&cloneParent != 0 {
		parent, exitSig = p.parent, p.exitSig
	}
	c := k.newProcessLocked(t.comm(), cred, p)
	if parent != p {
		delete(p.children, c.pid)
		if c.parent, c.ppid = parent, 1; parent != nil {
			c.ppid = parent.pid
			parent.children[c.pid] = c
		}
	}
	c.fsState, c.pidNS = fs, born
	if *ns != (nsSet{}) {
		c.ns = ns
	}
	c.pidNS.enter(c.pid)
	if born != nil && !born.begun {
		born.init, born.begun = c, true
	}
	c.cg = in
	c.setMM(mm)
	if c.fds = p.fds; flags&cloneFiles != 0 {
		p.fds.others++
	} else {
		c.fds = p.fds.clone()
	}
	sh := *p.sig
	if flags&cloneClearSighand != 0 { // handlers become SIG_DFL, SIG_IGN stays
		for s := range sh.act {
			if sh.act[s].handler != sigIGN {
				sh.act[s] = sigaction{}
			}
		}
	}
	c.sig = &sh
	c.exitSig, c.exe, c.exeMnt, c.exeDent = exitSig, p.exe, p.exeMnt, p.exeDent
	c.auxv = p.auxv
	c.exePath = p.exePath // (/proc shows its parent's until it execs)
	r := t.regs
	r.SetResult(0)
	if newsp != 0 {
		r.SP = newsp
	}
	if flags&cloneSettls != 0 {
		r.SetTLS(tls)
	}
	ct, err := k.newThreadLocked(c, &r)
	if err != nil {
		mm.free()
		k.dropProcessLocked(c)
		return -EAGAIN
	}
	done = true
	ct.mask, ct.alt = t.mask, t.alt
	ct.noNewPrivs = t.noNewPrivs
	ct.sc, ct.scStrict, ct.ll = t.sc, t.scStrict, t.ll
	var b [4]byte
	put32(b[:], uint32(t.showPid(c.pid)))
	if flags&cloneParentSettid != 0 {
		k.copyOutLocked(p, ptid, b[:])
	}
	if flags&cloneChildSettid != 0 {
		put32(b[:], uint32(c.pidNS.local(c.pid)))
		k.copyOutLocked(c, ctid, b[:])
	}
	if flags&cloneChildCleartid != 0 {
		ct.clearTID = ctid
	}
	ct.nice, ct.ioprio, ct.affinity = t.nice, t.ioprio, t.affinity
	k.schedChanged(ct)
	if flags&clonePidfd != 0 { // (there was room above)
		put32(b[:], uint32(k.installPidfd(t, c, 0)))
		k.copyOutLocked(p, pidfd, b[:])
	}
	var vf chan struct{}
	if flags&cloneVfork != 0 {
		vf = make(chan struct{})
		c.vforkers = append(c.vforkers, vf)
	}
	c.maker = t
	event := cloneEvent(flags, exitSig)
	k.traceChild(t, ct, event)
	k.startThreadLocked(ct)
	if t.into != nil {
		k.cgSettle()
	}
	n := int64(t.showPid(c.pid))
	if event != 0 && t.pt.tr != nil {
		k.eventStop(t, event, uint64(t.pt.tr.showPid(c.pid)))
	}
	if vf != nil {
		// The parent sleeps until the child exits (it cannot exec in M03).
		for {
			k.mu.Unlock()
			<-vf
			k.mu.Lock()
			break
		}
		if t.pt.tr != nil {
			k.eventStop(t, evVforkDone, uint64(n))
		}
	}
	return n
}

// ---------------------------------------------------------------------------
// wait4
// ---------------------------------------------------------------------------

const (
	wNohang, wUntraced, wContinued, wNothread, wAll, wClone = 1, 2, 8, 0x20000000, 0x40000000, 0x80000000
)
