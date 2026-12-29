// Package backlight sets the light behind the screen of a notebook at the
// chip that makes the picture, where the firmware cannot: AMD's processors
// with display engine 2.1 (Renoir, Lucienne, Cezanne, Barcelo). The registers
// and how they go together are from AMD's own driver (MIT, see NOTICE). What
// the firmware has set up is kept; only how long the light is on within each
// period changes. Nothing else of the graphics chip is touched.
//
// Written from the description and tested on imitated registers only: not
// yet tried on a real machine.
package backlight

import (
	"fmt"
	"io"
	"time"

	"cookie/arch"
	"cookie/kernel/linux"
	"cookie/shim"
)

// Version is this driver's own: a change to it needs a new one
// (scripts/driver-versions.sh, CHANGELOG.md).
const Version = "0.1.0"

// In bytes: the display engine's third segment begins at word 0x34c0.
const (
	regCtl    = (0x34c0 + 0x2888) * 4
	regPeriod = (0x34c0 + 0x288a) * 4
	regLock   = (0x34c0 + 0x288b) * 4

	ctlOn       = 1 << 31
	lockHeld    = 1 << 0
	lockPending = 1 << 8
	lockAlone   = 1 << 31 // changes do not wait for the rest of the engine

	steps = 255
)

type regs interface {
	read(at uintptr) uint32
	write(at uintptr, v uint32)
}

type mmio uintptr

func (m mmio) read(at uintptr) uint32     { return arch.MMIORead32(uintptr(m) + at) }
func (m mmio) write(at uintptr, v uint32) { arch.MMIOWrite32(uintptr(m)+at, v) }

type light struct {
	r      regs
	period uint64
	bits   uint // of the counter
}

// open looks whether the firmware has left a light that is on.
func open(r regs) (*light, error) {
	ctl, p := r.read(regCtl), r.read(regPeriod)
	if ctl == 0xffffffff || p == 0xffffffff {
		return nil, fmt.Errorf("the registers do not answer")
	}
	l := &light{r: r, bits: uint(p >> 16 & 15)}
	if l.bits == 0 {
		l.bits = 16
	}
	l.period = uint64(p) & (1<<l.bits - 1)
	if ctl&ctlOn == 0 || l.period == 0 || ctl&0xffff < 2 {
		return nil, fmt.Errorf("the firmware has not set it up (control %08x, period %08x)", ctl, p)
	}
	return l, nil
}

func (l *light) get() int {
	v := uint64(l.r.read(regCtl)&0xffff) << l.bits / l.period // of 1<<16
	return int(min((v*steps+1<<15)>>16, steps))
}

func (l *light) set(v int) {
	v = max(0, min(v, steps))
	part := uint64(v) * (1<<16 - 1) / steps
	if v == steps {
		part = 1 << 16
	}
	d := part * l.period
	d = d>>l.bits + d>>(l.bits-1)&1
	r := l.r
	r.write(regLock, r.read(regLock)|lockAlone|lockHeld)
	r.write(regCtl, r.read(regCtl)&^0xffff|uint32(min(d, 0xffff)))
	r.write(regLock, r.read(regLock)&^lockHeld)
	for end := time.Now().Add(20 * time.Millisecond); r.read(regLock)&lockPending != 0 && time.Now().Before(end); {
		time.Sleep(100 * time.Microsecond)
	}
}

// found is the chip, if there is one that this package knows.
func found() (shim.PCIDev, bool) {
	for _, d := range shim.PCIDevices() {
		if d.Vendor == 0x1002 && d.Class>>16 == 3 {
			switch d.Device {
			case 0x1636, 0x1638, 0x164c, 0x15e7:
				return d, true
			}
		}
	}
	return shim.PCIDev{}, false
}

// Attach takes the light, if it can; ok tells the ACPI driver to leave it.
func Attach(k *linux.Kernel, log io.Writer) (ok bool) {
	d, ok := found()
	if !ok {
		return false
	}
	say := func(f string, a ...any) {
		fmt.Fprintf(log, "[backlight] %s: "+f+"\n", append([]any{d.Name()}, a...)...)
	}
	va, size, ok := d.Map(5)
	if !ok || size < regLock+4 {
		say("no registers")
		return false
	}
	l, err := open(mmio(va))
	if err != nil {
		say("%v", err)
		return false
	}
	k.UseDriver("backlight", Version)
	k.AddBacklight(linux.Backlight{Name: "amdgpu_bl0", Kind: "raw", Path: append([]string{"pci0000:00"}, d.Path()...), Max: steps, Get: l.get, Set: l.set, Off: true})
	say("the light of the screen, at %d of %d", l.get(), steps)
	return true
}
