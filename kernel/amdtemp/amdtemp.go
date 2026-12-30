// Package amdtemp reads the temperature that AMD's processors from Zen on
// steer their speed and fans by. Programs find it where Linux has it:
// /sys/class/hwmon, a device named k10temp whose temp1 is "Tctl".
//
// Register facts are from AMD's "Open-Source Register Reference for AMD
// Family 17h Processors" (56255), 4.2.1, and from the ksmn driver of OpenBSD
// and amdtemp of FreeBSD (which later chips have it at the same address).
package amdtemp

import (
	"fmt"
	"io"

	"cookie/kernel/linux"
	"cookie/shim"
)

// Version is this driver's own: a change to it needs a new one
// (scripts/driver-versions.sh, CHANGELOG.md).
const Version = "0.1.0"

const (
	// The root complex's window to the registers of the processor's own network.
	cfgAddr, cfgData = 0x60, 0x64

	regCurrent = 0x59800 // bits 31..21: eighths of a degree
	rangeSel   = 1 << 19 // counted from -49 degrees
	tjSel      = 3 << 16 // the same, said by the firmware
)

// The root complexes of the processors that have it: Zen (1450), its
// notebook chips (15d0, 1630), Zen 2 (1480), Zen 3 and 4 (14b5, 14d8, 14e8).
var roots = map[uint16]bool{0x1450: true, 0x15d0: true, 0x1630: true, 0x1480: true, 0x14b5: true, 0x14d8: true, 0x14e8: true}

// milli is the temperature in thousandths of a degree Celsius.
func milli(v uint32) int {
	t := int(v>>21) * 125
	if v&rangeSel != 0 || v&tjSel == tjSel {
		t -= 49000
	}
	return t
}

// Attach looks for the sensor and shows it.
func Attach(k *linux.Kernel, log io.Writer) bool {
	for _, d := range shim.PCIDevices() {
		if d.Vendor != 0x1022 || !roots[d.Device] || d.Class>>8 != 0x0600 {
			continue
		}
		read := func() uint32 { return d.Window32(cfgAddr, regCurrent, cfgData) }
		if v := read(); v == 0 || v == 0xffffffff || milli(v) < -20000 || milli(v) > 150000 {
			fmt.Fprintf(log, "[amdtemp] %s: the sensor says %#x: not used\n", d.Name(), v)
			return false
		}
		k.AddDevice(linux.SysDevice{Path: []string{"pci0000:00", "0000:" + d.Name(), "hwmon", "hwmon0"}, Class: "hwmon",
			Attrs: map[string]string{"name": "k10temp\n", "temp1_label": "Tctl\n"},
			Live:  map[string]func() string{"temp1_input": func() string { return fmt.Sprintln(milli(read())) }}})
		fmt.Fprintf(log, "[amdtemp] %s: the processor's sensor, %d degrees now\n", d.Name(), milli(read())/1000)
		return true
	}
	return false
}
