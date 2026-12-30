package shim

import (
	"strconv"

	"cookie/arch"
	"cookie/platform/pci"
)

// PCIDev is a function on PCI, for the drivers of kernel/ (M14). The
// methods are for normal Go code, before the first process starts: the
// addresses they map are copied into each process's tables then.
type PCIDev struct {
	PA             uintptr // of its configuration space; names the device
	Vendor, Device uint16
	Class          uint32 // class << 16 | subclass << 8 | interface
	Subsystem      uint32 // device << 16 | vendor; of a normal function
	Revision       uint8
	at             uint32 // as pci.Fn.Dev
	i              int
}

func pciName(at uint32) string {
	const hex = "0123456789abcdef"
	b := [...]byte{hex[at>>20&15], hex[at>>16&15], ':', hex[at>>15&1], hex[at>>11&15], '.', hex[at>>8&7]}
	return string(b[:])
}

// Name is bus:device.function.
func (d PCIDev) Name() string { return pciName(d.at) }

func (d PCIDev) String() string {
	h := func(v uint32, n int) string {
		s := strconv.FormatUint(uint64(v)|1<<32, 16)
		return s[len(s)-n:]
	}
	return d.Name() + " " + h(uint32(d.Vendor), 4) + ":" + h(uint32(d.Device), 4) + " class " + h(d.Class, 6)
}

// PCIDevices lists the functions of all buses.
func PCIDevices() []PCIDev {
	out := make([]PCIDev, 0, nPCI)
	for i := 0; i < nPCI; i++ {
		f := pciAt(i)
		id := f.ID()
		p := PCIDev{PA: pciPA(f), Vendor: uint16(id), Device: uint16(id >> 16), Class: f.Class(), Revision: f.Read8(8), at: f.Dev, i: i}
		if _, bridge := f.Bridge(); !bridge {
			p.Subsystem = f.Read32(0x2c)
		}
		out = append(out, p)
	}
	return out
}

// pciTaken: a driver has looked into it.
var pciTaken [maxPCI]bool

// InUse: there is a driver for it.
func (d PCIDev) InUse() bool {
	l := apiLock()
	u := pciTaken[d.i&(maxPCI-1)] || devIndex(d.PA) >= 0
	apiUnlock(l)
	return u
}

//go:nosplit
func (d PCIDev) fn() *pci.Fn { return pciAt(d.i) }

// Map maps the memory of base address register bar: registers, not cached.
func (d PCIDev) Map(bar uint8) (va, size uintptr, ok bool) {
	l := apiLock()
	f := d.fn()
	pciPath(f)
	pa, n, ok := pciHost.BAR(*f, bar)
	if ok {
		pciTaken[d.i&(maxPCI-1)] = true
		va, ok = mapDevice(uintptr(pa), uintptr(n))
		f.Start(false)
	}
	apiUnlock(l)
	return va, uintptr(n), ok
}

// Open lets the device access memory and interrupt the boot CPU. Returns the
// word every interrupt bumps, as EnableDevIRQ; nil: it has no message
// interrupts (on arm64 always: lines need an acknowledgement the shim does
// not know), or is open already.
func (d PCIDev) Open() *uint32 {
	l := apiLock()
	w := d.open(true)
	apiUnlock(l)
	return w
}

// OpenMSI is Open for a device whose causes would have to be spread over
// the entries of MSI-X: with MSI it has one interrupt for all.
func (d PCIDev) OpenMSI() *uint32 {
	l := apiLock()
	w := d.open(false)
	apiUnlock(l)
	return w
}

//go:nosplit
func (d PCIDev) open(msix bool) *uint32 {
	if nDevs >= maxDevs || devIndex(d.PA) >= 0 {
		return nil
	}
	f, v := d.fn(), devAt(nDevs)
	pciPath(f)
	v.PA, v.pci = d.PA, d.i+1
	v.INTID, v.level, _ = pciIRQ(f)
	v.MSIX = msix && pciMSIX(f)
	if !pciMessages || !devIRQOn(v) {
		v.PA, v.pci, v.INTID, v.MSIX = 0, 0, 0, false
		return nil
	}
	f.Start(true)
	v.enabled = true
	nDevs++
	return &v.events
}

// Master lets the device access memory without an interrupt of its own: for
// a driver that looks by the clock.
func (d PCIDev) Master() {
	l := apiLock()
	f := d.fn()
	pciPath(f)
	f.Start(true)
	apiUnlock(l)
}

// SetConfig8 changes the bits of mask in a byte of the device's own part of
// its configuration space (from 0x40).
func (d PCIDev) SetConfig8(off uintptr, mask, v uint8) {
	if off < 0x40 {
		return
	}
	l := apiLock()
	f := d.fn()
	f.Write8(off, f.Read8(off)&^mask|v&mask)
	apiUnlock(l)
}

// Config reads 1, 2 or 4 bytes of the configuration space, SetConfig writes
// them: for the machine's bytecode.
func (d PCIDev) Config(off uintptr, n int) uint32 {
	l := apiLock()
	v := d.fn().Read32(off) >> (off & 3 * 8)
	apiUnlock(l)
	return v & uint32(1<<(8*n)-1)
}

func (d PCIDev) SetConfig(off uintptr, n int, v uint32) {
	l := apiLock()
	for i := range uintptr(n) {
		d.fn().Write8(off+i, uint8(v>>(8*i)))
	}
	apiUnlock(l)
}

// Window32 reads a register behind a pair in the configuration space: its
// address is written at one place, its value then read at the other.
func (d PCIDev) Window32(at uintptr, reg uint32, data uintptr) uint32 {
	l := apiLock()
	f := d.fn()
	arch.MMIOWrite32(f.Cfg+at&0xffc, reg)
	v := f.Read32(data)
	apiUnlock(l)
	return v
}

// Function finds what is at a place: the bus of the root, and the number
// (device<<16 | function) of every bridge on the way and of the function.
func Function(way []uint64) (PCIDev, bool) {
	up := uint8(0)
	if len(way) < 2 {
		return PCIDev{}, false
	}
	for n, adr := range way[1:] {
		found := false
		for i := 0; i < nPCI; i++ {
			at := pciAt(i).Dev
			if adr == uint64(at>>11&31)<<16|uint64(at>>8&7) && (n == 0 && uint64(at>>16&0xff) == way[0] || n > 0 && pciParent[i&(maxPCI-1)] == up) {
				if up, found = uint8(i+1), true; n == len(way)-2 {
					return PCIDevices()[i], true
				}
				break
			}
		}
		if !found {
			break
		}
	}
	return PCIDev{}, false
}
