package usb

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"sync"
	"testing"
	"time"
	"unsafe"
)

// adapter is a network adapter on the other side of the driver's requests.
type adapter struct {
	params  []byte
	mu      sync.Mutex
	asked   []string
	out     chan []byte
	in, say func([]byte)
	mac     string
}

func (a *adapter) Control(typ, req uint8, value, index uint16, data []byte) (int, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.asked = append(a.asked, fmt.Sprintf("%02x %02x %d %d %x", typ, req, value, index, data))
	if typ == 0xa1 && req == reqNTBParams {
		return copy(data, a.params), nil
	}
	return len(data), nil
}

func (a *adapter) Listen(addr uint8, size, n int, handle func([]byte)) error {
	if addr == 0x81 {
		a.say = handle
	} else {
		a.in = handle
	}
	return nil
}

func (a *adapter) Writer(addr uint8, size, n int) (func([]byte) error, error) {
	return func(p []byte) error {
		if len(p) > size {
			return ErrStall
		}
		a.out <- append([]byte(nil), p...)
		return nil
	}, nil
}

func TestRingAfter(t *testing.T) {
	r := ring{pa: 0x1000, va: uintptr(unsafe.Pointer(&new([4096 + 16]byte)[8])) &^ 15, cycle: 1}
	for i := 0; i < 3*ringLen; i++ {
		first := r.put(trb{})
		r.put(trb{})
		now := r.next()
		if got := r.after(first, 2); got != now {
			t.Fatalf("%d: %#x, not %#x", i, got, now)
		}
		q := r // what is put behind does not move it
		q.put(trb{})
		q.put(trb{})
		if got := q.after(first, 2); got != now {
			t.Fatalf("%d: %#x, not %#x, with more behind", i, got, now)
		}
	}
}
func (a *adapter) SetInterface(n, s uint8) error {
	a.Control(1, 11, uint16(s), uint16(n), nil)
	return nil
}
func (a *adapter) Text(uint8) string { return a.mac }

type sink struct {
	mu     sync.Mutex
	frames [][]byte
	state  string
}

func (s *sink) Input(f []byte) {
	s.mu.Lock()
	s.frames = append(s.frames, append([]byte(nil), f...))
	s.mu.Unlock()
}
func (s *sink) Carrier(on bool, speed int, d string) { s.state = fmt.Sprintf("%v %d %s", on, speed, d) }

// A telephone's NCM function, as a configuration descriptor: interfaces 3
// and 4, the data in setting 1.
var ncmConfig = unhex("09 02 00 00 02 01 00 80 00  09 04 03 00 01 02 0d 00 00  05 24 00 10 01  05 24 06 03 04  0d 24 0f 05 00 00 00 00 ea 05 00 00 00  06 24 1a 00 01 00  07 05 81 03 10 00 09" +
	"09 04 04 00 00 0a 00 01 00  09 04 04 01 02 0a 00 01 00  07 05 82 02 00 02 00  07 05 02 02 00 02 00")

func params(in, out, div, rem, align int) []byte {
	b := make([]byte, 28)
	le := binary.LittleEndian
	b[0], b[2] = 28, 1
	le.PutUint32(b[4:], uint32(in))
	le.PutUint32(b[16:], uint32(out))
	le.PutUint16(b[20:], uint16(div))
	le.PutUint16(b[22:], uint16(rem))
	le.PutUint16(b[24:], uint16(align))
	return b
}

func ncm(t *testing.T, a *adapter) (*netCard, *sink) {
	ctl, data := findNet(parseConfig(ncmConfig))
	if ctl == nil || ctl.Number != 3 || data.Number != 4 || data.Setting != 1 {
		t.Fatalf("found %+v %+v", ctl, data)
	}
	c, err := newNet(a, ctl, data)
	if err != nil {
		t.Fatal(err)
	}
	s := &sink{}
	gone := make(chan struct{})
	t.Cleanup(func() { close(gone) })
	c.nic, c.gone, c.log = s, gone, t.Logf
	if err := c.start(); err != nil {
		t.Fatal(err)
	}
	return c, s
}

func TestNCM(t *testing.T) {
	for _, p := range [][]byte{params(65536, 65536, 4, 2, 4), params(16384, 4096, 1, 0, 4), params(8192, 2048, 512, 14, 8), params(65536, 16384, 0, 9, 3)} {
		a := &adapter{params: p, out: make(chan []byte, 100), mac: "02A1b2c3D4e5"}
		c, s := ncm(t, a)
		if c.mac != [6]byte{2, 0xa1, 0xb2, 0xc3, 0xd4, 0xe5} || c.on {
			t.Fatalf("%x %v", c.mac, c.on)
		}
		a.say(unhex("a1 2a 00 00 03 00 08 00 00 ca 9a 3b 00 ca 9a 3b"))
		a.say(unhex("a1 00 01 00 03 00 00 00"))
		a.say(unhex("a1 00"))
		if s.state != "true 1000 full" {
			t.Fatal(s.state)
		}
		// What it sends comes back as what it receives.
		var want [][]byte
		for i := 0; i < 60; i++ {
			f := bytes.Repeat([]byte{byte(i)}, 60+i*24)
			want = append(want, f)
			for c.Send(f) != nil {
				time.Sleep(time.Millisecond)
			}
		}
		for deadline := time.After(3 * time.Second); len(s.frames) < len(want); {
			select {
			case b := <-a.out:
				if len(b) > c.most {
					t.Fatalf("a block of %d, more than %d", len(b), c.most)
				}
				at := int(binary.LittleEndian.Uint16(b[10:]))
				for i := at + 8; i < len(b)-4; i += 4 {
					if x := int(binary.LittleEndian.Uint16(b[i:])); x%c.div != c.rem {
						t.Fatalf("a frame at %d, not %d mod %d", x, c.rem, c.div)
					}
				}
				if at%c.align != 0 {
					t.Fatalf("the table at %d", at)
				}
				a.in(b)
			case <-deadline:
				t.Fatalf("%d of %d frames", len(s.frames), len(want))
			}
		}
		for i := range want {
			if !bytes.Equal(want[i], s.frames[i]) {
				t.Fatal("frame", i)
			}
		}
	}
}

func TestNetRefuses(t *testing.T) {
	ctl, data := findNet(parseConfig(ncmConfig))
	for _, a := range []*adapter{{params: params(16384, 16384, 4, 0, 4), mac: ""}, {params: params(16384, 16384, 4, 0, 4), mac: "ff0000000000"},
		{params: params(16384, 100, 4, 0, 4), mac: "020000000001"}, {params: nil, mac: "020000000001"}} {
		if _, err := newNet(a, ctl, data); err == nil {
			t.Errorf("%+v accepted", a)
		}
	}
	for cut := range ncmConfig { // no adapter without all of its parts
		findNet(parseConfig(ncmConfig[:cut]))
	}
	c := &netCard{queue: make(chan []byte, 1)}
	if c.Send(make([]byte, 60)) != nil || c.Send(make([]byte, 60)) == nil || c.Send(make([]byte, 1515)) == nil {
		t.Error("the queue")
	}
}

func FuzzFrames(f *testing.F) {
	c := &netCard{most: 4096, div: 4, rem: 2, align: 4}
	b, _ := c.block([][]byte{make([]byte, 60), make([]byte, 1514)})
	f.Add(b, ncmConfig)
	f.Fuzz(func(t *testing.T, b, conf []byte) {
		frames(b, func(x []byte) {
			if len(x) < 14 || len(x) > 1518 {
				t.Fatal(len(x))
			}
		})
		findNet(parseConfig(conf))
		(&netCard{nic: &sink{}, log: t.Logf}).notice(b)
	})
}
