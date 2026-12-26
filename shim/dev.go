package shim

import (
	"unsafe"

	"cookie/arch/arm64"
	"cookie/platform/fdt"
	"cookie/platform/qemuvirt"
	"cookie/platform/virtio"
)

// ---------------------------------------------------------------------------
// Device primitives for kernel drivers (M06, ADR-0007). The drivers
// themselves are normal Go (kernel/virtio); the shim only:
//   - lists the virtio devices, on virtio-mmio (from the FDT) and on PCI
//     (pci.go), and maps their registers Device-nGnRnE, EL1-only, in the
//     physmap; the registers' accessors are platform/virtio's Transport;
//   - hands out DMA frames (zeroed, outside the Go heap, explicit lifetime);
//   - runs the IRQ top half: it acknowledges the device's interrupt (so the
//     level line drops; PCI devices share lines, so each is asked), bumps the
//     device's event word and wakes the futex waiters on it.
// No driver code runs in IRQ context.
// ---------------------------------------------------------------------------

const (
	maxDevs    = 32
	irqPrioDev = 0xb0
)

// Dev describes one virtio device. PA names it: its virtio-mmio window or
// its PCI configuration space.
type Dev struct {
	virtio.Transport
	PA      uintptr
	pci     int // index of its function + 1; 0: virtio-mmio
	INTID   uint32
	level   bool
	enabled bool
	events  uint32 // futex word: bumped by every interrupt of the device
	irqs    uint64
}

var (
	devs     [maxDevs]Dev
	nDevs    int
	dmaPages uint64
)

//go:nosplit
func devAt(i int) *Dev { return &devs[i&(maxDevs-1)] }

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

// devInitPCI adds the virtio devices on PCI (apart from devInit: the boot
// stack's limit).
//
//go:nosplit
func devInitPCI() {
	first := nDevs
	for i := 0; i < nPCI && nDevs < maxDevs; i++ {
		f, d := pciAt(i), devAt(nDevs)
		var ok bool
		if d.INTID, d.level, ok = pciHost.IRQ(*f); !ok || !pciVirtio(f, &d.Transport) {
			continue
		}
		d.PA, d.pci = pciPA(f), i+1
		nDevs++
	}
	if nDevs > first {
		logDec("virtio-pci devices: ", uint64(nDevs-first))
	}
}

// Devices returns the virtio devices available to drivers (not the
// shim's own entropy device).
func Devices() []Dev {
	var out []Dev
	for i := 0; i < nDevs; i++ {
		d := devAt(i)
		if rngSource == 2 && d.ID == virtio.DeviceRNG && d.PA == vrngPA {
			continue
		}
		out = append(out, *d)
	}
	return out
}

func devIndex(pa uintptr) int {
	for i := 0; i < nDevs; i++ {
		if devAt(i).PA == pa {
			return i
		}
	}
	return -1
}

// EnableDevIRQ routes the device's interrupt to the boot CPU. Returns the
// futex word the driver waits on (bumped by every interrupt), or nil.
//
//go:nosplit
func EnableDevIRQ(pa uintptr) *uint32 {
	i := devIndex(pa)
	if i < 0 {
		return nil
	}
	d := apiLock()
	dv := devAt(i)
	ok := dv.enabled || gic.EnableSPI(dv.INTID, irqPrioDev, dv.level, bootMPIDR)
	dv.enabled = ok
	if ok && dv.pci != 0 {
		pciAt(dv.pci - 1).INTx(true)
	}
	apiUnlock(d)
	if !ok {
		return nil
	}
	return &dv.events
}

// devIRQ is the top half for a device interrupt (called with bigLock held,
// from ackIRQs). False if intid is not a device's.
//
//go:nosplit
func devIRQ(intid uint32) (found bool) {
	for i := 0; i < nDevs; i++ {
		d := devAt(i)
		if !d.enabled || d.INTID != intid {
			continue
		}
		found = true
		if d.AckIRQ() == 0 && d.pci != 0 {
			continue // another device on the same line
		}
		d.events++
		d.irqs++
		w := uintptr(unsafe.Pointer(&d.events))
		for j := 0; j < slotHi; j++ {
			t := th(j)
			if t.state == tsFutex && t.futex == w {
				t.state = tsRunnable
				t.deadline, t.futex = 0, 0
			}
		}
	}
	return found
}

// PCISlot is the device and function number of a device on PCI; false: it
// is on virtio-mmio.
func (d *Dev) PCISlot() (dev, fn int, ok bool) {
	if d.pci == 0 {
		return 0, 0, false
	}
	a := pciAt(d.pci - 1).Dev
	return int(a >> 11), int(a >> 8 & 7), true
}

// Barrier orders normal-memory writes (descriptor rings, buffers) before
// a following MMIO write (queue notify), and the reverse.
//
//go:nosplit
func Barrier() { arm64.DSBSY() }

// DMAAlloc returns a zeroed 4 KiB frame for device DMA: its PA and its
// kernel VA (physmap). 0 when memory is short (the kernel reserve is not
// touched for DMA beyond it).
//
//go:nosplit
func DMAAlloc() (pa, va uintptr) {
	d := apiLock()
	p := allocFrame()
	if p != 0 {
		dmaPages++
	}
	apiUnlock(d)
	if p == 0 {
		return 0, 0
	}
	return p, p2v(p)
}

// UserFrameAlloc returns a zeroed frame for memory a process shares
// (MAP_SHARED|MAP_ANONYMOUS) and maps with MapFrame, or 0 when only the
// kernel's reserve is left (the same rule as Map: a process cannot starve
// the runtime domain). Free it with UserFrameFree.
func UserFrameAlloc() uintptr {
	d := apiLock()
	var p uintptr
	if framesTotal-framesUsed < userReserveFrames {
		userOOM++
	} else if p = allocFrame(); p != 0 {
		sharedPages++
	}
	apiUnlock(d)
	return p
}

// UserFrameFree returns a frame from UserFrameAlloc; no page table may
// still map it.
func UserFrameFree(pa uintptr) {
	d := apiLock()
	freeFrame(pa)
	sharedPages--
	apiUnlock(d)
}

var sharedPages uint64

// PhysToVirt is the kernel (physmap) address of a frame from UserFrameAlloc.
func PhysToVirt(pa uintptr) uintptr { return p2v(pa) }

// DMAFree returns a frame from DMAAlloc.
//
//go:nosplit
func DMAFree(pa uintptr) {
	d := apiLock()
	freeFrame(pa)
	dmaPages--
	apiUnlock(d)
}

// DMAPages is the number of DMA frames in use.
func DMAPages() uint64 { return dmaPages }

// PageSize is the DMA frame size.
const PageSize = arm64.PageSize

// DevIRQs returns how many interrupts the device at pa raised.
func DevIRQs(pa uintptr) uint64 {
	if i := devIndex(pa); i >= 0 {
		return devAt(i).irqs
	}
	return 0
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

// FreeFrames is the number of free physical frames (page-cache reclaim
// watermarks), and UserReserveFrames the part kept for the runtime domain.
//
//go:nosplit
func FreeFrames() uint64 {
	d := apiLock()
	n := framesTotal - framesUsed
	apiUnlock(d)
	return n
}

const UserReserveFrames = userReserveFrames
