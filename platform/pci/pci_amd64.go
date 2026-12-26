package pci

import "cookie/arch"

type route struct{}

// OpenAt describes the bridge whose configuration space begins at ecam. A
// PC's bus addresses are the CPU's; the firmware has given the devices
// theirs. (An address of 0 to 1 GiB is
// RAM on every PC this kernel runs on, never a device.)
//
//go:nosplit
func (h *Host) OpenAt(ecam uint64) {
	h.ECAM = ecam
	h.win[0] = window{1 << 30, 1 << 30, 3 << 30}
	h.win[1] = window{4 << 30, 4 << 30, 1<<46 - 4<<30}
}

// MSIX returns the function's MSI-X capability and where its table is; it
// turns MSI-X on, with the whole function masked (Unmask).
//
//go:nosplit
func (f Fn) MSIX() (bar uint8, off uint32, entries int, ok bool) {
	c := f.msix()
	if c == 0 {
		return 0, 0, 0, false
	}
	ctl := arch.MMIORead16(f.Cfg + c + 2)
	arch.MMIOWrite16(f.Cfg+c+2, ctl|msixEnable|msixMask)
	t := f.Read32(c + 4)
	return uint8(t & 7), t &^ 7, int(ctl&0x7ff) + 1, true
}

// Unmask lets the function send the messages of its unmasked entries.
//
//go:nosplit
func (f Fn) Unmask() {
	if c := f.msix(); c != 0 {
		arch.MMIOWrite16(f.Cfg+c+2, arch.MMIORead16(f.Cfg+c+2)&^msixMask)
	}
}

const (
	msixEnable = 1 << 15
	msixMask   = 1 << 14
)

//go:nosplit
func (f Fn) msix() uintptr {
	c := f.NextCap(0)
	for i := 0; c != 0 && i < 48; i++ {
		if f.Read8(c) == CapMSIX {
			return c
		}
		c = f.NextCap(c)
	}
	return 0
}
