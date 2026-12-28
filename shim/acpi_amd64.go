package shim

import (
	"unsafe"

	"cookie/platform/acpi"
)

// What kernel/ needs for a device that is not on PCI but only described by
// ACPI: the description itself, its registers, and one interrupt line.

// DSDT returns a copy of the machine's description, a program in AML that
// nobody here runs; nil: there is none.
func DSDT() []byte {
	l := apiLock()
	t := acpiTable(fadt.DSDT)
	apiUnlock(l)
	if t == 0 {
		return nil
	}
	b := make([]byte, acpi.R32(t+4))
	copy(b, unsafe.Slice((*byte)(unsafe.Pointer(t)), len(b)))
	return b
}

// MapRegisters maps the registers at pa, not cached. For normal Go code
// before the first process starts, as PCIDev.Map. Memory is refused.
func MapRegisters(pa, size uintptr) (va uintptr, ok bool) {
	if size == 0 || pa+size < pa || pa < memEnd && pa+size > memBase {
		return 0, false
	}
	l := apiLock()
	va, ok = mapDevice(pa, size)
	apiUnlock(l)
	return va, ok
}

// The one line. It may be level triggered, and what makes it drop is the
// driver's work, not the top half's: that one only masks it, and the driver
// lets it through again (LineDone).
var (
	line       isaLine
	lineOpen   bool
	lineEvents uint32 // bumped by every interrupt
)

//go:nosplit
func lineIRQ() {
	ioapic.Mask(line.gsi)
	lineEvents++
	wordMoved(uintptr(unsafe.Pointer(&lineEvents)))
}

// LineOpen routes interrupt gsi to the boot CPU. Returns the word it bumps;
// nil: there is no such line, or it is taken.
func LineOpen(gsi uint32, level, low bool) *uint32 {
	l := apiLock()
	ok := lineRoute(gsi, level, low)
	apiUnlock(l)
	if !ok {
		return nil
	}
	return &lineEvents
}

//go:nosplit
func lineRoute(gsi uint32, level, low bool) bool {
	if lineOpen || ioapic.Base == 0 || gsi == ps2Line.gsi || uartIRQ && gsi == uartGSI {
		return false
	}
	line = isaLine{gsi: gsi, level: level, low: low}
	lineOpen = ioapic.Route(gsi, vecLine, level, low, lapic.ID())
	return lineOpen
}

// LineDone lets the next interrupt through.
func LineDone() {
	l := apiLock()
	if lineOpen {
		ioapic.Unmask(line.gsi)
	}
	apiUnlock(l)
}
