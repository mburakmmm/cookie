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
	if b := phyContext(actionAdd, &wlan.Network{Channel: 11}, wlan.Link{}); len(b) != 32 || b[8] != 11 || b[12] != 1 || b[13] != 0 || b[14] != 0 {
		t.Errorf("% x", b)
	}
	for _, x := range [][5]int{{128, 40, 126, 1, 4}, {128, 80, 122, 2, 5}, {128, 160, 114, 3, 7}, {36, 80, 42, 2, 1}, {36, 160, 50, 3, 3}, {48, 160, 50, 3, 0}, {52, 160, 50, 3, 4}, {128, 20, 128, 0, 0}} {
		if b := phyContext(actionModify, &wlan.Network{Channel: x[0]}, wlan.Link{Width: x[1], Centre: x[2]}); b[12] != 0 || int(b[13]) != x[3] || int(b[14]) != x[4] {
			t.Errorf("%v: % x", x, b)
		}
	}
	fast := wlan.Link{Width: 160, Centre: 114, VHT: true, Codings: [2]uint16{0x3ff, 0x1ff}, Short: 15, Length: 7, Spacing: 5, LDPC: true, STBC: true, Guard: true, Queues: [4]wlan.Queue{1: {Min: 31, Max: 63, Slots: 4, Hold: 3000}}}
	if b := stationCommand(true, n.BSSID, fast); le.Uint32(b[20:]) != 3<<26|1<<28|7<<19|5<<23 || le.Uint32(b[24:]) != 3<<26|3<<28|0xf<<19|7<<23 {
		t.Errorf("% x", b)
	}
	n.Link, n.Rates = fast, []byte{0x8c, 0x98}
	if b := choose(n); string(b) != "\x00\x00\x00\x00\x03\x02\x03\x0f\x03\x00\x50\x00\xff\x03\xff\x03\x00\x00\xff\x01\xff\x01\x00\x00\x37\x0f\x00\x00" {
		t.Errorf("% x", b)
	}
	if b := c.macContext(actionModify, n, 5, true); le.Uint32(b[40:]) != 3<<23 || le.Uint32(b[56:]) != 3 || string(b[76:84]) != "\x1f\x00\x3f\x00\x04\x04\xff\xff" {
		t.Errorf("% x", b)
	}
	n.Link = wlan.Link{Width: 40, Centre: 38, Codings: [2]uint16{0xff, 0}, Short: 3}
	if b := choose(n); b[4] != 1 || b[5] != 1 || b[7] != 3 || b[8] != 0 || b[12] != 0xff || b[14] != 0 {
		t.Errorf("% x", b)
	}
	n.Link = wlan.Link{}
	if b := choose(n); b[4]|b[5] != 0 || b[6] != 1 || le.Uint16(b[24:]) != 2352 {
		t.Errorf("% x", b)
	}
	if len(binding(actionAdd)) != 28 || len(stationCommand(true, n.BSSID, n.Link)) != 48 {
		t.Error("lengths")
	}
}

func TestSent(t *testing.T) {
	c := testCard()
	c.tx1.done, c.tx1.next = 250, 4 // ten on their way
	c.tx1.id, c.tx2.id = 7, 9
	answer := func(upTo uint32, status byte) []byte {
		d := make([]byte, 48)
		d[0], d[36], d[40] = 1, 7, status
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
	// The network's answer to a bundle.
	c.tx2.done, c.tx2.next = 200, 100
	d := make([]byte, 32, 48)
	d[28] = 2
	d = append(d, 7, 0, 90, 0, 0, 0, 0, 0, 9, 0, 40, 0, 0, 0, 0, 0)
	for i := range d {
		c.bundleSent(d[:i])
	}
	if c.bundleSent(d); c.tx1.done != 4 || c.tx2.done != 40 {
		t.Error(c.tx1.done, c.tx2.done)
	}
}

func TestSpeed(t *testing.T) {
	for r, want := range map[uint32]int{0: 1, 3: 11, 1<<8 | 7: 54, 2 << 8: 6, 2<<8 | 1<<4 | 7 | 1<<11 | 1<<20: 300, 3<<8 | 1<<4 | 9 | 2<<11 | 1<<20: 866, 3<<8 | 1<<4 | 9 | 3<<11 | 1<<20: 1733, 4 << 8: 0, 3<<8 | 15: 0, 3<<8 | 7<<11: 0} {
		if s := speed(r); s != want {
			t.Errorf("%#x: %d", r, s)
		}
	}
	c := testCard()
	c.setChannels(words(1, 0, 1))
	if c.Widest(1) != 20 || c.Widest(2) != 0 || c.Widest(36) != 0 || c.Widest(-1) != 0 || c.Widest(257) != 0 {
		t.Error(c.widths)
	}
	c.has5GHz = true
	l := make([]uint32, 17)
	l[14], l[15], l[16] = 1|7<<9, 1|1<<9, 1
	c.setChannels(words(l...))
	if c.Widest(36) != 160 || c.Widest(40) != 40 || c.Widest(44) != 20 {
		t.Error(c.widths)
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
