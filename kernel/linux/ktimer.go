package linux

import "time"

// Timers on CLOCK_REALTIME, CLOCK_MONOTONIC and CLOCK_BOOTTIME: timerfd
// (fs/timerfd.c) and POSIX timers (kernel/time/posix-timers.c). Timers on
// the CPU-time clocks and the alarm clocks (which need an RTC alarm) are
// refused with EINVAL.

const (
	nrTimerfdCreate, nrTimerfdSettime, nrTimerfdGettime                             = 85, 86, 87
	nrTimerCreate, nrTimerGettime, nrTimerGetoverrun, nrTimerSettime, nrTimerDelete = 107, 108, 109, 110, 111

	timerAbstime, tfdCancelOnSet          = 1, 2
	sigevSignal, sigevNone, sigevThreadID = 0, 1, 4
	siTimer, siQueue                      = -2, -1
	ptimerMax                             = 1024 // per process (Linux: RLIMIT_SIGPENDING)
	ktimerMinDelay                        = 50 * time.Microsecond
	ECANCELED                             = 125
)

// ktimer is an interval timer on one clock. Periods that pass before it
// runs are counted, not run one by one. k.mu guards it.
type ktimer struct {
	k            *Kernel
	realtime     bool
	armed        bool
	at, interval time.Duration // next expiry on the clock
	t            *time.Timer
	gen          uint64
	fire         func(n uint64)
}

func timerClock(clk int) (realtime, ok bool) { return clk == 0, clk == 0 || clk == 1 || clk == 7 }

func (c *ktimer) now() time.Duration {
	if c.realtime {
		return time.Duration(wallNow().UnixNano())
	}
	return time.Since(bootTime)
}

func (c *ktimer) stop() {
	c.gen++
	c.armed = false
	if c.t != nil {
		c.t.Stop()
	}
	delete(c.k.rtTimers, c)
}

func (c *ktimer) set(value, interval time.Duration, abs bool) {
	c.stop()
	c.interval = interval
	if value == 0 {
		return
	}
	if !abs {
		value += c.now()
	}
	c.at, c.armed = value, true
	if c.realtime {
		if c.k.rtTimers == nil {
			c.k.rtTimers = map[*ktimer]bool{}
		}
		c.k.rtTimers[c] = true
	}
	c.arm()
}

func (c *ktimer) arm() {
	c.gen++
	gen := c.gen
	if c.t != nil {
		c.t.Stop()
	}
	c.t = time.AfterFunc(max(c.at-c.now(), ktimerMinDelay), func() {
		c.k.mu.Lock()
		defer c.k.mu.Unlock()
		if c.gen == gen && c.armed {
			c.expire()
		}
	})
}

func (c *ktimer) expire() {
	late := c.now() - c.at
	if late < 0 { // the clock was set or slewed meanwhile
		c.arm()
		return
	}
	n := uint64(1)
	if c.interval > 0 {
		n += uint64(late / c.interval)
		c.at += time.Duration(n) * c.interval
		c.arm()
	} else {
		c.stop()
	}
	c.fire(n)
}

// timersClockSetLocked: CLOCK_REALTIME was set.
func (k *Kernel) timersClockSetLocked() {
	for c := range k.rtTimers {
		c.arm()
	}
	for f := range k.cancelOnSet {
		f.tfd.canceled = true
		k.fileChangedLocked(f)
	}
}

func (c *ktimer) spec() (b [32]byte) {
	left := time.Duration(0)
	if c.armed {
		left = max(c.at-c.now(), 1)
	}
	put64(b[0:], uint64(c.interval/time.Second))
	put64(b[8:], uint64(c.interval%time.Second))
	put64(b[16:], uint64(left/time.Second))
	put64(b[24:], uint64(left%time.Second))
	return b
}

func (k *Kernel) readItimerspec(p *Process, va uint64) (interval, value time.Duration, e int64) {
	if interval, e = readTimespec(k, p, va); e == 0 {
		value, e = readTimespec(k, p, va+16)
	}
	return
}

// --- timerfd ---------------------------------------------------------------

type timerfd struct {
	ktimer
	ticks    uint64
	cancel   bool // TFD_TIMER_CANCEL_ON_SET
	canceled bool
}

func (k *Kernel) sysTimerfdCreate(t *Thread, clk, flags int) int64 {
	rt, ok := timerClock(clk)
	if !ok || flags&^(oCloexec|oNonblock) != 0 {
		return -EINVAL
	}
	f := &openFile{k: k, kind: fileTimerfd, flags: oRDWR | flags&oNonblock, tfd: &timerfd{}}
	f.tfd.ktimer = ktimer{k: k, realtime: rt, fire: func(n uint64) {
		f.tfd.ticks += n
		k.fileChangedLocked(f)
	}}
	return t.p.fds.install(f, flags&oCloexec != 0)
}

func (k *Kernel) timerfdOf(t *Thread, fd int) (*openFile, int64) {
	e := t.p.fds.fd[fd]
	if e == nil {
		return nil, -EBADF
	}
	if e.f.kind != fileTimerfd {
		return nil, -EINVAL
	}
	return e.f, 0
}

func (k *Kernel) sysTimerfdSettime(t *Thread, fd, flags int, newVA, oldVA uint64) int64 {
	iv, v, e := k.readItimerspec(t.p, newVA)
	if e != 0 {
		return e
	}
	if flags&^(timerAbstime|tfdCancelOnSet) != 0 {
		return -EINVAL
	}
	f, e := k.timerfdOf(t, fd)
	if e != 0 {
		return e
	}
	d := f.tfd
	old := d.spec()
	d.ticks, d.canceled = 0, false
	d.cancel = d.realtime && flags&(timerAbstime|tfdCancelOnSet) == timerAbstime|tfdCancelOnSet
	if d.cancel {
		if k.cancelOnSet == nil {
			k.cancelOnSet = map[*openFile]bool{}
		}
		k.cancelOnSet[f] = true
	} else {
		delete(k.cancelOnSet, f)
	}
	d.set(v, iv, flags&timerAbstime != 0)
	if oldVA != 0 && k.copyOutLocked(t.p, oldVA, old[:]) != nil {
		return -EFAULT
	}
	return 0
}

func (k *Kernel) sysTimerfdGettime(t *Thread, fd int, va uint64) int64 {
	f, e := k.timerfdOf(t, fd)
	if e != 0 {
		return e
	}
	b := f.tfd.spec()
	if k.copyOutLocked(t.p, va, b[:]) != nil {
		return -EFAULT
	}
	return 0
}

func (k *Kernel) timerfdRead(t *Thread, f *openFile, buf, n uint64) int64 {
	if n < 8 {
		return -EINVAL
	}
	d, orig := f.tfd, t.regs.X[0]
	for d.ticks == 0 && !d.canceled {
		if f.flags&oNonblock != 0 {
			return -EAGAIN
		}
		if woken, _ := k.blockLocked(t, k.fdChange, -1); !woken {
			return k.restartOrEINTR(t, true, orig)
		}
	}
	if d.canceled {
		d.canceled, d.ticks = false, 0
		return -ECANCELED
	}
	var b [8]byte
	put64(b[:], d.ticks)
	if k.copyOutLocked(t.p, buf, b[:]) != nil {
		return -EFAULT
	}
	d.ticks = 0
	return 8
}

// --- POSIX timers ----------------------------------------------------------

type ptimer struct {
	ktimer
	id          int
	notify, sig int
	tid         int // SIGEV_THREAD_ID
	val         uint64
	queued      bool // its signal is pending: later expiries only count
	over, last  uint64
}

func (k *Kernel) sysTimerCreate(t *Thread, clk int, evVA, idVA uint64) int64 {
	rt, ok := timerClock(clk)
	if !ok {
		return -EINVAL
	}
	p := t.p
	tm := &ptimer{notify: sigevSignal, sig: sigALRM}
	for p.ptimers[tm.id] != nil {
		tm.id++
	}
	if tm.id >= ptimerMax {
		return -EAGAIN
	}
	tm.val = uint64(tm.id)
	if evVA != 0 {
		var b [64]byte
		if k.copyInLocked(p, evVA, b[:]) != nil {
			return -EFAULT
		}
		tm.val, tm.sig, tm.notify = le64(b[:]), int(int32(le32(b[8:]))), int(int32(le32(b[12:])))
		switch tm.notify {
		case sigevThreadID:
			tm.tid = int(int32(le32(b[16:])))
			if p.threads[tm.tid] == nil {
				return -EINVAL
			}
		case sigevSignal, sigevNone, 2: // (SIGEV_THREAD: to the kernel a plain signal)
		default:
			return -EINVAL
		}
		if tm.notify != sigevNone && (tm.sig < 1 || tm.sig > nsig) {
			return -EINVAL
		}
	}
	tm.ktimer = ktimer{k: k, realtime: rt, fire: func(n uint64) { k.ptimerFired(p, tm, n) }}
	var b [4]byte
	put32(b[:], uint32(tm.id))
	if k.copyOutLocked(p, idVA, b[:]) != nil {
		return -EFAULT
	}
	if p.ptimers == nil {
		p.ptimers = map[int]*ptimer{}
	}
	p.ptimers[tm.id] = tm
	return 0
}

func (k *Kernel) ptimerFired(p *Process, tm *ptimer, n uint64) {
	if tm.notify == sigevNone || p.exiting || p.zombie {
		return
	}
	if tm.queued {
		tm.over += n
		return
	}
	tm.over = n - 1
	info := sigInfo{code: siTimer, pid: tm.id, val: tm.val, tm: tm}
	if tm.notify == sigevThreadID {
		o := p.threads[tm.tid]
		if o == nil {
			return
		}
		had := o.pending&bit(tm.sig) != 0
		k.sendThreadSignalLocked(o, tm.sig, info)
		tm.queued = o.pending&bit(tm.sig) != 0 && (!had || tm.sig >= sigRTMIN)
		return
	}
	had := p.pending&bit(tm.sig) != 0
	k.sendProcessSignalLocked(p, tm.sig, info)
	tm.queued = p.pending&bit(tm.sig) != 0 && (!had || tm.sig >= sigRTMIN)
}

func (k *Kernel) sysTimerSettime(t *Thread, id, flags int, newVA, oldVA uint64) int64 {
	if newVA == 0 {
		return -EINVAL
	}
	iv, v, e := k.readItimerspec(t.p, newVA)
	if e != 0 {
		return e
	}
	tm := t.p.ptimers[id]
	if tm == nil {
		return -EINVAL
	}
	old := tm.spec()
	tm.over, tm.last = 0, 0
	tm.set(v, iv, flags&timerAbstime != 0)
	if oldVA != 0 && k.copyOutLocked(t.p, oldVA, old[:]) != nil {
		return -EFAULT
	}
	return 0
}

func (k *Kernel) sysTimerGettime(t *Thread, id int, va uint64) int64 {
	tm := t.p.ptimers[id]
	if tm == nil {
		return -EINVAL
	}
	b := tm.spec()
	if k.copyOutLocked(t.p, va, b[:]) != nil {
		return -EFAULT
	}
	return 0
}

func (k *Kernel) sysTimerGetoverrun(t *Thread, id int) int64 {
	tm := t.p.ptimers[id]
	if tm == nil {
		return -EINVAL
	}
	return int64(min(tm.last, 1<<31-1)) // DELAYTIMER_MAX
}

func (k *Kernel) sysTimerDelete(t *Thread, id int) int64 {
	tm := t.p.ptimers[id]
	if tm == nil {
		return -EINVAL
	}
	tm.stop()
	delete(t.p.ptimers, id)
	return 0
}

// stopPtimersLocked removes the timers of p (exit, exec).
func (k *Kernel) stopPtimersLocked(p *Process) {
	for _, tm := range p.ptimers {
		tm.stop()
	}
	p.ptimers = nil
}
