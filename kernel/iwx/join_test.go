package iwx

import (
	"bytes"
	"encoding/binary"
	"testing"

	"cookie/kernel/wlan"
)

func TestRates(t *testing.T) {
	usual := []byte("\x82\x84\x8b\x96\x0c\x12\x18\x24\x30\x48\x60\x6c")
	fast := []byte("\x8c\x12\x98\x24\xb0\x48\x60\x6c")
	for _, c := range []struct {
		l            []byte
		channel      int
		cck, ofdm, r uint32
	}{
		{usual, 6, 0xf, 1 | 1<<2 | 1<<4, 1 << 14},
		{[]byte{0x96, 0x0c}, 6, 0xf, 1 | 1<<2 | 1<<4, 1<<14 | 3},
		{fast, 36, 0xf, 1 | 1<<2 | 1<<4, 1<<14 | 1<<8},
		{[]byte{0x98, 0x24}, 36, 0xf, 1 | 1<<2, 1<<14 | 1<<8 | 2}, // 12 is the lowest that all know
		{nil, 36, 0xf, 1 | 1<<2 | 1<<4, 1<<14 | 1<<8},
		{nil, 1, 0xf, 1 | 1<<2 | 1<<4, 1 << 14},
	} {
		if cck, ofdm := basic(c.l); cck != c.cck || ofdm != c.ofdm {
			t.Errorf("% x: %#x %#x", c.l, cck, ofdm)
		}
		if r := lowest(&wlan.Network{Rates: c.l, Channel: c.channel}); r != c.r {
			t.Errorf("% x: rate %#x", c.l, r)
		}
	}
}

func TestJoinCommands(t *testing.T) {
	c := testCard()
	c.Address = [6]byte{2, 0, 0, 0, 0, 9}
	n := &wlan.Network{BSSID: [6]byte{2, 0, 0, 0, 0, 1}, Channel: 36, Interval: 100, DTIM: 3}
	b, le := c.macContext(actionModify, n, 5, true), binary.LittleEndian
	if len(b) != 148 || !bytes.Equal(b[16:22], c.Address[:]) || !bytes.Equal(b[24:30], n.BSSID[:]) || le.Uint32(b[116:]) != 100 || le.Uint32(b[124:]) != 300 || le.Uint32(b[136:]) != 5 || b[100] != 1 {
		t.Errorf("% x", b)
	}
	if b := c.macContext(actionRemove, n, 5, true); le.Uint32(b[4:]) != actionRemove || !bytes.Equal(b[8:], make([]byte, 140)) {
		t.Errorf("% x", b)
	}
	if b := phyContext(actionAdd, 11); len(b) != 32 || b[8] != 11 || b[12] != 1 {
		t.Errorf("% x", b)
	}
	if len(binding(actionAdd)) != 28 || len(stationCommand(true, n.BSSID)) != 48 {
		t.Error("lengths")
	}
}

func TestSent(t *testing.T) {
	c := testCard()
	c.tx1.done, c.tx1.next = 250, 4 // ten on their way
	answer := func(upTo uint32, status byte) []byte {
		d := make([]byte, 48)
		d[0], d[40] = 1, status
		binary.LittleEndian.PutUint32(d[44:], upTo)
		return d
	}
	for _, x := range []struct{ upTo, done uint32 }{{252, 252}, {2, 2}, {9, 2}, {250, 2}, {300, 2}, {4, 4}} {
		if c.sent(answer(x.upTo, 1)); c.tx1.done != x.done {
			t.Errorf("%d: %d", x.upTo, c.tx1.done)
		}
	}
	if c.sent(answer(4, 0x83)); c.tx1.lost != 1 {
		t.Error("lost")
	}
}

// A frame whose header is not a multiple of four has two bytes after it.
func TestPadding(t *testing.T) {
	c := testCard()
	f := append(beacon(7)[:24], 0xee, 0xee)
	f = append(f, beacon(7)[24:]...)
	d := heard(3, 1, f)
	d[3] = flagPad
	if c.frame(d, false); len(c.networks) != 1 {
		t.Error("lost")
	}
	for n := range d {
		c.frame(d[:n], false)
	}
	short := heard(3, 1, make([]byte, 25))
	short[3] = flagPad
	c.frame(short, false)
}
