package shim

import (
	"unsafe"

	"cookie/arch"
	"cookie/platform/virtio"
)

// ---------------------------------------------------------------------------
// Device primitives for kernel drivers (M06, ADR-0007). The drivers
// themselves are normal Go (kernel/virtio); the shim only:
//   - lists the virtio devices, on virtio-mmio (from the device tree) and on PCI
//     (pci.go), and maps their registers Device-nGnRnE, EL1-only, in the
//     physmap; the registers' accessors are platform/virtio's Transport;
//   - hands out DMA frames (zeroed, outside the Go heap, explicit lifetime);
//   - runs the IRQ top half: it acknowledges the device's interrupt (so the
//     level line drops; PCI devices share lines, so each is asked), bumps the
//     device's event word and wakes the futex waiters on it.
// No driver code runs in IRQ context.
// ---------------------------------------------------------------------------

const (
	maxDevs = 32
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

// devInitPCI adds the virtio devices on PCI (apart from devInit: the boot
// stack's limit).
//
//go:nosplit
func devInitPCI() {
	first := nDevs
	for i := 0; i < nPCI && nDevs < maxDevs; i++ {
		f, d := pciAt(i), devAt(nDevs)
		var ok bool
		if d.INTID, d.level, ok = pciIRQ(f); !ok || !pciVirtio(f, &d.Transport) {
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
		if d.ID == 0 { // of PCIDev.Open
			continue
		}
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
	ok := dv.enabled || devIRQOn(dv)
	dv.enabled = ok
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
		if !irqAck(d) {
			continue // another device on the same line
		}
		d.events++
		d.irqs++
		wordMoved(uintptr(unsafe.Pointer(&d.events)))
	}
	return found
}

// PCIPath names the functions from bus 0 to the device, as Linux's
// /sys/devices does; nil: it is on virtio-mmio.
func (d *Dev) PCIPath() []string { return pciPathOf(d.pci) }

// Path is PCIPath.
func (d PCIDev) Path() []string { return pciPathOf(d.i + 1) }

func pciPathOf(at int) (path []string) {
	for i := at; i != 0; i = int(pciParent[(i-1)&(maxPCI-1)]) {
		path = append([]string{"0000:" + pciName(pciAt(i-1).Dev)}, path...)
	}
	return path
}

// Barrier orders normal-memory writes (descriptor rings, buffers) before
// a following MMIO write (queue notify), and the reverse.
//
//go:nosplit
func Barrier() { arch.Barrier() }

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

// DMARun returns n zeroed frames that follow one another, for a device that
// wants larger pieces than a page; 0 when there are none. They come from
// memory nobody has had yet, of which little may be left on a machine that
// has run for long: a driver takes them once and keeps them.
func DMARun(n uintptr) (pa, va uintptr) {
	d := apiLock()
	if n > 0 && n <= (memEnd-bumpNext)>>arch.PageShift && framesTotal-framesUsed >= userReserveFrames+uint64(n) {
		pa = bumpNext
		bumpNext += n << arch.PageShift
		framesUsed += uint64(n)
		framesPeak = max(framesPeak, framesUsed)
		dmaPages += uint64(n)
	}
	apiUnlock(d)
	if pa == 0 {
		return 0, 0
	}
	va = p2v(pa) // (nobody else knows these frames)
	clear(unsafe.Slice((*byte)(unsafe.Pointer(va)), n<<arch.PageShift))
	return pa, va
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
const PageSize = arch.PageSize

// DevIRQs returns how many interrupts the device at pa raised.
func DevIRQs(pa uintptr) uint64 {
	if i := devIndex(pa); i >= 0 {
		return devAt(i).irqs
	}
	return 0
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
