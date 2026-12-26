package shim

import (
	"cookie/arch/arm64"
	"cookie/platform/fdt"
	"cookie/platform/pci"
	"cookie/platform/virtio"
)

// The PCI functions of the machine, for the shim's own entropy device, the
// watchdog and the virtio devices of the drivers.

const maxPCI = 32

var (
	pciHost pci.Host
	pciFns  [maxPCI]pci.Fn
	nPCI    int
)

//go:nosplit
func pciAt(i int) *pci.Fn { return &pciFns[i&(maxPCI-1)] }

// pciPA is the physical address of a function's configuration space, which
// names the device (Dev.PA).
//
//go:nosplit
func pciPA(f *pci.Fn) uintptr { return f.Cfg - physOff }

// pciInit lists the functions of bus 0. None may raise an interrupt until
// it has a driver: the lines are shared.
//
//go:nosplit
func pciInit(blob fdt.Blob) {
	if !pciHost.Open(blob) {
		return
	}
	pciHost.Assign = bi(biEFIPA) == 0
	for dev := uint32(0); dev < 32; dev++ {
		for fn := uint32(0); fn < 8 && nPCI < maxPCI; fn++ {
			cfg, ok := mapDevice(uintptr(pciHost.ECAM)+uintptr(dev<<15|fn<<12), arm64.PageSize)
			if !ok {
				return
			}
			f := pci.Fn{Cfg: cfg, Dev: dev<<11 | fn<<8}
			if f.ID() != ^uint32(0) {
				f.INTx(false)
				*pciAt(nPCI) = f
				nPCI++
			}
			if fn == 0 && (f.ID() == ^uint32(0) || !f.Multi()) {
				break
			}
		}
	}
}

// pciVirtio opens the virtio device that a function is, if it is one.
//
//go:nosplit
func pciVirtio(f *pci.Fn, t *virtio.Transport) bool {
	id := virtio.PCIDevice(*f)
	if id == 0 {
		return false
	}
	for typ := uint8(1); typ <= 4; typ++ {
		bar, off, length, mul, ok := virtio.PCIStructure(*f, typ)
		if !ok || length == 0 {
			continue
		}
		pa, size, ok := pciHost.BAR(*f, bar)
		if !ok || uint64(off)+uint64(length) > size {
			continue
		}
		va, ok := mapDevice(uintptr(pa)+uintptr(off), uintptr(length))
		if !ok {
			return false
		}
		t.SetPCI(id, typ, va, length, mul)
	}
	if !t.Complete() {
		return false
	}
	f.Start(true)
	return true
}
