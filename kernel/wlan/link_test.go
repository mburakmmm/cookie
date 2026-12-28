package wlan

import (
	"context"
	"encoding/binary"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"
)

// fastNetwork has the elements of a common router: 802.11ac on channel 128.
func fastNetwork() Network {
	e := "\x2d\x1a\xef\x09\x17\xff\xff" + strings.Repeat("\x00", 21) +
		"\x3d\x16\x80\x07\x03" + strings.Repeat("\x00", 19) +
		"\xbf\x0c\xf6\x79\xca\x33\xfa\xff\x0c\x06\xfa\xff\x0c\x06" +
		"\xc0\x05\x01\x7a\x72\xfc\xff" +
		"\xdd\x18" + wmm + "\x01\x01\x00\x00" + "\x03\xa4\x00\x00" + "\x27\xa4\x00\x00" + "\x42\x43\x5e\x00" + "\x62\x32\x2f\x00"
	return Network{BSSID: bssid, SSID: "home", Channel: 128, Signal: -49, Elements: []byte(e)}
}

func TestLink(t *testing.T) {
	all := func(int) int { return 160 }
	n := fastNetwork()
	l := n.link(all, false)
	if l.Width != 160 || l.Centre != 114 || !l.VHT || l.Codings != [2]uint16{0x3ff, 0x3ff} || l.Short != 15 || l.Length != 7 || l.Spacing != 5 || !l.LDPC || !l.STBC || !l.Guard ||
		l.Queues != [4]Queue{{15, 1023, 7, 0}, {15, 1023, 3, 0}, {7, 15, 2, 94}, {3, 7, 2, 47}} {
		t.Errorf("%+v", l)
	}
	for _, c := range []struct {
		name          string
		at            int // the byte of the elements that is not as it was
		b             byte
		channel       int
		width, centre int
		vht           bool
	}{
		{"80 here", -1, 0, 128, 80, 122, true},
		{"the other half", -1, 80, 128, 80, 122, true},
		{"80 there", 28 + 24 + 14 + 4, 0, 128, 80, 122, true},
		{"40", 28 + 24 + 14 + 2, 0, 128, 40, 126, true},
		{"a middle that does not fit", 28 + 24 + 14 + 3, 121, 128, 40, 126, true},
		{"the second channel on the wrong side", 28 + 3, 5, 128, 20, 128, true},
		{"20", 28 + 3, 0, 128, 20, 128, true},
		{"no 802.11ac", 28 + 24, 99, 128, 40, 126, false},
		{"2.4 GHz", 28 + 24, 99, 9, 20, 9, false},
		{"old", 0, 99, 128, 0, 0, false},
		{"no classes", 28 + 24 + 14 + 7, 99, 128, 0, 0, false},
	} {
		n := fastNetwork()
		n.Channel = c.channel
		if c.at >= 0 {
			n.Elements[c.at] = c.b
		}
		widest := all
		if c.at < 0 {
			widest = func(ch int) int {
				if c.b != 0 && ch >= 116 {
					return 160
				}
				return 80
			}
		}
		if l := n.link(widest, true); l.Width != c.width || l.Centre != c.centre || l.VHT != c.vht || l.VHT && l.Width == 20 && l.Codings[1] != 0x1ff {
			t.Errorf("%s: %+v", c.name, l)
		}
	}
	for _, c := range [][3]int{{36, 40, 38}, {40, 40, 38}, {44, 80, 42}, {64, 160, 50}, {100, 160, 114}, {144, 80, 138}, {149, 80, 155}, {161, 40, 159}, {165, 20, 165}} {
		if m := centre(c[0], c[1]); m != c[2] {
			t.Errorf("%v: %d", c, m)
		}
	}
	near := fastNetwork()
	near.Channel, near.Signal = 9, -40
	if near.Worth() >= n.Worth() {
		t.Error("the strong, slow one is worth more")
	}
	if n.Signal = -80; near.Worth() <= n.Worth() {
		t.Error("the weak, fast one is worth more")
	}
}

// newNetwork is fastNetwork with 802.11ax.
func newNetwork() Network {
	n := fastNetwork()
	n.Elements = append(n.Elements, "\xff\x26\x23"+"\x0d\x01\x08\x9a\x40\x00"+"\x0c\x70\x4c\x89\xfd\xdb\x83\x9c\x11\x10\x00"+"\xfa\xff\xfe\xff\xfa\xff\xfd\xff"+
		"\x79\x1c\xc7\x71\x1c\xc7\x71\x1c"+"\xc7\x71\x1c"...)
	n.Elements[len(fastNetwork().Elements)+1] = byte(len(n.Elements) - len(fastNetwork().Elements) - 2)
	n.Elements = append(n.Elements, "\xff\x07\x24\xf4\x3f\x00\x19\xfc\xff"...)
	n.Elements = append(n.Elements, "\xff\x0e\x26\x00\x03\xa4\x08\x27\xa5\x09\x42\x43\x0a\x62\x32\x0b"...)
	return n
}

func TestNewest(t *testing.T) {
	all := func(int) int { return 160 }
	n := newNetwork()
	if n.link(all, false).HE != nil {
		t.Error("what the card does not know")
	}
	l := n.link(all, true)
	h := l.HE
	if h == nil || h.Codings != [2][2]uint16{{0xfff, 0xfff}, {0xfff, 0xfff}} || h.Colour != 0x19 || h.Pause != 4 || h.Guard != 0x3ff || !h.Padded || h.MAC[3] != 0x9a || h.PHY[6] != 0x83 {
		t.Fatalf("%+v", h)
	}
	if *h.Together != [4]Together{{7, 10, 7, 9}, {4, 10, 3, 8}, {3, 4, 2, 10}, {2, 3, 2, 11}} && *h.Together != [4]Together{{5, 10, 7, 9}, {4, 10, 3, 8}, {3, 4, 2, 10}, {2, 3, 2, 11}} {
		t.Errorf("%+v", h.Together)
	}
	if h.Padding != [2][5][2]uint8{{{7, 0}, {7, 0}, {7, 0}, {7, 0}, {7, 7}}, {{7, 0}, {7, 0}, {7, 0}, {7, 0}, {7, 7}}} {
		t.Errorf("%v", h.Padding)
	}
	if l.Longest != 11454 {
		t.Error(l.Longest)
	}
	// What we say about ourselves is read in the same way.
	found := 0
	elements(l.abilities(), func(id byte, d []byte) {
		if id != elementExtra {
			return
		}
		found++
		me := readHE(d[1:], []byte{0, 0, 0, 0, 0, 0}, nil)
		if me == nil || me.Codings != h.Codings || me.Padding != [2][5][2]uint8{{{7, 7}, {7, 7}, {7, 0}, {7, 0}, {7, 7}}, {{7, 7}, {7, 7}, {7, 0}, {7, 0}, {7, 7}}} {
			t.Errorf("%+v", me)
		}
	})
	if found != 1 {
		t.Error("we do not say that we know it")
	}
	h.PHY[6], h.PHY[9] = 0, 1<<6
	caps := append(append(h.MAC[:], h.PHY[:]...), 0xfe, 0xff, 0xfd, 0xff, 0xff, 0xff, 0xff, 0xff)
	op := []byte{0, 0, 0, 0, 0, 0}
	if x := readHE(caps, op, nil); x == nil || x.Padding[1][2] != [2]uint8{0, 7} || x.Codings != [2][2]uint16{{0xfff, 0}, {0, 0}} || x.Together != nil {
		t.Errorf("%+v", x)
	}
	for i := range caps {
		readHE(caps[:i], op, nil)
	}
	n.Elements = append(n.Elements[:0:0], newNetwork().Elements...)
	n.Elements = n.Elements[:len(fastNetwork().Elements)+2+30] // broken off
	if n.link(all, true).HE != nil {
		t.Error("half of it is enough")
	}
}

func FuzzLink(f *testing.F) {
	f.Add(newNetwork().Elements, uint8(128))
	f.Add(newNetwork().Elements, uint8(9))
	f.Add(fastNetwork().Elements, uint8(128))
	f.Add(fastNetwork().Elements, uint8(9))
	f.Add(fastNetwork().Elements, uint8(63))
	f.Add(fastNetwork().Elements, uint8(32))
	f.Fuzz(func(t *testing.T, b []byte, channel uint8) {
		n := Network{Channel: int(channel), Elements: b}
		allowed := func(c int) int {
			if c >= 36 && c <= 144 && c%4 == 0 || c >= 149 && c <= 177 && c%4 == 1 {
				return 160
			}
			return 0
		}
		l := n.link(allowed, true)
		if d := max(l.Centre-n.Channel, n.Channel-l.Centre); l.Width > 20 && (d > l.Width/10-2 || d%4 != 2 || allowed(n.Channel) == 0) {
			t.Fatalf("%+v", l)
		}
		l.abilities()
	})
}

// Whatever way the parts come in, they go out in order and once.
func TestOrder(t *testing.T) {
	for seed := range uint64(300) {
		r := rand.New(rand.NewPCG(seed, 1))
		size := uint16(1 + r.IntN(window))
		start := uint16(r.IntN(numbers))
		o := &order{size: size, head: start}
		var got []int
		pass := func(h Heard) { got = append(got, int(binary.LittleEndian.Uint16(h.Frame))) }
		const all = 5000
		lost := map[int]bool{}
		for low, done := 0, map[int]bool{}; low < all; { // the network's side: it goes on when the first has arrived
			i := low + r.IntN(int(size))
			if i >= all || done[i] && r.IntN(8) != 0 {
				if i >= all {
					i = low
				} else {
					continue
				}
			}
			next := low
			if i == low && r.IntN(50) == 0 { // it gives up
				lost[i] = true
				done[i] = true
			} else {
				done[i] = true
			}
			for done[low] {
				delete(done, low)
				low++
			}
			if next = low; lost[i] {
				o.release(uint16(start+uint16(next))&(numbers-1), pass)
				o.follow(pass)
				continue
			}
			o.put(Heard{Frame: binary.LittleEndian.AppendUint16(nil, uint16(i))}, (start+uint16(i))&(numbers-1), (start+uint16(next))&(numbers-1), pass)
		}
		if !slices.IsSorted(got) || len(slices.Compact(slices.Clone(got))) != len(got) || len(got)+len(lost) != all || o.kept != 0 {
			t.Fatalf("seed %d, size %d: %d of %d, %d lost, %d kept", seed, size, len(got), all, len(lost), o.kept)
		}
	}
}

func TestBundles(t *testing.T) {
	a := newAccess(t, WPA2)
	rsn := a.net.RSN
	a.net = fastNetwork()
	a.net.Security, a.net.RSN = WPA2, rsn
	up, down := a.station()
	if err := a.st.Join(context.Background(), a.net, Login{PMK: &a.pmk}); err != nil {
		t.Fatal(err)
	}
	eth := "\x02\x00\x00\x00\x00\x07" + string(us[:]) + "\x08\x00hello"
	if err := a.st.Send([]byte(eth)); err != nil || a.fast != 1 || string(a.data[0]) != eth[:6]+eth[12:] {
		t.Errorf("%v %q", err, a.data)
	}
	action := func(b string) { a.st.Receive(Heard{Frame: a.air(mgmtAction, 0, us, []byte(b))}) }
	said := func(n int) []byte {
		t.Helper()
		wait(t, "no answer", func() bool { a.mu.Lock(); defer a.mu.Unlock(); return len(a.said) == n })
		return a.said[n-1]
	}
	// Class 0, at once, 256 at a time, several in one; from number 4094 on.
	action("\x03\x00\x07\x03\x40\x00\x00\xe0\xff")
	if b := said(1); string(b) != "\x03\x01\x07\x00\x00\x02\x10\x00\x00" || a.orders[0] != [3]int{0, 4094, 64} {
		t.Errorf("% x %v", b, a.orders)
	}
	part := func(number uint16, pn byte, next uint16) Heard {
		h := a.sealed(us, 0, pn, snap+"\x08\x00"+fmt.Sprint(pn))
		h.Frame[0] |= classed
		binary.LittleEndian.PutUint16(h.Frame[22:], number<<4)
		h.Frame = slices.Insert(h.Frame, 24, 0, 0)
		h.Bundled, h.Next = true, next
		return h
	}
	heard := func(want string) {
		t.Helper()
		s := ""
		for range want {
			select {
			case b := <-up:
				s += string(b[14:])
			case <-time.After(time.Second):
			}
		}
		if s != want || len(up) != 0 {
			t.Errorf("%q, not %q; %d more", s, want, len(up))
		}
	}
	bad := part(100, 9, 101) // a made-up one must not move anything
	bad.Decrypted = false
	a.st.Receive(bad)
	a.st.Receive(part(4095, 2, 4094))
	a.st.Receive(part(0, 3, 4094))
	heard("")
	a.st.Receive(part(4094, 1, 1))
	heard("123")
	a.st.Receive(part(4094, 1, 1)) // once more
	a.st.Receive(part(2, 5, 1))    // 1 is missing
	heard("")
	a.st.Release(0, 2)
	heard("5")
	a.st.Receive(part(4, 7, 3)) // and here nobody says so
	heard("7")
	a.st.Receive(part(3, 6, 5))
	heard("")

	action("\x03\x02\x00\x08\x01\x00") // the network ends it
	wait(t, "not ended", func() bool { a.mu.Lock(); defer a.mu.Unlock(); return len(a.orders) == 2 })
	if a.orders[1] != [3]int{} {
		t.Error(a.orders)
	}
	action("\x03\x00\x08\x1e\x00\x00\x00\x00\x00") // the card refuses that one
	if b := said(2); b[3] != statusDeclined {
		t.Errorf("% x", b)
	}
	for _, s := range []string{"", "\x03", "\x03\x00\x08\x02\x00\x00\x00\x00", "\x03\x02\x00\x00", "\x05\x00\x08\x02\x00\x00\x00\x00\x00", "\x03\x02\x00\x00\x00\x00"} {
		action(s)
	}

	// The network goes down to a narrow channel: that is not what we joined.
	b := append(make([]byte, 12), 0, 4, 'h', 'o', 'm', 'e')
	for i := range 3 {
		n := fastNetwork()
		n.Elements[28+3] = 0
		a.st.Receive(Heard{Frame: a.air(mgmtBeacon, 0, [6]byte{255, 255, 255, 255, 255, 255}, append(b, n.Elements...))})
		if i < 2 && len(down) != 0 {
			t.Error("too early")
		}
	}
	select {
	case err := <-down:
		if err != errMoved {
			t.Error(err)
		}
	case <-time.After(time.Second):
		t.Error("still there")
	}
	if len(a.said) != 2 {
		t.Errorf("%q", a.said)
	}

	a.old, a.fast = true, 0 // it does not take us for a fast one
	if err := a.st.Join(context.Background(), a.net, Login{PMK: &a.pmk}); err != nil {
		t.Fatal(err)
	}
	if err := a.st.Send([]byte(eth)); err != nil || a.fast != 0 {
		t.Error(err, a.fast)
	}
}
