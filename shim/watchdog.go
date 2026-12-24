package shim

import (
	"cookie/arch/arm64"
	"cookie/platform/fdt"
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
	wdtExpired bool         // the watchdog caused the last reset
	wdtBoot    uint32       // cookie.watchdog=, seconds; 0: not started at boot
)

// watchdogInit finds the device and stops it.
//
//go:nosplit
func watchdogInit(blob fdt.Blob) {
	ecam, bus, cpu, size, ok := i6300esb.Window(blob)
	if !ok {
		return
	}
	for slot := uintptr(0); slot < 32; slot++ {
		cfg, ok := mapDevice(uintptr(ecam)+slot<<15, arm64.PageSize)
		if !ok {
			return
		}
		if arm64.MMIORead32(cfg) != i6300esb.ID {
			continue
		}
		pa, ok := i6300esb.BAR(cfg, bus, cpu, size)
		if !ok {
			logs("i6300esb: no usable address for BAR 0")
			return
		}
		reg, ok := mapDevice(uintptr(pa), 16)
		if !ok {
			return
		}
		wdt = i6300esb.Dev{Cfg: cfg, Reg: reg}
		if wdtExpired = wdt.Init(); wdtExpired {
			logs("i6300esb watchdog; it caused the last reset")
		} else {
			logs("i6300esb watchdog")
		}
		return
	}
}

// watchdogBoot starts the watchdog for cookie.watchdog=sec.
//
//go:nosplit
func watchdogBoot(sec int64) {
	switch {
	case sec < 1 || sec > i6300esb.MaxTimeout:
		logs("cookie.watchdog=: want 1 to 2046 seconds; NOT started")
	case wdt.Reg == 0:
		logs("cookie.watchdog=: no watchdog device; NOT started")
	default:
		wdtBoot = uint32(sec)
		wdt.Start(wdtBoot)
		logDec("watchdog started, seconds=", uint64(sec))
	}
}

// Watchdog describes the machine's watchdog.
type Watchdog struct {
	Name    string
	Max     uint32 // longest timeout, seconds
	Expired bool   // it caused the last reset
	Boot    uint32 // it was started at boot with this timeout; 0: not
}

// WatchdogInfo returns the machine's watchdog; false: it has none.
func WatchdogInfo() (Watchdog, bool) {
	return Watchdog{"i6300ESB timer", i6300esb.MaxTimeout, wdtExpired, wdtBoot}, wdt.Reg != 0
}

// WatchdogStart starts the timer, or restarts it with a new timeout
// (1..Max seconds). Only with a device present, as the next two.
//
//go:nosplit
func WatchdogStart(sec uint32) { d := apiLock(); wdt.Start(sec); apiUnlock(d) }

// WatchdogPing restarts the running timer.
//
//go:nosplit
func WatchdogPing() { d := apiLock(); wdt.Ping(); apiUnlock(d) }

// WatchdogStop stops the timer.
//
//go:nosplit
func WatchdogStop() { d := apiLock(); wdt.Stop(); apiUnlock(d) }
