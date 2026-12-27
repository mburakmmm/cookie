package usb

// The report descriptor of a HID device (HID 1.11 §6.2.2): which bits of its
// reports mean what.

type hidField struct {
	report   uint8
	output   bool
	app      uint32 // usage of the collection it is in
	bit      int    // where it begins, without the report's number
	size     int    // bits of each value
	count    int
	variable bool // a value for each usage; else each value names a usage
	relative bool
	usages   []uint32
	min, max int32
	pmin     int32
	pmax     int32
	unit     uint32
	exp      int
}

type hidGlobal struct {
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

const hidMaxUsages = 1024

func hidParse(b []byte) (fields []hidField, numbered bool) {
	var g hidGlobal
	var stack []hidGlobal
	var usages []uint32
	var low uint32
	var apps []uint32
	at := map[int]int{} // bits so far, by report and direction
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
			g.report, numbered = uint8(u), true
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
			if len(usages) < hidMaxUsages {
				usages = append(usages, usage())
			}
		case 0x18:
			low = usage()
		case 0x28:
			for v, hi := low, usage(); v <= hi && len(usages) < hidMaxUsages; v++ {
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
			pos := at[key]
			if g.size*g.count > 8*4096 {
				return
			}
			at[key] = pos + g.size*g.count
			if tag != 0xb0 && u&1 == 0 && g.size > 0 && g.size <= 32 && len(usages) > 0 && len(fields) < 256 {
				f := hidField{report: g.report, output: tag == 0x90, bit: pos, size: g.size, count: g.count, variable: u&2 != 0, relative: u&4 != 0,
					usages: usages, min: g.min, max: g.max, pmin: g.pmin, pmax: g.pmax, unit: g.unit, exp: g.exp}
				if f.min >= 0 && f.max < 0 { // a maximum meant without a sign
					f.max = int32(min(g.maxRaw, 1<<31-1))
				}
				if len(apps) > 0 {
					f.app = apps[len(apps)-1]
				}
				fields = append(fields, f)
			}
		}
		if tag&0x0c == 0 || tag == 0x80 || tag == 0x90 || tag == 0xb0 { // a main item ends the local ones
			usages, low = nil, 0
		}
	}
	return
}

// value reads value i of the field from a report.
func (f *hidField) value(rep []byte, i int) int32 {
	at := f.bit + i*f.size
	if at+f.size > len(rep)*8 {
		return 0
	}
	var v uint64
	for k := 0; k <= (at%8+f.size-1)/8; k++ {
		v |= uint64(rep[at/8+k]) << (8 * k)
	}
	u := uint32(v >> (at % 8) & (1<<f.size - 1))
	if f.min < 0 {
		return int32(u<<(32-f.size)) >> (32 - f.size)
	}
	return int32(u)
}

// usage of value i.
func (f *hidField) usage(i int) uint32 { return f.usages[min(i, len(f.usages)-1)] }
