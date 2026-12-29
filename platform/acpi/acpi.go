// Package acpi reads the static ACPI tables the shim needs on a PC: where
// the interrupt controllers, the CPUs and PCI's configuration space are, and
// the registers for power-off, reset and the power management timer. There
// is no AML interpreter; the one object needed from the DSDT, \_S5 (the
// values that power the machine off), is a constant package and is searched
// for. Tables are given by their mapped address. All functions are nosplit
// and allocation-free.
package acpi

import "unsafe"

const HeaderSize = 36

//go:nosplit
func R8(p uintptr) uint8 { return *(*uint8)(unsafe.Pointer(p)) }

//go:nosplit
func R16(p uintptr) uint16 { return uint16(R8(p)) | uint16(R8(p+1))<<8 }

//go:nosplit
func R32(p uintptr) uint32 { return uint32(R16(p)) | uint32(R16(p+2))<<16 }

//go:nosplit
func R64(p uintptr) uint64 { return uint64(R32(p)) | uint64(R32(p+4))<<32 }

// Sig is a table's signature as R32 reads it.
//
//go:nosplit
func Sig(s string) uint32 {
	return uint32(s[0]) | uint32(s[1])<<8 | uint32(s[2])<<16 | uint32(s[3])<<24
}

//go:nosplit
func Sum(p, n uintptr) uint8 {
	var s uint8
	for i := uintptr(0); i < n; i++ {
		s += R8(p + i)
	}
	return s
}

// Root is the RSDP at p: the address of the XSDT (entry size 8) or, with
// ACPI 1.0, the RSDT (4).
//
//go:nosplit
func Root(p uintptr) (table uint64, entry uintptr, ok bool) {
	if R64(p) != 0x2052545020445352 || Sum(p, 20) != 0 { // "RSD PTR "
		return 0, 0, false
	}
	if R8(p+15) >= 2 && Sum(p, uintptr(R32(p+20))) == 0 {
		if x := R64(p + 24); x != 0 {
			return x, 8, true
		}
	}
	return uint64(R32(p + 16)), 4, true
}

// MADT entries.
const (
	MADTLocalAPIC   = 0 // R8(e+3) id, R32(e+4) flags
	MADTIOAPIC      = 1 // R32(e+4) address, R32(e+8) first interrupt
	MADTOverride    = 2 // R8(e+3) ISA line, R32(e+4) interrupt, R16(e+8) flags
	MADTLocalX2APIC = 9 // R32(e+4) id, R32(e+8) flags
	CPUEnabled      = 1

	madtLAPIC = 36
	madtFirst = 44
	mcfgFirst = 44
	mcfgEntry = 16
)

// MADTLAPIC is the local APICs' address.
//
//go:nosplit
func MADTLAPIC(t uintptr) uint64 { return uint64(R32(t + madtLAPIC)) }

// MADTNext returns the offset of the entry after the one at off (0: the
// first), or 0 at the end.
//
//go:nosplit
func MADTNext(t, off uintptr) uintptr {
	if off == 0 {
		off = madtFirst
	} else {
		off += uintptr(R8(t + off + 1))
	}
	n := uintptr(R32(t + 4))
	if off+2 > n || R8(t+off+1) < 2 || off+uintptr(R8(t+off+1)) > n {
		return 0
	}
	return off
}

// MCFG returns where the configuration space of segment 0's buses begins
// (bus 0) and its size; false: none that includes bus 0.
//
//go:nosplit
func MCFG(t uintptr) (base, size uint64, ok bool) {
	n := uintptr(R32(t + 4))
	for e := uintptr(mcfgFirst); e+mcfgEntry <= n; e += mcfgEntry {
		if R16(t+e+8) == 0 && R8(t+e+10) == 0 {
			return R64(t + e), (uint64(R8(t+e+11)) + 1) << 20, true
		}
	}
	return 0, 0, false
}

// FADT fields. I/O ports are 0 when absent.
type FADT struct {
	DSDT          uint64
	FACS          uint64 // memory that is shared with the firmware
	SMICmd        uint16
	Enable        uint8 // written to SMICmd to turn ACPI mode on
	PM1aEvt       uint16
	PM1bEvt       uint16
	PM1aCnt       uint16
	PM1bCnt       uint16
	PMTimer       uint16
	PMTimer32     bool // it counts 32 bits, not 24
	ResetSpace    uint8
	ResetReg      uint64 // 0: no reset register
	ResetValue    uint8
	HWReduced     bool
	AMLButton     bool  // the power button is described by a control method
	CenturyInCMOS uint8 // index of the century's byte; 0: none
}

//go:nosplit
func ReadFADT(t uintptr, f *FADT) {
	n := uintptr(R32(t + 4))
	f.DSDT = uint64(R32(t + 40))
	if n >= 148 {
		if x := R64(t + 140); x != 0 {
			f.DSDT = x
		}
	}
	f.FACS = uint64(R32(t + 36))
	if n >= 140 && f.FACS == 0 {
		f.FACS = R64(t + 132)
	}
	f.SMICmd = uint16(R32(t + 48))
	f.Enable = R8(t + 52)
	f.PM1aEvt = uint16(R32(t + 56))
	f.PM1bEvt = uint16(R32(t + 60))
	f.PM1aCnt = uint16(R32(t + 64))
	f.PM1bCnt = uint16(R32(t + 68))
	f.PMTimer = uint16(R32(t + 76))
	f.CenturyInCMOS = R8(t + 108)
	if n < 116 {
		return
	}
	flags := R32(t + 112)
	f.PMTimer32 = flags&(1<<8) != 0
	f.AMLButton = flags&(1<<4) != 0
	f.HWReduced = flags&(1<<20) != 0
	if flags&(1<<10) != 0 && n >= 129 {
		f.ResetSpace, f.ResetReg, f.ResetValue = R8(t+116), R64(t+120), R8(t+128)
	}
}

// S5 finds the \_S5 package in the DSDT at t: the sleep types that PM1a and
// PM1b control get for power-off.
//
//go:nosplit
func S5(t uintptr) (a, b uint8, ok bool) {
	n := uintptr(R32(t + 4))
	name := Sig("_S5_")
	for i := uintptr(HeaderSize); i+16 < n; i++ {
		// NameOp, an optional root prefix, the name, PackageOp
		if R32(t+i) != name || R8(t+i+4) != 0x12 {
			continue
		}
		if c := R8(t + i - 1); c != 0x08 && !(c == '\\' && R8(t+i-2) == 0x08) {
			continue
		}
		p := t + i + 5
		p += uintptr(R8(p)>>6) + 1 // PkgLength
		p++                        // the number of elements
		if a, p, ok = amlByte(p); !ok {
			return 0, 0, false
		}
		b, _, ok = amlByte(p)
		return a, b, ok
	}
	return 0, 0, false
}

// amlByte reads a small constant and returns what follows it.
//
//go:nosplit
func amlByte(p uintptr) (v uint8, next uintptr, ok bool) {
	switch R8(p) {
	case 0x00, 0x01:
		return R8(p), p + 1, true
	case 0x0a: // BytePrefix
		return R8(p + 1), p + 2, true
	}
	return 0, p, false
}
