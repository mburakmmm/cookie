package shim

import (
	"unsafe"

	"cookie/arch/arm64"
	"cookie/platform/fdt"
	"cookie/platform/virtio"
)

// Entropy for AT_RANDOM and getrandom(2): FEAT_RNG (RNDR) when the CPU has
// it, otherwise a virtio-rng device (M01; needed for QEMU HVF on Apple
// Silicon). There is deliberately no fallback: without a real source the
// shim refuses to boot rather than hand the runtime predictable "random"
// bytes.

var (
	haveRNDR  bool
	vrng      virtio.RNG
	vrngBus   virtio.Transport
	vpool     uintptr // VA of the last device-filled buffer
	vpoolLen  int
	vpoolOff  int
	vrngPA    uintptr // the virtio-rng device the shim owns (as Dev.PA)
	rngSource int     // 1 = FEAT_RNG, 2 = virtio-rng (an int: no pointer stores in trap code)
)

//go:nosplit
func entropyInit(blob fdt.Blob) uintptr {
	if arm64.HasRNDR(arm64.ReadIDAA64ISAR0()) {
		haveRNDR = true
		rngSource = 1
		logs("entropy: FEAT_RNG (RNDR)")
		return 0
	}
	for i := 0; i < 64; i++ {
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
		va, ok := mapDevice(uintptr(pa), uintptr(size))
		if !ok {
			return 40
		}
		if !vrngBus.OpenMMIO(va) || vrngBus.ID != virtio.DeviceRNG {
			continue
		}
		if rc := vrngInit(uintptr(pa)); rc != 1 {
			return rc
		}
	}
	for i := 0; i < nPCI; i++ {
		f := pciAt(i)
		if virtio.PCIDevice(*f) != virtio.DeviceRNG {
			continue
		}
		vrngBus = virtio.Transport{}
		if !pciVirtio(f, &vrngBus) {
			logHex("virtio-rng (PCI) without usable registers at ", uint64(pciPA(f)))
			continue
		}
		if rc := vrngInit(pciPA(f)); rc != 1 {
			return rc
		}
	}
	logs("FATAL: no entropy source: CPU lacks FEAT_RNG and no virtio-rng device")
	logs("       (QEMU: -cpu max on TCG, or -device virtio-rng-pci, or -device virtio-rng-device -global virtio-mmio.force-legacy=false)")
	return 2
}

// vrngInit starts the device of vrngBus: 0, a boot failure code, or 1 if
// this device does not work.
//
//go:nosplit
func vrngInit(pa uintptr) uintptr {
	q, b := allocFrame(), allocFrame()
	if q == 0 || b == 0 {
		return 41
	}
	if !vrng.Init(&vrngBus, physOff+q, q, physOff+b, b) {
		logHex("virtio-rng initialisation failed at ", uint64(pa))
		return 1
	}
	rngSource = 2
	vrngPA = pa
	logHex("entropy: virtio-rng at ", uint64(pa))
	return 0
}

// rndr returns 64 random bits from the active source.
//
//go:nosplit
func rndr() (uint64, bool) {
	if haveRNDR {
		for try := 0; try < 64; try++ {
			if v, ok := arm64.RNDR(); ok {
				return v, true
			}
		}
		rngFailures++
		return 0, false
	}
	var v uint64
	for k := 0; k < 8; k++ {
		if vpoolOff >= vpoolLen {
			vpool, vpoolLen = vrng.Fill()
			vpoolOff = 0
			if vpoolLen == 0 {
				rngFailures++
				return 0, false
			}
		}
		v = v<<8 | uint64(*(*byte)(unsafe.Pointer(vpool + uintptr(vpoolOff))))
		*(*byte)(unsafe.Pointer(vpool + uintptr(vpoolOff))) = 0 // never hand out a byte twice
		vpoolOff++
	}
	return v, true
}

var rngFailures uint64

var rngWaiting uint64 // CNTVCT when the source was first found empty, 0: it is not

const rngPatience = 30 // seconds

// rngGone notes that the source had nothing (ok false) or something, and
// reports whether it has been silent for so long that it counts as dead.
//
//go:nosplit
func rngGone(ok bool) bool {
	if ok {
		rngWaiting = 0
		return false
	}
	now := monoTicks()
	if rngWaiting == 0 {
		rngWaiting = now | 1
	}
	return now-rngWaiting > rngPatience*cntFreq && now > rngWaiting
}
