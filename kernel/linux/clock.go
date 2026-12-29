package linux

import (
	"sync"
	"time"
)

// The settable wall clock (CLOCK_REALTIME) of Linux processes.
//
// The runtime's own clock (the shim's PL031 epoch plus the generic timer)
// is never changed; user-visible wall time is that clock plus an offset
// kept here. settimeofday/clock_settime step the offset; adjtimex adds a
// frequency correction and slews an offset at up to 500 ppm (Linux's
// adjtime rate, MAX_TICKADJ). The Linux NTP PLL/FLL loop is reduced to
// that slew: an ADJ_OFFSET in PLL mode is absorbed linearly at 500 ppm
// rather than with the loop's time constant (reported in the M07R
// report). Every wall-clock reader goes through wallNow.

const (
	maxFreq      = 500 << 16         // MAXFREQ_SCALED: 500 ppm in 2^-16 ppm units
	slewPPM      = 500               // MAX_TICKADJ: 500 us of correction per second
	maxPhase     = 500_000_000       // MAXPHASE: 0.5 s (ADJ_OFFSET is clamped to it)
	ntpPhaseLim  = 16_000_000        // NTP_PHASE_LIMIT in us: maxerror beyond it is unsynchronised
	staPLL       = 0x0001            // STA_PLL
	staUnsync    = 0x0040            // STA_UNSYNC
	staNano      = 0x2000            // STA_NANO
	staRO        = 0xff00 &^ staNano // read-only status bits (PPS, clock errors, mode)
	timeOK       = 0
	timeError    = 5
	settodSecMax = (1<<63 - 1) / 1_000_000_000 / 2 // TIME_SETTOD_SEC_MAX (well past year 2262 guard)
)

var wall = struct {
	sync.Mutex
	off       time.Duration // added to the runtime clock
	last      time.Time     // when off was last advanced (monotonic)
	freq      int64         // 2^-16 ppm
	slew      time.Duration // offset still to be slewed (adjtime / PLL offset)
	pll       bool          // the slew came from an ADJ_OFFSET in PLL mode (reported as offset)
	status    int32
	maxerror  int64 // us
	esterror  int64 // us
	constant  int64
	tai       int32
	maxerrAt  time.Time
	tzMinutes int32 // sys_tz
	tzDST     int32
	tzSet     bool // the first tz-only settimeofday warps the clock (persistent clock in local time)
}{status: staUnsync, maxerror: ntpPhaseLim, esterror: ntpPhaseLim}

// advance moves off forward to now (frequency correction and slew).
func advanceLocked(now time.Time) {
	if wall.last.IsZero() {
		wall.last, wall.maxerrAt = now, now
		return
	}
	el := now.Sub(wall.last)
	if el <= 0 {
		return
	}
	wall.last = now
	wall.off += time.Duration(int64(el) / 1_000_000 * wall.freq >> 16)
	if wall.slew != 0 {
		step := el * slewPPM / 1_000_000
		if wall.slew > 0 {
			step = min(step, wall.slew)
		} else {
			step = -min(step, -wall.slew)
		}
		wall.off += step
		wall.slew -= step
	}
	// maxerror grows by 500 us/s until the clock counts as unsynchronised.
	if s := now.Sub(wall.maxerrAt) / time.Second; s > 0 {
		wall.maxerrAt = wall.maxerrAt.Add(s * time.Second)
		wall.maxerror += int64(s) * slewPPM
		if wall.maxerror > ntpPhaseLim {
			wall.maxerror = ntpPhaseLim
			wall.status |= staUnsync
		}
	}
}

// wallNow is CLOCK_REALTIME for Linux processes (and file timestamps).
// Its monotonic reading still comes from the runtime clock, so durations
// between wallNow values are unaffected by clock steps.
func wallNow() time.Time {
	now := time.Now()
	wall.Lock()
	advanceLocked(now)
	vdsoWallLocked()
	off := wall.off
	wall.Unlock()
	return now.Add(off)
}

// setWall steps CLOCK_REALTIME to t: the NTP state is cleared, as
// do_settimeofday64 (TK_CLEAR_NTP). Absolute realtime waits re-evaluate.
func (k *Kernel) setWallLocked(t time.Time) {
	now := time.Now()
	wall.Lock()
	advanceLocked(now)
	wall.off = t.Sub(now.Round(0))
	wall.slew, wall.pll = 0, false
	wall.status |= staUnsync
	wall.maxerror, wall.esterror = ntpPhaseLim, ntpPhaseLim
	wall.maxerrAt = now
	vdsoWallLocked()
	wall.Unlock()
	k.clockWasSetLocked()
}

// clockWasSetLocked wakes every wait so absolute CLOCK_REALTIME sleeps
// recompute their deadline (Linux clock_was_set).
func (k *Kernel) clockWasSetLocked() {
	close(k.realtimeSet)
	k.realtimeSet = make(chan struct{})
	k.futexClockSetLocked()
	k.timersClockSetLocked()
	k.anyChangedLocked()
}

// validSettod: a new wall time must be valid and not before the boot
// (CLOCK_REALTIME may not go below CLOCK_MONOTONIC: do_settimeofday64).
func validSettod(sec, nsec int64) bool {
	if sec < 0 || nsec < 0 || nsec >= 1_000_000_000 || sec >= settodSecMax {
		return false
	}
	return time.Duration(sec)*time.Second+time.Duration(nsec) >= time.Since(bootTime)
}

func (k *Kernel) sysClockSettime(t *Thread, clk int, ts uint64) int64 {
	if clk != 0 { // only CLOCK_REALTIME is settable
		return -EINVAL
	}
	var b [16]byte
	if k.copyInLocked(t.p, ts, b[:]) != nil {
		return -EFAULT
	}
	if !t.cred.can(capSysTime) {
		return -EPERM // CAP_SYS_TIME
	}
	sec, nsec := int64(le64(b[:])), int64(le64(b[8:]))
	if !validSettod(sec, nsec) {
		return -EINVAL
	}
	k.setWallLocked(time.Unix(sec, nsec))
	return 0
}

func (k *Kernel) sysGettimeofday(t *Thread, tv, tz uint64) int64 {
	if tv != 0 {
		n := wallNow()
		var b [16]byte
		put64(b[:], uint64(n.Unix()))
		put64(b[8:], uint64(n.Nanosecond()/1000))
		if k.copyOutLocked(t.p, tv, b[:]) != nil {
			return -EFAULT
		}
	}
	if tz != 0 {
		var b [8]byte
		wall.Lock()
		put32(b[:], uint32(wall.tzMinutes))
		put32(b[4:], uint32(wall.tzDST))
		wall.Unlock()
		if k.copyOutLocked(t.p, tz, b[:]) != nil {
			return -EFAULT
		}
	}
	return 0
}

// settimeofday: tv steps the clock; tz sets sys_tz. The first call that
// sets only tz warps the clock by tz_minuteswest (a persistent clock kept
// in local time, as Linux timekeeping_warp_clock); hwclock --utc passes 0.
func (k *Kernel) sysSettimeofday(t *Thread, tv, tz uint64) int64 {
	var tvb [16]byte
	var tzb [8]byte
	if tv != 0 && k.copyInLocked(t.p, tv, tvb[:]) != nil {
		return -EFAULT
	}
	if tz != 0 && k.copyInLocked(t.p, tz, tzb[:]) != nil {
		return -EFAULT
	}
	sec, usec := int64(le64(tvb[:])), int64(le64(tvb[8:]))
	if tv != 0 && (usec < 0 || usec >= 1_000_000 || !validSettod(sec, usec*1000)) {
		return -EINVAL
	}
	mins := int32(le32(tzb[:]))
	if tz != 0 && (mins < -15*60 || mins > 15*60) {
		return -EINVAL
	}
	if !t.cred.can(capSysTime) {
		return -EPERM
	}
	if tz != 0 {
		wall.Lock()
		first := !wall.tzSet
		wall.tzMinutes, wall.tzDST, wall.tzSet = mins, int32(le32(tzb[4:])), true
		wall.Unlock()
		if first && tv == 0 && mins != 0 {
			k.setWallLocked(wallNow().Add(time.Duration(mins) * time.Minute))
		}
	}
	if tv != 0 {
		k.setWallLocked(time.Unix(sec, usec*1000))
	}
	return 0
}

// struct timex (arm64, 208 bytes) field offsets.
const (
	txModes, txOffset, txFreq, txMaxerror, txEsterror, txStatus = 0, 8, 16, 24, 32, 40
	txConstant, txPrecision, txTolerance, txTimeSec, txTimeUsec = 48, 56, 64, 72, 80
	txTick, txTai, timexSize                                    = 88, 160, 208

	adjOffset, adjFrequency, adjMaxerror, adjEsterror = 0x0001, 0x0002, 0x0004, 0x0008
	adjStatus, adjTimeconst, adjTai, adjSetoffset     = 0x0010, 0x0020, 0x0080, 0x0100
	adjMicro, adjNano, adjTick                        = 0x1000, 0x2000, 0x4000
	adjOffsetSingleshot, adjOffsetSSRead              = 0x8001, 0xa001
	tickUsec                                          = 10000 // USER_HZ 100
)

func (k *Kernel) sysAdjtimex(t *Thread, buf uint64) int64 {
	return k.clockAdjtime(t, 0, buf)
}

// clock_adjtime / adjtimex: CLOCK_REALTIME only.
func (k *Kernel) clockAdjtime(t *Thread, clk int, buf uint64) int64 {
	if clk != 0 {
		return -EOPNOTSUPP
	}
	b := make([]byte, timexSize)
	if k.copyInLocked(t.p, buf, b) != nil {
		return -EFAULT
	}
	modes := le32(b[txModes:])
	if modes != 0 && modes != adjOffsetSSRead && !t.cred.can(capSysTime) {
		return -EPERM
	}
	sgn := func(off int) int64 { return int64(le64(b[off:])) }
	if modes&adjTick != 0 && (sgn(txTick) < 9*tickUsec/10 || sgn(txTick) > 11*tickUsec/10) {
		return -EINVAL
	}
	if modes&adjTick != 0 && sgn(txTick) != tickUsec {
		return -EINVAL // only the nominal tick: a changed tick length is not provided
	}
	if modes&adjSetoffset != 0 {
		sec, sub := sgn(txTimeSec), sgn(txTimeUsec)
		lim := int64(1_000_000)
		if modes&adjNano != 0 {
			lim = 1_000_000_000
		}
		if sub < 0 || sub >= lim {
			return -EINVAL
		}
		d := time.Duration(sec) * time.Second
		if modes&adjNano != 0 {
			d += time.Duration(sub)
		} else {
			d += time.Duration(sub) * time.Microsecond
		}
		n := wallNow().Add(d)
		if !validSettod(n.Unix(), int64(n.Nanosecond())) {
			return -EINVAL
		}
		k.setWallLocked(n)
	}
	now := time.Now()
	wall.Lock()
	advanceLocked(now)
	if modes == adjOffsetSingleshot { // adjtime(3): slew offset us at 500 ppm; returns the old remainder
		old := wall.slew
		wall.slew, wall.pll = time.Duration(sgn(txOffset))*time.Microsecond, false
		put64(b[txOffset:], uint64(int64(old/time.Microsecond)))
	} else if modes == adjOffsetSSRead {
		put64(b[txOffset:], uint64(int64(wall.slew/time.Microsecond)))
	} else {
		if modes&adjStatus != 0 {
			wall.status = wall.status&staRO | int32(le32(b[txStatus:]))&^staRO
		}
		if modes&adjNano != 0 {
			wall.status |= staNano
		}
		if modes&adjMicro != 0 {
			wall.status &^= staNano
		}
		if modes&adjFrequency != 0 {
			wall.freq = max(-maxFreq, min(maxFreq, sgn(txFreq)))
		}
		if modes&adjMaxerror != 0 {
			wall.maxerror, wall.maxerrAt = max(0, min(ntpPhaseLim, sgn(txMaxerror))), now
		}
		if modes&adjEsterror != 0 {
			wall.esterror = max(0, min(ntpPhaseLim, sgn(txEsterror)))
		}
		if modes&adjTimeconst != 0 {
			wall.constant = max(0, min(10, sgn(txConstant)))
		}
		if modes&adjTai != 0 && sgn(txConstant) >= 0 {
			wall.tai = int32(sgn(txConstant))
		}
		if modes&adjOffset != 0 && wall.status&staPLL != 0 {
			o := sgn(txOffset)
			if wall.status&staNano == 0 {
				o *= 1000
			}
			o = max(-maxPhase, min(maxPhase, o))
			wall.slew, wall.pll = time.Duration(o), true
		}
		off := int64(0)
		if wall.pll {
			off = int64(wall.slew)
			if wall.status&staNano == 0 {
				off /= 1000
			}
		}
		put64(b[txOffset:], uint64(off))
	}
	put64(b[txFreq:], uint64(wall.freq))
	put64(b[txMaxerror:], uint64(wall.maxerror))
	put64(b[txEsterror:], uint64(wall.esterror))
	put32(b[txStatus:], uint32(wall.status))
	put64(b[txConstant:], uint64(wall.constant))
	put64(b[txPrecision:], 1) // time_precision: 1 us
	put64(b[txTolerance:], uint64(maxFreq))
	cur := now.Add(wall.off)
	sub := int64(cur.Nanosecond() / 1000)
	if wall.status&staNano != 0 {
		sub = int64(cur.Nanosecond())
	}
	put64(b[txTimeSec:], uint64(cur.Unix()))
	put64(b[txTimeUsec:], uint64(sub))
	put64(b[txTick:], tickUsec)
	put32(b[txTai:], uint32(wall.tai))
	state := int64(timeOK)
	if wall.status&staUnsync != 0 {
		state = timeError
	}
	wall.Unlock()
	if k.copyOutLocked(t.p, buf, b) != nil {
		return -EFAULT
	}
	return state
}
