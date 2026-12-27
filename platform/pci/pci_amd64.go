package pci

import "cookie/arch"

type route struct{}

// OpenAt describes the bridge whose configuration space is at ecam. A
// PC's bus addresses are the CPU's; the firmware has given the devices
// theirs. (An address of 0 to 1 GiB is
// RAM on every PC this kernel runs on, never a device.)
//
//go:nosplit
func (h *Host) OpenAt(ecam, size uint64) {
	h.ECAM, h.Size = ecam, size
	h.win[0] = window{1 << 30, 1 << 30, 3 << 30}
	h.win[1] = window{4 << 30, 4 << 30, 1<<46 - 4<<30}
}

// MSIX returns the function's MSI-X capability and where its table is; it
// turns MSI-X on, with the whole function masked (Unmask).
//
//go:nosplit
func (f Fn) MSIX() (bar uint8, off uint32, entries int, ok bool) {
	c := f.Cap(CapMSIX)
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
	if c := f.Cap(CapMSIX); c != 0 {
		arch.MMIOWrite16(f.Cfg+c+2, arch.MMIORead16(f.Cfg+c+2)&^msixMask)
	}
}

const (
	msixEnable = 1 << 15
	msixMask   = 1 << 14
)

// MSI lets the function send data to addr as its only message; false: it has
// no such capability.
//
//go:nosplit
func (f Fn) MSI(addr uint64, data uint16) bool {
	c := f.Cap(CapMSI)
	if c == 0 {
		return false
	}
	at := f.Cfg + c
	ctl := arch.MMIORead16(at+2) &^ (msiEnable | 7<<4) // one message
	arch.MMIOWrite16(at+2, ctl)
	arch.MMIOWrite32(at+4, uint32(addr))
	at += 8
	if ctl&msi64 != 0 {
		arch.MMIOWrite32(at, uint32(addr>>32))
		at += 4
	} else if addr>>32 != 0 {
		return false
	}
	arch.MMIOWrite16(at, data)
	if ctl&msiMasks != 0 {
		arch.MMIOWrite32(at+4, 0)
	}
	arch.MMIOWrite16(f.Cfg+c+2, ctl|msiEnable)
	return true
}

const (
	msiEnable = 1 << 0
	msi64     = 1 << 7
	msiMasks  = 1 << 8
)
