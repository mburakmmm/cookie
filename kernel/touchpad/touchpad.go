// Package touchpad drives the touchpad of a laptop that has it on I2C, as
// HID over I2C, with AMD's I2C and GPIO controllers in between. ACPI says
// where all that is (dsdt.go).
package touchpad

import (
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"time"

	"cookie/arch"
	"cookie/kernel/event"
	"cookie/kernel/hid"
	"cookie/kernel/linux"
	"cookie/shim"
)

// Version is this driver's own: a change to it needs a new one
// (scripts/driver-versions.sh, CHANGELOG.md).
const Version = "0.1.0"

// The GPIO controller (AMDI0030): a register for each pin, and one for all in
// the place of pin 63.
const (
	pins, masterPin = 144, 63

	pinLevel, pinLow       = 1 << 8, 1 << 9 // of the interrupt
	pinBoth                = 1 << 10
	pinEnable, pinUnmasked = 1 << 11, 1 << 12
	pinIsHigh              = 1 << 16
	pinPullUp, pinPullDown = 1 << 20, 1 << 21
	pinRaised              = 1 << 28 // write 1 to clear
	pinDebounce            = 0xff
	masterDone             = 1 << 29
)

type mmio uintptr

func (m mmio) rd(r uintptr) uint32    { return arch.MMIORead32(uintptr(m) + r) }
func (m mmio) wr(r uintptr, v uint32) { arch.MMIOWrite32(uintptr(m)+r, v) }

// Pad is a touchpad that answers.
type Pad struct {
	Place
	log  io.Writer
	name string
	hid  *hidI2C
	gpio regs
	t    *touch
	Bad  int // reports that could not be read, one after the other
}

// Start finds the touchpad and adds it as an input device. false: the
// machine's description has none that this knows.
func Start(k *linux.Kernel, log io.Writer) (bool, error) {
	place, ok := Find(shim.DSDT())
	if !ok {
		return false, nil
	}
	p, err := Open(place, shim.MapRegisters, log)
	if err != nil {
		return true, err
	}
	p.pinSetup()
	word := shim.LineOpen(p.GSI, p.Level, p.Low)
	p.t.emit = k.AddInput(p.Device())
	go p.run(word)
	return true, nil
}

// Open talks to the touchpad at p; mapping gives the address of registers.
func Open(p Place, mapping func(pa, size uintptr) (uintptr, bool), log io.Writer) (*Pad, error) {
	bus, ok := mapping(uintptr(p.BusPA), 0x100)
	gpio, ok2 := mapping(uintptr(p.GPIOPA), pins*4)
	if !ok || !ok2 {
		return nil, errors.New("no room for its registers")
	}
	b, err := openI2C(mmio(bus))
	if err != nil {
		return nil, err
	}
	return open(p, b, mmio(gpio), log)
}

func open(p Place, bus transferer, gpio regs, log io.Writer) (*Pad, error) {
	var errs error
	for _, part := range p.Parts {
		h, err := openHID(bus, part.addr, part.desc)
		if err != nil {
			errs = errors.Join(errs, fmt.Errorf("%s: %w", part.name, err))
			continue
		}
		d := &Pad{Place: p, log: log, name: part.name, hid: h, gpio: gpio}
		if err := d.start(); err != nil {
			return nil, fmt.Errorf("%s: %w", part.name, err)
		}
		return d, nil
	}
	return nil, errs
}

func (p *Pad) start() error {
	b, err := p.hid.start()
	if err != nil {
		return err
	}
	desc := hid.Parse(b)
	if p.t = newTouch(&desc); p.t == nil || !desc.Numbered {
		return errors.New("it has no reports of a touchpad")
	}
	most := 5
	set := map[uint8][]byte{} // what makes it a touchpad; until then it plays a mouse
	var order []uint8
	for i := range desc.Fields {
		f := &desc.Fields[i]
		if !f.Feature || !f.Variable {
			continue
		}
		for j := 0; j < f.Count; j++ {
			v := uint32(0)
			switch f.Usage(j) {
			case useMax:
				if b, err := p.hid.feature(f.Report, desc.Len(hid.Feature, f.Report)); err == nil && f.Value(b, j) > 0 {
					most = int(f.Value(b, j))
				}
				continue
			case useMode:
				v = modeTouchpad
			case useSurface, useSwitch:
				v = useYes
			case useLatency: // 0: the usual one
			default:
				continue
			}
			if set[f.Report] == nil {
				set[f.Report] = make([]byte, desc.Len(hid.Feature, f.Report))
				order = append(order, f.Report)
			}
			f.Set(set[f.Report], j, v)
		}
	}
	for _, id := range order {
		if err := p.hid.setFeature(id, set[id]); err != nil {
			return fmt.Errorf("its mode: %w", err)
		}
	}
	p.t.ready(most, func(uint16, uint16, int32) {})
	fmt.Fprintf(p.log, "[touchpad] %s %04x:%04x on %s: %d fingers\n", p.name, p.hid.vendor, p.hid.product, p.Bus, p.t.max)
	return nil
}

// Device describes it as Linux does.
func (p *Pad) Device() linux.InputDevice {
	d := p.t.device()
	d.Name = fmt.Sprintf("%s:00 %04X:%04X Touchpad", p.name, p.hid.vendor, p.hid.product)
	d.Phys = "i2c-" + p.name + ":00"
	d.ID = [4]uint16{0x18, p.hid.vendor, p.hid.product, 0x100}
	return d
}

// pinSetup lets the pin interrupt, and no other: what the firmware left on
// would hold the controller's line for ever.
func (p *Pad) pinSetup() {
	for i := uintptr(0); i < pins; i++ {
		if v := p.gpio.rd(4 * i); i != masterPin && i != uintptr(p.Pin) && v&(pinEnable|pinUnmasked) != 0 {
			p.gpio.wr(4*i, v&^(pinEnable|pinUnmasked|pinRaised))
		}
	}
	r := 4 * uintptr(p.Pin)
	v := p.gpio.rd(r)&^(pinDebounce|pinLow|pinBoth|pinPullDown) | pinLevel | pinPullUp
	if p.PinLow {
		v |= pinLow
	}
	p.gpio.wr(r, v|pinRaised)
	p.gpio.wr(r, v&^pinRaised|pinEnable|pinUnmasked)
}

func (p *Pad) pinDone() {
	r := 4 * uintptr(p.Pin)
	p.gpio.wr(r, p.gpio.rd(r)|pinRaised)
	p.gpio.wr(4*masterPin, p.gpio.rd(4*masterPin)|masterDone)
}

// Asks: the touchpad has a report.
func (p *Pad) Asks() bool {
	return p.gpio.rd(4*uintptr(p.Pin))&pinIsHigh == 0 == p.PinLow
}

// Listen gives the events to emit.
func (p *Pad) Listen(emit func(typ, code uint16, value int32)) { p.t.emit = emit }

// Take reads reports as long as there are any; false: there were none.
func (p *Pad) Take() (any bool) {
	for i := 0; i < 32 && p.Asks(); i++ {
		b, err := p.hid.input()
		if err != nil {
			if p.Bad++; p.Bad == 3 {
				fmt.Fprintf(p.log, "[touchpad] %v\n", err)
			}
			return any
		}
		p.Bad = 0
		any = true
		if len(b) > 0 {
			p.t.input(b[0], b[1:])
		}
	}
	return any
}

// Quiet: nothing has come for a while. A touchpad tells of a finger all the
// time that it is there, even if it does not move, so none is.
func (p *Pad) Quiet() {
	if p.t.down() {
		p.t.frame()
	}
}

const quiet = 100 * time.Millisecond

// run takes the reports. As long as no interrupt has come it looks by itself
// too, so that the touchpad works on a machine whose interrupt never comes.
func (p *Pad) run(word *uint32) {
	var ev *event.Waiter
	if word != nil {
		ev = event.New(word)
	} else {
		fmt.Fprintf(p.log, "[touchpad] interrupt %d cannot be used: it is asked 100 times a second\n", p.GSI)
	}
	seen, unasked, last := uint32(0), 0, time.Now()
	for {
		if ev != nil {
			seen = atomic.LoadUint32(word)
		}
		if p.Take() {
			last = time.Now()
			if ev != nil && atomic.LoadUint32(word) != 0 {
				if unasked >= 0 {
					fmt.Fprintf(p.log, "[touchpad] interrupt %d comes\n", p.GSI)
				}
				unasked = -1
			} else if ev != nil && unasked >= 0 {
				unasked++
			}
			if unasked == 5 {
				fmt.Fprintln(p.log, "[touchpad] no interrupt: it is asked 100 times a second")
			}
		} else if time.Since(last) >= quiet {
			p.Quiet()
		}
		if p.Bad > 0 { // not at once again: its line is still up
			time.Sleep(min(time.Duration(p.Bad)*10*time.Millisecond, time.Second))
		}
		p.pinDone()
		if ev != nil {
			shim.LineDone()
		}
		switch {
		case ev == nil || seen == 0:
			time.Sleep(10 * time.Millisecond)
		case p.t.down():
			ev.Wait(seen, quiet)
		default:
			ev.Wait(seen, time.Hour)
		}
	}
}
