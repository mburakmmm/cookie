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
	pl011DR = 0x00
	pl011FR = 0x18
	frTXFF  = 1 << 5
	frRXFE  = 1 << 4

	pl031DR = 0x00

	psciSystemOff   = 0x84000008
	psciSystemReset = 0x84000009
	psciVersion     = 0x84000000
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

// RTCSeconds reads the PL031 data register (seconds since the Unix epoch as
// programmed by QEMU from the host clock).
//
//go:nosplit
func RTCSeconds(base uintptr) uint32 { return *mmio32(base + pl031DR) }

// PSCIVersion returns the PSCI version word via the given conduit.
//
//go:nosplit
func PSCIVersion(smc bool) uint64 { return arm64.PSCICall(psciVersion, 0, 0, 0, smc) }

// PSCISystemOff powers the machine off; returns only on failure.
//
//go:nosplit
func PSCISystemOff(smc bool) uint64 { return arm64.PSCICall(psciSystemOff, 0, 0, 0, smc) }
