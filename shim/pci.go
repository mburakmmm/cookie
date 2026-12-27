package shim

import (
	"cookie/arch"
	"cookie/platform/pci"
	"cookie/platform/virtio"
)

// The PCI functions of the machine, for the shim's own entropy device, the
// watchdog and the drivers.

const maxPCI = 128

var (
	pciHost   pci.Host
	pciFns    [maxPCI]pci.Fn
	pciParent [maxPCI]uint8 // the bridge before the function: its index + 1 (0: bus 0)
	nPCI      int
	pciLost   int       // functions beyond maxPCI
	pciBuses  [4]uint64 // seen
)

//go:nosplit
func pciAt(i int) *pci.Fn { return &pciFns[i&(maxPCI-1)] }

// pciPA is the physical address of a function's configuration space, which
// names the device (Dev.PA).
//
//go:nosplit
func pciPA(f *pci.Fn) uintptr { return f.Cfg - physOff }

// pciInit lists the functions of all buses the firmware numbered: a bus, then
// the ones behind its bridges. None may raise an interrupt until it has a
// driver.
//
//go:nosplit
func pciInit() {
	pciScan(0, 0, false)
	blind := 0
	for i := 0; i < nPCI; i++ {
		f := pciAt(i)
		bus, ok := f.Bridge()
		if !ok {
			continue
		}
		if bus == 0 {
			blind++ // no firmware, no numbers
		} else if bus > f.Bus() && uint64(bus) < pciHost.Size>>20 && pciBuses[bus>>6&3]>>(bus&63)&1 == 0 {
			pciScan(bus, i+1, f.Link())
		}
	}
	logDec("PCI functions: ", uint64(nPCI))
	if pciLost > 0 {
		logDec("PCI functions left out, the table is full: ", uint64(pciLost))
	}
	if blind > 0 {
		logDec("PCI bridges without a bus number, not looked behind: ", uint64(blind))
	}
}

//go:nosplit
func pciScan(bus uint32, parent int, link bool) {
	pciBuses[bus>>6&3] |= 1 << (bus & 63)
	for dev := uint32(0); dev < 32; dev++ {
		for fn := uint32(0); fn < 8; fn++ {
			at := bus<<16 | dev<<11 | fn<<8
			cfg, ok := mapDevice(uintptr(pciHost.ECAM)+uintptr(at)<<4, arch.PageSize)
			if !ok {
				return
			}
			f := pci.Fn{Cfg: cfg, Dev: at}
			id := f.ID()
			if id != ^uint32(0) {
				f.Quiet()
				if nPCI < maxPCI {
					*pciAt(nPCI) = f
					pciParent[nPCI&(maxPCI-1)] = uint8(parent)
					nPCI++
				} else {
					pciLost++
				}
			}
			if fn == 0 && (id == ^uint32(0) || !f.Multi()) {
				break
			}
		}
		if link {
			return
		}
	}
}

// pciIndex is the place of f in the list.
//
//go:nosplit
func pciIndex(f *pci.Fn) int {
	for i := 0; i < nPCI; i++ {
		if pciAt(i).Cfg == f.Cfg {
			return i
		}
	}
	return 0
}

// pciPath lets the bridges before f pass on its memory accesses, both ways.
//
//go:nosplit
func pciPath(f *pci.Fn) {
	for p := pciParent[pciIndex(f)&(maxPCI-1)]; p != 0; p = pciParent[(p-1)&(maxPCI-1)] {
		pciAt(int(p - 1)).Start(true)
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
	pciPath(f)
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
	t.MSIX = pciMSIX(f)
	f.Start(true)
	return true
}
