package i6300esb

import (
	"cookie/arch/arm64"
	"cookie/platform/fdt"
)

// PCI as far as this one device needs it: the generic ECAM host bridge of
// the FDT, function 0 of the devices on bus 0 (where QEMU puts a device
// without a bus= option), and BAR 0 in the bridge's 32-bit memory window.

const (
	cfgCommand = 0x04
	cfgBAR0    = 0x10
	cmdMemory  = 1 << 1
	barSize    = 0x1000 // the device decodes 16 bytes; it gets a page
)

// Window finds the bridge: its ECAM base and the 32-bit memory window as
// bus address, CPU address and size.
//
//go:nosplit
func Window(blob fdt.Blob) (ecam, bus, cpu, size uint64, ok bool) {
	n, ok := blob.FindCompatible("pci-host-ecam-generic")
	if !ok {
		return 0, 0, 0, 0, false
	}
	p, ok := blob.Prop(n, "reg")
	if !ok {
		return 0, 0, 0, 0, false
	}
	if ecam, _, ok = fdt.Reg(p, 0); !ok {
		return 0, 0, 0, 0, false
	}
	if p, ok = blob.Prop(n, "ranges"); !ok {
		return 0, 0, 0, 0, false
	}
	// Entries of 7 cells: flags, bus address (2), CPU address (2), size (2).
	for off := uintptr(0); off+28 <= uintptr(p.Len); off += 28 {
		if fdt.BE32(p.Ptr+off)>>24&3 == 2 { // 32-bit memory space
			return ecam, fdt.BE64(p.Ptr + off + 4), fdt.BE64(p.Ptr + off + 12), fdt.BE64(p.Ptr + off + 20), true
		}
	}
	return 0, 0, 0, 0, false
}

// BAR makes BAR 0 of the device at cfg usable and returns its CPU address.
// The address the firmware gave it is kept; without firmware (-kernel) it
// gets the last page of the window.
//
//go:nosplit
func BAR(cfg uintptr, bus, cpu, size uint64) (uint64, bool) {
	if size < barSize {
		return 0, false
	}
	a := uint64(arm64.MMIORead32(cfg+cfgBAR0) &^ 0xf)
	if a == 0 {
		a = bus + size - barSize
		arm64.MMIOWrite32(cfg+cfgBAR0, uint32(a))
		if uint64(arm64.MMIORead32(cfg+cfgBAR0)&^0xf) != a {
			return 0, false
		}
	}
	if a < bus || a-bus > size-barSize {
		return 0, false
	}
	arm64.MMIOWrite16(cfg+cfgCommand, arm64.MMIORead16(cfg+cfgCommand)|cmdMemory)
	return a - bus + cpu, true
}
