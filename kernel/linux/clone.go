package linux

import (
	"time"

	"cookie/shim"
)

// ---------------------------------------------------------------------------
// futex (FUTEX_WAIT / FUTEX_WAKE; no PI, requeue or bitset variants). The
// key is the address space and address, except for a shared (not
// FUTEX_PRIVATE_FLAG) futex in a MAP_SHARED mapping, which is keyed by the
// shared object and offset so that processes mapping it at different
// addresses meet (get_futex_key: inode/page offset).
// ---------------------------------------------------------------------------

type futexKey struct {
	mm   int
	obj  any // shared futex: the *shmObj or page-cache *inode (mm is then 0)
	addr uint64
}

// futexKeyOf: the key for uaddr in p (shared: not FUTEX_PRIVATE_FLAG).
func futexKeyOf(p *Process, uaddr uint64, shared bool) futexKey {
	if shared {
		if i := p.mm.find(uintptr(uaddr)); i >= 0 {
			v := p.mm.vmas[i]
			off := v.off + uint64(uintptr(uaddr)-v.start)
			if v.shm != nil {
				return futexKey{obj: v.shm, addr: off}
			}
			if v.shared && v.file != nil {
				return futexKey{obj: v.file, addr: off}
			}
		}
	}
	return futexKey{mm: p.mm.id, addr: uaddr}
}

type futexWaiter struct {
	wake chan struct{}
}

const (
	futexWaitOp, futexWakeOp = 0, 1
	futexPrivate             = 128
	futexClockRealtime       = 256
)

func (k *Kernel) sysFutex(t *Thread, uaddr uint64, op int, val uint32, ts, uaddr2 uint64, val3 uint32) int64 {
	cmd := op &^ (futexPrivate | futexClockRealtime)
	if uaddr&3 != 0 {
		return -EINVAL
	}
	key := futexKeyOf(t.p, uaddr, op&futexPrivate == 0)
	switch cmd {
	case futexWaitOp:
		if op&futexClockRealtime != 0 {
			return -ENOSYS
		}
		timeout := time.Duration(-1)
		if ts != 0 {
			d, e := readTimespec(k, t.p, ts)
			if e != 0 {
				return e
			}
			timeout = d
		}
		var b [4]byte
		if k.copyInLocked(t.p, uaddr, b[:]) != nil {
			return -EFAULT
		}
		if le32(b[:]) != val {
			return -EAGAIN
		}
		w := &futexWaiter{wake: make(chan struct{})}
		k.futex[key] = append(k.futex[key], w)
		orig := t.regs.X[0]
		woken, timedOut := k.blockLocked(t, w.wake, timeout)
		if woken {
			return 0
		}
		k.futexRemoveLocked(key, w)
		if timedOut {
			return -ETIMEDOUT
		}
		// ERESTARTSYS without a timeout, ERESTART_RESTARTBLOCK with one.
		return k.restartOrEINTR(t, ts == 0, orig)
	case futexWakeOp:
		return int64(k.futexWakeKeyLocked(key, int(int32(val))))
	}
	return -ENOSYS
}

// futexWakeLocked: a shared wake (clear_child_tid, as mm_release).
func (k *Kernel) futexWakeLocked(p *Process, uaddr uint64, n int) int {
	return k.futexWakeKeyLocked(futexKeyOf(p, uaddr, true), n)
}

func (k *Kernel) futexWakeKeyLocked(key futexKey, n int) int {
	ws := k.futex[key]
	woken := 0
	for len(ws) > 0 && woken < n {
		close(ws[0].wake)
		ws = ws[1:]
		woken++
	}
	if len(ws) == 0 {
		delete(k.futex, key)
	} else {
		k.futex[key] = ws
	}
	return woken
}

func (k *Kernel) futexRemoveLocked(key futexKey, w *futexWaiter) {
	ws := k.futex[key]
	for i, x := range ws {
		if x == w {
			k.futex[key] = append(ws[:i:i], ws[i+1:]...)
			break
		}
	}
	if len(k.futex[key]) == 0 {
		delete(k.futex, key)
	}
}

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

// sysClone(flags, newsp, parent_tid, tls, child_tid): arm64 argument order.
func (k *Kernel) sysClone(t *Thread, flags, newsp, ptid, tls, ctid uint64) int64 {
	if flags&cloneThread != 0 {
		if flags&cloneSighand == 0 || flags&cloneVM == 0 {
			return -EINVAL
		}
		if flags&^cloneThreadSet != 0 {
			return -EINVAL
		}
		return k.cloneThread(t, flags, newsp, ptid, tls, ctid)
	}
	exitSig := int(flags & 0xff)
	rest := flags &^ 0xff
	// fork: no sharing flags; vfork: CLONE_VM|CLONE_VFORK (shared address
	// space, parent suspended). Namespaces,
	// pidfd, ptrace and partial sharing (CLONE_FILES alone...) are refused.
	switch rest &^ (cloneParentSettid | cloneChildSettid | cloneChildCleartid | cloneSettls) {
	case 0, cloneVM | cloneVfork, cloneVM:
	default:
		return -EINVAL
	}
	if exitSig > nsig {
		return -EINVAL
	}
	return k.fork(t, flags, exitSig, newsp, ptid, tls, ctid)
}

func (k *Kernel) cloneThread(t *Thread, flags, newsp, ptid, tls, ctid uint64) int64 {
	p := t.p
	r := t.regs
	r.X[0] = 0
	if newsp != 0 {
		r.SP = newsp
	}
	if flags&cloneSettls != 0 {
		r.TPIDR = tls
	}
	if k.nprocOver(p) {
		return -EAGAIN // RLIMIT_NPROC
	}
	c, err := k.newThreadLocked(p, &r)
	if err != nil {
		return -EAGAIN
	}
	c.mask = t.mask
	c.alt = altStack{flags: ssDisable}
	if flags&cloneChildCleartid != 0 {
		c.clearTID = ctid
	}
	var b [4]byte
	put32(b[:], uint32(c.tid))
	if flags&cloneParentSettid != 0 && k.copyOutLocked(p, ptid, b[:]) != nil ||
		flags&cloneChildSettid != 0 && k.copyOutLocked(p, ctid, b[:]) != nil {
		shim.FreeTask(c.task)
		delete(p.threads, c.tid)
		k.byTask[c.task&(shim.MaxTasks-1)].Store(nil)
		return -EFAULT
	}
	k.startThreadLocked(c)
	return int64(c.tid)
}

func (k *Kernel) fork(t *Thread, flags uint64, exitSig int, newsp, ptid, tls, ctid uint64) int64 {
	p := t.p
	if k.nprocOver(p) {
		return -EAGAIN // RLIMIT_NPROC
	}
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
		if !shim.ForkMM(mm.id, p.mm.id) {
			p.mm.mu.Unlock()
			mm.free()
			return -ENOMEM
		}
		mm.vmas = append([]vma(nil), p.mm.vmas...)
		mm.pagesMapped.Store(p.mm.pagesMapped.Load())
		p.mm.mu.Unlock()
		mm.syncShm() // the child's page tables share the parent's shared frames
		mm.maxPages = p.mm.maxPages
		mm.brkStart, mm.brkCur = p.mm.brkStart, p.mm.brkCur
		mm.lay = p.mm.lay
		mm.membarrier = p.mm.membarrier // registrations survive fork (not exec), as Linux
	}
	c := k.newProcessLocked(p.name, p.cred, p)
	c.setMM(mm)
	c.fds = p.fds.clone()
	sh := *p.sig
	c.sig = &sh
	r := t.regs
	r.X[0] = 0
	if newsp != 0 {
		r.SP = newsp
	}
	if flags&cloneSettls != 0 {
		r.TPIDR = tls
	}
	ct, err := k.newThreadLocked(c, &r)
	if err != nil {
		mm.free()
		k.dropProcessLocked(c)
		return -EAGAIN
	}
	ct.mask, ct.alt = t.mask, t.alt
	var b [4]byte
	put32(b[:], uint32(c.pid))
	if flags&cloneParentSettid != 0 {
		k.copyOutLocked(p, ptid, b[:])
	}
	if flags&cloneChildSettid != 0 {
		k.copyOutLocked(c, ctid, b[:])
	}
	if flags&cloneChildCleartid != 0 {
		ct.clearTID = ctid
	}
	_ = exitSig // SIGCHLD is sent on exit (the only exit signal supported)
	var vf chan struct{}
	if flags&cloneVfork != 0 {
		vf = make(chan struct{})
		c.vforkers = append(c.vforkers, vf)
	}
	k.startThreadLocked(ct)
	if vf != nil {
		// The parent sleeps until the child exits (it cannot exec in M03).
		for {
			k.mu.Unlock()
			<-vf
			k.mu.Lock()
			break
		}
	}
	return int64(c.pid)
}

// ---------------------------------------------------------------------------
// wait4
// ---------------------------------------------------------------------------

const (
	wNohang, wUntraced, wContinued, wNothread, wAll, wClone = 1, 2, 8, 0x20000000, 0x40000000, 0x80000000
)

func (k *Kernel) sysWait4(t *Thread, pid int, status uint64, options int, rusage uint64) int64 {
	if options&^(wNohang|wUntraced|wContinued|wNothread|wAll|wClone) != 0 {
		return -EINVAL
	}
	p := t.p
	for {
		match := 0
		for _, c := range p.children {
			if pid > 0 && c.pid != pid || pid == 0 && c.pgid != p.pgid || pid < -1 && c.pgid != -pid {
				continue
			}
			match++
			var ws int32
			switch {
			case c.zombie:
				ws = c.status.waitStatus()
				u, cu := k.processCPU(c)
				p.childCPU += u + cu
				c.reaped = true
				delete(p.children, c.pid)
				delete(k.procs, c.pid)
			case options&wUntraced != 0 && c.stopped && c.stopSig != 0:
				ws = 0x7f | int32(c.stopSig)<<8
				c.stopSig = 0
			case options&wContinued != 0 && c.contRep:
				ws = 0xffff
				c.contRep = false
			default:
				continue
			}
			if status != 0 {
				var b [4]byte
				put32(b[:], uint32(ws))
				if k.copyOutLocked(p, status, b[:]) != nil {
					return -EFAULT
				}
			}
			if rusage != 0 {
				var z [144]byte // struct rusage: resource usage is not accounted (zeros, see report)
				if k.copyOutLocked(p, rusage, z[:]) != nil {
					return -EFAULT
				}
			}
			return int64(c.pid)
		}
		if match == 0 {
			return -ECHILD
		}
		if options&wNohang != 0 {
			return 0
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
		orig := t.regs.X[0]
		if woken, _ := k.blockLocked(t, ch, -1); !woken {
			return k.restartOrEINTR(t, true, orig)
		}
	}
}

// futexDropMMLocked forgets waiters of an address space that is gone.
func (k *Kernel) futexDropMMLocked(mm int) {
	for key := range k.futex {
		if key.mm == mm {
			delete(k.futex, key)
		}
	}
}
