package linux

import (
	"time"

	"cookie/shim"
)

// Process groups and sessions, identity syscalls, ioctl dispatch, sync,
// system information, CPU-time reports, reboot, mremap, clock_nanosleep,
// rt_sigsuspend and rt_sigpending.

func (k *Kernel) sysSetsid(t *Thread) int64 {
	p := t.p
	for _, o := range k.procs {
		if o.pgid == p.pid && !o.reaped {
			return -EPERM // already a process-group leader
		}
	}
	p.sid, p.pgid, p.ctty = p.pid, p.pid, nil
	return int64(p.pid)
}

func (k *Kernel) sysGetsid(t *Thread, pid int) int64 {
	if pid == 0 {
		return int64(t.p.sid)
	}
	p := k.procs[pid]
	if p == nil || p.reaped {
		return -ESRCH
	}
	return int64(p.sid)
}

func (k *Kernel) sysSetpgid(t *Thread, pid, pgid int) int64 {
	me := t.p
	if pid == 0 {
		pid = me.pid
	}
	if pgid == 0 {
		pgid = pid
	}
	if pgid < 0 {
		return -EINVAL
	}
	p := k.procs[pid]
	if p == nil || p.reaped || p != me && p.parent != me {
		return -ESRCH
	}
	if p != me {
		if p.sid != me.sid {
			return -EPERM
		}
		if p.execed {
			return -EACCES
		}
	}
	if p.sid == p.pid {
		return -EPERM // a session leader cannot move
	}
	if pgid != pid {
		ok := false
		for _, o := range k.procs {
			if o.pgid == pgid && o.sid == me.sid && !o.reaped {
				ok = true
			}
		}
		if !ok {
			return -EPERM
		}
	}
	p.pgid = pgid
	return 0
}

// ---------------------------------------------------------------------------
// Identity
// ---------------------------------------------------------------------------

const noChange = ^uint32(0)

// setres implements setresuid/setresgid: unprivileged callers may only pick
// among their current real, effective and saved ids.
func setres(c *Cred, r, e, s uint32, gid bool) int64 {
	cur := [3]*uint32{&c.UID, &c.EUID, &c.SUID}
	if gid {
		cur = [3]*uint32{&c.GID, &c.EGID, &c.SGID}
	}
	allowed := func(v uint32) bool {
		return v == noChange || c.EUID == 0 || v == *cur[0] || v == *cur[1] || v == *cur[2]
	}
	if !allowed(r) || !allowed(e) || !allowed(s) {
		return -EPERM
	}
	for i, v := range [3]uint32{r, e, s} {
		if v != noChange {
			*cur[i] = v
		}
	}
	if gid {
		c.fsSyncGID()
	} else {
		c.fsSyncUID()
	}
	return 0
}

func (k *Kernel) sysGetres(t *Thread, a, b, c uint64, gid bool) int64 {
	cr := t.p.cred
	v := [3]uint32{cr.UID, cr.EUID, cr.SUID}
	if gid {
		v = [3]uint32{cr.GID, cr.EGID, cr.SGID}
	}
	for i, va := range []uint64{a, b, c} {
		var w [4]byte
		put32(w[:], v[i])
		if k.copyOutLocked(t.p, va, w[:]) != nil {
			return -EFAULT
		}
	}
	return 0
}

// setreuid/setregid: the real id may become the effective id; the saved id
// follows the effective id when the real id changes or it differs from it.
func setre(c *Cred, r, e uint32, gid bool) int64 {
	ru, eu, su := &c.UID, &c.EUID, &c.SUID
	if gid {
		ru, eu, su = &c.GID, &c.EGID, &c.SGID
	}
	priv := c.EUID == 0
	if r != noChange && !priv && r != *ru && r != *eu {
		return -EPERM
	}
	if e != noChange && !priv && e != *ru && e != *eu && e != *su {
		return -EPERM
	}
	oldR := *ru
	if r != noChange {
		*ru = r
	}
	if e != noChange {
		*eu = e
	}
	if r != noChange || e != noChange && e != oldR {
		*su = *eu
	}
	if gid {
		c.fsSyncGID()
	} else {
		c.fsSyncUID()
	}
	return 0
}

// setfsuid/setfsgid: always return the previous id; change it when the
// caller is privileged or names its real, effective, saved or current fs id.
func setfs(c *Cred, id uint32, gid bool) int64 {
	ids := [4]uint32{c.UID, c.EUID, c.SUID, c.FSUID}
	cur := &c.FSUID
	if gid {
		ids, cur = [4]uint32{c.GID, c.EGID, c.SGID, c.FSGID}, &c.FSGID
	}
	old := *cur
	if id != noChange && (c.EUID == 0 || id == ids[0] || id == ids[1] || id == ids[2] || id == ids[3]) {
		*cur = id
	}
	return int64(old)
}

func (k *Kernel) sysGetgroups(t *Thread, n int, list uint64) int64 {
	g := t.p.cred.Groups
	if n < 0 {
		return -EINVAL
	}
	if n == 0 {
		return int64(len(g))
	}
	if n < len(g) {
		return -EINVAL
	}
	b := make([]byte, 4*len(g))
	for i, x := range g {
		put32(b[i*4:], x)
	}
	if len(b) > 0 && k.copyOutLocked(t.p, list, b) != nil {
		return -EFAULT
	}
	return int64(len(g))
}

func (k *Kernel) sysSetgroups(t *Thread, n int, list uint64) int64 {
	if t.p.cred.EUID != 0 {
		return -EPERM
	}
	if n < 0 || n > 65536 {
		return -EINVAL
	}
	b := make([]byte, 4*n)
	if n > 0 && k.copyInLocked(t.p, list, b) != nil {
		return -EFAULT
	}
	g := make([]uint32, n)
	for i := range g {
		g[i] = le32(b[i*4:])
	}
	t.p.cred.Groups = g
	return 0
}

// ---------------------------------------------------------------------------
// ioctl
// ---------------------------------------------------------------------------

const fionbio, fioclex, fionclex = 0x5421, 0x5451, 0x5450

func (k *Kernel) sysIoctl(t *Thread, fd int, cmd uint32, arg uint64) int64 {
	e := t.p.fds.fd[fd]
	if e == nil || e.f.pathOnly {
		return -EBADF
	}
	switch cmd {
	case fioclex:
		e.cloexec = true
		return 0
	case fionclex:
		e.cloexec = false
		return 0
	case fionbio:
		v, err := k.readU64(t.p, arg)
		if err != nil {
			return -EFAULT
		}
		if uint32(v) != 0 {
			e.f.flags |= oNonblock
		} else {
			e.f.flags &^= oNonblock
		}
		return 0
	case fioasync, fiosetown, siocspgrp:
		var b [4]byte
		if k.copyInLocked(t.p, arg, b[:]) != nil {
			return -EFAULT
		}
		v := int(int32(le32(b[:])))
		if cmd == fioasync {
			k.setAsyncLocked(e.f, v != 0)
			return 0
		}
		return k.setOwnerLocked(t, e.f, v)
	case fiogetown, siocgpgrp:
		var b [4]byte
		put32(b[:], uint32(int32(ownerOf(e.f))))
		if k.copyOutLocked(t.p, arg, b[:]) != nil {
			return -EFAULT
		}
		return 0
	}
	switch e.f.kind {
	case fileSocket:
		if cmd == fionread {
			var b [4]byte
			n := 0
			switch s := e.f.sock; {
			case s.tcp != nil:
				if s.tcp.Listening() {
					return -EINVAL // as Linux on a listening TCP socket
				}
				n = s.tcp.Queued()
			case s.udp != nil:
				n = s.udp.NextSize()
			case s.ux != nil:
				if s.ux.listening {
					return -EINVAL
				}
				if s.ux.typ == sockStream {
					n = len(s.ux.rx)
				} else if len(s.ux.dq) > 0 {
					n = len(s.ux.dq[0].data) // the next datagram (unix_inq_len)
				}
			default:
				r, ok := s.ops.(*rawSock)
				if !ok {
					return -ENOTTY // netlink, packet: SIOCINQ is not provided
				}
				n = max(r.c.NextSize(), 0)
			}
			put32(b[:], uint32(n))
			if k.copyOutLocked(t.p, arg, b[:]) != nil {
				return -EFAULT
			}
			return 0
		}
		return k.ifIoctl(t, cmd, arg)
	case fileDevice:
		return e.f.dev.ioctl(k, t, e.f, cmd, arg)
	case filePipe:
		if cmd == fionread {
			var b [4]byte
			put32(b[:], uint32(len(e.f.pipe.buf)))
			if k.copyOutLocked(t.p, arg, b[:]) != nil {
				return -EFAULT
			}
			return 0
		}
	case fileInode:
		if e.f.blk != nil {
			return k.blkIoctl(t, e.f.blk, cmd, arg)
		}
		if v := e.f.ino.efv; v != nil && !v.dir && (cmd == fsIocGetflags || cmd == fsIocSetflags) {
			var b [4]byte
			if cmd == fsIocSetflags && k.copyInLocked(t.p, arg, b[:]) != nil {
				return -EFAULT
			}
			if cmd == fsIocSetflags && roAt(e.f.mnt, e.f.ino) {
				return -EROFS
			}
			fl, r := k.efiIoctl(t.p.cred, e.f.ino, cmd, le32(b[:]))
			if r != 0 {
				return r
			}
			if cmd == fsIocGetflags {
				put32(b[:], fl)
				if k.copyOutLocked(t.p, arg, b[:]) != nil {
					return -EFAULT
				}
			}
			return 0
		}
		if cmd == fionread && e.f.ino.isReg() {
			var b [4]byte
			put32(b[:], uint32(max(0, k.isize(e.f.ino)-e.f.off)))
			if k.copyOutLocked(t.p, arg, b[:]) != nil {
				return -EFAULT
			}
			return 0
		}
	}
	return -ENOTTY
}

func (k *Kernel) sysFsync(t *Thread, fd int) int64 {
	e := t.p.fds.fd[fd]
	if e == nil {
		return -EBADF
	}
	if e.f.kind != fileInode {
		return -EINVAL
	}
	if x := e.f.ino.x; x != nil {
		return ext2Errno(x.fs.fsync(e.f.ino))
	}
	return 0 // tmpfs: nothing to write back
}

// ---------------------------------------------------------------------------
// System information and CPU time
// ---------------------------------------------------------------------------

func (k *Kernel) sysSysinfo(t *Thread, buf uint64) int64 {
	s := shim.Snapshot()
	b := make([]byte, 112)
	put64(b[0:], uint64(time.Since(bootTime)/time.Second))
	put64(b[32:], s.FramesTotal*pageSize)                    // totalram
	put64(b[40:], (s.FramesTotal-s.FramesUsed)*pageSize)     // freeram
	put64(b[48:], uint64(k.fs.used))                         // sharedram: tmpfs data
	b[80], b[81] = byte(len(k.procs)), byte(len(k.procs)>>8) // procs (u16)
	put32(b[104:], 1)                                        // mem_unit
	if k.copyOutLocked(t.p, buf, b) != nil {
		return -EFAULT
	}
	return 0
}

const clkTck = 100

// processCPU: CPU time of p's live threads plus its finished ones. Time a
// task runs at EL0 is user time; the kernel work done for it runs on
// runtime threads and is not charged to the process (stime stays 0).
func (k *Kernel) processCPU(p *Process) (utime, cutime time.Duration) {
	ns := p.deadCPU
	for _, o := range p.threads {
		ns += time.Duration(shim.TaskCPUNs(o.task))
	}
	return ns, p.childCPU
}

func (k *Kernel) sysTimes(t *Thread, buf uint64) int64 {
	u, cu := k.processCPU(t.p)
	if buf != 0 {
		b := make([]byte, 32)
		put64(b[0:], uint64(u*clkTck/time.Second))
		put64(b[16:], uint64(cu*clkTck/time.Second))
		if k.copyOutLocked(t.p, buf, b) != nil {
			return -EFAULT
		}
	}
	return int64(time.Since(bootTime) * clkTck / time.Second)
}

func (k *Kernel) sysGetrusage(t *Thread, who int, buf uint64) int64 {
	var u time.Duration
	switch who {
	case 0: // RUSAGE_SELF
		u, _ = k.processCPU(t.p)
	case -1: // RUSAGE_CHILDREN
		_, u = k.processCPU(t.p)
	case 1: // RUSAGE_THREAD
		u = time.Duration(shim.TaskCPUNs(t.task))
	default:
		return -EINVAL
	}
	b := make([]byte, 144)
	put64(b[0:], uint64(u/time.Second))
	put64(b[8:], uint64(u%time.Second/time.Microsecond))
	put64(b[32:], t.p.mm.pagesMapped.Load()*pageSize/1024) // ru_maxrss (KiB): resident pages now
	if k.copyOutLocked(t.p, buf, b) != nil {
		return -EFAULT
	}
	return 0
}

// ---------------------------------------------------------------------------
// reboot, mremap, clock_nanosleep, sigsuspend, sigpending
// ---------------------------------------------------------------------------

const (
	rebootMagic1, rebootMagic2a, rebootMagic2b, rebootMagic2c, rebootMagic2d = 0xfee1dead, 672274793, 85072278, 369367448, 537993216
	rebootRestart, rebootHalt, rebootPowerOff, rebootCadOn, rebootCadOff     = 0x01234567, 0xcdef0123, 0x4321fedc, 0x89abcdef, 0
)

func (k *Kernel) sysReboot(t *Thread, m1, m2, cmd uint32) int64 {
	if t.p.cred.EUID != 0 {
		return -EPERM
	}
	if m1 != rebootMagic1 || m2 != rebootMagic2a && m2 != rebootMagic2b && m2 != rebootMagic2c && m2 != rebootMagic2d {
		return -EINVAL
	}
	switch cmd {
	case rebootCadOn, rebootCadOff:
		return 0
	case rebootRestart, rebootHalt, rebootPowerOff:
		stopWatchdog()
		if k.OnReboot != nil {
			k.rebootCmd = cmd
			go k.OnReboot(cmd)
		}
		return 0
	}
	return -EINVAL
}

const mremapMaymove, mremapFixed, mremapDontunmap = 1, 2, 4

func (k *Kernel) sysMremap(t *Thread, old, oldSize, newSize uint64, flags int, newAddr uint64) int64 {
	m := t.p.mm
	a := uintptr(old)
	if a&(pageSize-1) != 0 || flags&^(mremapMaymove|mremapFixed) != 0 || flags&mremapFixed != 0 && flags&mremapMaymove == 0 {
		return -EINVAL
	}
	on, ok1 := pageUp(uintptr(oldSize))
	nn, ok2 := pageUp(uintptr(newSize))
	if !ok1 || !ok2 || nn == 0 || on == 0 {
		return -EINVAL
	}
	i := m.find(a)
	if i < 0 || m.vmas[i].end < a+on {
		return -EFAULT
	}
	v := m.vmas[i]
	if flags&mremapFixed == 0 {
		if nn <= on {
			if nn < on {
				m.carve(a+nn, a+on)
			}
			return int64(a)
		}
		if m.vmas[i].end == a+on && m.rangeFree(a+on, a+nn) { // grow in place
			m.vmas[i].end = a + nn
			return int64(a)
		}
		if flags&mremapMaymove == 0 {
			return -ENOMEM
		}
	}
	var dst uintptr
	if flags&mremapFixed != 0 {
		dst = uintptr(newAddr)
		if dst&(pageSize-1) != 0 || dst < minAddr || dst+nn > userLimit || dst < a+on && a < dst+nn {
			return -EINVAL
		}
		m.carve(dst, dst+nn)
	} else {
		g, ok := m.findGap(nn, m.lay.mmapTop)
		if !ok {
			return -ENOMEM
		}
		dst = g
	}
	nv := v // a moved file mapping keeps its file offset
	nv.start, nv.end = dst, dst+nn
	m.insert(nv)
	if v.shared || v.shm != nil {
		// Shared pages are not copied: the moved range faults the same
		// page-cache or shared frames back in (copying would unshare them).
		m.carve(a, a+on)
		return int64(dst)
	}
	page := make([]byte, pageSize)
	for off := uintptr(0); off < min(on, nn); off += pageSize {
		if present, _ := shim.Present(m.id, a+off); !present {
			continue // never touched: stays demand-zero
		}
		if shim.CopyIn(m.id, ptr(&page[0]), a+off, pageSize) != pageSize {
			return -EFAULT
		}
		if r := shim.Map(m.id, dst+off, v.prot|shim.ProtRead, ptr(&page[0]), pageSize); r != 0 {
			return -ENOMEM
		}
		if v.prot&shim.ProtRead == 0 {
			shim.Protect(m.id, dst+off, pageSize, v.prot)
		}
		m.pagesMapped.Add(1)
	}
	m.carve(a, a+on)
	return int64(dst)
}

func (k *Kernel) sysClockNanosleep(t *Thread, clk, flags int, req, rem uint64) int64 {
	switch clk {
	case 0, 1, 7: // REALTIME, MONOTONIC, BOOTTIME
	case 2, 3:
		return -EINVAL // CPU-time clocks cannot be slept on here (Linux: EINVAL for thread clock)
	default:
		return -EINVAL
	}
	if flags&^1 != 0 {
		return -EINVAL
	}
	d, e := readTimespec(k, t.p, req)
	if e != 0 {
		return e
	}
	if flags&1 != 0 && clk == 0 { // TIMER_ABSTIME on CLOCK_REALTIME: follows clock steps
		target := d
		for {
			left := target - time.Duration(wallNow().UnixNano())
			if left <= 0 {
				return 0
			}
			woken, timedOut := k.blockLocked(t, k.realtimeSet, left)
			if !woken && !timedOut {
				return -EINTR // a signal, as the relative sleep below
			}
			// Timed out or the clock was set: re-check against the wall clock
			// (a slew may also have moved it meanwhile).
		}
	}
	if flags&1 != 0 { // TIMER_ABSTIME on a monotonic clock
		d -= time.Since(bootTime)
		if d <= 0 {
			return 0
		}
	}
	start := time.Now()
	if _, timedOut := k.blockLocked(t, nil, d); timedOut {
		return 0
	}
	if rem != 0 && flags&1 == 0 {
		left := max(0, d-time.Since(start))
		var b [16]byte
		put64(b[:], uint64(left/time.Second))
		put64(b[8:], uint64(left%time.Second))
		if k.copyOutLocked(t.p, rem, b[:]) != nil {
			return -EFAULT
		}
	}
	return -EINTR
}

func (k *Kernel) sysRtSigsuspend(t *Thread, mask, size uint64) int64 {
	if size != 8 {
		return -EINVAL
	}
	if e := k.withSigmask(t, mask, size); e != 0 {
		return e
	}
	for {
		woken, _ := k.blockLocked(t, nil, -1)
		if !woken {
			return -EINTR // the handler returns to the original mask (uc_sigmask)
		}
	}
}

func (k *Kernel) sysRtSigpending(t *Thread, set, size uint64) int64 {
	if size != 8 {
		return -EINVAL
	}
	var b [8]byte
	put64(b[:], (t.pending|t.p.pending)&t.mask)
	if k.copyOutLocked(t.p, set, b[:]) != nil {
		return -EFAULT
	}
	return 0
}

// rt_sigtimedwait(set, info, timeout, size): wait for one of the signals in
// set (normally blocked) and take it without running a handler. EAGAIN on
// timeout, EINTR when a handled signal outside set arrives.
func (k *Kernel) sysRtSigtimedwait(t *Thread, setVA, infoVA, tsVA, size uint64) int64 {
	if size != 8 {
		return -EINVAL
	}
	set, err := k.readU64(t.p, setVA)
	if err != nil {
		return -EFAULT
	}
	set &^= unblockable
	d := time.Duration(-1)
	if tsVA != 0 {
		var e int64
		if d, e = readTimespec(k, t.p, tsVA); e != 0 {
			return e
		}
	}
	deadline := time.Now().Add(d)
	for {
		if avail := (t.pending | t.p.pending) & set; avail != 0 {
			sig := 1
			for avail&1 == 0 {
				avail >>= 1
				sig++
			}
			var info sigInfo
			if t.pending&bit(sig) != 0 {
				info = k.dequeueLocked(&t.pending, &t.rtq, &t.info, sig)
			} else {
				info = k.dequeueLocked(&t.p.pending, &t.p.rtq, &t.p.info, sig)
			}
			if infoVA != 0 {
				b := make([]byte, 128)
				put32(b[0:], uint32(sig))
				put32(b[8:], uint32(int32(info.code)))
				put32(b[16:], uint32(info.pid))
				put32(b[20:], info.uid)
				if k.copyOutLocked(t.p, infoVA, b) != nil {
					return -EFAULT
				}
			}
			return int64(sig)
		}
		wait := time.Duration(-1)
		if d >= 0 {
			if wait = time.Until(deadline); wait <= 0 {
				return -EAGAIN
			}
		}
		// Wake on any new signal; a handled one outside set interrupts.
		ch := make(chan struct{})
		t.sigWaiters = append(t.sigWaiters, ch)
		k.mu.Unlock()
		var to <-chan time.Time
		if wait >= 0 {
			tm := time.NewTimer(wait)
			to = tm.C
			defer tm.Stop()
		}
		select {
		case <-ch:
		case <-t.intr:
		case <-to:
		}
		k.mu.Lock()
		if k.signalPendingLocked(t) && (t.pending|t.p.pending)&set == 0 {
			return -EINTR
		}
	}
}
