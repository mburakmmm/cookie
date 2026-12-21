package linux

import "time"

// Interval timers (setitimer/getitimer), M07. ITIMER_REAL counts wall
// time and sends SIGALRM to the process (si_code SI_KERNEL), reloading
// with it_interval; musl's alarm() is setitimer(ITIMER_REAL). The timer
// survives execve and is not inherited by fork, as on Linux; it stops when
// the process exits. ITIMER_VIRTUAL and ITIMER_PROF need per-thread CPU
// time sampling that Cookie does not do yet: they fail with EINVAL rather
// than pretend to run (docs/m07/ABI_STATUS.md).

const (
	itimerReal, itimerVirtual, itimerProf = 0, 1, 2
	nrGetitimer, nrSetitimer              = 102, 103
)

type itimer struct {
	t        *time.Timer
	at       time.Time // next expiry (zero: disarmed)
	interval time.Duration
	gen      uint64 // invalidates a firing that raced with a re-arm
}

func readItimerTV(b []byte) (time.Duration, bool) {
	sec, usec := int64(le64(b)), int64(le64(b[8:]))
	if sec < 0 || usec < 0 || usec >= 1000000 {
		return 0, false
	}
	return time.Duration(sec)*time.Second + time.Duration(usec)*time.Microsecond, true
}

func putTimeval(b []byte, d time.Duration) {
	if d < 0 {
		d = 0
	}
	put64(b, uint64(d/time.Second))
	put64(b[8:], uint64((d%time.Second+time.Microsecond-1)/time.Microsecond))
}

// itimerValue is the current {it_interval, it_value} of p's real timer.
func (p *Process) itimerValue() (interval, value time.Duration) {
	it := &p.itReal
	if it.at.IsZero() {
		return it.interval, 0
	}
	v := time.Until(it.at)
	if v <= 0 {
		v = time.Microsecond // expired, signal not yet generated
	}
	return it.interval, v
}

func (k *Kernel) sysGetitimer(t *Thread, which int, va uint64) int64 {
	if which == itimerVirtual || which == itimerProf {
		return -EINVAL
	}
	if which != itimerReal {
		return -EINVAL
	}
	var b [32]byte
	iv, v := t.p.itimerValue()
	putTimeval(b[0:], iv)
	putTimeval(b[16:], v)
	if k.copyOutLocked(t.p, va, b[:]) != nil {
		return -EFAULT
	}
	return 0
}

func (k *Kernel) sysSetitimer(t *Thread, which int, newVA, oldVA uint64) int64 {
	if which != itimerReal {
		return -EINVAL // VIRTUAL/PROF: not provided (see above)
	}
	var nb [32]byte
	var iv, v time.Duration
	if newVA != 0 {
		if k.copyInLocked(t.p, newVA, nb[:]) != nil {
			return -EFAULT
		}
		var ok1, ok2 bool
		iv, ok1 = readItimerTV(nb[0:])
		v, ok2 = readItimerTV(nb[16:])
		if !ok1 || !ok2 {
			return -EINVAL
		}
	}
	if oldVA != 0 {
		var ob [32]byte
		oiv, ov := t.p.itimerValue()
		putTimeval(ob[0:], oiv)
		putTimeval(ob[16:], ov)
		if k.copyOutLocked(t.p, oldVA, ob[:]) != nil {
			return -EFAULT
		}
	}
	if newVA != 0 {
		k.armRealLocked(t.p, v, iv)
	}
	return 0
}

// armRealLocked (re)arms p's ITIMER_REAL; value 0 disarms it.
func (k *Kernel) armRealLocked(p *Process, value, interval time.Duration) {
	it := &p.itReal
	it.gen++
	if it.t != nil {
		it.t.Stop()
		it.t = nil
	}
	it.interval = interval
	if value == 0 {
		it.at = time.Time{}
		return
	}
	it.at = time.Now().Add(value)
	gen := it.gen
	it.t = time.AfterFunc(value, func() {
		k.mu.Lock()
		defer k.mu.Unlock()
		if it.gen != gen || p.exiting || p.zombie {
			return
		}
		k.sendProcessSignalLocked(p, sigALRM, sigInfo{code: siKernel})
		if it.interval > 0 {
			k.armRealLocked(p, it.interval, it.interval)
		} else {
			it.at, it.t = time.Time{}, nil
		}
	})
}

// stopTimersLocked disarms p's timers (exit).
func (k *Kernel) stopTimersLocked(p *Process) { k.armRealLocked(p, 0, 0) }
