package linux

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"cookie/shim"
)

// Sleeping, as Linux does it without the firmware's help ("s2idle"): writing
// "mem" or "freeze" to /sys/power/state writes back the disks, keeps every
// thread of every program where it is, puts out the screen's light, and
// comes back when a key is pressed, a lid opened, or the clock's alarm
// (/sys/class/rtc/rtc0/wakealarm) is due. The machine draws less because
// nothing runs on it; its devices stay as they are, so that nothing has to
// be set up again. The firmware's own states (S3, S4) are not used: after
// S3 a graphics chip must be set up anew, which only its own driver can.
//
// Unlike on Linux, CLOCK_MONOTONIC goes on during it, as CLOCK_BOOTTIME
// does: what was to wait for some time has waited when the machine wakes.

type sleep struct {
	by        *Thread // who asked; nil: awake
	why       string  // it ended; "": it has not
	done, bad int
	alarm     time.Time
	timer     *time.Timer
}

func (k *Kernel) sysPower() *inode {
	count := func(n *int) *inode {
		return k.dynFile(func(*Kernel, *Process) string { return strconv.Itoa(*n) + "\n" }, 0444)
	}
	same := k.sysctl(func(*Kernel, *Process) string { return "[s2idle]\n" }, func(k *Kernel, t *Thread, b []byte) int64 {
		if strings.TrimSpace(string(b)) != "s2idle" {
			return -EINVAL
		}
		return int64(len(b))
	})
	return k.staticDir(map[string]*inode{
		"state":     k.sysctl(func(*Kernel, *Process) string { return "freeze mem\n" }, sleepNow),
		"mem_sleep": same,
		"suspend_stats": k.staticDir(map[string]*inode{"success": count(&k.sleep.done), "fail": count(&k.sleep.bad),
			"last_wakeup": k.dynFile(func(k *Kernel, _ *Process) string { return k.sleep.why + "\n" }, 0444)}),
	})
}

func sleepNow(k *Kernel, t *Thread, b []byte) int64 {
	switch strings.TrimSpace(string(b)) {
	case "mem", "freeze":
	default:
		return -EINVAL
	}
	s := &k.sleep
	if s.by != nil {
		return -EBUSY
	}
	if k.syncAll() != 0 {
		s.bad++
		return -EIO
	}
	s.by, s.why = t, ""
	k.asleep.Store(true)
	for _, p := range k.procs { // who runs, stops at the next trap; who waits, when that ends
		for _, o := range p.threads {
			if o != t {
				shim.Kick(o.task)
			}
		}
	}
	k.darken(true)
	from := time.Now()
	fmt.Fprintf(k.log, "[linux] sleep: begins\n")
	for s.why == "" && !t.p.exiting {
		if d := k.watchdog; d != nil && d.running { // nobody else can feed it now
			shim.WatchdogPing()
			after := time.AfterFunc(time.Duration(max(d.timeout, 3))*time.Second/3, func() {
				k.mu.Lock()
				k.changedLocked()
				k.mu.Unlock()
			})
			k.waitq.Wait()
			after.Stop()
			continue
		}
		k.waitq.Wait()
	}
	k.darken(false)
	s.by = nil
	s.done++
	k.asleep.Store(false)
	k.changedLocked()
	fmt.Fprintf(k.log, "[linux] sleep: over after %.1f s: %s\n", time.Since(from).Seconds(), s.why)
	return int64(len(b))
}

// held: t is to stay in the kernel while the machine sleeps.
func (k *Kernel) held(t *Thread) bool { return k.sleep.by != nil && k.sleep.by != t }

// wakeLocked ends the sleep, if there is one.
func (k *Kernel) wakeLocked(why string) {
	if s := &k.sleep; s.by != nil && s.why == "" {
		s.why = why
		k.changedLocked()
	}
}

// wakes: this event of an input device ends the sleep: a key or button that
// goes down, a lid that opens.
func wakes(typ, code uint16, value int32) bool {
	return typ == evKey && value == 1 || typ == evSw && code == 0 && value == 0
}

// --- the clock's alarm -------------------------------------------------------------

// AddClock makes the clock that runs while the machine is off known.
func (k *Kernel) AddClock() {
	k.ttyDevices()
	if _, ok := shim.RTCRead(); !ok {
		return
	}
	now := func(f string) func() string {
		return func() string {
			s, _ := shim.RTCRead()
			return time.Unix(int64(s), 0).UTC().Format(f)
		}
	}
	k.AddDevice(SysDevice{Path: []string{"platform", "rtc", "rtc", "rtc0"}, Class: "rtc", Env: []string{fmt.Sprintf("MAJOR=%d", rtcMajor), "MINOR=0", "DEVNAME=rtc0"},
		Attrs: map[string]string{"dev": fmt.Sprintf("%d:0", rtcMajor), "name": "cookie", "hctosys": "1"},
		Live: map[string]func() string{"date": now("2006-01-02"), "time": now("15:04:05"),
			"since_epoch": func() string { s, _ := shim.RTCRead(); return strconv.FormatUint(uint64(s), 10) },
			"wakealarm": func() string {
				if a := k.sleep.alarm; !a.IsZero() {
					return strconv.FormatInt(a.Unix(), 10)
				}
				return sysEmpty
			}},
		Store: map[string]func(string) int64{"wakealarm": k.setAlarm}})
}

// setAlarm takes what Linux's file does: seconds since 1970, "+" seconds from
// now, "+=" seconds after the one that is set. A time that is over takes the
// alarm back.
func (k *Kernel) setAlarm(v string) int64 {
	s, now := &k.sleep, wallNow()
	later, again := strings.HasPrefix(v, "+"), strings.HasPrefix(v, "+=")
	n, err := strconv.ParseInt(strings.TrimLeft(v, "+="), 0, 64)
	if err != nil {
		return -EINVAL
	}
	at := time.Unix(n, 0)
	switch {
	case again && s.alarm.IsZero():
		return -EINVAL
	case again:
		at = s.alarm.Add(time.Duration(n) * time.Second)
	case later:
		at = time.Unix(now.Unix()+n, 0)
	}
	if at.After(now) && !s.alarm.IsZero() && !again {
		return -EBUSY
	}
	if s.timer != nil {
		s.timer.Stop()
	}
	s.alarm = time.Time{}
	if at.After(now) {
		s.alarm = at
		s.timer = time.AfterFunc(at.Sub(now), func() {
			k.mu.Lock()
			defer k.mu.Unlock()
			if s.alarm == at {
				s.alarm = time.Time{}
				k.wakeLocked("the clock's alarm")
			}
		})
	}
	return 0
}
