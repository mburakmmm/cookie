package virtio

import (
	"cookie/arch"
	"cookie/platform/pci"
)

// Transport is a way to a virtio device's registers. Drivers use the names
// (offsets) of the virtio-mmio registers (virtio 1.2 §4.2.2); for a device
// on PCI (§4.1) each stands for the field with the same meaning. The
// interrupt status is the shim's alone: on PCI, reading it acknowledges.
type Transport struct {
	ID                          uint32  // virtio device id
	mmio                        uintptr // the register window; 0: on PCI
	common, notify, isr, config uintptr
	notifyLen                   uintptr
	notifyMul                   uint32
	doorbell                    [maxQueues]uintptr // where to announce queue i
	MSIX                        bool               // PCI: every interrupt is MSI-X vector 0
}

const (
	regInterruptStatus = 0x060
	regInterruptACK    = 0x064
	regConfigGen       = 0x0fc
	regConfig          = 0x100
	maxQueues          = 8

	// struct virtio_pci_common_cfg
	pciDevFeatSel = 0x00
	pciDevFeat    = 0x04
	pciDrvFeatSel = 0x08
	pciDrvFeat    = 0x0c
	pciMSIXConfig = 0x10
	pciStatus     = 0x14
	pciConfigGen  = 0x15
	pciQueueSel   = 0x16
	pciQueueSize  = 0x18
	pciQueueMSIX  = 0x1a
	pciQueueReady = 0x1c
	pciNotifyOff  = 0x1e
	pciQueueDesc  = 0x20
	pciCommonLen  = 0x38

	pciVendor = 0x1af4
)

// OpenMMIO describes the device at a mapped virtio-mmio window. False: an
// empty slot, or a transport version other than 2.
//
//go:nosplit
func (t *Transport) OpenMMIO(base uintptr) bool {
	if t.ID = Probe(base); t.ID == 0 {
		return false
	}
	t.mmio = base
	return true
}

// PCIDevice is the virtio device id of a PCI function, 0 if it is none.
//
//go:nosplit
func PCIDevice(f pci.Fn) uint32 {
	id := f.ID()
	switch dev := id >> 16; {
	case id&0xffff != pciVendor:
	case dev >= 0x1040 && dev < 0x1080:
		return dev - 0x1040
	case dev >= 0x1000 && dev < 0x1040: // "transitional": the old and the new interface
		return f.SubsystemID()
	}
	return 0
}

// PCIStructure returns where the device's structure of the given type lies
// (1 common, 2 notify, 3 ISR, 4 device configuration): BAR, offset, length
// and, for 2, the multiplier.
//
//go:nosplit
func PCIStructure(f pci.Fn, typ uint8) (bar uint8, off, length, mul uint32, ok bool) {
	c := f.NextCap(0)
	for i := 0; c != 0 && i < pci.MaxCaps; i++ {
		if f.Read8(c) == pci.CapVendor && f.Read8(c+3) == typ {
			return f.Read8(c + 4), f.Read32(c + 8), f.Read32(c + 12), f.Read32(c + 16), true
		}
		c = f.NextCap(c)
	}
	return 0, 0, 0, 0, false
}

// SetPCI sets the mapped address of one structure; Complete says whether
// the device can be used with what was set (configuration space is
// optional: virtio-rng has none).
//
//go:nosplit
func (t *Transport) SetPCI(id uint32, typ uint8, va uintptr, length, mul uint32) {
	t.ID = id
	switch typ {
	case 1:
		if length >= pciCommonLen {
			t.common = va
		}
	case 2:
		t.notify, t.notifyLen, t.notifyMul = va, uintptr(length), mul
	case 3:
		t.isr = va
	case 4:
		t.config = va
	}
}

//go:nosplit
func (t *Transport) Complete() bool {
	return t.mmio != 0 || t.common != 0 && t.notify != 0 && t.isr != 0
}

// PCI: the device is on PCI.
//
//go:nosplit
func (t *Transport) PCI() bool { return t.mmio == 0 }

//go:nosplit
func (t *Transport) R32(reg uintptr) uint32 {
	if t.mmio != 0 {
		return arch.MMIORead32(t.mmio + reg)
	}
	switch reg {
	case regMagic:
		return magicValue
	case regVersion:
		return 2
	case regDeviceID:
		return t.ID
	case regDeviceFeatures:
		return arch.MMIORead32(t.common + pciDevFeat)
	case regQueueNumMax:
		return uint32(arch.MMIORead16(t.common + pciQueueSize))
	case regQueueReady:
		return uint32(arch.MMIORead16(t.common + pciQueueReady))
	case regStatus:
		return uint32(arch.MMIORead8(t.common + pciStatus))
	case regConfigGen:
		return uint32(arch.MMIORead8(t.common + pciConfigGen))
	}
	if reg >= regConfig && t.config != 0 {
		return arch.MMIORead32(t.config + reg - regConfig)
	}
	return 0
}

//go:nosplit
func (t *Transport) W32(reg uintptr, v uint32) {
	if t.mmio != 0 {
		arch.MMIOWrite32(t.mmio+reg, v)
		return
	}
	switch reg {
	case regDevFeatSel:
		arch.MMIOWrite32(t.common+pciDevFeatSel, v)
	case regDrvFeatSel:
		arch.MMIOWrite32(t.common+pciDrvFeatSel, v)
	case regDriverFeatures:
		arch.MMIOWrite32(t.common+pciDrvFeat, v)
	case regStatus:
		arch.MMIOWrite8(t.common+pciStatus, uint8(v))
		if t.MSIX && v != 0 { // (a reset forgets it)
			arch.MMIOWrite16(t.common+pciMSIXConfig, 0)
		}
	case regQueueSel:
		arch.MMIOWrite16(t.common+pciQueueSel, uint16(v))
	case regQueueNum:
		arch.MMIOWrite16(t.common+pciQueueSize, uint16(v))
	case regQueueDescLo, regQueueDescHi:
		arch.MMIOWrite32(t.common+pciQueueDesc+reg-regQueueDescLo, v)
	case regQueueDriverLo, regQueueDriverHi:
		arch.MMIOWrite32(t.common+pciQueueDesc+8+reg-regQueueDriverLo, v)
	case regQueueDeviceLo, regQueueDeviceHi:
		arch.MMIOWrite32(t.common+pciQueueDesc+16+reg-regQueueDeviceLo, v)
	case regQueueReady:
		// The place of the queue's doorbell: outside its structure, the
		// queue stays disabled (and reads so).
		q := uint32(arch.MMIORead16(t.common + pciQueueSel))
		at := uintptr(arch.MMIORead16(t.common+pciNotifyOff)) * uintptr(t.notifyMul)
		if q >= maxQueues || at+2 > t.notifyLen {
			return
		}
		t.doorbell[q&(maxQueues-1)] = t.notify + at
		if t.MSIX {
			arch.MMIOWrite16(t.common+pciQueueMSIX, 0)
		}
		arch.MMIOWrite16(t.common+pciQueueReady, uint16(v))
	case regQueueNotify:
		if a := t.doorbell[v&(maxQueues-1)]; a != 0 {
			arch.MMIOWrite16(a, uint16(v))
		}
	}
}

// Config8 and SetConfig8 access one byte of the configuration space.
//
//go:nosplit
func (t *Transport) Config8(off uintptr) uint8 {
	switch {
	case t.mmio != 0:
		return arch.MMIORead8(t.mmio + regConfig + off)
	case t.config != 0:
		return arch.MMIORead8(t.config + off)
	}
	return 0
}

//go:nosplit
func (t *Transport) SetConfig8(off uintptr, v uint8) {
	switch {
	case t.mmio != 0:
		arch.MMIOWrite8(t.mmio+regConfig+off, v)
	case t.config != 0:
		arch.MMIOWrite8(t.config+off, v)
	}
}

// AckIRQ reads and acknowledges the device's interrupt status; 0: the
// interrupt was not this device's. For the shim's interrupt handler only.
//
//go:nosplit
func (t *Transport) AckIRQ() uint32 {
	if t.mmio == 0 {
		return uint32(arch.MMIORead8(t.isr))
	}
	st := arch.MMIORead32(t.mmio + regInterruptStatus)
	arch.MMIOWrite32(t.mmio+regInterruptACK, st)
	return st
}
