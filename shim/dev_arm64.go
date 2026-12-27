package shim

import (
	"cookie/platform/fdt"
	"cookie/platform/pci"
	"cookie/platform/qemuvirt"
)

// devInit records every virtio-mmio node (the shim's own virtio-rng, if it
// uses one, is listed too but never handed to a driver: see Devices).
//
//go:nosplit
func devInit(blob fdt.Blob) {
	for i := 0; i < 64 && nDevs < maxDevs; i++ {
		n, ok := blob.NthCompatible("virtio,mmio", i)
		if !ok {
			break
		}
		p, ok := blob.Prop(n, "reg")
		if !ok {
			continue
		}
		pa, size, ok := fdt.Reg(p, 0)
		if !ok {
			continue
		}
		intid, level, ok := fdtIRQ(blob, n, 0)
		if !ok {
			continue
		}
		va, ok := mapDevice(uintptr(pa), uintptr(size))
		if !ok {
			continue
		}
		d := devAt(nDevs)
		if !d.OpenMMIO(va) {
			continue // empty slot (QEMU lists 32 transports)
		}
		d.PA, d.INTID, d.level = uintptr(pa), intid, level
		nDevs++
	}
	if nDevs > 0 {
		logDec("virtio-mmio devices: ", uint64(nDevs))
	}
}

// RTC: the PL031 the shim found in the device tree, for the kernel's
// /dev/rtc0. RTCRead returns the counter (seconds since the epoch) and
// false when the machine has no RTC; RTCWrite loads the counter. Neither
// touches the runtime's own clock (realtimeBase is fixed at boot).
//
//go:nosplit
func RTCRead() (uint32, bool) {
	if rtcVA == 0 {
		return 0, false
	}
	return qemuvirt.RTCSeconds(rtcVA), true
}

//go:nosplit
func RTCWrite(sec uint32) bool {
	if rtcVA == 0 {
		return false
	}
	qemuvirt.RTCSet(rtcVA, sec)
	return true
}

const irqPrioDev = 0xb0

// pciIRQ is the interrupt of a PCI function: its INTx line. Behind a bridge
// it comes out as one of the bridge's own, turned by the device's number
// (PCI-to-PCI Bridge 1.2, 9.1).
//
//go:nosplit
func pciIRQ(f *pci.Fn) (intid uint32, level, ok bool) {
	dev, pin := f.Dev, f.IntPin()
	if pin == 0 {
		return 0, false, false
	}
	for p := pciParent[pciIndex(f)&(maxPCI-1)]; p != 0; p = pciParent[(p-1)&(maxPCI-1)] {
		pin = (pin-1+dev>>11&31)&3 + 1
		dev = pciAt(int(p - 1)).Dev
	}
	return pciHost.IRQ(dev, pin)
}

// pciMSIX: devices signal through their INTx lines here.
//
//go:nosplit
func pciMSIX(f *pci.Fn) bool { return false }

// devIRQOn routes the device's interrupt to the boot CPU.
//
//go:nosplit
func devIRQOn(d *Dev) bool {
	if !gic.EnableSPI(d.INTID, irqPrioDev, d.level, bootMPIDR) {
		return false
	}
	if d.pci != 0 {
		pciAt(d.pci - 1).INTx(true)
	}
	return true
}

// irqAck acknowledges the interrupt at the device (the level line drops);
// false: it was another device's on the same line.
//
//go:nosplit
func irqAck(d *Dev) bool { return d.AckIRQ() != 0 || d.pci == 0 }

const pciMessages = false // (dev_amd64.go)
