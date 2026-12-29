// Package pci is what the shim needs of PCI Express: the host bridge (from
// the device tree, pci_arm64.go, or ACPI, pci_amd64.go), the functions on its
// buses, bridges, base address registers, capabilities and interrupts: INTx
// lines on arm64, MSI-X and MSI on amd64. All functions are nosplit and
// allocation-free: the shim uses them before the Go runtime starts.
package pci

import "cookie/arch"

// Configuration space (PCI Local Bus 3.0, chapter 6).
const (
	cfgCommand = 0x04
	cfgStatus  = 0x06
	cfgClass   = 0x08
	cfgHeader  = 0x0e
	cfgBAR0    = 0x10
	cfgBuses   = 0x18 // of a bridge: primary, secondary, subordinate
	cfgSubID   = 0x2e
	cfgCapPtr  = 0x34
	cfgIntPin  = 0x3d
	cmdMemory  = 1 << 1
	cmdMaster  = 1 << 2
	cmdNoINTx  = 1 << 10
	statusCaps = 1 << 4
	CapMSI     = 0x05
	CapVendor  = 0x09
	CapPCIe    = 0x10
	CapMSIX    = 0x11
	MaxCaps    = 48 // (a list may be a loop)
	maxWindows = 2
)

type window struct{ bus, cpu, size uint64 }

// Host is the host bridge. Its windows are the memory it passes on to the
// devices: [0] below 4 GiB on the bus, [1] above.
type Host struct {
	ECAM uint64
	Size uint64 // of the ECAM: 1 MiB per bus
	win  [maxWindows]window
	// Without firmware nothing has given the devices addresses: Assign makes
	// BAR do it, from the start of the low window up.
	Assign bool
	next   uint64

	route
}

// Fn is one function: its configuration space, mapped.
type Fn struct {
	Cfg uintptr
	Dev uint32 // bus<<16 | device<<11 | function<<8, as in the device tree
}

// ID is device id << 16 | vendor id; ^0: nothing there.
//
//go:nosplit
func (f Fn) ID() uint32 { return arch.MMIORead32(f.Cfg) }

//go:nosplit
func (f Fn) SubsystemID() uint32 { return uint32(arch.MMIORead16(f.Cfg + cfgSubID)) }

// Multi: the device has functions besides 0.
//
//go:nosplit
func (f Fn) Multi() bool { return arch.MMIORead8(f.Cfg+cfgHeader)&0x80 != 0 }

//go:nosplit
func (f Fn) Bus() uint32 { return f.Dev >> 16 & 0xff }

// Class is class << 16 | subclass << 8 | interface.
//
//go:nosplit
func (f Fn) Class() uint32 { return arch.MMIORead32(f.Cfg+cfgClass) >> 8 }

// Bridge returns the bus behind a PCI-to-PCI bridge (0: the firmware gave
// it none).
//
//go:nosplit
func (f Fn) Bridge() (bus uint32, ok bool) {
	if arch.MMIORead8(f.Cfg+cfgHeader)&0x7f != 1 {
		return 0, false
	}
	return uint32(arch.MMIORead8(f.Cfg + cfgBuses + 1)), true
}

// Cap returns the offset of the first capability of the given kind, or 0.
//
//go:nosplit
func (f Fn) Cap(id uint8) uintptr {
	c := f.NextCap(0)
	for i := 0; c != 0 && i < MaxCaps; i++ {
		if f.Read8(c) == id {
			return c
		}
		c = f.NextCap(c)
	}
	return 0
}

// Link: a PCI Express port with a link behind it, on which there is only
// device 0 (some answer to the other numbers as well).
//
//go:nosplit
func (f Fn) Link() bool {
	c := f.Cap(CapPCIe)
	if c == 0 {
		return false
	}
	typ := f.Read8(c+2) >> 4
	return typ == 4 || typ == 6 // root port, downstream port of a switch
}

// Quiet turns off every way the function has to raise an interrupt; the
// firmware may have left some on.
//
//go:nosplit
func (f Fn) Quiet() {
	f.INTx(false)
	for _, id := range [...]uint8{CapMSI, CapMSIX} {
		if c := f.Cap(id); c != 0 {
			on := uint16(1) // MSI enable
			if id == CapMSIX {
				on = 1 << 15
			}
			if v := arch.MMIORead16(f.Cfg + c + 2); v&on != 0 {
				arch.MMIOWrite16(f.Cfg+c+2, v&^on)
			}
		}
	}
}

// IntPin is the function's INTx line: 1 to 4, 0: none.
//
//go:nosplit
func (f Fn) IntPin() uint32 { return uint32(arch.MMIORead8(f.Cfg + cfgIntPin)) }

// Start lets the function decode its memory and access the machine's.
//
//go:nosplit
func (f Fn) Start(master bool) {
	c := arch.MMIORead16(f.Cfg+cfgCommand) | cmdMemory
	if master {
		c |= cmdMaster
	}
	arch.MMIOWrite16(f.Cfg+cfgCommand, c)
}

// INTx allows or forbids the function to raise its (shared) interrupt line.
//
//go:nosplit
func (f Fn) INTx(on bool) {
	c := arch.MMIORead16(f.Cfg+cfgCommand) | cmdNoINTx
	if on {
		c &^= cmdNoINTx
	}
	arch.MMIOWrite16(f.Cfg+cfgCommand, c)
}

// NextCap returns the offset of the capability after the one at off (0:
// the first), or 0. The list is the device's: callers bound the steps.
//
//go:nosplit
func (f Fn) NextCap(off uintptr) uintptr {
	if off == 0 {
		if arch.MMIORead16(f.Cfg+cfgStatus)&statusCaps == 0 {
			return 0
		}
		off = cfgCapPtr - 1
	}
	if off = uintptr(arch.MMIORead8(f.Cfg+off+1)) &^ 3; off < 0x40 {
		return 0
	}
	return off
}

//go:nosplit
func (f Fn) Read8(off uintptr) uint8 { return arch.MMIORead8(f.Cfg + off&0xfff) }

//go:nosplit
func (f Fn) Write8(off uintptr, v uint8) { arch.MMIOWrite8(f.Cfg+off&0xfff, v) }

//go:nosplit
func (f Fn) Read32(off uintptr) uint32 { return arch.MMIORead32(f.Cfg + off&0xffc) }

// BAR returns the CPU address and size of the function's memory BAR i.
//
//go:nosplit
func (h *Host) BAR(f Fn, i uint8) (cpu, size uint64, ok bool) {
	if i > 5 {
		return 0, 0, false
	}
	reg := f.Cfg + cfgBAR0 + uintptr(i)*4
	lo := arch.MMIORead32(reg)
	wide := lo&6 == 4
	if lo&1 != 0 || wide && i == 5 { // I/O space; no upper half
		return 0, 0, false
	}
	a := uint64(lo &^ 0xf)
	// The size: the address bits that cannot be set. The function must not
	// decode the address meanwhile.
	c := arch.MMIORead16(f.Cfg + cfgCommand)
	arch.MMIOWrite16(f.Cfg+cfgCommand, c&^cmdMemory)
	arch.MMIOWrite32(reg, ^uint32(0))
	mask := uint64(arch.MMIORead32(reg)&^0xf) | 0xffffffff<<32
	if wide {
		hi := arch.MMIORead32(reg + 4)
		a |= uint64(hi) << 32
		arch.MMIOWrite32(reg+4, ^uint32(0))
		mask = mask&0xffffffff | uint64(arch.MMIORead32(reg+4))<<32
		arch.MMIOWrite32(reg+4, hi)
	}
	arch.MMIOWrite32(reg, lo)
	if size = ^mask + 1; mask&0xffffffff == 0 && !wide || size == 0 {
		arch.MMIOWrite16(f.Cfg+cfgCommand, c)
		return 0, 0, false
	}
	if a == 0 && h.Assign {
		w := &h.win[0]
		al := max(size, arch.PageSize) - 1 // no two devices in one page
		b := (h.next + al) &^ al
		if b < h.next || b-w.bus > w.size || w.size-(b-w.bus) < al+1 {
			return 0, 0, false
		}
		h.next = b + al + 1
		a = b
		arch.MMIOWrite32(reg, uint32(a))
		if wide {
			arch.MMIOWrite32(reg+4, 0)
		}
	}
	arch.MMIOWrite16(f.Cfg+cfgCommand, c)
	for j := 0; j < maxWindows; j++ {
		w := &h.win[j]
		if a != 0 && a >= w.bus && a-w.bus < w.size && w.size-(a-w.bus) >= size {
			return a - w.bus + w.cpu, size, true
		}
	}
	return 0, 0, false
}
