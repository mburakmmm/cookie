package main

import (
	"fmt"
	"runtime"
	"time"

	"cookie/kernel/linux"
	"cookie/shim"
)

// attachPowerButton adds the machine's power button as an input device, as
// Linux's button.ko does. What a press means is for the system to decide.
func attachPowerButton(k *linux.Kernel) {
	log, _ := k.Log()
	aml, err := shim.PowerButtonOpen()
	if err != "" {
		if runtime.GOARCH == "amd64" {
			fmt.Fprintf(log, "[power] no power button: %s\n", err)
		}
		return
	}
	if aml {
		fmt.Fprintln(log, "[power] the firmware describes the power button in ACPI bytecode, which is not read: it may not work")
	}
	const evKey, keyPower, keyWakeup, busHost = 1, 116, 143, 0x19
	keys := make([]byte, 96)
	keys[keyPower/8] = 1 << (keyPower % 8)
	keys[keyWakeup/8] |= 1 << (keyWakeup % 8) // (Linux lists it too)
	emit := k.AddInput(linux.InputDevice{Name: "Power Button", Phys: "LNXPWRBN/button/input0", ID: [4]uint16{busHost, 0, 1, 0},
		Bits: map[int][]byte{evKey: keys}, NoUniq: true})
	go func() {
		for range time.Tick(200 * time.Millisecond) {
			if shim.PowerButtonPressed() {
				for _, v := range []int32{1, 0} {
					emit(evKey, keyPower, v)
					emit(0, 0, 0)
				}
			}
		}
	}()
}
