// Package qemuvirt contains the QEMU `virt` board devices the M00 shim needs:
// PL011 UART (polled), PL031 RTC and PSCI system power control. Device base
// addresses always come from the FDT; nothing here assumes fixed MMIO.
// All functions are nosplit and allocation-free (trap-context safe).
package qemuvirt

import (
	"unsafe"

	"cookie/arch/arm64"
)

const (
	pl011DR   = 0x00
	pl011FR   = 0x18
	pl011IMSC = 0x38
	pl011ICR  = 0x44
	imscRX    = 1 << 4 // RXIM
	imscRT    = 1 << 6 // RTIM (receive timeout)
	frTXFF    = 1 << 5
	frRXFE    = 1 << 4

	pl031DR = 0x00
	pl031LR = 0x08 // load register: writing it sets the counter

	psciSystemOff   = 0x84000008
	psciSystemReset = 0x84000009
	psciVersion     = 0x84000000
	psciCPUOn64     = 0xC4000003
)

//go:nosplit
func mmio32(addr uintptr) *uint32 { return (*uint32)(unsafe.Pointer(addr)) }

// UARTPutc writes one byte to a PL011 at base (polled).
//
//go:nosplit
func UARTPutc(base uintptr, c byte) {
	if base == 0 {
		return
	}
	for *mmio32(base + pl011FR)&frTXFF != 0 {
	}
	*mmio32(base + pl011DR) = uint32(c)
}

// UARTGetc returns a received byte if the RX FIFO is not empty.
//
//go:nosplit
func UARTGetc(base uintptr) (byte, bool) {
	if base == 0 || *mmio32(base + pl011FR)&frRXFE != 0 {
		return 0, false
	}
	return byte(*mmio32(base + pl011DR)), true
}

// UARTSetRxIRQ enables or masks the PL011 receive / receive-timeout
// interrupts. The line is level-sensitive and stays asserted while unread
// data is in the FIFO, so it is only enabled while a reader waits.
//
//go:nosplit
func UARTSetRxIRQ(base uintptr, on bool) {
	if base == 0 {
		return
	}
	if on {
		*mmio32(base + pl011IMSC) = imscRX | imscRT
	} else {
		*mmio32(base + pl011IMSC) = 0
		*mmio32(base + pl011ICR) = imscRX | imscRT
	}
}

// RTCSeconds reads the PL031 data register (seconds since the Unix epoch as
// programmed by QEMU from the host clock).
//
//go:nosplit
func RTCSeconds(base uintptr) uint32 { return *mmio32(base + pl031DR) }

// RTCSet loads the PL031 counter (seconds since the epoch).
//
//go:nosplit
func RTCSet(base uintptr, sec uint32) { *mmio32(base + pl031LR) = sec }

// PSCIVersion returns the PSCI version word via the given conduit.
//
//go:nosplit
func PSCIVersion(smc bool) uint64 { return arm64.PSCICall(psciVersion, 0, 0, 0, smc) }

// PSCICPUOn starts the CPU with affinity mpidr at physical address entry
// (MMU off, at the caller's or a higher EL) with x0 = ctx. Returns the PSCI
// status (0 = SUCCESS; negative values as two's complement).
//
//go:nosplit
func PSCICPUOn(smc bool, mpidr, entry, ctx uint64) uint64 {
	return arm64.PSCICall(psciCPUOn64, mpidr, entry, ctx, smc)
}

// PSCISystemReset resets the machine (cold reset: the firmware boots
// again); returns only on failure.
//
//go:nosplit
func PSCISystemReset(smc bool) uint64 { return arm64.PSCICall(psciSystemReset, 0, 0, 0, smc) }

// PSCISystemOff powers the machine off; returns only on failure.
//
//go:nosplit
func PSCISystemOff(smc bool) uint64 { return arm64.PSCICall(psciSystemOff, 0, 0, 0, smc) }
