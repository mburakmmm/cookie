package touchpad

import (
	"bytes"
	"encoding/binary"
)

// Where the touchpad is. ACPI describes it in the DSDT, which is a program
// (AML), and there is nothing here that could run one. What does not depend
// on anything is written there as plain data though, and is searched for:
// which I2C controller the touchpad is on, with that one's registers, and
// which pin of the GPIO controller it interrupts with, with that one's
// registers and interrupt line. What the program would work out is the address
// on the bus, because one description serves whichever touchpad the machine
// was built with: for that the parts it names are tried.

var le = binary.LittleEndian

// part is a touchpad by its ACPI name, with the numbers its machines' DSDTs
// have beside that.
type part struct {
	name string
	addr uint16 // on the bus
	desc uint16 // register of the HID descriptor
}

var parts = []part{
	{"ELAN0504", 0x15, 0x01},
	{"SYNA7DB5", 0x2c, 0x20},
}

// Place is what the DSDT tells.
type Place struct {
	Parts      []part
	Bus        string // the controller's name
	BusPA      uint32
	Speed      uint32
	GPIOPA     uint32
	Pin        uint16
	PinLow     bool // it interrupts while it is low
	GSI        uint32
	Level, Low bool // the GPIO controller's own interrupt
}

// device is a Device object: its name and all that is in it.
type device struct {
	name string
	body []byte
}

func nameChar(c byte, first bool) bool {
	return c >= 'A' && c <= 'Z' || c == '_' || !first && c >= '0' && c <= '9'
}

// devices finds the Device objects (5b 82, a length, a name of four letters).
// Bytes that look like one but are something else do no harm: nobody asks
// for their names.
func devices(b []byte) (out []device) {
	for i := 0; i+7 < len(b); i++ {
		if b[i] != 0x5b || b[i+1] != 0x82 {
			continue
		}
		p := i + 2
		more := int(b[p] >> 6)
		n := int(b[p] & 0x3f)
		if more > 0 {
			n &= 15
		}
		if p+1+more+4 > len(b) {
			continue
		}
		for k := 0; k < more; k++ {
			n |= int(b[p+1+k]) << (4 + 8*k)
		}
		at := p + 1 + more
		if p+n > len(b) || at+4 > p+n {
			continue
		}
		name := b[at : at+4]
		if !nameChar(name[0], true) || !nameChar(name[1], false) || !nameChar(name[2], false) || !nameChar(name[3], false) {
			continue
		}
		out = append(out, device{string(name), b[at+4 : p+n]})
	}
	return out
}

func text(s string) []byte { return append(append([]byte{0x0d}, s...), 0) }

// resources calls f for each large resource descriptor of a kind in b, until
// it says that it was the one.
func resources(b []byte, kind byte, f func(r []byte) bool) bool {
	for i := 0; i+3 <= len(b); i++ {
		if b[i] != kind {
			continue
		}
		if n := 3 + int(le.Uint16(b[i+1:])); i+n <= len(b) && f(b[i:i+n]) {
			return true
		}
	}
	return false
}

// source is the last name of the path at the end of a descriptor.
func source(r []byte, at int) (string, bool) {
	if at < 0 || at >= len(r) || r[at] != '\\' || r[len(r)-1] != 0 {
		return "", false
	}
	p := r[at : len(r)-1]
	if len(p) < 5 || bytes.IndexByte(p, 0) >= 0 {
		return "", false
	}
	return string(p[len(p)-4:]), true
}

// Find looks for a touchpad on an AMD laptop's I2C controller.
func Find(dsdt []byte) (Place, bool) {
	all := devices(dsdt)
	controller := func(name, id string) []byte {
		for _, d := range all {
			if d.name == name && bytes.Contains(d.body, text(id)) {
				return d.body
			}
		}
		return nil
	}
	memory := func(b []byte) (pa uint32) { // Memory32Fixed
		resources(b, 0x86, func(r []byte) bool {
			if len(r) != 12 || le.Uint32(r[8:]) < 0x100 {
				return false
			}
			pa = le.Uint32(r[4:])
			return pa != 0 && pa&0xff == 0
		})
		return pa
	}
	for _, d := range all {
		var p Place
		if !bytes.Contains(d.body, text("PNP0C50")) {
			continue
		}
		for _, k := range parts {
			if bytes.Contains(d.body, text(k.name)) {
				p.Parts = append(p.Parts, k)
			}
		}
		if len(p.Parts) == 0 {
			continue
		}
		var bus, gpio []byte
		resources(d.body, 0x8e, func(r []byte) bool { // I2cSerialBus
			if len(r) < 20 || r[5] != 1 || le.Uint16(r[10:]) != 6 {
				return false
			}
			name, ok := source(r, 18)
			if ok {
				bus, p.Bus, p.Speed = controller(name, "AMDI0010"), name, le.Uint32(r[12:])
			}
			return bus != nil
		})
		resources(d.body, 0x8c, func(r []byte) bool { // GpioInt
			if len(r) < 26 || r[4] != 0 || r[7]&1 != 0 { // (level only)
				return false
			}
			pin, src := int(le.Uint16(r[14:])), int(le.Uint16(r[17:]))
			name, ok := source(r, src)
			if ok && pin >= 23 && pin+2 <= src {
				gpio, p.Pin, p.PinLow = controller(name, "AMDI0030"), le.Uint16(r[pin:]), r[7]>>1&3 == 1
			}
			return gpio != nil
		})
		if bus == nil || gpio == nil || p.Pin == masterPin || p.Pin >= pins {
			continue
		}
		p.BusPA, p.GPIOPA = memory(bus), memory(gpio)
		irq := resources(gpio, 0x89, func(r []byte) bool { // Interrupt
			if len(r) != 9 || r[4] != 1 {
				return false
			}
			p.GSI, p.Level, p.Low = le.Uint32(r[5:]), r[3]&2 == 0, r[3]&4 != 0
			return p.GSI < 256
		})
		if p.BusPA != 0 && p.GPIOPA != 0 && irq {
			return p, true
		}
	}
	return Place{}, false
}
