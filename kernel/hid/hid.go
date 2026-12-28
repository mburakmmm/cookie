// Package hid reads the report descriptor of a HID device (HID 1.11 §6.2.2):
// which bits of its reports mean what. It does not matter how the device is
// attached.
package hid

// Field is one main item of the descriptor.
type Field struct {
	Report     uint8
	Output     bool
	Feature    bool
	App        uint32 // usage of the application collection it is in
	Bit        int    // where it begins, without the report's number
	Size       int    // bits of each value
	Count      int
	Variable   bool // a value for each usage; else each value names a usage
	Relative   bool
	Usages     []uint32
	Min, Max   int32
	PMin, PMax int32
	Unit       uint32
	Exp        int
}

// Kinds of reports.
const (
	Input   = 0
	Output  = 1
	Feature = 3
)

// Desc is a report descriptor, read.
type Desc struct {
	Fields   []Field     // those that hold values
	Numbered bool        // each report begins with its number
	bits     map[int]int // of each report, by number and kind
}

// Len is how many bytes a report has, without its number.
func (d *Desc) Len(kind int, report uint8) int { return (d.bits[int(report)<<2|kind] + 7) / 8 }

type global struct {
	page       uint32
	min, max   int32
	maxRaw     uint32
	pmin, pmax int32
	unit       uint32
	exp        int
	size       int
	count      int
	report     uint8
}

const maxUsages = 1024

// Parse reads as much of a descriptor as makes sense.
func Parse(b []byte) (d Desc) {
	var g global
	var stack []global
	var usages []uint32
	var low uint32
	var apps []uint32
	d.bits = map[int]int{}
	for len(b) > 0 {
		if b[0] == 0xfe { // a long item: none is defined
			if len(b) < 3 || len(b) < 3+int(b[1]) {
				return
			}
			b = b[3+int(b[1]):]
			continue
		}
		n := int(b[0] & 3)
		if n == 3 {
			n = 4
		}
		if len(b) < 1+n {
			return
		}
		tag := b[0] &^ 3
		var u uint32
		for i := 0; i < n; i++ {
			u |= uint32(b[1+i]) << (8 * i)
		}
		s := int32(u)
		if n > 0 && n < 4 {
			s = int32(u<<(32-8*n)) >> (32 - 8*n)
		}
		b = b[1+n:]
		usage := func() uint32 {
			if n < 4 {
				return g.page<<16 | u
			}
			return u
		}
		switch tag {
		case 0x04:
			g.page = u
		case 0x14:
			g.min = s
		case 0x24:
			g.max, g.maxRaw = s, u
		case 0x34:
			g.pmin = s
		case 0x44:
			g.pmax = s
		case 0x54:
			g.exp = int(int8(u<<4)) >> 4
		case 0x64:
			g.unit = u
		case 0x74:
			g.size = int(min(u, 1<<16))
		case 0x84:
			g.report, d.Numbered = uint8(u), true
		case 0x94:
			g.count = int(min(u, 1<<16))
		case 0xa4:
			if len(stack) < 16 {
				stack = append(stack, g)
			}
		case 0xb4:
			if len(stack) > 0 {
				g, stack = stack[len(stack)-1], stack[:len(stack)-1]
			}
		case 0x08:
			if len(usages) < maxUsages {
				usages = append(usages, usage())
			}
		case 0x18:
			low = usage()
		case 0x28:
			for v, hi := low, usage(); v <= hi && len(usages) < maxUsages; v++ {
				usages = append(usages, v)
			}
		case 0xa0: // collection
			a := uint32(0)
			if len(apps) > 0 {
				a = apps[len(apps)-1]
			}
			if u == 1 && len(usages) > 0 {
				a = usages[0]
			}
			if len(apps) < 64 {
				apps = append(apps, a)
			}
		case 0xc0:
			if len(apps) > 0 {
				apps = apps[:len(apps)-1]
			}
		case 0x80, 0x90, 0xb0: // input, output, feature
			key := int(g.report)<<2 | int(tag>>4&3)
			pos := d.bits[key]
			if g.size*g.count > 8*4096 {
				return
			}
			d.bits[key] = pos + g.size*g.count
			if u&1 == 0 && g.size > 0 && g.size <= 32 && len(usages) > 0 && len(d.Fields) < 512 {
				f := Field{Report: g.report, Output: tag == 0x90, Feature: tag == 0xb0, Bit: pos, Size: g.size, Count: g.count, Variable: u&2 != 0, Relative: u&4 != 0,
					Usages: usages, Min: g.min, Max: g.max, PMin: g.pmin, PMax: g.pmax, Unit: g.unit, Exp: g.exp}
				if f.Min >= 0 && f.Max < 0 { // a maximum meant without a sign
					f.Max = int32(min(g.maxRaw, 1<<31-1))
				}
				if len(apps) > 0 {
					f.App = apps[len(apps)-1]
				}
				d.Fields = append(d.Fields, f)
			}
		}
		if tag&0x0c == 0 || tag == 0x80 || tag == 0x90 || tag == 0xb0 { // a main item ends the local ones
			usages, low = nil, 0
		}
	}
	return
}

// Value reads value i of the field from a report.
func (f *Field) Value(rep []byte, i int) int32 {
	at := f.Bit + i*f.Size
	if at+f.Size > len(rep)*8 {
		return 0
	}
	var v uint64
	for k := 0; k <= (at%8+f.Size-1)/8; k++ {
		v |= uint64(rep[at/8+k]) << (8 * k)
	}
	u := uint32(v >> (at % 8) & (1<<f.Size - 1))
	if f.Min < 0 {
		return int32(u<<(32-f.Size)) >> (32 - f.Size)
	}
	return int32(u)
}

// Set writes value i of the field into a report.
func (f *Field) Set(rep []byte, i int, v uint32) {
	at := f.Bit + i*f.Size
	for k := 0; k < f.Size && at+k < len(rep)*8; k++ {
		rep[(at+k)/8] &^= 1 << ((at + k) % 8)
		rep[(at+k)/8] |= byte(v>>k&1) << ((at + k) % 8)
	}
}

// Usage of value i.
func (f *Field) Usage(i int) uint32 { return f.Usages[min(i, len(f.Usages)-1)] }

// Resolution in units per mm, of a field that gives its length; else 0.
func (f *Field) Resolution() int32 {
	mm := 0.0
	switch f.Unit {
	case 0x11: // cm
		mm = 10
	case 0x13: // inch
		mm = 25.4
	}
	for e := f.Exp; e > 0; e-- {
		mm *= 10
	}
	for e := f.Exp; e < 0; e++ {
		mm /= 10
	}
	if l := float64(f.PMax-f.PMin) * mm; l > 0 {
		return int32(float64(int64(f.Max)-int64(f.Min))/l + 0.5)
	}
	return 0
}
