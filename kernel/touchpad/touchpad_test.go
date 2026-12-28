package touchpad

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"io"
	"strings"
	"testing"

	"cookie/kernel/hid"
)

// The report descriptor of an ELAN 04f3:312b, which Linux shows in
// /sys/bus/hid: a mouse, a touchpad that tells one finger per report, and
// the reports that switch between them.
var elan, _ = hex.DecodeString("05010902a10185010901a10005091901290215002501750195028102950681030501093009311581257f750895028106750895058103c00600ff0901850e09c5150026ff0075089504b102c00600ff0901a101855c0901950b75088106850d09c5150026ff0075089504b102850c09c696d0027508b102850b09c795427508b102c0050d0905a10185040922a102150025010947094295027501810275019502810395017504250f095181020501150026840c7510550e6513093035004690019501810246f30026990726990709318102050d150025649503c0550c66011047ffff000027ffff000075109501095681020954257f9501750881020509090125017501950181029507810309c5750895028103050d85020955095975049502250fb102850709607501950115002501b102950fb1030600ff0600ff850609c5150026ff007508960001b102c0050d090ea10185030922a10009521500250a75109501b102c00922a100850509570958750195022501b102950eb103c0c0")

// model is an ELAN as HID over I2C.
type model struct {
	features map[byte][]byte
	power    bool
	pending  [][]byte
}

func (m *model) transfer(addr uint16, w, r []byte) error {
	if addr != 0x15 {
		return fmt.Errorf("nobody at %#x", addr)
	}
	answer := func(b []byte) { copy(r, append(b, bytes.Repeat([]byte{0xff}, len(r))...)) }
	switch {
	case len(w) == 0:
		if len(m.pending) == 0 {
			answer([]byte{0, 0})
			return nil
		}
		b := m.pending[0]
		m.pending = m.pending[1:]
		answer(append([]byte{byte(len(b) + 2), byte((len(b) + 2) >> 8)}, b...))
	case bytes.Equal(w, []byte{1, 0}):
		b := make([]byte, 30)
		for i, v := range []uint16{30, 0x100, uint16(len(elan)), 2, 3, 15, 0, 0, 5, 6, 0x4f3, 0x312b, 4} {
			le.PutUint16(b[2*i:], v)
		}
		answer(b)
	case bytes.Equal(w, []byte{2, 0}) && m.power:
		answer(elan)
	case bytes.Equal(w, []byte{5, 0, 0, 8}):
		m.power = true
	case bytes.Equal(w, []byte{5, 0, 0, 1}) && m.power:
		m.features = map[byte][]byte{2: {0x35}, 3: {0, 0}, 5: {0, 0}, 7: {0, 0}}
	case len(w) == 6 && w[3] == cmdGet && w[2]>>4 == 3 && w[4] == 6:
		f := m.features[w[2]&15]
		answer(append([]byte{byte(3 + len(f)), 0, w[2] & 15}, f...))
	case len(w) > 9 && w[3] == cmdSet && w[2]>>4 == 3 && w[4] == 6 && int(le.Uint16(w[6:])) == len(w)-6 && w[8] == w[2]&15:
		if len(w)-9 != len(m.features[w[8]]) {
			return fmt.Errorf("feature %d of %d bytes", w[8], len(w)-9)
		}
		m.features[w[8]] = w[9:]
	default:
		return fmt.Errorf("not understood: % x", w)
	}
	return nil
}

// flat is registers without a will of their own.
type flat map[uintptr]uint32

func (f flat) rd(r uintptr) uint32    { return f[r] }
func (f flat) wr(r uintptr, v uint32) { f[r] = v }

// rep is a report of the ELAN: one finger.
func rep(id int, tip, sure bool, x, y, count, clock int, click bool) []byte {
	b := make([]byte, 12)
	b[0] = 4
	bit := func(on bool, v byte) byte {
		if on {
			return v
		}
		return 0
	}
	b[1] = bit(sure, 1) | bit(tip, 2) | byte(id)<<4
	le.PutUint16(b[2:], uint16(x))
	le.PutUint16(b[4:], uint16(y))
	le.PutUint16(b[6:], uint16(clock))
	b[8], b[9] = byte(count), bit(click, 1)
	return b
}

func openModel(t *testing.T) (*Pad, *model, *strings.Builder) {
	m := &model{}
	p, err := open(Place{Parts: []part{parts[1], parts[0]}, Pin: 9, PinLow: true}, m, flat{}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	p.Listen(func(typ, code uint16, v int32) {
		if typ == 0 {
			out.WriteString("| ")
		} else if typ != evMsc {
			fmt.Fprintf(&out, "%d/%x/%d ", typ, code, v)
		}
	})
	return p, m, &out
}

func TestOpen(t *testing.T) {
	p, m, _ := openModel(t)
	if got := fmt.Sprint(m.features); got != "map[2:[53] 3:[3 0] 5:[3 0] 7:[0 0]]" {
		t.Error("features", got)
	}
	d := p.Device()
	if d.Name != "ELAN0504:00 04F3:312B Touchpad" || p.t.max != 5 {
		t.Error(d.Name, p.t.max)
	}
	// What Linux 7.0 says of the same device.
	for a, want := range map[int][5]int32{0: {0, 3204, 0, 0, 32}, 1: {0, 1945, 0, 0, 32}, 0x2f: {0, 4}, 0x35: {0, 3204, 0, 0, 32}, 0x36: {0, 1945, 0, 0, 32}, 0x37: {0, 2}, 0x39: {0, 65535}} {
		if d.Abs[a] != want {
			t.Errorf("axis %#x: %v, not %v", a, d.Abs[a], want)
		}
	}
	if got := hex.EncodeToString(d.Bits[evAbs]); got != "030000000080e002" || len(d.Abs) != 7 {
		t.Error("axes", got)
	}
	if got := strings.TrimRight(hex.EncodeToString(d.Bits[evKey]), "0"); got != strings.Repeat("00", 0x22)+"01000000000020e5" {
		t.Error("keys", got)
	}
}

func TestTouch(t *testing.T) {
	for _, c := range []struct {
		name string
		in   [][]byte
		want string
	}{
		{"a finger moves and leaves", [][]byte{rep(0, true, true, 100, 200, 1, 1, false), rep(0, true, true, 110, 200, 1, 2, false), rep(0, false, true, 110, 200, 1, 3, false)},
			"s0 id0 100,200 n1 p100,200 | s0 id0 110,200 n1 p110,200 | s0 id-1 n0 | "},
		{"two fingers in two reports each", [][]byte{rep(0, true, true, 100, 200, 2, 1, false), rep(1, true, true, 500, 600, 0, 1, false),
			rep(0, false, true, 100, 200, 2, 2, false), rep(1, true, true, 510, 600, 0, 2, true)},
			"s0 id0 100,200 s1 id1 500,600 n2 p100,200 | s1 id1 510,600 s0 id-1 n1 p510,600 click | "},
		{"a palm", [][]byte{rep(3, true, false, 9, 9, 1, 1, false)}, "s0 id0 palm 9,9 n1 p9,9 | "},
		{"more fingers than are told", [][]byte{rep(0, true, true, 1, 1, 2, 1, false), rep(0, true, true, 2, 2, 1, 2, false)}, "s0 id0 1,1 s0 id0 2,2 n1 p2,2 | "},
		{"too short, and another report", [][]byte{{4, 3, 1}, {1, 0, 1, 1}, {}}, ""},
	} {
		p, m, _ := openModel(t)
		out := ""
		n := 0
		p.Listen(func(typ, code uint16, v int32) {
			switch {
			case typ == evAbs && code == mtSlot:
				out += fmt.Sprintf("s%d ", v)
			case typ == evAbs && code == mtTracking:
				out += fmt.Sprintf("id%d ", v)
			case typ == evAbs && code == mtTool && v == toolPalm:
				out += "palm "
			case typ == evAbs && code == mtX:
				out += fmt.Sprintf("%d,", v)
			case typ == evAbs && code == mtY, typ == evAbs && code == absY:
				out += fmt.Sprintf("%d ", v)
			case typ == evAbs && code == absX:
				out += fmt.Sprintf("p%d,", v)
			case typ == evKey && code == btnTouch:
				n = 0
			case typ == evKey && code != btnLeft && v == 1:
				for i, c := range btnCount {
					if i > 0 && c == code {
						n = i
					}
				}
			case typ == evKey && code == btnLeft && v == 1:
				out += "click "
			case typ == 0:
				out += "| "
			}
			if typ == evKey && code == btnFive {
				out += fmt.Sprintf("n%d ", n)
			}
		})
		m.pending = c.in
		for range c.in {
			p.gpio.wr(4*9, 0)
			b, err := p.hid.input()
			if err != nil {
				t.Fatal(err)
			}
			if len(b) > 0 {
				p.t.input(b[0], b[1:])
			}
		}
		if out != c.want {
			t.Errorf("%s:\n%s\nnot\n%s", c.name, out, c.want)
		}
		if strings.HasPrefix(c.name, "two") {
			if p.Quiet(); p.t.down() {
				t.Error("fingers stay for ever")
			}
		}
	}
}

func TestPins(t *testing.T) {
	g := flat{0: 0x001578e3, 4 * 9: 0x00050000, 4 * 63: 0xff000000, 4 * 70: 0x00050000}
	p := &Pad{Place: Place{Pin: 9, PinLow: true}, gpio: g}
	p.pinSetup()
	if g[36] != 0x00151b00 || g[0] != 0x001560e3 || g[4*63] != 0xff000000 || g[4*70] != 0x00050000 { // (pin 9 as Linux has it)
		t.Errorf("%#x %#x", g[36], g[0])
	}
	if p.Asks() {
		t.Error("the pin is high")
	}
}

// chip is the I2C controller with the model behind it, as far as the driver
// goes: a transfer happens when its last byte is queued.
type chip struct {
	m      *model
	on     bool
	tar    uint32
	w      []byte
	reads  int
	rx     []byte
	raw    uint32
	bad    string
	stalls bool
}

func (c *chip) rd(r uintptr) uint32 {
	switch r {
	case icType:
		return icMagic
	case icParam:
		return 7<<16 | 7<<8
	case icEnabled:
		if c.on {
			return 1
		}
	case icStatus:
		v := uint32(statTxRoom)
		if len(c.rx) > 0 {
			v |= statRx
		}
		return v
	case icRaw:
		return c.raw
	case icClear, icClearAbort:
		c.raw = 0
	case icData:
		if len(c.rx) == 0 {
			c.bad = "read from an empty queue"
			return 0
		}
		b := c.rx[0]
		c.rx = c.rx[1:]
		return uint32(b)
	}
	return 0
}

func (c *chip) wr(r uintptr, v uint32) {
	switch r {
	case icEnable:
		if c.on = v&1 != 0; !c.on {
			c.w, c.rx, c.reads, c.raw = nil, nil, 0, 0
		}
	case icTar:
		if c.on {
			c.bad = "address changed while on"
		}
		c.tar = v
	case icData:
		if !c.on {
			c.bad = "written while off"
		}
		if v&dataRead == 0 {
			c.w = append(c.w, byte(v))
		} else {
			if (c.reads == 0 && len(c.w) > 0) != (v&dataAgain != 0) {
				c.bad = "repeated start in the wrong place"
			}
			c.reads++
			if len(c.rx) >= 8 {
				c.bad = "queue overrun"
			}
			b := make([]byte, 700)
			if c.m.transfer(uint16(c.tar), c.w, b) == nil {
				c.rx = append(c.rx, b[c.reads-1])
			}
		}
		if v&dataStop != 0 && !c.stalls {
			c.raw |= rawStop
			if c.reads == 0 && c.m.transfer(uint16(c.tar), c.w, nil) != nil || c.tar != 0x15 {
				c.raw |= rawAbort
			}
		}
	}
}

func TestController(t *testing.T) {
	c := &chip{m: &model{}}
	b, err := openI2C(c)
	if err != nil || b.depth != 8 {
		t.Fatal(err, b)
	}
	p, err := open(Place{Parts: parts}, b, flat{}, io.Discard)
	if err != nil || c.bad != "" || p.t.max != 5 {
		t.Fatal(err, c.bad)
	}
	if err := b.transfer(0x2c, []byte{0x20, 0}, make([]byte, 30)); err == nil {
		t.Error("nobody is there, and answers")
	}
	c.stalls = true
	if err := b.transfer(0x15, []byte{1, 0}, make([]byte, 30)); err == nil || c.on {
		t.Error("a transfer without end:", err, c.on)
	}
}

// --- the DSDT ---

func object(name string, parts ...[]byte) []byte {
	body := append([]byte(name), bytes.Join(parts, nil)...)
	n := len(body) + 2
	return append([]byte{0x5b, 0x82, 0x40 | byte(n&15), byte(n >> 4)}, body...)
}

func large(kind byte, b ...byte) []byte {
	return append([]byte{kind, byte(len(b)), byte(len(b) >> 8)}, b...)
}

func example() []byte {
	fixed := func(pa uint32, n byte) []byte {
		return large(0x86, 1, byte(pa), byte(pa>>8), byte(pa>>16), byte(pa>>24), 0, n, 0, 0)
	}
	path := func(s string) []byte { return append([]byte(s), 0) }
	return bytes.Join([][]byte{bytes.Repeat([]byte{0x5b, 0x82}, 20), // looks like objects
		object("I2CC", text("AMDI0010"), fixed(0xfedc4000, 0x10)),
		object("I2CD", text("AMDI0010"), fixed(0xfedc5000, 0x10)),
		object("GPIO", text("AMDI0030"), large(0x89, 0x0d, 1, 7, 0, 0, 0), fixed(0xfed81500, 4), fixed(0xfed81200, 1)),
		object("TPAD", text("SYNA7DB5"), text("PNP0C50"), text("ELAN0504"),
			large(0x8e, append([]byte{1, 0, 1, 2, 0, 0, 1, 6, 0, 0x80, 0x1a, 6, 0, 0, 0}, path(`\_SB.I2CD`)...)...),
			large(0x8c, append([]byte{1, 0, 1, 0, 2, 0, 1, 0, 0, 0, 0, 23, 0, 0, 25, 0, 35, 0, 0, 0, 9, 0}, path(`\_SB.GPIO`)...)...)),
		{0x5b, 0x82}}, nil)
}

func TestFind(t *testing.T) {
	b := example()
	p, ok := Find(b)
	if got := fmt.Sprintf("%v %+v", ok, p); got != "true {Parts:[{name:ELAN0504 addr:21 desc:1} {name:SYNA7DB5 addr:44 desc:32}] Bus:I2CD BusPA:4275851264 Speed:400000 GPIOPA:4275574016 Pin:9 PinLow:true GSI:7 Level:true Low:true}" {
		t.Error(got)
	}
	for _, without := range []string{"PNP0C50", "AMDI0030", "AMDI0010", `\_SB.I2CD`, "ELAN0504"} {
		c := bytes.ReplaceAll(b, []byte(without), bytes.Repeat([]byte("x"), len(without)))
		if p, ok := Find(c); ok != (without == "ELAN0504") {
			t.Errorf("without %s: %+v", without, p)
		}
	}
	if _, ok := Find(nil); ok {
		t.Error("nothing has a touchpad")
	}
}

func FuzzFind(f *testing.F) {
	f.Add(example())
	f.Fuzz(func(t *testing.T, b []byte) { Find(b) })
}

func FuzzReport(f *testing.F) {
	f.Add(elan, rep(0, true, true, 1, 2, 2, 3, false))
	f.Fuzz(func(t *testing.T, desc, b []byte) {
		d := hid.Parse(desc)
		if p := newTouch(&d); p != nil {
			p.ready(5, func(uint16, uint16, int32) {})
			p.device()
			for i := 0; i < 3 && len(b) > 0; i++ {
				p.input(p.report, b[1:])
			}
			p.frame()
		}
	})
}
