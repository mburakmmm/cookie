package usb

import (
	"bytes"
	"encoding/binary"
	"math/rand"
	"testing"
)

// A camera as its descriptors describe it: YUYV 640x480 and 320x240, MJPEG
// 1280x720, on a controller of high speed.
const camConfig = "09 02 00 00 02 01 00 80 fa  08 0b 00 02 0e 03 00 00" +
	"09 04 00 00 01 0e 01 00 00  0d 24 01 00 01 4d 00 c0 e1 e4 00 01 01  12 24 02 01 01 02 00 00 00 00 00 00 00 00 03 00 00 00" +
	"0b 24 05 02 01 00 00 02 7f 17 00  09 24 03 03 01 01 00 02 00  07 05 83 03 10 00 06" +
	"09 04 01 00 00 0e 02 00 00  0f 24 01 02 00 00 81 00 03 00 00 00 01 00 00" +
	"1b 24 04 01 02 59 55 59 32 00 00 10 00 80 00 00 aa 00 38 9b 71 10 01 00 00 00 00" +
	"26 24 05 01 00 80 02 e0 01 00 00 77 01 00 00 ca 08 00 60 09 00 15 16 05 00 03 15 16 05 00 20 a1 07 00 2a 2c 0a 00" +
	"1e 24 05 02 00 40 01 f0 00 00 00 77 01 00 00 ca 08 00 58 02 00 15 16 05 00 01 15 16 05 00" +
	"0b 24 06 02 01 01 01 00 00 00 00  1e 24 07 01 00 00 05 d0 02 00 00 77 01 00 00 ca 08 00 20 1c 00 15 16 05 00 01 15 16 05 00" +
	"09 04 01 01 01 0e 02 00 00  07 05 81 05 80 00 01  09 04 01 02 01 0e 02 00 00  07 05 81 05 00 14 01  09 04 01 03 01 0e 02 00 00  07 05 81 05 20 13 01"

type fakeCam struct {
	t       *testing.T
	probe   []byte
	agreed  bool
	setting uint8
	e       Endpoint
	handle  func([]byte)
	log     []string
	value   uint16
}

func (c *fakeCam) Control(typ, req uint8, value, index uint16, data []byte) (int, error) {
	switch {
	case index == 1 && typ == 0x21 && value == vsProbe<<8:
		c.probe = bytes.Clone(data)
		pay := uint32(3060)
		if data[2] == 2 {
			pay = 800
		}
		binary.LittleEndian.PutUint32(c.probe[22:], pay)
	case index == 1 && typ == 0xa1:
		return copy(data, c.probe), nil
	case index == 1 && value == vsCommit<<8:
		c.agreed = bytes.Equal(data, c.probe)
	case index == 0x200 && req == uvcCur && typ == 0xa1:
		binary.LittleEndian.PutUint16(data, c.value)
	case index == 0x200 && req == uvcSet:
		c.value = binary.LittleEndian.Uint16(data)
	case index == 0x200:
		binary.LittleEndian.PutUint16(data, map[uint8]uint16{uvcMin: 0xffc0, uvcMax: 64, uvcRes: 1, uvcDef: 0}[req])
	default:
		c.t.Errorf("control %x %x %x %x", typ, req, value, index)
	}
	return len(data), nil
}

func (c *fakeCam) SetInterface(n, s uint8) error { c.setting = s; return nil }
func (c *fakeCam) Stream(e Endpoint, begin func() error, handle func([]byte)) (func(), error) {
	if !c.agreed {
		c.t.Error("a stream before it was agreed on")
	}
	c.e, c.handle = e, handle
	return func() { c.handle = nil }, begin()
}

func testCamera(t *testing.T) (*camera, *fakeCam) {
	fs := parseConfig(unhex(camConfig))
	f := &fakeCam{t: t}
	c := &camera{d: f, speed: speedHigh, vs: 1, version: 0x100, ways: fs[2:]}
	c.formats, c.ids = parseFormats(fs[1].Extra)
	return c, f
}

func TestCamera(t *testing.T) {
	c, f := testCamera(t)
	if len(c.formats) != 2 || len(c.formats[0].Sizes) != 2 || c.formats[0].Sizes[0].W != 640 || c.formats[0].Sizes[0].Bytes != 614400 || len(c.formats[0].Sizes[0].Intervals) != 3 ||
		c.formats[1].FourCC != "MJPG" || c.formats[1].Sizes[0].H != 720 || c.formats[1].Sizes[0].Default != 333333 {
		t.Fatalf("%+v", c.formats)
	}
	var got [][]byte
	keep := func(b []byte) { got = append(got, bytes.Clone(b)) }
	if err := c.start(1, 0, 333333, keep); err != nil || f.setting != 3 || f.e.payload(speedHigh) != 800*3 { // (0x1320: three times 800)
		t.Fatal(err, f.setting, f.e)
	}
	c.ways[1].Endpoints[0].MaxPacket = 0x0c00
	if err := c.start(0, 1, 333333, keep); err == nil {
		t.Fatal("3060 bytes do not fit into any setting")
	}
	c.ways[1].Endpoints[0].MaxPacket = 0x1400
	if err := c.start(0, 1, 333333, keep); err != nil || f.setting != 2 {
		t.Fatal(err, f.setting)
	}
	// Frames cut into pieces, some of them lost or marked as bad.
	r := rand.New(rand.NewSource(1))
	n, toggle := 320*240*2, byte(0)
	var want [][]byte
	for i := range 40 {
		frame := make([]byte, n)
		r.Read(frame)
		bad, noEnd := i%5 == 3, i%7 == 2
		for o := 0; o < n; {
			l := min(n-o, r.Intn(3060))
			p := append([]byte{12, toggle | 0x80}, make([]byte, 10)...)
			p = append(p, frame[o:o+l]...)
			if o += l; o == n && !noEnd {
				p[1] |= headEnd
			}
			if bad && o > n/2 {
				bad = false
				if i%2 == 0 {
					continue
				}
				p[1] |= headError
			}
			f.handle(p)
			if r.Intn(4) == 0 {
				f.handle([]byte{12, toggle | 0x80, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}) // nothing to say
			}
		}
		if i%5 != 3 {
			want = append(want, frame)
		}
		toggle ^= 1
	}
	if len(got) != len(want) {
		t.Fatal(len(got), "frames, not", len(want))
	}
	for i := range got {
		if !bytes.Equal(got[i], want[i]) {
			t.Fatal("frame", i, "differs")
		}
	}
	if c.end(); f.setting != 0 || f.handle != nil {
		t.Fatal("it still sends")
	}
	l := c.controls(2, 1)
	if len(l) != 1 || l[0].Min != -64 || l[0].Max != 64 || l[0].Set(-7) != nil {
		t.Fatalf("%+v", l)
	}
	if v, err := l[0].Get(); v != -7 || err != nil {
		t.Fatal(v, err)
	}
}

func FuzzCamera(f *testing.F) {
	f.Add(unhex(camConfig))
	f.Fuzz(func(t *testing.T, desc []byte) {
		a := &assembler{frame: func([]byte) {}, most: 100}
		for _, w := range parseConfig(desc) {
			fs, ids := parseFormats(w.Extra)
			for i, x := range fs {
				if len(x.Sizes) != len(ids[i].frames) || len(x.Sizes) == 0 {
					t.Fatal("sizes without numbers")
				}
				for _, s := range x.Sizes {
					if len(s.Intervals) == 0 || s.Default == 0 || s.Bytes == 0 {
						t.Fatalf("%+v", s)
					}
				}
			}
			a.take(w.Extra)
		}
	})
}
