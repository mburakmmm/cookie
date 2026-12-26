package shim

import (
	"cookie/arch"
	"cookie/platform/fdt"
	"cookie/platform/virtio"
)

//go:nosplit
func entropyInit(blob fdt.Blob) uintptr {
	if arch.HasRNDR(arch.ReadIDAA64ISAR0()) {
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
	return entropyNone
}
