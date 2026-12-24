package linux

import (
	"fmt"

	"cookie/shim"
)

// /dev/watchdog (misc 10:130) and /dev/watchdog0: the interface of Linux's
// watchdog core (Documentation/watchdog/watchdog-api.rst) over the
// hardware watchdog of the shim. Opening starts the timer, every write and
// WDIOC_KEEPALIVE restart it, and closing stops it only if the last write
// held the character 'V' (magic close); otherwise the machine is reset
// when the time runs out. A watchdog started at boot (cookie.watchdog=)
// keeps its timeout and runs on until it is opened here.
//
// Not provided, as with Linux's i6300esb driver: WDIOC_GETTIMELEFT. Not
// provided although Linux can: pretimeouts (WDIOC_SETPRETIMEOUT fails with
// EOPNOTSUPP, as on a Linux without CONFIG_WATCHDOG_HRTIMER_PRETIMEOUT) and
// /sys/class/watchdog.

const (
	watchdogMajor   = 248 // Linux allocates this one dynamically
	watchdogTimeout = 30  // default, seconds

	wdiocGetSupport    = 0x80285700 // _IOR('W', 0, struct watchdog_info)
	wdiocGetStatus     = 0x80045701
	wdiocGetBootStatus = 0x80045702
	wdiocSetOptions    = 0x80045704
	wdiocKeepalive     = 0x80045705
	wdiocSetTimeout    = 0xc0045706
	wdiocGetTimeout    = 0x80045707
	wdiocSetPretimeout = 0xc0045708
	wdiocGetPretimeout = 0x80045709
	wdiocGetTimeleft   = 0x8004570a

	wdiofCardReset     = 0x20
	wdiofSetTimeout    = 0x80
	wdiofMagicClose    = 0x100
	wdiofKeepalivePing = 0x8000
	wdiosDisableCard   = 1
	wdiosEnableCard    = 2
)

type watchdogDev struct {
	name       string
	max        uint32
	timeout    uint32
	bootStatus uint32
	running    bool // the timer runs
	open       bool
	magic      bool // the last write held a 'V'
	pinged     bool // since the last WDIOC_GETSTATUS
}

func (k *Kernel) openWatchdog() (chardev, int64) {
	if k.watchdog == nil {
		in, ok := shim.WatchdogInfo()
		if !ok {
			return nil, -ENODEV
		}
		d := &watchdogDev{name: in.Name, max: in.Max, timeout: watchdogTimeout}
		if in.Boot != 0 {
			d.timeout, d.running = in.Boot, true
		}
		if in.Expired {
			d.bootStatus = wdiofCardReset
		}
		k.watchdog = d
	}
	d := k.watchdog
	if d.open {
		return nil, -EBUSY
	}
	d.open, d.magic = true, false
	d.start()
	return d, 0
}

func (d *watchdogDev) start() {
	d.running, d.pinged = true, true
	shim.WatchdogStart(d.timeout)
}

func (d *watchdogDev) ping() {
	if d.running {
		d.pinged = true
		shim.WatchdogPing()
	}
}

func (d *watchdogDev) stop() {
	d.running = false
	shim.WatchdogStop()
}

// close is the last close of the description.
func (d *watchdogDev) close(k *Kernel) {
	if d.magic {
		d.stop()
	} else if d.running {
		fmt.Fprintf(k.log, "[linux] watchdog: watchdog0: watchdog did not stop!\n")
		d.ping()
	}
	d.open, d.magic = false, false
}

// stopWatchdog stops the timer for reboot(2), as Linux's i6300esb driver
// does: syncing the disks may take longer than the timeout.
func stopWatchdog() {
	if _, ok := shim.WatchdogInfo(); ok {
		shim.WatchdogStop()
	}
}

func (d *watchdogDev) read(k *Kernel, t *Thread, f *openFile, buf, n uint64) int64 { return -EINVAL }
func (d *watchdogDev) ready() uint32                                               { return epollIn | epollOut }
func (d *watchdogDev) seekable() bool                                              { return false }

func (d *watchdogDev) write(k *Kernel, t *Thread, f *openFile, buf, n uint64) int64 {
	if n == 0 {
		return 0
	}
	d.magic = false
	var b [256]byte
	for off := uint64(0); off < n; {
		c := b[:min(n-off, uint64(len(b)))]
		if k.copyInLocked(t.p, buf+off, c) != nil {
			return -EFAULT
		}
		for _, x := range c {
			d.magic = d.magic || x == 'V'
		}
		off += uint64(len(c))
	}
	d.ping()
	return int64(n)
}

func (d *watchdogDev) ioctl(k *Kernel, t *Thread, f *openFile, cmd uint32, arg uint64) int64 {
	put := func(v uint32) int64 {
		var b [4]byte
		put32(b[:], v)
		if k.copyOutLocked(t.p, arg, b[:]) != nil {
			return -EFAULT
		}
		return 0
	}
	var v uint32
	if cmd == wdiocSetOptions || cmd == wdiocSetTimeout || cmd == wdiocSetPretimeout {
		var b [4]byte
		if k.copyInLocked(t.p, arg, b[:]) != nil {
			return -EFAULT
		}
		v = le32(b[:])
	}
	switch cmd {
	case wdiocGetSupport:
		var b [40]byte // options, firmware_version, identity[32]
		put32(b[:], wdiofSetTimeout|wdiofMagicClose|wdiofKeepalivePing)
		copy(b[8:39], d.name)
		if k.copyOutLocked(t.p, arg, b[:]) != nil {
			return -EFAULT
		}
		return 0
	case wdiocGetStatus:
		s := d.bootStatus
		if d.magic {
			s |= wdiofMagicClose
		}
		if d.pinged {
			s |= wdiofKeepalivePing
		}
		d.pinged = false
		return put(s)
	case wdiocGetBootStatus:
		return put(d.bootStatus)
	case wdiocSetOptions:
		if v&wdiosDisableCard != 0 {
			d.stop()
		}
		if v&wdiosEnableCard != 0 {
			d.start()
		}
		if v&(wdiosDisableCard|wdiosEnableCard) == 0 {
			return -ENOTTY
		}
		return 0
	case wdiocKeepalive:
		d.ping()
		return 0
	case wdiocSetTimeout:
		if v < 1 || v > d.max {
			return -EINVAL
		}
		d.timeout = v
		if d.running {
			d.start()
		}
		return put(v)
	case wdiocGetTimeout:
		return put(d.timeout)
	case wdiocGetPretimeout:
		return put(0)
	case wdiocSetPretimeout, wdiocGetTimeleft:
		return -EOPNOTSUPP
	}
	return -ENOTTY
}
