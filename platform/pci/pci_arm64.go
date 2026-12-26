package pci

import (
	"cookie/arch"
	"cookie/platform/fdt"
)

const (
	cellsInMap  = 5 // of an interrupt-map entry before the parent's unit address
	rangesEntry = 28
)

// route is the bridge's interrupt-map: how INTx lines reach the GIC.
type route struct {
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

// IRQ returns the GIC interrupt id of the function's INTx line and whether
// it is level sensitive. Lines are shared between devices.
//
//go:nosplit
func (h *Host) IRQ(f Fn) (intid uint32, level, ok bool) {
	pin := uint32(arch.MMIORead8(f.Cfg + cfgIntPin))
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
