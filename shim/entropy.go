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
	vpool     uintptr // VA of the last device-filled buffer
	vpoolLen  int
	vpoolOff  int
	vrngPA    uintptr // the virtio-rng window the shim owns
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
		if virtio.Probe(va) != virtio.DeviceRNG {
			continue
		}
		q, b := allocFrame(), allocFrame()
		if q == 0 || b == 0 {
			return 41
		}
		if !vrng.Init(va, physOff+q, q, physOff+b, b) {
			logHex("virtio-rng initialisation failed at ", pa)
			continue
		}
		rngSource = 2
		vrngPA = uintptr(pa)
		logHex("entropy: virtio-rng (virtio-mmio v2) at ", pa)
		return 0
	}
	logs("FATAL: no entropy source: CPU lacks FEAT_RNG and no virtio-rng device")
	logs("       (QEMU: -cpu max on TCG, or -device virtio-rng-device -global virtio-mmio.force-legacy=false)")
	return 2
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
