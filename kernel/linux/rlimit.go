package linux

import "cookie/shim"

// Resource limits (getrlimit/setrlimit/prlimit64). Every limit is kept per
// process, inherited on fork and kept across execve, and a change follows
// Linux's rules (soft <= hard; raising the hard limit needs privilege). A
// limit is only accepted where the kernel actually holds programs to it:
//
//   - enforced: RLIMIT_AS and RLIMIT_DATA (mmap, brk, mremap),
//     RLIMIT_NOFILE (descriptor allocation, dup, F_DUPFD),
//     RLIMIT_FSIZE (writes and truncation: SIGXFSZ and EFBIG) and
//     RLIMIT_NPROC (fork and clone per real uid, uid 0 exempt);
//   - any value is honoured because the kernel never uses the resource:
//     RLIMIT_CORE (no core files are written), RLIMIT_LOCKS (unused by
//     Linux too), RLIMIT_MSGQUEUE (no POSIX message queues), RLIMIT_RSS
//     (ignored by Linux), RLIMIT_RTPRIO and RLIMIT_RTTIME (there are no
//     realtime policies);
//   - not enforced (CPU, STACK, MEMLOCK, SIGPENDING, NICE): only the current values may be set again; any other
//     value is refused with EINVAL rather than accepted and ignored (report).

const (
	rlimCPU, rlimFSIZE, rlimDATA, rlimSTACK, rlimCORE, rlimRSS = 0, 1, 2, 3, 4, 5
	rlimNPROC, rlimNOFILE, rlimMEMLOCK, rlimAS, rlimLOCKS      = 6, 7, 8, 9, 10
	rlimSIGPENDING, rlimMSGQUEUE, rlimNICE, rlimRTPRIO         = 11, 12, 13, 14
	rlimRTTIME, rlimNLIMITS                                    = 15, 16

	rlimInf = ^uint64(0)
)

type rlimit struct{ cur, max uint64 }

type rlimits [rlimNLIMITS]rlimit

func defaultRlimits() rlimits {
	var r rlimits
	for i := range r {
		r[i] = rlimit{rlimInf, rlimInf}
	}
	r[rlimSTACK] = rlimit{stackSize, stackSize}
	r[rlimNOFILE] = rlimit{maxFDs, maxFDs}
	r[rlimMSGQUEUE] = rlimit{819200, 819200}
	return r
}

func rlimitHonoured(res int) bool {
	switch res {
	case rlimAS, rlimDATA, rlimRTPRIO, rlimRTTIME, rlimFSIZE, rlimNPROC, rlimNOFILE, rlimCORE, rlimLOCKS, rlimMSGQUEUE, rlimRSS:
		return true
	}
	return false
}

// rlimitPeer: may caller act on target's limits (prlimit64's check)?
func rlimitPeer(c, tc Cred) bool {
	return c.capIn(tc.ns, capSysResource) || c.UID == tc.UID && c.UID == tc.EUID && c.UID == tc.SUID &&
		c.GID == tc.GID && c.GID == tc.EGID && c.GID == tc.SGID
}

func (k *Kernel) sysPrlimit(t *Thread, pid, res int, newl, oldl uint64) int64 {
	p := t.p
	if pid = t.pidArg(pid); pid != 0 && pid != p.pid {
		if p = k.procs[pid]; p == nil || p.zombie {
			return -ESRCH
		}
		if !rlimitPeer(t.cred, p.cred) {
			return -EPERM
		}
	}
	if res < 0 || res >= rlimNLIMITS {
		return -EINVAL
	}
	old := p.rlim[res]
	var nl rlimit
	if newl != 0 {
		var b [16]byte
		if k.copyInLocked(t.p, newl, b[:]) != nil {
			return -EFAULT
		}
		nl = rlimit{le64(b[:]), le64(b[8:])}
		if nl.cur > nl.max {
			return -EINVAL
		}
		if nl.max > old.max && !t.cred.can(capSysResource) {
			return -EPERM // CAP_SYS_RESOURCE
		}
		if res == rlimNOFILE && nl.max > maxFDs {
			return -EPERM // above fs.nr_open (here: the descriptor table size)
		}
		if !rlimitHonoured(res) && nl != old {
			return -EINVAL // not enforced here: see the comment above
		}
	}
	if oldl != 0 {
		var b [16]byte
		put64(b[:], old.cur)
		put64(b[8:], old.max)
		if k.copyOutLocked(t.p, oldl, b[:]) != nil {
			return -EFAULT
		}
	}
	if newl != 0 {
		p.rlim[res] = nl
		if res == rlimNOFILE {
			p.fds.limit = int(nl.cur)
		}
	}
	return 0
}

// sysSetrlimit / getrlimit are prlimit64 on the caller.
func (k *Kernel) sysSetrlimit(t *Thread, res int, va uint64) int64 {
	return k.sysPrlimit(t, 0, res, va, 0)
}

// vmOver: would n more bytes of address space pass RLIMIT_AS, or (data:
// private writable memory) RLIMIT_DATA?
func (p *Process) vmOver(n uint64, data bool) bool {
	as, dl := p.rlim[rlimAS].cur, p.rlim[rlimDATA].cur
	if as == rlimInf && (dl == rlimInf || !data) {
		return false
	}
	total, priv := n, n
	for _, v := range p.mm.vmas {
		s := uint64(v.end - v.start)
		total += s
		if v.shm == nil && !v.shared && v.kind != vmaStack && v.prot&shim.ProtWrite != 0 {
			priv += s
		}
	}
	return total > as || data && priv > dl
}

// nprocOver: would one more task for p's real uid pass RLIMIT_NPROC?
func (k *Kernel) nprocOver(t *Thread) bool {
	p := t.p
	lim := p.rlim[rlimNPROC].cur
	if lim == rlimInf || p.cred.UID == 0 || t.cred.can(capSysResource) || t.cred.can(capSysAdmin) {
		return false
	}
	n := uint64(0)
	for _, o := range k.procs {
		if !o.zombie && o.cred.UID == p.cred.UID {
			n += uint64(len(o.threads))
		}
	}
	return n >= lim
}

// fsizeCheck applies RLIMIT_FSIZE to a write of n bytes at off: the bytes
// that may be written, or EFBIG (with SIGXFSZ) when off is at the limit.
func (k *Kernel) fsizeCheck(t *Thread, off int64, n uint64) (uint64, int64) {
	lim := t.p.rlim[rlimFSIZE].cur
	if lim == rlimInf || uint64(off)+n <= lim {
		return n, 0
	}
	if uint64(off) >= lim {
		k.sendThreadSignalLocked(t, sigXFSZ, sigInfo{code: siKernel})
		return 0, -EFBIG
	}
	return lim - uint64(off), 0
}
