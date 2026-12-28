package iwx

import (
	"bytes"
	"encoding/binary"
	"math/rand/v2"
	"runtime"
	"testing"
	"unsafe"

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
	fast := wlan.Link{Width: 160, Centre: 114, VHT: true, Codings: [2]uint16{0x3ff, 0x1ff}, Short: 15, Length: 7, Spacing: 5, Longest: 3895, LDPC: true, STBC: true, Guard: true, Queues: [4]wlan.Queue{1: {Min: 31, Max: 63, Slots: 4, Hold: 3000}}}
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
	for r, want := range map[uint32]int{0: 1, 3: 11, 1<<8 | 7: 54, 2 << 8: 6, 2<<8 | 1<<4 | 7 | 1<<11 | 1<<20: 300, 3<<8 | 1<<4 | 9 | 2<<11 | 1<<20: 866, 3<<8 | 1<<4 | 9 | 3<<11 | 1<<20: 1733, 4<<8 | 5<<11: 0, 4<<8 | 12: 0, 4<<8 | 1<<4 | 11 | 3<<11: 2401, 4<<8 | 11 | 2<<11 | 3<<20: 510, 3<<8 | 15: 0, 3<<8 | 7<<11: 0} {
		if s := readRate(r).Speed / 10; s != want {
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

func TestNewest(t *testing.T) {
	c := testCard()
	c.fw.commands = map[[2]uint8]uint8{{groupData, msgNewest}: 2, {groupData, msgRates}: 4}
	if c.hasAX = true; c.Newest() {
		t.Error("an old firmware")
	}
	c.fw.api[1] |= 1 << (apiNewest - 32)
	if !c.Newest() {
		t.Error("not known")
	}
	h := &wlan.HE{Codings: [2][2]uint16{{0xfff, 0x3ff}, {0xff, 0}}, MAC: [6]byte{1, 0x80, 0x59, 0x1a, 4}, PHY: [11]byte{1: 0x20, 2: 8, 3: 8}, Padded: true, Colour: 25, Pause: 4, Guard: 0x3ff,
		Together: &[4]wlan.Together{1: {Min: 4, Max: 10, Slots: 3, Time: 8}}}
	h.Padding[1][3] = [2]uint8{7, 1}
	b, le := newest(h), binary.LittleEndian
	if len(b) != 88 || b[0] != 0 || b[1] != 8 || le.Uint32(b[4:]) != 1<<13|1<<8|1<<7|1<<11|1<<12 || le.Uint32(b[16:]) != 1|3<<1|1<<4|1<<5|1<<6 || string(b[36:40]) != "\x00\x00\x07\x01" ||
		string(b[40:44]) != "\x19\x04\xff\x03" || string(b[56:64]) != "\x04\x00\x0a\x00\x03\x00\x08\x00" {
		t.Errorf("% x", b)
	}
	n := &wlan.Network{Channel: 36, Link: wlan.Link{Width: 160, Centre: 50, VHT: true, Length: 7, Longest: 11454, LDPC: true, HE: h}}
	if b := choose(n); string(b[4:24]) != "\x03\x03\x03\x00\x0b\x00\x10\x00\xff\x0f\xff\x03\x00\x00\xff\x00\x00\x00\x00\x00" || le.Uint16(b[24:]) != 11454 {
		t.Errorf("% x", b)
	}
	if b := stationCommand(true, n.BSSID, n.Link); le.Uint32(b[20:])>>19&0xf != 9 {
		t.Errorf("% x", b)
	}
	if b := c.macContext(actionModify, n, 5, true); le.Uint32(b[52:]) != 1<<2|1<<6|1<<14 {
		t.Errorf("% x", b)
	}
	// The firmware says how long a message of several may be.
	c.longest.Store(3839)
	say := func(length, classes uint32) uint32 { c.rate(words(0, 2, 0, length, classes)); return c.together.Load() }
	if say(3000, 1) != 3000 || say(8000, 1) != 3839 || say(1999, 1) != 0 || say(3000, 2) != 0 {
		t.Error("lengths")
	}
	for i := range 21 {
		c.rate(words(0, 3, 0, 3000, 1, 0)[:i])
	}
}

// What the card finds in its memory is what we were given, in order, however
// it is put together.
func TestTogether(t *testing.T) {
	const page = 4096
	mem := make([]uint64, (txLen+40)*page/8)
	defer runtime.KeepAlive(mem)
	base := (uintptr(unsafe.Pointer(&mem[0])) + page - 1) &^ (page - 1)
	at := func(i int) uintptr { return base + uintptr(i)*page }
	le := binary.LittleEndian
	for seed := range uint64(60) {
		r := rand.New(rand.NewPCG(seed, 7))
		c := testCard()
		c.reg = at(txLen + 34)
		q := &c.tx2
		q.ring, q.size, q.id = at(txLen), at(txLen+33), 9
		for i := range q.buf {
			q.buf[i].va, q.buf[i].pa = at(i), at(i)
		}
		q.next, q.done = uint32(r.IntN(txLen)), 0
		q.done = q.next
		read := q.next
		most := []uint32{0, 3839, 3895, 11454, 2100}[seed%5]
		c.together.Store(most)
		var want, got [][]byte
		take := func() { // what the card does with the next one
			d := bytesAt(q.ring+uintptr(read)*tfdSize, tfdSize)
			var m []byte
			for i := range int(le.Uint16(d)) {
				m = append(m, bytesAt(uintptr(le.Uint64(d[4+10*i:])), int(le.Uint16(d[2+10*i:])))...)
			}
			n, how := int(le.Uint16(m[4:])), le.Uint16(m[6:])
			if m[0] != msgTransmit || m[2] != byte(read) || int(how>>8&0x1f)*2 != 26 && how&0xff00 != 0 && how>>13 == 0 || int(le.Uint16(bytesAt(q.size, 512)[2*read:])) != (n+3)/4 {
				t.Fatalf("% x", m[:24])
			}
			f := append([]byte{}, m[24:50]...)
			body := m[50:]
			if how&padded != 0 {
				body = body[2:]
			}
			if len(f)+len(body) != n || how&padded != 0 == (how&inParts != 0) || how&inParts != 0 != (f[24]&0x80 != 0) {
				t.Fatalf("length %d of %d, %#x", len(f)+len(body), n, how)
			}
			if how&inParts == 0 {
				got = append(got, append(f, body...))
				return
			}
			if n+16 > int(most) || string(f[16:22]) != string(f[4:10]) {
				t.Fatalf("%d bytes, % x", n, f)
			}
			f[24] &^= 0x80
			for parts := 0; len(body) > 0; parts++ {
				l := int(binary.BigEndian.Uint16(body[12:]))
				g := append([]byte{}, f...)
				copy(g[16:], body[:6])
				copy(g[10:], body[6:12])
				got = append(got, append(g, body[14:14+l]...))
				body = body[min(len(body), 14+(l+2+3)&^3-2):]
			}
		}
		for i := range 4000 {
			switch r.IntN(8) {
			case 0: // some have gone out
				n := (q.next - read) % txLen
				for range n - min(n, uint32(r.IntN(60))) {
					take()
					read = (read + 1) % txLen
				}
				c.freed(q, read, false)
			default:
				f := make([]byte, 26+8+[]int{40, 1500, r.IntN(1501)}[r.IntN(3)])
				for j := range f {
					f[j] = byte(r.Uint32())
				}
				clear(f[:4])
				clear(f[22:26])
				f[0] = 0x88
				copy(f[4:], "ACCESS")
				le.PutUint16(f[32:], uint16(i))
				if err := c.Transmit(f, true); err == nil || err == errBusy {
					want = append(want, f)
				}
			}
			if (q.next-q.done)%txLen == 0 && q.parts != 0 {
				t.Fatal("one waits for ever")
			}
		}
		for i := 0; (q.next-read)%txLen != 0 || q.parts != 0; i++ {
			if i > txLen {
				t.Fatal("no end")
			}
			for ; read != q.next; read = (read + 1) % txLen {
				take()
			}
			c.freed(q, read, false)
		}
		if len(got) != len(want) {
			t.Fatalf("%d of %d", len(got), len(want))
		}
		for i := range got {
			if !bytes.Equal(got[i], want[i]) {
				t.Fatalf("message %d of %d:\n% x\n% x", i, len(got), got[i][:40], want[i][:40])
			}
		}
		if (q.together != 0) != (most > 2100) && most != 2100 {
			t.Errorf("most %d: %d were made of several", most, q.together)
		}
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
