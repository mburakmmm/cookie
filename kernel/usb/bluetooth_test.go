package usb

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"
	"time"
)

// intelChip imitates Intel's loader: it takes the program in pieces, checks
// that nothing is missing, and runs it when it is told where.
type intelChip struct {
	t       *testing.T
	b       *btDev
	note    func([]byte)
	in      func([]byte)
	tlv     bool
	got     map[byte][]byte
	running bool
	ddc     [][]byte
	fw      []byte
}

func (c *intelChip) Listen(addr uint8, size, n int, h func([]byte)) error {
	if addr == 0x81 {
		c.note = h
	} else {
		c.in = h
	}
	return nil
}

func (c *intelChip) SetInterface(uint8, uint8) error { return nil }
func (c *intelChip) Text(uint8) string               { return "" }
func (c *intelChip) Control(typ, req uint8, value, index uint16, p []byte) (int, error) {
	op := binary.LittleEndian.Uint16(p)
	if typ != 0x20 || len(p) != 3+int(p[2]) {
		c.t.Errorf("a command % x", p)
	}
	done := func(b ...byte) {
		e := append([]byte{0x0e, byte(4 + len(b)), 1, p[0], p[1], 0}, b...)
		c.note(e[:1]) // in two pieces
		c.note(e[1:])
	}
	switch op {
	case 0xfc05:
		image := byte(6)
		if c.running {
			image = 0x23
		}
		if !c.tlv {
			done(0x37, 0x14, 1, image, 3, 0, 0, 0, 0)
			break
		}
		image = map[bool]byte{false: 1, true: 3}[c.running]
		done(0x10, 4, 0x00, 0x04, 0x01, 0x04, 0x11, 4, 0x10, 0x04, 0x02, 0x02, 0x12, 4, 0, 0, 0x17, 0, 0x99, 0, 0x1c, 1, image, 0x2e, 1, 0, 0x2f, 1, 1)
	case 0xfc0d:
		done(make([]byte, 21)...)
	case 0xfc01:
		if !bytes.Equal(p[3:], []byte{0, 0, 0, 1, 0x44, 0x33, 0x22, 0x11}) {
			c.t.Errorf("started at % x", p[3:])
		}
		c.running = true
		c.note([]byte{0xff, 1, 2})
	case 0xfc8b:
		c.ddc = append(c.ddc, bytes.Clone(p[3:]))
		done()
	case 0xfc52:
		done()
	default:
		c.t.Errorf("command %04x", op)
	}
	return len(p), nil
}

func (c *intelChip) Writer(addr uint8, size, n int) (func([]byte) error, error) {
	return func(p []byte) error {
		if p[0] != 9 || p[1] != 0xfc || int(p[2]) != len(p)-3 {
			c.t.Fatalf("a piece % x", p)
		}
		if len(p[4:])%4 != 0 {
			c.t.Errorf("a piece of %d bytes", len(p[4:]))
		}
		c.got[p[3]] = append(c.got[p[3]], p[4:]...)
		c.in([]byte{0x0e, 4, 1, 9, 0xfc, 0})
		head := 644
		if c.tlv {
			head += 320
		}
		if len(c.got[1]) == len(c.fw)-head {
			c.in([]byte{0xff, 5, 6, 0, 0, 0, 0})
		}
		return nil
	}, nil
}

func TestIntelBluetooth(t *testing.T) {
	for _, tlv := range []bool{false, true} {
		head := 644
		if tlv {
			head += 320
		}
		fw := make([]byte, head)
		for i := range fw {
			fw[i] = byte(i * 7)
		}
		if tlv {
			copy(fw[644:], []byte{6, 0, 0, 0, 0, 0, 0, 0, 0, 0, 2, 0})
		}
		for i := range 40 { // commands of odd lengths, whose sum is whole words
			n := []int{9, 250, 1, 253, 7}[i%5]
			fw = append(append(fw, 0x8e, 0xfc, byte(n)), make([]byte, n)...)
		}
		fw = append(fw, 0x0e, 0xfc, 5, 0x44, 0x33, 0x22, 0x11, 0)
		for (len(fw)-head)%4 != 0 {
			fw = append(append(fw, 0, 0, 1), 0)[:len(fw)+4]
			fw = append(fw[:len(fw)-4], 0, 0, 2, 0, 0)
		}
		c := &intelChip{t: t, tlv: tlv, got: map[byte][]byte{}, fw: fw}
		want := map[bool]string{false: "intel/ibt-20-1-3", true: "intel/ibt-0440-0241"}[tlv]
		b := &btDev{d: c, evs: make(chan []byte, 64), say: t.Logf, read: func(name string, _ int64) ([]byte, error) {
			switch name {
			case want + ".sfi":
				return fw, nil
			case want + ".ddc":
				return []byte{2, 1, 2, 3, 4, 5, 6}, nil
			}
			return nil, errors.New("no file " + name)
		}}
		c.b = b
		if err := b.open(&Endpoint{Address: 0x81}, &Endpoint{Address: 0x82}, &Endpoint{Address: 2}); err != nil {
			t.Fatal(err)
		}
		done := make(chan error, 1)
		go func() { done <- b.intel() }()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(tlv, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("stuck")
		}
		if !c.running || !bytes.Equal(c.got[1], fw[head:]) || len(c.ddc) != 2 || !bytes.Equal(c.ddc[1], []byte{3, 4, 5, 6}) {
			t.Errorf("%v: it runs: %v, %d bytes of %d, %v", tlv, c.running, len(c.got[1]), len(fw)-head, c.ddc)
		}
		if n := len(c.got[0]) + len(c.got[2]) + len(c.got[3]); n != map[bool]int{false: 640, true: 320}[tlv] {
			t.Errorf("%d bytes of the signature", n)
		}
	}
}

// Data that comes in any pieces gives the same packets.
func TestBluetoothPieces(t *testing.T) {
	var all []byte
	var want [][]byte
	for i := range 50 {
		n := i * 37 % 700
		p := append([]byte{1, 0x20, byte(n), byte(n >> 8)}, bytes.Repeat([]byte{byte(i)}, n)...)
		all, want = append(all, p...), append(want, append([]byte{btData}, p...))
	}
	for _, size := range []int{1, 3, 64, 1000, len(all)} {
		var got [][]byte
		b := &btDev{take: func(p []byte) { got = append(got, bytes.Clone(p)) }}
		for i := 0; i < len(all); i += size {
			b.join(&b.data, btData, all[i:min(i+size, len(all))])
		}
		if len(got) != len(want) {
			t.Fatalf("%d packets, not %d", len(got), len(want))
		}
		for i := range got {
			if !bytes.Equal(got[i], want[i]) {
				t.Fatalf("pieces of %d: packet %d", size, i)
			}
		}
	}
}
