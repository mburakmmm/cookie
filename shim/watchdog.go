package shim

import (
	"cookie/platform/amdfch"
	"cookie/platform/i6300esb"
)

// The hardware watchdog (M08H). The boot argument cookie.watchdog=N starts
// it before the Go runtime does, and from then on nothing in the kernel
// restarts it: if user space has not taken it over (/dev/watchdog) within
// N seconds, the hardware resets the machine, whatever the kernel is doing.
// With a one-shot boot entry (UEFI BootNext) the firmware then starts the
// previous kernel.

var (
	wdt        i6300esb.Dev // Reg is 0 without a device
	wdtAMD     amdfch.Dev   // 0: none
	wdtMax     uint32       // longest timeout, seconds; 0: no watchdog
	wdtExpired bool         // the watchdog caused the last reset
	wdtBoot    uint32       // cookie.watchdog=, seconds; 0: not started at boot
)

// watchdogInit finds the device and stops it.
//
//go:nosplit
func watchdogInit() {
	for i := 0; i < nPCI; i++ {
		f := pciAt(i)
		if f.ID() == amdfch.ID && f.Read8(8) >= amdfch.Revision {
			pciTaken[i&(maxPCI-1)] = watchdogAMD()
			return
		}
		if f.ID() != i6300esb.ID {
			continue
		}
		pciPath(f)
		pa, _, ok := pciHost.BAR(*f, 0)
		if !ok {
			logs("i6300esb: no usable address for BAR 0")
			return
		}
		reg, ok := mapDevice(uintptr(pa), 16)
		if !ok {
			return
		}
		f.Start(false)
		wdt, wdtMax = i6300esb.Dev{Cfg: f.Cfg, Reg: reg}, i6300esb.MaxTimeout
		if wdtExpired = wdt.Init(); wdtExpired {
			logs("i6300esb watchdog; it caused the last reset")
		} else {
			logs("i6300esb watchdog")
		}
		return
	}
}

// watchdogAMD sets up the one in AMD's chipset.
//
//go:nosplit
func watchdogAMD() bool {
	reg, ok := mapDevice(amdfch.Base, amdfch.Size)
	if !ok {
		return false
	}
	d := amdfch.Dev(reg)
	if wdtExpired, ok = d.Init(); !ok {
		logs("amdfch: the chipset's watchdog does not answer")
		return false
	}
	wdtAMD, wdtMax = d, amdfch.MaxTimeout
	if wdtExpired {
		logs("amdfch watchdog; it caused the last reset")
	} else {
		logs("amdfch watchdog")
	}
	return true
}

// The two devices, as one. The caller holds the lock, or is alone (boot).
//
//go:nosplit
func wdtStart(sec uint32) {
	if wdtAMD != 0 {
		wdtAMD.Start(sec)
	} else {
		wdt.Start(sec)
	}
}

//go:nosplit
func wdtPing() {
	if wdtAMD != 0 {
		wdtAMD.Ping()
	} else {
		wdt.Ping()
	}
}

//go:nosplit
func wdtStop() {
	if wdtAMD != 0 {
		wdtAMD.Stop()
	} else {
		wdt.Stop()
	}
}

// watchdogBoot starts the watchdog for cookie.watchdog=sec.
//
//go:nosplit
func watchdogBoot(sec int64) {
	switch {
	case sec == 0: // for init: leave it alone
	case sec < 1 || sec > i6300esb.MaxTimeout:
		logs("cookie.watchdog=: want 1 to 2046 seconds; NOT started")
	case wdtMax == 0:
		logs("cookie.watchdog=: no watchdog device; NOT started")
	default:
		wdtBoot = uint32(sec)
		wdtStart(wdtBoot)
		logDec("watchdog started, seconds=", uint64(sec))
	}
}

// Watchdog describes the machine's watchdog.
type Watchdog struct {
	Name    string
	Driver  string
	Max     uint32 // longest timeout, seconds
	Expired bool   // it caused the last reset
	Boot    uint32 // it was started at boot with this timeout; 0: not
}

// WatchdogInfo returns the machine's watchdog; false: it has none.
func WatchdogInfo() (Watchdog, bool) {
	name, driver := "i6300ESB timer", "i6300esb"
	if wdtAMD != 0 {
		name, driver = "SP5100 TCO timer", "amdfch" // what Linux calls it
	}
	return Watchdog{name, driver, wdtMax, wdtExpired, wdtBoot}, wdtMax != 0
}

// WatchdogStart starts the timer, or restarts it with a new timeout
// (1..Max seconds). Only with a device present, as the next two.
//
//go:nosplit
func WatchdogStart(sec uint32) { d := apiLock(); wdtStart(sec); apiUnlock(d) }

// WatchdogPing restarts the running timer.
//
//go:nosplit
func WatchdogPing() { d := apiLock(); wdtPing(); apiUnlock(d) }

// WatchdogStop stops the timer.
//
//go:nosplit
func WatchdogStop() { d := apiLock(); wdtStop(); apiUnlock(d) }
