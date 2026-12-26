// Package pci is what the shim needs of PCI Express: the generic ECAM host
// bridge of the device tree, the functions on its bus 0 (where QEMU puts a
// device without a bus= option), their base address registers, capabilities
// and INTx lines. Devices behind PCI bridges are not looked for, and there
// is no MSI. All functions are nosplit and allocation-free: the shim uses
// them before the Go runtime starts.
package pci

import (
	"cookie/arch/arm64"
	"cookie/platform/fdt"
)

// Configuration space (PCI Local Bus 3.0, chapter 6).
const (
	cfgCommand  = 0x04
	cfgStatus   = 0x06
	cfgHeader   = 0x0e
	cfgBAR0     = 0x10
	cfgSubID    = 0x2e
	cfgCapPtr   = 0x34
	cfgIntPin   = 0x3d
	cmdMemory   = 1 << 1
	cmdMaster   = 1 << 2
	cmdNoINTx   = 1 << 10
	statusCaps  = 1 << 4
	CapVendor   = 0x09
	maxWindows  = 2
	cellsInMap  = 5 // of an interrupt-map entry before the parent's unit address
	rangesEntry = 28
)

type window struct{ bus, cpu, size uint64 }

// Host is the host bridge. Its windows are the memory it passes on to the
// devices: [0] below 4 GiB on the bus, [1] above.
type Host struct {
	ECAM uint64
	win  [maxWindows]window
	// Without firmware nothing has given the devices addresses: Assign makes
	// BAR do it, from the start of the low window up.
	Assign bool
	next   uint64

	irqMap, irqMapLen uintptr
	maskDev, maskPin  uint32
	gicCells          uintptr
}

// Open finds the bridge.
//
//go:nosplit
func (h *Host) Open(blob fdt.Blob) bool {
	n, ok := blob.FindCompatible("pci-host-ecam-generic")
	if !ok {
		return false
	}
	p, ok := blob.Prop(n, "reg")
	if !ok {
		return false
	}
	if h.ECAM, _, ok = fdt.Reg(p, 0); !ok {
		return false
	}
	if p, ok = blob.Prop(n, "ranges"); !ok {
		return false
	}
	// Entries of 7 cells: flags, bus address (2), CPU address (2), size (2).
	for off := uintptr(0); off+rangesEntry <= uintptr(p.Len); off += rangesEntry {
		if space := fdt.BE32(p.Ptr+off) >> 24 & 3; space >= 2 { // 2: 32-bit memory, 3: 64-bit
			h.win[(space-2)&1] = window{fdt.BE64(p.Ptr + off + 4), fdt.BE64(p.Ptr + off + 12), fdt.BE64(p.Ptr + off + 20)}
		}
	}
	h.next = h.win[0].bus
	if m, ok := blob.Prop(n, "interrupt-map-mask"); ok && m.Len == 16 {
		if p, ok = blob.Prop(n, "interrupt-map"); ok {
			h.maskDev, h.maskPin = fdt.BE32(m.Ptr), fdt.BE32(m.Ptr+12)
			h.irqMap, h.irqMapLen = p.Ptr, uintptr(p.Len)
		}
	}
	if g, ok := blob.FindCompatible("arm,gic-v3"); ok {
		if p, ok = blob.Prop(g, "#address-cells"); ok {
			if v, ok := fdt.Cell(p, 0); ok && v <= 2 {
				h.gicCells = uintptr(v)
			}
		}
	}
	return true
}

// Fn is one function: its configuration space, mapped.
type Fn struct {
	Cfg uintptr
	Dev uint32 // device<<11 | function<<8, as in the device tree
}

// ID is device id << 16 | vendor id; ^0: nothing there.
//
//go:nosplit
func (f Fn) ID() uint32 { return arm64.MMIORead32(f.Cfg) }

//go:nosplit
func (f Fn) SubsystemID() uint32 { return uint32(arm64.MMIORead16(f.Cfg + cfgSubID)) }

// Multi: the device has functions besides 0.
//
//go:nosplit
func (f Fn) Multi() bool { return arm64.MMIORead8(f.Cfg+cfgHeader)&0x80 != 0 }

// Start lets the function decode its memory and access the machine's.
//
//go:nosplit
func (f Fn) Start(master bool) {
	c := arm64.MMIORead16(f.Cfg+cfgCommand) | cmdMemory
	if master {
		c |= cmdMaster
	}
	arm64.MMIOWrite16(f.Cfg+cfgCommand, c)
}

// INTx allows or forbids the function to raise its (shared) interrupt line.
//
//go:nosplit
func (f Fn) INTx(on bool) {
	c := arm64.MMIORead16(f.Cfg+cfgCommand) | cmdNoINTx
	if on {
		c &^= cmdNoINTx
	}
	arm64.MMIOWrite16(f.Cfg+cfgCommand, c)
}

// NextCap returns the offset of the capability after the one at off (0:
// the first), or 0. The list is the device's: callers bound the steps.
//
//go:nosplit
func (f Fn) NextCap(off uintptr) uintptr {
	if off == 0 {
		if arm64.MMIORead16(f.Cfg+cfgStatus)&statusCaps == 0 {
			return 0
		}
		off = cfgCapPtr - 1
	}
	if off = uintptr(arm64.MMIORead8(f.Cfg+off+1)) &^ 3; off < 0x40 {
		return 0
	}
	return off
}

//go:nosplit
func (f Fn) Read8(off uintptr) uint8 { return arm64.MMIORead8(f.Cfg + off&0xfff) }

//go:nosplit
func (f Fn) Read32(off uintptr) uint32 { return arm64.MMIORead32(f.Cfg + off&0xffc) }

// BAR returns the CPU address and size of the function's memory BAR i.
//
//go:nosplit
func (h *Host) BAR(f Fn, i uint8) (cpu, size uint64, ok bool) {
	if i > 5 {
		return 0, 0, false
	}
	reg := f.Cfg + cfgBAR0 + uintptr(i)*4
	lo := arm64.MMIORead32(reg)
	wide := lo&6 == 4
	if lo&1 != 0 || wide && i == 5 { // I/O space; no upper half
		return 0, 0, false
	}
	a := uint64(lo &^ 0xf)
	// The size: the address bits that cannot be set. The function must not
	// decode the address meanwhile.
	c := arm64.MMIORead16(f.Cfg + cfgCommand)
	arm64.MMIOWrite16(f.Cfg+cfgCommand, c&^cmdMemory)
	arm64.MMIOWrite32(reg, ^uint32(0))
	mask := uint64(arm64.MMIORead32(reg)&^0xf) | 0xffffffff<<32
	if wide {
		hi := arm64.MMIORead32(reg + 4)
		a |= uint64(hi) << 32
		arm64.MMIOWrite32(reg+4, ^uint32(0))
		mask = mask&0xffffffff | uint64(arm64.MMIORead32(reg+4))<<32
		arm64.MMIOWrite32(reg+4, hi)
	}
	arm64.MMIOWrite32(reg, lo)
	if size = ^mask + 1; mask&0xffffffff == 0 && !wide || size == 0 {
		arm64.MMIOWrite16(f.Cfg+cfgCommand, c)
		return 0, 0, false
	}
	if a == 0 && h.Assign {
		w := &h.win[0]
		al := max(size, arm64.PageSize) - 1 // no two devices in one page
		b := (h.next + al) &^ al
		if b < h.next || b-w.bus > w.size || w.size-(b-w.bus) < al+1 {
			return 0, 0, false
		}
		h.next = b + al + 1
		a = b
		arm64.MMIOWrite32(reg, uint32(a))
		if wide {
			arm64.MMIOWrite32(reg+4, 0)
		}
	}
	arm64.MMIOWrite16(f.Cfg+cfgCommand, c)
	for j := 0; j < maxWindows; j++ {
		w := &h.win[j]
		if a != 0 && a >= w.bus && a-w.bus < w.size && w.size-(a-w.bus) >= size {
			return a - w.bus + w.cpu, size, true
		}
	}
	return 0, 0, false
}

// IRQ returns the GIC interrupt id of the function's INTx line and whether
// it is level sensitive. Lines are shared between devices.
//
//go:nosplit
func (h *Host) IRQ(f Fn) (intid uint32, level, ok bool) {
	pin := uint32(arm64.MMIORead8(f.Cfg + cfgIntPin))
	if pin == 0 || h.irqMap == 0 {
		return 0, false, false
	}
	entry := (cellsInMap + h.gicCells + 3) * 4
	for off := uintptr(0); off+entry <= h.irqMapLen; off += entry {
		p := h.irqMap + off
		if fdt.BE32(p)&h.maskDev != f.Dev&h.maskDev || fdt.BE32(p+12)&h.maskPin != pin&h.maskPin {
			continue
		}
		p += (cellsInMap + h.gicCells) * 4
		if fdt.BE32(p) != 0 { // a shared peripheral interrupt
			return 0, false, false
		}
		return 32 + fdt.BE32(p+4), fdt.BE32(p+8)&0xc != 0, true
	}
	return 0, false, false
}
