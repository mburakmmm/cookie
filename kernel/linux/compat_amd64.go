package linux

import (
	"time"
)

// System calls of x86-64 that asm-generic (arm64) does not have: older
// forms of others, served by the same code, and arch_prctl.
const (
	nrOpen, nrStat, nrLstat, nrPoll, nrAccess, nrPipe, nrSelect, nrDup2          = 2, 4, 6, 7, 21, 22, 23, 33
	nrPause, nrAlarm, nrFork, nrVfork, nrGetdents, nrRename, nrMkdir, nrRmdir    = 34, 37, 57, 58, 78, 82, 83, 84
	nrCreat, nrLink, nrUnlink, nrSymlink, nrReadlink, nrChmod, nrChown, nrLchown = 85, 86, 87, 88, 89, 90, 92, 94
	nrGetpgrp, nrUtime, nrMknod, nrArchPrctl, nrTime, nrEpollCreate, nrEpollWait = 111, 132, 133, 158, 201, 213, 232
	nrUtimes, nrFutimesat, nrSignalfd, nrEventfd                                 = 235, 261, 282, 284
	nrInotifyInit                                                                = 253
	archSetGS, archSetFS, archGetFS, archGetGS, archGetCpuid                     = 0x1001, 0x1002, 0x1003, 0x1004, 0x1011
)

// syscallArch turns an older form into the one that replaced it (nr and a),
// or serves it.
func (k *Kernel) syscallArch(t *Thread, nr *uint64, a *[6]uint64) (v int64, done bool) {
	cwd := int64(atFDCWD)
	at := uint64(cwd)
	to := func(n uint64, args ...uint64) (int64, bool) {
		*nr, *a = n, [6]uint64{}
		copy(a[:], args)
		return 0, false
	}
	switch *nr {
	case nrClone: // the last two the other way round
		a[3], a[4] = a[4], a[3]
	case nrOpen:
		return to(nrOpenat, at, a[0], a[1], a[2])
	case nrCreat:
		return to(nrOpenat, at, a[0], oCreat|oWRONLY|oTrunc, a[1])
	case nrStat:
		return to(nrNewfstatat, at, a[0], a[1], 0)
	case nrLstat:
		return to(nrNewfstatat, at, a[0], a[1], atSymlinkNofollow)
	case nrAccess:
		return to(nrFaccessat, at, a[0], a[1])
	case nrPipe:
		return to(nrPipe2, a[0], 0)
	case nrRename:
		return to(nrRenameat, at, a[0], at, a[1])
	case nrMkdir:
		return to(nrMkdirat, at, a[0], a[1])
	case nrRmdir:
		return to(nrUnlinkat, at, a[0], atRemovedir)
	case nrUnlink:
		return to(nrUnlinkat, at, a[0], 0)
	case nrLink:
		return to(nrLinkat, at, a[0], at, a[1], 0)
	case nrSymlink:
		return to(nrSymlinkat, a[0], at, a[1])
	case nrReadlink:
		return to(nrReadlinkat, at, a[0], a[1], a[2])
	case nrChmod:
		return to(nrFchmodat, at, a[0], a[1])
	case nrChown:
		return to(nrFchownat, at, a[0], a[1], a[2], 0)
	case nrLchown:
		return to(nrFchownat, at, a[0], a[1], a[2], atSymlinkNofollow)
	case nrMknod:
		return to(nrMknodat, at, a[0], a[1], a[2])
	case nrFork:
		return to(nrClone, sigCHLD)
	case nrVfork:
		return to(nrClone, cloneVM|cloneVfork|sigCHLD)
	case nrGetpgrp:
		return to(nrGetpgid, 0)
	case nrEpollWait:
		return to(nrEpollPwait, a[0], a[1], a[2], a[3], 0, 0)
	case nrInotifyInit:
		return to(nrInotifyInit1, 0)
	case nrEpollCreate:
		if int32(a[0]) <= 0 {
			return -EINVAL, true
		}
		return to(nrEpollCreate1, 0)
	case nrSignalfd:
		return to(nrSignalfd4, a[0], a[1], a[2], 0)
	case nrEventfd:
		return to(nrEventfd2, a[0], 0)
	case nrDup2:
		if a[0], a[1] = uint64(uint32(a[0])), uint64(uint32(a[1])); a[0] == a[1] {
			if !t.p.fds.valid(int(int32(a[0]))) {
				return -EBADF, true
			}
			return int64(a[0]), true
		}
		return to(nrDup3, a[0], a[1], 0)
	case nrGetdents:
		return k.getdents(t, int(int32(a[0])), a[1], uint64(uint32(a[2])), true), true
	case nrPoll:
		d := time.Duration(-1)
		if ms := int32(a[2]); ms >= 0 {
			d = time.Duration(ms) * time.Millisecond
		}
		return k.poll(t, a[0], uint64(uint32(a[1])), d, func(time.Time) {}, 0, 0), true
	case nrSelect:
		return k.sysSelect(t, int(int32(a[0])), a[1], a[2], a[3], a[4]), true
	case nrPause:
		for {
			if woken, _ := k.blockLocked(t, nil, -1); !woken {
				return -EINTR, true
			}
		}
	case nrAlarm:
		_, left := t.p.itimerValue()
		k.armRealLocked(t.p, time.Duration(uint32(a[0]))*time.Second, 0)
		// Rounded as Linux: never 0 while an alarm was pending.
		s := int64((left + time.Second/2) / time.Second)
		if s == 0 && left > 0 {
			s = 1
		}
		return s, true
	case nrTime:
		s := wallNow().Unix()
		if a[0] != 0 {
			var b [8]byte
			put64(b[:], uint64(s))
			if k.copyOutLocked(t.p, a[0], b[:]) != nil {
				return -EFAULT, true
			}
		}
		return s, true
	case nrUtime:
		return k.oldTimes(t, atFDCWD, a[0], a[1], true), true
	case nrUtimes:
		return k.oldTimes(t, atFDCWD, a[0], a[1], false), true
	case nrFutimesat:
		return k.oldTimes(t, int(int32(a[0])), a[1], a[2], false), true
	case nrArchPrctl:
		return k.sysArchPrctl(t, int(int32(a[0])), a[1]), true
	}
	return 0, false
}

// sysSelect: select(2) takes and returns the time in a struct timeval, which
// need not be normalised.
func (k *Kernel) sysSelect(t *Thread, nfds int, r, w, e, tvp uint64) int64 {
	d, left := time.Duration(-1), func(time.Time) {}
	if tvp != 0 {
		var b [16]byte
		if k.copyInLocked(t.p, tvp, b[:]) != nil {
			return -EFAULT
		}
		sec, usec := int64(le64(b[:])), int64(le64(b[8:]))
		if sec += usec / 1e6; sec < 0 || usec < 0 {
			return -EINVAL
		}
		d = time.Duration(min(sec, 1<<32))*time.Second + time.Duration(usec%1e6)*time.Microsecond
		left = func(end time.Time) {
			putTimeval(b[:], max(time.Until(end), 0))
			k.copyOutLocked(t.p, tvp, b[:])
		}
	}
	return k.selectFDs(t, nfds, r, w, e, d, left, 0)
}

// oldTimes serves utime (struct utimbuf: seconds), utimes and futimesat (two
// struct timeval).
func (k *Kernel) oldTimes(t *Thread, dirfd int, path, times uint64, secs bool) int64 {
	if times == 0 {
		return k.setTimes(t, dirfd, path, nil, 0)
	}
	b, n := make([]byte, 32), 32
	if secs {
		n = 16
	}
	if k.copyInLocked(t.p, times, b[:n]) != nil {
		return -EFAULT
	}
	if secs {
		put64(b[16:], le64(b[8:]))
		put64(b[8:], 0)
		return k.setTimes(t, dirfd, path, b, 0)
	}
	for _, o := range []int{8, 24} {
		us := le64(b[o:])
		if us >= 1e6 {
			return -EINVAL
		}
		put64(b[o:], us*1000)
	}
	return k.setTimes(t, dirfd, path, b, 0)
}

func (k *Kernel) sysArchPrctl(t *Thread, op int, v uint64) int64 {
	r := &t.regs
	switch op {
	case archSetFS, archSetGS:
		if v >= userLimit {
			return -EPERM
		}
		if op == archSetFS {
			r.FSBase = v
		} else {
			r.GSBase = v
		}
		return 0
	case archGetFS, archGetGS:
		var b [8]byte
		put64(b[:], r.FSBase)
		if op == archGetGS {
			put64(b[:], r.GSBase)
		}
		if k.copyOutLocked(t.p, v, b[:]) != nil {
			return -EFAULT
		}
		return 0
	case archGetCpuid:
		return 1 // CPUID is not trapped
	}
	return -EINVAL
}
