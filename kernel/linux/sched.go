package linux

import (
	"runtime"

	"cookie/shim"
)

// Scheduling interface. The scheduler (shim/thread.go) is round robin: nice
// sets the length of a thread's slice, in Linux's ratio of 1.25 per step,
// and the CPU mask is kept. There is one policy, SCHED_OTHER: the realtime,
// deadline, batch and idle ones are refused (EPERM for the realtime ones,
// as for a process without the right to them).

const (
	nrSchedSetparam, nrSchedSetscheduler, nrSchedGetscheduler, nrSchedGetparam      = 118, 119, 120, 121
	nrSchedSetaffinity, nrSchedPrioMax, nrSchedPrioMin, nrSchedRRInterval, nrGetcpu = 122, 125, 126, 127, 168
	nrSetpriority, nrGetpriority, nrCapget, nrCapset                                = 140, 141, 90, 91
	nrMlock, nrMunlock, nrMlockall, nrMunlockall, nrFadvise64, nrReadahead          = 228, 229, 230, 231, 223, 213
)

// slicePermille: 1000 * 1.25^-nice, held between 1/20 and 8 slices.
func slicePermille(nice int) uint32 {
	w := 1000.0
	for ; nice > 0; nice-- {
		w /= 1.25
	}
	for ; nice < 0; nice++ {
		w *= 1.25
	}
	return uint32(min(max(w, 50), 8000))
}

func (k *Kernel) schedChanged(t *Thread) {
	shim.SetTaskSched(t.task, t.affinity, slicePermille(t.nice))
}

// schedTarget: pid 0 is the caller.
func (k *Kernel) schedTarget(t *Thread, pid int) (*Thread, int64) {
	if pid < 0 {
		return nil, -EINVAL
	}
	if pid == 0 {
		return t, 0
	}
	if o := k.threadByTID(pid); o != nil {
		return o, 0
	}
	return nil, -ESRCH
}

func maySched(c, o Cred) bool { return c.EUID == 0 || c.EUID == o.EUID || c.EUID == o.UID }

func onlineMask() uint64 { return uint64(1)<<uint(runtime.NumCPU()) - 1 }

func (t *Thread) cpus() uint64 {
	if t.affinity != 0 {
		return t.affinity
	}
	return onlineMask()
}

func (k *Kernel) sysSchedSetaffinity(t *Thread, pid int, size, va uint64) int64 {
	b := make([]byte, 128)
	if n := min(size, 128); n > 0 && k.copyInLocked(t.p, va, b[:n]) != nil {
		return -EFAULT
	}
	o, e := k.schedTarget(t, pid)
	if e != 0 {
		return e
	}
	if !maySched(t.p.cred, o.p.cred) {
		return -EPERM
	}
	m := le64(b) & onlineMask()
	if m == 0 {
		return -EINVAL
	}
	if m == onlineMask() {
		m = 0
	}
	o.affinity = m
	k.schedChanged(o)
	return 0
}

func (k *Kernel) sysSchedPolicy(t *Thread, nr uint64, pid int, pol int, va uint64) int64 {
	o, e := k.schedTarget(t, pid)
	if e != 0 {
		return e
	}
	switch nr {
	case nrSchedGetscheduler:
		return 0
	case nrSchedGetparam:
		if va == 0 {
			return -EINVAL
		}
		if k.copyOutLocked(t.p, va, make([]byte, 4)) != nil {
			return -EFAULT
		}
		return 0
	case nrSchedRRInterval:
		var b [16]byte
		put64(b[8:], uint64(slicePermille(o.nice))*shim.SliceNs/1000)
		if k.copyOutLocked(t.p, va, b[:]) != nil {
			return -EFAULT
		}
		return 0
	}
	if nr == nrSchedSetparam {
		pol = 0
	}
	if va == 0 {
		return -EINVAL
	}
	prio, e := k.readU32(t.p, va)
	if e != 0 {
		return e
	}
	switch pol &^ 0x40000000 { // SCHED_RESET_ON_FORK
	case 0:
		if prio != 0 {
			return -EINVAL
		}
		if !maySched(t.p.cred, o.p.cred) {
			return -EPERM
		}
		return 0
	case 1, 2:
		if prio < 1 || prio > 99 {
			return -EINVAL
		}
		return -EPERM
	}
	return -EINVAL
}

func schedPrioLimit(pol int, hi bool) int64 {
	switch pol {
	case 1, 2: // SCHED_FIFO, SCHED_RR
		if hi {
			return 99
		}
		return 1
	case 0, 3, 5, 6:
		return 0
	}
	return -EINVAL
}

// sysPriority: getpriority and setpriority for a thread, a process group
// or a user.
func (k *Kernel) sysPriority(t *Thread, which, who int, nice int, set bool) int64 {
	var ts []*Thread
	all := func(match func(p *Process) bool) {
		for _, p := range k.procs {
			if !p.zombie && match(p) {
				for _, o := range p.threads {
					ts = append(ts, o)
				}
			}
		}
	}
	switch which {
	case 0:
		if o, e := k.schedTarget(t, who); e == 0 {
			ts = append(ts, o)
		}
	case 1:
		if who == 0 {
			who = t.p.pgid
		}
		all(func(p *Process) bool { return p.pgid == who })
	case 2:
		uid := uint32(who)
		if who == 0 {
			uid = t.p.cred.UID
		}
		all(func(p *Process) bool { return p.cred.UID == uid })
	default:
		return -EINVAL
	}
	if len(ts) == 0 {
		return -ESRCH
	}
	if !set {
		best := int64(1)
		for _, o := range ts {
			best = max(best, int64(20-o.nice))
		}
		return best
	}
	nice = min(max(nice, -20), 19)
	var e int64
	for _, o := range ts {
		switch c := t.p.cred; {
		case !maySched(c, o.p.cred):
			e = -EPERM
		case nice < o.nice && c.EUID != 0:
			e = -EACCES // RLIMIT_NICE is 0
		default:
			o.nice = nice
			k.schedChanged(o)
		}
	}
	return e
}

func (k *Kernel) sysGetcpu(t *Thread, cpuVA, nodeVA uint64) int64 {
	var b [4]byte
	put32(b[:], uint32(shim.TaskCPU(t.task)))
	if cpuVA != 0 && k.copyOutLocked(t.p, cpuVA, b[:]) != nil {
		return -EFAULT
	}
	if nodeVA != 0 && k.copyOutLocked(t.p, nodeVA, make([]byte, 4)) != nil {
		return -EFAULT
	}
	return 0
}

// Capabilities follow uid 0 here: a process with it has all of them, any
// other none. capget says so; capset accepts only what already holds.
const capAll = 1<<41 - 1

func capSets(c Cred) (eff, perm uint64) {
	if c.EUID == 0 {
		eff = capAll
	}
	if c.UID == 0 || c.EUID == 0 || c.SUID == 0 {
		perm = capAll
	}
	return
}

func (k *Kernel) sysCap(t *Thread, hdr, data uint64, set bool) int64 {
	const v3 = 0x20080522
	var h [8]byte
	if k.copyInLocked(t.p, hdr, h[:]) != nil {
		return -EFAULT
	}
	if v := le32(h[:]); v != v3 && v != 0x20071026 {
		put32(h[:], v3)
		if k.copyOutLocked(t.p, hdr, h[:4]) != nil {
			return -EFAULT
		}
		if data == 0 && !set {
			return 0
		}
		return -EINVAL
	}
	o, e := k.schedTarget(t, int(int32(le32(h[4:]))))
	if e != 0 {
		return e
	}
	eff, perm := capSets(o.p.cred)
	var b [24]byte
	put32(b[0:], uint32(eff))
	put32(b[4:], uint32(perm))
	put32(b[12:], uint32(eff>>32))
	put32(b[16:], uint32(perm>>32))
	if !set {
		if data != 0 && k.copyOutLocked(t.p, data, b[:]) != nil {
			return -EFAULT
		}
		return 0
	}
	var w [24]byte
	if k.copyInLocked(t.p, data, w[:]) != nil {
		return -EFAULT
	}
	if o != t || w != b {
		return -EPERM
	}
	return 0
}

// mlock: memory is never swapped here, so a locked page is one that is
// present; locking brings the pages in.
func (k *Kernel) sysMlock(t *Thread, addr, length uint64, lock bool) int64 {
	m, a := t.p.mm, pageDown(uintptr(addr))
	end, ok := pageUp(uintptr(addr) + uintptr(length))
	if !ok || end < a {
		return -EINVAL
	}
	for p := a; p < end; {
		i := m.find(p)
		if i < 0 {
			return -ENOMEM
		}
		p = m.vmas[i].end
	}
	if lock {
		return k.populate(m, a, end)
	}
	return 0
}

func (k *Kernel) populate(m *addrSpace, a, end uintptr) int64 {
	for p := a; p < end; p += pageSize {
		i := m.find(p)
		if i < 0 || m.vmas[i].prot == 0 {
			continue
		}
		if sig, _ := k.faultInLocked(m, p, m.vmas[i].prot&shim.ProtWrite != 0 && !m.vmas[i].shared, false); sig != 0 {
			return -ENOMEM
		}
	}
	return 0
}

func (k *Kernel) sysMlockall(t *Thread, flags int) int64 {
	if flags == 0 || flags&^7 != 0 || flags == 4 {
		return -EINVAL
	}
	m := t.p.mm
	if flags&2 != 0 { // MCL_FUTURE
		m.lockFuture = true
	}
	if flags&1 != 0 && flags&4 == 0 {
		for _, v := range append([]vma(nil), m.vmas...) {
			if e := k.populate(m, v.start, v.end); v.kind != vmaStack && e != 0 {
				return e
			}
		}
	}
	return 0
}

// fadvise64, readahead: advice about a regular file's cache.
func (k *Kernel) sysFadvise(t *Thread, fd int, off, n int64, advice int, ahead bool) int64 {
	e := t.p.fds.fd[fd]
	if e == nil || e.f.pathOnly || ahead && !e.f.readable() {
		return -EBADF
	}
	if e.f.kind == filePipe && !ahead {
		return -ESPIPE
	}
	if advice < 0 || advice > 5 || n < 0 || ahead && (e.f.kind != fileInode || !e.f.ino.isReg()) {
		return -EINVAL
	}
	if (ahead || advice == 3) && e.f.kind == fileInode && e.f.ino.isReg() {
		f := e.f
		f.refs++
		k.prefetchLocked(f.ino, off, min(n, 1<<20))
		f.release()
	}
	return 0
}
