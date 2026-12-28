// Package i6300esb drives the watchdog timer of the Intel 6300ESB, a PCI
// device (8086:25ab) that QEMU offers on any board with PCI
// (-device i6300esb). When its timer runs out the machine is reset by the
// hardware: nothing in the kernel has to work for that.
//
// Register facts are from Intel's 6300ESB I/O Controller Hub datasheet,
// chapter "Watchdog Timer". The timer has two stages which run one after
// the other; stage 1 raises no interrupt here, the end of stage 2 resets.
// All functions are nosplit and allocation-free: the shim arms the timer
// before the Go runtime starts. Callers serialise them (the two-write
// unlock sequence must not be interleaved).
package i6300esb

import "cookie/arch"

// Version is this driver's own: a change to it needs a new one
// (scripts/driver-versions.sh, CHANGELOG.md).
const Version = "0.1.0"

const (
	ID = 0x25ab8086 // device id << 16 | vendor id

	cfgConfig = 0x60 // 16 bits: interrupt type, clock, reset output
	cfgLock   = 0x68 // 8 bits: lock, enable, mode

	regTimer1 = 0x00 // 20-bit preload values, in clock ticks
	regTimer2 = 0x04
	regReload = 0x0c // 16 bits: unlock sequence, reload, timeout flag

	configNoInt = 0x3    // no stage 1 interrupt; 1 kHz clock, reset enabled
	lockEnable  = 1 << 1 // not locked: the timer can be stopped again
	reloadTimer = 1 << 8
	timedOut    = 1 << 9 // set by a reset of this timer; write 1 to clear

	// MaxTimeout is the longest timeout in seconds: two stages of 2^20
	// ticks of 1/1024 s, less the last one.
	MaxTimeout = 2 * 0x3ff
)

// Dev is one device: its configuration space and its memory registers.
type Dev struct{ Cfg, Reg uintptr }

// preload is the value of each stage's timer for a timeout in seconds:
// half of it, in ticks of 1/1024 s.
//
//go:nosplit
func preload(sec uint32) uint32 { return sec << 9 }

// unlock allows the next write to one of the registers.
//
//go:nosplit
func (d Dev) unlock() {
	arch.MMIOWrite16(d.Reg+regReload, 0x80)
	arch.MMIOWrite16(d.Reg+regReload, 0x86)
}

// Init stops the timer and selects its mode. It returns whether the last
// reset of the machine was caused by this timer, and clears that flag.
//
//go:nosplit
func (d Dev) Init() (expired bool) {
	d.Stop()
	arch.MMIOWrite16(d.Cfg+cfgConfig, configNoInt)
	expired = arch.MMIORead16(d.Reg+regReload)&timedOut != 0
	d.unlock()
	arch.MMIOWrite16(d.Reg+regReload, timedOut)
	return expired
}

// Start sets the timeout (1..MaxTimeout seconds) and starts the timer, or
// starts it again with the new timeout.
//
//go:nosplit
func (d Dev) Start(sec uint32) {
	d.unlock()
	arch.MMIOWrite32(d.Reg+regTimer1, preload(sec))
	d.unlock()
	arch.MMIOWrite32(d.Reg+regTimer2, preload(sec))
	d.Ping()
	arch.MMIOWrite8(d.Cfg+cfgLock, lockEnable)
}

// Ping starts the running timer from the beginning.
//
//go:nosplit
func (d Dev) Ping() {
	d.unlock()
	arch.MMIOWrite16(d.Reg+regReload, reloadTimer)
}

// Stop disables the timer.
//
//go:nosplit
func (d Dev) Stop() { arch.MMIOWrite8(d.Cfg+cfgLock, 0) }
