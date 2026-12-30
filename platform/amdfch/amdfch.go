// Package amdfch drives the watchdog timer in the chipset part of AMD's
// processors (the FCH, SMBus function 1022:790b from revision 0x51 on: Zen).
// When its timer runs out the machine is reset by the hardware: nothing in
// the kernel has to work for that.
//
// Register facts are from AMD's "BIOS and Kernel Developer's Guide for AMD
// Family 15h Models 60h-6Fh Processors" (50742), 3.26.12 and 3.26.16, whose
// layout the later chips keep at the same addresses. All functions are
// nosplit and allocation-free: the shim arms the timer before the Go runtime
// starts. Callers serialise them.
package amdfch

import "cookie/arch"

// Version is this driver's own: a change to it needs a new one
// (scripts/driver-versions.sh, CHANGELOG.md).
const Version = "0.1.0"

const (
	ID       = 0x790b1022 // device id << 16 | vendor id, of the SMBus function
	Revision = 0x51       // from this one on the registers are where Base says

	Base = 0xfed80000 // AcpiMmio
	Size = 0x1000

	regDecode = 0x300 // PMx00
	regReset  = 0x3c0 // PMxC0: why the last reset
	regCtl    = 0xb00 // WDTx00
	regCount  = 0xb04 // WDTx04: 16 bits

	decodeWDT   = 1 << 7
	freqSecond  = 3 << 24
	optionsMask = 3 << 26 // 0: enabled

	resetWDT = 1 << 25 // write 1 to clear, as the others there

	ctlRun      = 1 << 0
	ctlFired    = 1 << 1 // write 1 to clear
	ctlPowerOff = 1 << 2 // instead of a reset
	ctlDisabled = 1 << 3 // read-only
	ctlTrigger  = 1 << 7

	// MaxTimeout is the longest timeout in seconds.
	MaxTimeout = 0xffff
)

// Dev is the address of the registers, Base mapped.
type Dev uintptr

//go:nosplit
func (d Dev) ctl() uint32 { return arch.MMIORead32(uintptr(d) + regCtl) }

// Init stops the timer and makes it count seconds. ok: there is one that
// works. expired: the last reset of the machine was caused by this timer;
// that flag is cleared.
//
//go:nosplit
func (d Dev) Init() (expired, ok bool) {
	pm := arch.MMIORead32(uintptr(d) + regDecode)
	if pm == 0xffffffff { // nothing answers there
		return false, false
	}
	arch.MMIOWrite32(uintptr(d)+regDecode, pm&^optionsMask|freqSecond|decodeWDT)
	c := d.ctl()
	if c == 0xffffffff || c&ctlDisabled != 0 {
		return false, false
	}
	expired = c&ctlFired != 0 || arch.MMIORead32(uintptr(d)+regReset)&resetWDT != 0
	if expired {
		// (the low half are settings: they stay)
		arch.MMIOWrite32(uintptr(d)+regReset, arch.MMIORead32(uintptr(d)+regReset)&0xffc0|resetWDT)
	}
	arch.MMIOWrite32(uintptr(d)+regCtl, ctlFired)
	return expired, true
}

// Start sets the timeout (1..MaxTimeout seconds) and starts the timer, or
// starts it again with the new timeout.
//
//go:nosplit
func (d Dev) Start(sec uint32) {
	arch.MMIOWrite32(uintptr(d)+regCount, sec)
	arch.MMIOWrite32(uintptr(d)+regCtl, ctlRun)
	d.Ping()
}

// Ping starts the running timer from the beginning.
//
//go:nosplit
func (d Dev) Ping() { arch.MMIOWrite32(uintptr(d)+regCtl, ctlRun|ctlTrigger) }

// Stop stops the timer.
//
//go:nosplit
func (d Dev) Stop() { arch.MMIOWrite32(uintptr(d)+regCtl, 0) }
