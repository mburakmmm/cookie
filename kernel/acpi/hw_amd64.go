package acpi

import (
	"errors"

	"cookie/arch"
	"cookie/shim"
)

func hardware() (board, [][]byte) { return pc{}, shim.FirmwareTables() }

type pc struct{}

func (pc) port(at uint16, width int, write bool, v uint32) uint32 {
	switch {
	case width == 8 && write:
		arch.Out8(at, uint8(v))
	case width == 16 && write:
		arch.Out16(at, uint16(v))
	case write:
		arch.Out32(at, v)
	case width == 8:
		return uint32(arch.In8(at))
	case width == 16:
		return uint32(arch.In16(at))
	default:
		return arch.In32(at)
	}
	return 0
}

func (pc) memory(pa uint64, width int, write bool, v uint64) (uint64, error) {
	va, ok := shim.FirmwareMemory(uintptr(pa), uintptr(width/8))
	if !ok {
		return 0, errors.New("memory that is not the firmware's")
	}
	if va&uintptr(width/8-1) != 0 { // in bytes
		r := uint64(0)
		for i := range uintptr(width / 8) {
			if write {
				arch.MMIOWrite8(va+i, uint8(v>>(8*i)))
			} else {
				r |= uint64(arch.MMIORead8(va+i)) << (8 * i)
			}
		}
		return r, nil
	}
	switch {
	case width == 8 && write:
		arch.MMIOWrite8(va, uint8(v))
	case width == 16 && write:
		arch.MMIOWrite16(va, uint16(v))
	case write:
		arch.MMIOWrite32(va, uint32(v))
		if width == 64 {
			arch.MMIOWrite32(va+4, uint32(v>>32))
		}
	case width == 8:
		return uint64(arch.MMIORead8(va)), nil
	case width == 16:
		return uint64(arch.MMIORead16(va)), nil
	case width == 64:
		return uint64(arch.MMIORead32(va)) | uint64(arch.MMIORead32(va+4))<<32, nil
	default:
		return uint64(arch.MMIORead32(va)), nil
	}
	return 0, nil
}

func (pc) pci(way []uint64, reg uint64, width int, write bool, v uint32) (uint32, error) {
	d, ok := shim.Function(way)
	if !ok {
		return 0, errors.New("no such PCI function")
	}
	if write {
		d.SetConfig(uintptr(reg), width/8, v)
		return 0, nil
	}
	return d.Config(uintptr(reg), width/8), nil
}

func (pc) firmwareLock() *uint32 { return shim.FirmwareLock() }
func (pc) unlocked()             { shim.FirmwareUnlocked() }
