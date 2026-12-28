package usb

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strings"

	"cookie/kernel/linux"
)

// Keyboards, mice and tablets, as /dev/input/eventN. What Linux names a
// usage is in linux/input-event-codes.h; the usages are in the HID Usage
// Tables. Game controllers, touch screens and hi-resolution wheels'
// features are not handled.

const (
	classHID = 3

	evKey, evRel, evAbs, evMsc, evLed, evRep = 1, 2, 3, 4, 0x11, 0x14
	mscScan                                  = 4
	relHWheel, relWheel, relWheelHi, relHWHi = 6, 8, 0x0b, 0x0c
	btnMisc, btnMouse, keyUnknown            = 0x100, 0x110, 240

	pageDesktop, pageKeys, pageLED, pageButton, pageConsumer = 1, 7, 8, 9, 0x0c
)

var hidKeys = func() (t [256]uint16) {
	copy(t[4:], []uint16{30, 48, 46, 32, 18, 33, 34, 35, 23, 36, 37, 38, 50, 49, 24, 25, 16, 19, 31, 20, 22, 47, 17, 45, 21, 44, // A to Z
		2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 28, 1, 14, 15, 57, 12, 13, 26, 27, 43, 43, 39, 40, 41, 51, 52, 53, 58,
		59, 60, 61, 62, 63, 64, 65, 66, 67, 68, 87, 88, 99, 70, 119, 110, 102, 104, 111, 107, 109, 106, 105, 108, 103,
		69, 98, 55, 74, 78, 96, 79, 80, 81, 75, 76, 77, 71, 72, 73, 82, 83, 86, 127, 116, 117,
		183, 184, 185, 186, 187, 188, 189, 190, 191, 192, 193, 194, 134, 138, 130, 132, 128, 129, 131, 137, 133, 135, 136, 113, 115, 114})
	t[0x85] = 121
	copy(t[0x87:], []uint16{89, 93, 124, 92, 94, 95})
	copy(t[0x90:], []uint16{122, 123, 90, 91, 85})
	t[0xb6], t[0xb7] = 179, 180
	copy(t[0xe0:], []uint16{29, 42, 56, 125, 97, 54, 100, 126,
		// Beyond the standard, but some keyboards' media keys are here.
		164, 166, 165, 163, 161, 115, 114, 113, 150, 158, 159, 128, 136, 177, 178, 176, 142, 152, 173, 140})
	for i := range t {
		if i > 3 && t[i] == 0 {
			t[i] = keyUnknown
		}
	}
	return
}()

var hidConsumer = map[uint32]uint16{0x30: 116, 0x32: 142, 0x40: 139, 0x6f: 225, 0x70: 224, 0xb5: 163, 0xb6: 165, 0xb7: 166, 0xb8: 161, 0xcd: 164,
	0xe2: 113, 0xe9: 115, 0xea: 114, 0x183: 171, 0x18a: 155, 0x192: 140, 0x194: 144, 0x221: 217, 0x223: 172, 0x224: 158, 0x225: 159, 0x226: 128, 0x227: 173, 0x22a: 156}

// evCode is the event of a usage.
func evCode(f *hidField, u uint32) (typ, code uint16, ok bool) {
	id := u & 0xffff
	switch u >> 16 {
	case pageDesktop:
		switch {
		case id >= 0x30 && id <= 0x35 && f.relative:
			return evRel, uint16(id - 0x30), true
		case id >= 0x30 && id <= 0x35:
			return evAbs, uint16(id - 0x30), true
		case id == 0x38 && f.relative:
			return evRel, relWheel, true
		case id >= 0x81 && id <= 0x83:
			return evKey, [...]uint16{116, 142, 143}[id-0x81], true
		}
	case pageKeys:
		if id < 256 && hidKeys[id] != 0 {
			return evKey, hidKeys[id], true
		}
	case pageButton:
		if id == 0 || id > 16 {
			return
		}
		if f.app == pageDesktop<<16|1 || f.app == pageDesktop<<16|2 {
			return evKey, uint16(btnMouse + id - 1), true
		}
		return evKey, uint16(btnMisc + id - 1), true
	case pageConsumer:
		if id == 0x238 && f.relative {
			return evRel, relHWheel, true
		}
		if c := hidConsumer[id]; c != 0 {
			return evKey, c, true
		}
	case pageLED:
		if id >= 1 && id <= 5 {
			return evLed, [...]uint16{0, 1, 2, 3, 4}[id-1], true
		}
	}
	return
}

type hid struct {
	d        *Device
	f        *Interface
	fields   []hidField
	numbered bool
	old      map[*hidField][]int32
	emit     func(typ, code uint16, value int32)
	out      map[uint8][]byte // output reports as last sent
}

func setBit(b map[int][]byte, typ, code int) {
	if b[typ] == nil {
		b[typ] = make([]byte, 0x300/8)
	}
	b[typ][code>>3] |= 1 << (code & 7)
}

func startHID(k *linux.Kernel, d *Device, f *Interface) error {
	version, length := uint16(0), 0
	for x := f.Extra; len(x) >= 2 && int(x[0]) >= 2 && int(x[0]) <= len(x); x = x[x[0]:] {
		if x[1] == 0x21 && x[0] >= 9 {
			version, length = binary.LittleEndian.Uint16(x[2:]), int(binary.LittleEndian.Uint16(x[7:]))
		}
	}
	if length == 0 || length > 4096 {
		return errors.New("usb: HID without a report descriptor")
	}
	b := make([]byte, length)
	n, err := d.Control(0x81, reqDescriptor, 0x22<<8, uint16(f.Number), b)
	if err != nil {
		return err
	}
	h := &hid{d: d, f: f, old: map[*hidField][]int32{}, out: map[uint8][]byte{}}
	h.fields, h.numbered = hidParse(b[:n])
	in := linux.InputDevice{Name: strings.TrimSpace(d.Maker + " " + d.Name), Phys: fmt.Sprintf("usb-0000:%s/input%d", d.path, f.Number),
		Uniq: d.Serial, ID: [4]uint16{3, d.Vendor, d.Product, version}, Bits: map[int][]byte{}, Abs: map[int][5]int32{}}
	if in.Name == "" {
		in.Name = fmt.Sprintf("HID %04x:%04x", d.Vendor, d.Product)
	}
	keyboard := false
	for i := range h.fields {
		f := &h.fields[i]
		for j, u := range f.usages {
			if f.variable && j >= f.count {
				break
			}
			typ, code, ok := evCode(f, u)
			if !ok || f.output != (typ == evLed) {
				continue
			}
			setBit(in.Bits, int(typ), int(code))
			switch {
			case typ == evKey:
				setBit(in.Bits, evMsc, mscScan)
				keyboard = keyboard || u>>16 == pageKeys
			case typ == evAbs:
				in.Abs[int(code)] = [5]int32{f.min, f.max, 0, 0, resolution(f)}
			case typ == evRel && code == relWheel:
				setBit(in.Bits, evRel, relWheelHi)
			case typ == evRel && code == relHWheel:
				setBit(in.Bits, evRel, relHWHi)
			}
		}
		h.old[f] = make([]int32, f.count)
	}
	if in.Bits[evKey] == nil && in.Bits[evRel] == nil && in.Bits[evAbs] == nil {
		return errors.New("usb: HID with nothing this kernel knows")
	}
	if keyboard {
		in.Bits[evRep] = []byte{3}
	}
	if in.Bits[evLed] != nil {
		in.Status = h.light
	}
	if f.Sub == 1 {
		d.Control(0x21, 11, 1, uint16(f.Number), nil) // reports as described, not the BIOS's
	}
	d.Control(0x21, 10, 0, uint16(f.Number), nil) // a report only when something changes (few obey, none must)
	for _, e := range f.Endpoints {
		if e.Kind == epInt && e.Address&dirIn != 0 {
			var remove func()
			h.emit, remove = k.AddInputDevice(in)
			d.whenGone(remove)
			return d.Listen(e.Address, max(e.MaxPacket&0x7ff, h.longest()), 4, h.report)
		}
	}
	return errors.New("usb: HID without an interrupt endpoint")
}

func (h *hid) longest() (n int) {
	for _, f := range h.fields {
		if !f.output {
			n = max(n, (f.bit+f.size*f.count+7)/8+1)
		}
	}
	return min(n, 4096)
}

// resolution in units per mm, of a field that gives its length.
func resolution(f *hidField) int32 {
	mm := 0.0
	switch f.unit {
	case 0x11: // cm
		mm = 10
	case 0x13: // inch
		mm = 25.4
	}
	for e := f.exp; e > 0; e-- {
		mm *= 10
	}
	for e := f.exp; e < 0; e++ {
		mm /= 10
	}
	if l := float64(f.pmax-f.pmin) * mm; l > 0 {
		return int32(float64(int64(f.max)-int64(f.min))/l + 0.5)
	}
	return 0
}

// report turns one from the device into events.
func (h *hid) report(b []byte) {
	id := uint8(0)
	if h.numbered {
		if len(b) == 0 {
			return
		}
		id, b = b[0], b[1:]
	}
	any := false
	for i := range h.fields {
		f := &h.fields[i]
		if f.output || f.report != id || len(b)*8 < f.bit+f.size*f.count {
			continue
		}
		any = true
		old := h.old[f]
		if f.variable {
			for j := range old {
				v := f.value(b, j)
				if f.min < f.max && !f.relative && (v < f.min || v > f.max) {
					continue // no value (HID 1.11 §5.10)
				}
				h.event(f, f.usage(j), v, old[j])
				old[j] = v
			}
			continue
		}
		now := make([]int32, f.count)
		full := false
		for j := range now {
			now[j] = f.value(b, j)
			full = full || h.named(f, now[j]) == pageKeys<<16|1 // more keys than it can say
		}
		if full {
			continue
		}
		for j := range now {
			if !has(now, old[j]) {
				h.event(f, h.named(f, old[j]), 0, 1)
			}
			if !has(old, now[j]) {
				h.event(f, h.named(f, now[j]), 1, 0)
			}
		}
		copy(old, now)
	}
	if any {
		h.emit(0, 0, 0)
	}
}

func has(l []int32, v int32) bool {
	for _, x := range l {
		if x == v {
			return true
		}
	}
	return false
}

// named is the usage that value v of an array names; 0: none.
func (h *hid) named(f *hidField, v int32) uint32 {
	if i := int64(v) - int64(f.min); v <= f.max && i >= 0 && i < int64(len(f.usages)) {
		return f.usages[i]
	}
	return 0
}

func (h *hid) event(f *hidField, u uint32, v, old int32) {
	typ, code, ok := evCode(f, u)
	if !ok || typ == evLed {
		return
	}
	switch typ {
	case evKey:
		if v = min(max(v, 0), 1); v == min(max(old, 0), 1) {
			return
		}
		h.emit(evMsc, mscScan, int32(u))
	case evRel:
		if h.emit(typ, code, v); code == relWheel {
			h.emit(evRel, relWheelHi, 120*v)
		} else if code == relHWheel {
			h.emit(evRel, relHWHi, 120*v)
		}
		return
	}
	h.emit(typ, code, v)
}

// light switches one of the keyboard's lights.
func (h *hid) light(typ, code uint16, value int32) error {
	if typ != evLed {
		return nil
	}
	for i := range h.fields {
		f := &h.fields[i]
		if !f.output || !f.variable || f.size != 1 {
			continue
		}
		for j := 0; j < f.count && j < len(f.usages); j++ {
			if t, c, ok := evCode(f, f.usages[j]); !ok || t != evLed || c != code {
				continue
			}
			n := 0
			for _, g := range h.fields {
				if g.output && g.report == f.report {
					n = max(n, (g.bit+g.size*g.count+7)/8)
				}
			}
			if h.out[f.report] == nil {
				h.out[f.report] = make([]byte, n+1)
				h.out[f.report][0] = f.report
			}
			o, at := h.out[f.report], f.bit+j
			o[1+at/8] &^= 1 << (at % 8)
			if value != 0 {
				o[1+at/8] |= 1 << (at % 8)
			}
			if !h.numbered {
				o = o[1:]
			}
			_, err := h.d.Control(0x21, 9, 2<<8|uint16(f.report), uint16(h.f.Number), o)
			return err
		}
	}
	return nil
}
