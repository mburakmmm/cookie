package shim

import (
	"cookie/arch"
	"cookie/platform/pc"
	"cookie/platform/pci"
)

// Devices on a PC: each function with a driver has one message (MSI-X, else
// MSI) to the boot CPU. (Lines, INTx, would need the DSDT's routing, which is code.)

// msixTable is the mapped first entry of each function's MSI-X table.
var msixTable [maxPCI]uintptr

// pciIRQ is the interrupt of the PCI function about to become device nDevs: a
// vector of its own.
//
//go:nosplit
func pciIRQ(f *pci.Fn) (vector uint32, level, ok bool) {
	return vecDev + uint32(nDevs), false, true
}

// pciMSIX turns on MSI-X, masked, and masks every entry of the table; the
// device's interrupts all use the first.
//
//go:nosplit
func pciMSIX(f *pci.Fn) bool {
	bar, off, n, ok := f.MSIX()
	if !ok {
		return false
	}
	pa, size, ok := pciHost.BAR(*f, bar)
	if !ok || uint64(off)+uint64(n)*16 > size {
		return false
	}
	va, ok := mapDevice(uintptr(pa)+uintptr(off), uintptr(n)*16)
	if !ok {
		return false
	}
	f.Start(false)
	for i := uintptr(0); i < uintptr(n); i++ {
		arch.MMIOWrite32(va+i*16+12, 1)
	}
	msixTable[pciIndex(f)&(maxPCI-1)] = va
	return true
}

// devIRQOn routes the device's interrupt to the boot CPU.
//
//go:nosplit
func devIRQOn(d *Dev) bool {
	if d.pci == 0 {
		return false
	}
	f, va := pciAt(d.pci-1), msixTable[(d.pci-1)&(maxPCI-1)]
	addr := 0xfee00000 | uint32(cpuAt(0).id)<<12
	if !d.MSIX {
		return f.MSI(uint64(addr), uint16(d.INTID))
	}
	arch.MMIOWrite32(va, addr)
	arch.MMIOWrite32(va+4, 0)
	arch.MMIOWrite32(va+8, d.INTID)
	arch.MMIOWrite32(va+12, 0)
	f.Unmask()
	return true
}

// irqAck: a message is the device's alone and needs no acknowledgement.
//
//go:nosplit
func irqAck(d *Dev) bool { return true }

// RTC: the CMOS clock, for the kernel's /dev/rtc0. Seconds since the epoch;
// false when the machine has none. Neither touches the runtime's own clock
// (realtimeBase is fixed at boot).
//
//go:nosplit
func RTCRead() (uint32, bool) {
	d := apiLock()
	s, ok := pc.RTCSeconds(fadt.CenturyInCMOS)
	apiUnlock(d)
	return uint32(s), ok
}

//go:nosplit
func RTCWrite(sec uint32) bool {
	d := apiLock()
	_, ok := pc.RTCSeconds(fadt.CenturyInCMOS)
	if ok {
		pc.RTCSet(uint64(sec), fadt.CenturyInCMOS)
	}
	apiUnlock(d)
	return ok
}

// pciMessages: devices interrupt with messages, which need no acknowledgement.
const pciMessages = true
