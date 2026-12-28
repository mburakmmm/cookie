package shim

import "cookie/platform/pc"

// PowerButtonOpen makes the chipset note presses of the power button. err:
// why it cannot. aml: the firmware describes the button in its own bytecode,
// which nothing here reads; the chipset's bit may then stay silent.
func PowerButtonOpen() (aml bool, err string) {
	switch {
	case fadt.HWReduced:
		return false, "hardware-reduced ACPI: the machine has no fixed power button"
	case fadt.PM1aEvt == 0 || fadt.PM1aCnt == 0:
		return false, "ACPI names no power management registers"
	}
	d := apiLock()
	ok := pc.ACPIMode(&fadt)
	if ok {
		pc.ButtonOn(&fadt)
	}
	apiUnlock(d)
	if !ok {
		return false, "the firmware does not hand over power management"
	}
	return fadt.AMLButton, ""
}

// PowerButtonPressed: the button was pressed since the last call.
func PowerButtonPressed() bool {
	d := apiLock()
	p := pc.ButtonPressed(&fadt)
	apiUnlock(d)
	return p
}
