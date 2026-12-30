package net

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"testing"
	"time"
)

// tap is a card whose frames the test reads.
type tap struct{ q chan []byte }

func (t *tap) Send(f []byte) error {
	select {
	case t.q <- append([]byte(nil), f...):
	default:
	}
	return nil
}

func alone(t *testing.T) (*Stack, *tap) {
	w := &tap{make(chan []byte, 1024)}
	s := New(w, [6]byte{2, 0, 0, 0, 0, 1})
	t.Cleanup(s.Close)
	s.Configure(V4(10, 0, 2, 15), V4(255, 255, 255, 0), V4(10, 0, 2, 2), true)
	return s, w
}

// next is the next frame that fits.
func (w *tap) next(t *testing.T, what string, fits func(f []byte) bool) []byte {
	t.Helper()
	for end := time.After(12 * time.Second); ; {
		select {
		case f := <-w.q:
			if fits(f) {
				return f
			}
		case <-end:
			t.Fatalf("no %s", what)
		}
	}
}

func icmp6(kind byte) func([]byte) bool {
	return func(f []byte) bool { return len(f) > 54 && f[12] == 0x86 && f[20] == protoICMPv6 && f[54] == kind }
}

var routerMAC = [6]byte{0x52, 0x55, 10, 0, 2, 2}

func in6(s *Stack, from IP, to IP, hop byte, m []byte) {
	m[2], m[3] = 0, 0
	binary.BigEndian.PutUint16(m[2:], checksum(m, pseudo(from, to, protoICMPv6, len(m))))
	in6raw(s, ip6Packet(from, to, protoICMPv6, hop, m))
}

func in6raw(s *Stack, p []byte) {
	f := append(append(append([]byte{}, s.MAC[:]...), routerMAC[:]...), 0x86, 0xdd)
	s.Input(append(f, p...))
}

var (
	router1 = From16([]byte{0xfe, 0x80, 15: 2})
	router2 = From16([]byte{0xfe, 0x80, 15: 3})
	doc     = From16([]byte{0x20, 1, 0xd, 0xb8, 15: 0})
	far     = From16([]byte{0x20, 1, 0xd, 0xb8, 7: 9, 15: 1})
)

func advert(life uint16, pref byte, opts ...byte) []byte {
	m := make([]byte, 16, 128)
	m[0], m[4], m[5] = icmp6RA, 64, pref<<3
	binary.BigEndian.PutUint16(m[6:], life)
	return append(m, opts...)
}

func prefixOpt(p IP) []byte {
	o := make([]byte, 32)
	o[0], o[1], o[2], o[3] = ndOptPrefix, 4, 64, 0xc0
	binary.BigEndian.PutUint32(o[4:], 86400)
	binary.BigEndian.PutUint32(o[8:], 14400)
	copy(o[16:], p.b[:])
	return o
}

func global(s *Stack) IP {
	for _, a := range s.Addrs6() {
		if a.Ifindex == IfCard && a.Flags&IfaFTentative == 0 && a.IP.b[0] == 0x20 {
			return a.IP
		}
	}
	return Any6
}

// online has s get an address and a router, whose neighbor entry is known.
func online(t *testing.T, s *Stack) IP {
	in6(s, router1, allNodes, 255, advert(1800, 0, append(prefixOpt(doc), ndOptSLLA, 1, 0x52, 0x55, 10, 0, 2, 2)...))
	wait(t, "a global address", func() bool { return global(s) != Any6 })
	return global(s)
}

func TestFragments(t *testing.T) {
	a, b := pair(t, 0)
	defer a.Close()
	defer b.Close()
	wait(t, "DAD", func() bool {
		return len(a.Addrs6()) > 0 && a.Addrs6()[0].Flags&IfaFTentative == 0 && b.Addrs6()[0].Flags&IfaFTentative == 0
	})
	for _, to := range []IP{V4(10, 0, 2, 2), b.Addrs6()[0].IP} {
		srv, cl := b.NewUDP6(), a.NewUDP6()
		srv.Max = 1 << 20
		srv.Bind(Addr{IP: Any6, Port: 53})
		for _, n := range []int{1452, 1453, 1473, 4096, 65507} {
			msg := make([]byte, n)
			rand.Read(msg)
			if _, err := cl.SendTo(msg, &Addr{IP: to, Port: 53}); err != nil {
				t.Fatal(to, n, err)
			}
			buf := make([]byte, 65535)
			wait(t, "a long datagram", func() bool {
				got, _, _, err := srv.RecvFrom(buf)
				return err == nil && bytes.Equal(buf[:got], msg)
			})
		}
		cl.Whole = true
		if _, err := cl.SendTo(make([]byte, 1473), &Addr{IP: to, Port: 53}); !errors.Is(err, ErrMsgSize) {
			t.Fatalf("in one piece only: %v", err)
		}
		srv.Close()
	}
	if len(b.frags) != 0 || b.fragUsed != 0 {
		t.Fatalf("%d left, %d bytes", len(b.frags), b.fragUsed)
	}
}

// Pieces in any order, twice, overlapping, never complete, too many.
func TestFragmentsBad(t *testing.T) {
	s, _ := alone(t)
	k := func(id uint32) fragKey { return fragKey{src: far, dst: doc, id: id} }
	whole := make([]byte, 4000)
	rand.Read(whole)
	s.mu.Lock()
	defer s.mu.Unlock()
	put := func(id uint32, at, end int) []byte {
		b, _ := s.join(k(id), at, end < len(whole), whole[at:end], []byte{1}, 17)
		return b
	}
	for _, order := range [][][2]int{{{2400, 4000}, {0, 1200}, {0, 1200}, {1200, 2400}}, {{0, 1200}, {1200, 2400}, {2400, 4000}}, {{1200, 2400}, {2400, 4000}, {0, 1200}}} {
		var b []byte
		for _, o := range order {
			b = put(1, o[0], o[1])
		}
		if !bytes.Equal(b, whole) || len(s.frags) != 0 || s.fragUsed != 0 {
			t.Fatalf("%v: %d bytes, %d waiting, %d used", order, len(b), len(s.frags), s.fragUsed)
		}
	}
	for i, bad := range [][][2]int{{{0, 1200}, {800, 2400}}, {{1200, 2400}, {0, 1208}}, {{2400, 4000}, {0, 2408}}, {{0, 1200}, {0, 2400}}} {
		id := uint32(10 + i)
		put(id, bad[0][0], bad[0][1])
		if put(id, bad[1][0], bad[1][1]) != nil || !s.frags[k(id)].broken || s.fragUsed != 0 {
			t.Fatalf("overlap %v was taken", bad)
		}
		for _, o := range [][2]int{{0, 1200}, {1200, 2400}, {2400, 4000}} {
			if put(id, o[0], o[1]) != nil {
				t.Fatal("a broken packet came whole")
			}
		}
	}
	for id := uint32(100); id < 100+8192; id++ {
		put(id, 0, 1200)
		if s.fragUsed > fragMemory {
			t.Fatal("too much memory", s.fragUsed)
		}
	}
	s.oldFrags(time.Now().Add(61 * time.Second))
	if len(s.frags) != 0 || s.fragUsed != 0 {
		t.Fatal("old pieces stay", len(s.frags), s.fragUsed)
	}
}

// A router says that packets are too long: TCP sends again what was under
// way, in segments that fit; a stranger's word counts for nothing.
func TestPathMTU(t *testing.T) {
	s, w := alone(t)
	me := online(t, s)
	c := s.NewTCP6()
	c.Connect(Addr{IP: far, Port: 80})
	tcp := func(f []byte) bool { return len(f) > 74 && f[12] == 0x86 && f[20] == protoTCP }
	syn := w.next(t, "SYN", tcp)
	h := syn[54:]
	seq := binary.BigEndian.Uint32(h[4:]) + 1
	reply := make([]byte, 24)
	copy(reply, h[2:4])
	copy(reply[2:], h[:2])
	binary.BigEndian.PutUint32(reply[4:], 1000)
	binary.BigEndian.PutUint32(reply[8:], seq)
	reply[12], reply[13], reply[14], reply[15] = 6<<4, tcpSYN|tcpACK, 0xff, 0xff
	copy(reply[20:], []byte{2, 4, 0x05, 0xa0}) // MSS 1440
	binary.BigEndian.PutUint16(reply[16:], checksum(reply, pseudo(far, me, protoTCP, len(reply))))
	in6raw(s, ip6Packet(far, me, protoTCP, 64, reply))
	msg := make([]byte, 5000)
	rand.Read(msg)
	if n, err := c.Write(msg); n != len(msg) {
		t.Fatal(n, err)
	}
	long := w.next(t, "a full segment", func(f []byte) bool { return tcp(f) && len(f) == 1514 })
	big := func(kind byte, mtu int, p []byte) {
		m := append([]byte{kind, 0, 0, 0, 0, 0, byte(mtu >> 8), byte(mtu)}, p[:200]...)
		in6(s, router1, me, 64, m)
	}
	bad := append([]byte(nil), long[14:]...)
	binary.BigEndian.PutUint32(bad[44:], seq+1<<30)
	big(icmp6TooBig, 1300, bad)
	if s.mtuTo(far, Way{}) != 1500 {
		t.Fatal("a number that was never sent is believed")
	}
	if big(icmp6TooBig, 900, long[14:]); s.mtuTo(far, Way{}) != 1500 {
		t.Fatal("less than IPv6 allows is believed")
	}
	big(icmp6TooBig, 1280, long[14:])
	if n := s.mtuTo(far, Way{}); n != 1280 {
		t.Fatal("path MTU", n)
	}
	got := map[uint32][]byte{}
	for n := 0; n < len(msg); {
		f := w.next(t, "a segment sent again", func(f []byte) bool { return tcp(f) && len(f) > 74 && f[67]&tcpPSH != 0 && len(f) <= 1294 })
		b := f[14+40+int(f[66]>>4)*4:]
		at := binary.BigEndian.Uint32(f[58:]) - seq
		if got[at] == nil {
			got[at] = b
			n += len(b)
		}
	}
	for at, b := range got {
		if !bytes.Equal(b, msg[at:int(at)+len(b)]) {
			t.Fatal("wrong bytes at", at)
		}
	}
	// A datagram for there goes in pieces of 1280 bytes at most.
	u := s.NewUDP6()
	u.SendTo(make([]byte, 1400), &Addr{IP: far, Port: 9})
	f := w.next(t, "a piece", func(f []byte) bool { return len(f) > 54 && f[12] == 0x86 && f[20] == protoFrag })
	if len(f) > 1294 {
		t.Fatal(len(f))
	}
	s.mu.Lock()
	s.exc[far].until = time.Now()
	s.mu.Unlock()
	if s.mtuTo(far, Way{}) != 1500 {
		t.Fatal("it is remembered for ever")
	}
}

// Groups are told, twice, and again when a router asks, in its language.
func TestListeners(t *testing.T) {
	s, w := alone(t)
	ll := eui64(linkLocal6, s.MAC)
	report := func(kind byte) func(f []byte) bool {
		return func(f []byte) bool { return len(f) > 62 && f[12] == 0x86 && f[20] == 0 && f[62] == kind }
	}
	for range 2 {
		f := w.next(t, "a report", report(icmp6Report2))
		p := f[14:]
		src, dst := From16(p[8:24]), From16(p[24:40])
		if dst != allMLDv2 || p[7] != 1 || !bytes.Equal(p[40:48], []byte{58, 0, 5, 2, 0, 0, 1, 0}) || checksum(p[48:], pseudo(src, dst, protoICMPv6, len(p)-48)) != 0 ||
			p[56] != mldToExclude || From16(p[60:76]) != solicitedNode(ll) || f[0] != 0x33 || f[5] != 0x16 {
			t.Fatalf("%x", f)
		}
	}
	wait(t, "DAD", func() bool { return s.Addrs6()[0].Flags&IfaFTentative == 0 })
	q := make([]byte, 28)
	q[0], q[5] = icmp6Query, 100
	in6(s, router1, allNodes, 1, q)
	f := w.next(t, "an answer", report(icmp6Report2))
	if f[14+56] != mldIsExclude || From16(f[22:38]) != ll {
		t.Fatalf("%x", f)
	}
	in6(s, router1, allNodes, 1, append([]byte(nil), q[:24]...))
	if f = w.next(t, "an answer of the first version", report(icmp6Report1)); From16(f[70:86]) != solicitedNode(ll) || From16(f[38:54]) != solicitedNode(ll) {
		t.Fatalf("%x", f)
	}
}

// Two routers: the better is used, and the other when that one is silent.
func TestRouters(t *testing.T) {
	s, w := alone(t)
	online(t, s)
	in6(s, router2, allNodes, 255, advert(1800, 1, ndOptSLLA, 1, 0x52, 0x55, 10, 0, 2, 3))
	hop := func() IP {
		s.mu.Lock()
		defer s.mu.Unlock()
		p, e := s.route(far, Way{})
		if e != nil {
			t.Fatal(e)
		}
		return p.hop
	}
	if hop() != router2 {
		t.Fatal("the router that says it is better is not used")
	}
	s.mu.Lock()
	s.v6.retrans = 60 * time.Millisecond
	s.v6.nd[router2].ask = time.Now()
	s.mu.Unlock()
	f := w.next(t, "a question to the router alone", func(f []byte) bool { return icmp6(icmp6NS)(f) && f[0] == 0x52 && f[5] == 3 })
	if From16(f[62:78]) != router2 {
		t.Fatalf("%x", f)
	}
	wait(t, "the other router", func() bool { return hop() == router1 })
	u := s.NewUDP6()
	u.SendTo([]byte("x"), &Addr{IP: far, Port: 9})
	f = w.next(t, "a datagram", func(f []byte) bool { return len(f) > 60 && f[12] == 0x86 && f[20] == protoUDP })
	if [6]byte(f[:6]) != routerMAC {
		t.Fatalf("sent to %x", f[:6])
	}
	// It says who is nearer: that one is used, but only on its word.
	r := func(from IP) {
		m := make([]byte, 48)
		m[0] = icmp6Redirect
		copy(m[8:], router2.b[:])
		copy(m[24:], far.b[:])
		copy(m[40:], []byte{ndOptTLLA, 1, 0x52, 0x55, 10, 0, 2, 3})
		in6(s, from, global(s), 255, m)
	}
	r(router2)
	if s.exc[far] != nil {
		t.Fatal("a stranger redirects")
	}
	r(router1)
	u.SendTo([]byte("x"), &Addr{IP: far, Port: 9})
	if f = w.next(t, "a datagram", func(f []byte) bool { return len(f) > 60 && f[12] == 0x86 && f[20] == protoUDP }); f[5] != 3 {
		t.Fatalf("sent to %x", f[:6])
	}
	in6(s, router1, allNodes, 255, advert(0, 0))
	in6(s, router2, allNodes, 255, advert(0, 0))
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, e := s.route(far, Way{}); !errors.Is(e, ErrNetUnreach) {
		t.Fatal("routers that are none any more", e)
	}
}

func TestStableAddresses(t *testing.T) {
	s, w := alone(t)
	s.SetUp(false)
	s.SetConf6(func(c *Conf6) { c.GenMode, c.Secret = GenStable, From16([]byte{1, 2, 3, 15: 4}) })
	s.SetUp(true)
	a := online(t, s)
	if a == eui64(doc, s.MAC) || Prefix(a, 64) != Prefix(doc, 64) {
		t.Fatal(a)
	}
	news := func() (l []Event6) { l = s.News6(); return }
	news()
	s.SetCarrier(false)
	s.SetCarrier(true) // the same network again: the same address
	var gone bool
	for _, e := range news() {
		gone = gone || e.Gone && e.Addr != nil && e.Addr.IP == a
	}
	if b := online(t, s); b != a || !gone {
		t.Fatal("another address in the same network", a, b, gone)
	}
	s.SetCarrier(false)
	s.SetCarrier(true)
	for len(w.q) > 0 {
		<-w.q
	}
	in6(s, router1, allNodes, 255, advert(1800, 0, prefixOpt(doc)...))
	w.next(t, "the question for the address", func(f []byte) bool { return icmp6(icmp6NS)(f) && From16(f[62:78]) == a })
	m := make([]byte, 32) // somebody has it
	m[0], m[4] = icmp6NA, 0x20
	copy(m[8:], a.b[:])
	m[24], m[25], m[26] = ndOptTLLA, 1, 9
	in6(s, a, allNodes, 255, m)
	wait(t, "another address", func() bool { return global(s) != Any6 })
	if global(s) == a {
		t.Fatal("two have the same address")
	}
	s.SetConf6(func(c *Conf6) { c.Off = true })
	for _, x := range s.Addrs6() {
		if x.Ifindex == IfCard {
			t.Fatal("switched off, and it has", x.IP)
		}
	}
	in6(s, router1, allNodes, 255, advert(1800, 0, prefixOpt(doc)...))
	s.SetConf6(func(c *Conf6) { c.Off = false })
	if online(t, s) == a {
		// (the count of clashes begins anew: the first is tried again)
		return
	}
}

func TestGivenAddress(t *testing.T) {
	s, _ := alone(t)
	ip := far
	if err := s.AddAddr6(ip, 64, false, 0, 0, false); err != nil {
		t.Fatal(err)
	}
	if err := s.AddAddr6(ip, 64, false, 0, 0, false); !errors.Is(err, ErrExist) {
		t.Fatal(err)
	}
	on := func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		o := ip
		o.b[15] = 77
		p, e := s.route(o, Way{})
		return e == nil && p.hop == o && p.src == ip
	}
	wait(t, "the address and its network", on)
	s.SetCarrier(false)
	s.SetCarrier(true)
	wait(t, "both on another cable", on)
	if err := s.DelAddr6(ip, 64); err != nil || on() {
		t.Fatal(err)
	}
	if err := s.DelAddr6(ip, 64); !errors.Is(err, ErrAddrNotAvail) {
		t.Fatal(err)
	}
}

// Headers in between, and what is not known: passed over, or complained of.
func TestHeaders(t *testing.T) {
	s, w := alone(t)
	me := online(t, s)
	u := s.NewUDP6()
	u.Bind(Addr{IP: Any6, Port: 7})
	d := make([]byte, 12)
	d[1], d[3], d[5] = 9, 7, 12
	copy(d[8:], "hey!")
	binary.BigEndian.PutUint16(d[6:], checksum(d, pseudo(far, me, protoUDP, len(d))))
	pad := func(next byte) []byte { return []byte{next, 0, 1, 4, 0, 0, 0, 0} }
	body := append(append(append(pad(protoDstOpts), pad(protoFrag)...), protoUDP, 0, 0, 0, 0, 0, 0, 1), d...)
	in6raw(s, ip6Packet(far, me, protoHopOpts, 64, body))
	buf := make([]byte, 16)
	if n, _, _, err := u.RecvFrom(buf); err != nil || string(buf[:n]) != "hey!" {
		t.Fatal(n, err)
	}
	for _, x := range []struct {
		nh   byte
		body []byte
		code byte
		at   uint32
	}{{200, make([]byte, 8), 1, 6}, {protoDstOpts, append(pad(200), 0), 1, 40}, {protoDstOpts, append([]byte{protoUDP, 0, 0x9e, 4, 0, 0, 0, 0}, d...), 2, 42},
		{protoRouting, append([]byte{protoUDP, 0, 0, 1, 0, 0, 0, 0}, d...), 0, 42}, {protoDstOpts, append(pad(protoHopOpts), pad(protoUDP)...), 1, 40}} {
		in6raw(s, ip6Packet(far, me, x.nh, 64, x.body))
		if f := w.next(t, "a complaint", icmp6(icmp6Param)); f[55] != x.code || binary.BigEndian.Uint32(f[58:]) != x.at {
			t.Fatalf("%d: code %d at %d", x.nh, f[55], binary.BigEndian.Uint32(f[58:]))
		}
	}
	if _, _, _, err := u.RecvFrom(buf); !errors.Is(err, ErrWouldBlock) {
		t.Fatal("something came through", err)
	}
}

func FuzzInput(f *testing.F) {
	f.Add(ip6Packet(far, doc, protoHopOpts, 64, []byte{protoFrag, 0, 1, 4, 0, 0, 0, 0, 17, 0, 0, 1, 0, 0, 0, 1, 1, 2, 3, 4, 5, 6, 7, 8}))
	f.Add(ip4Packet(V4(10, 0, 2, 2), V4(10, 0, 2, 15), 17, 64, 0, make([]byte, 32)))
	s := New(&tap{make(chan []byte, 1)}, [6]byte{2, 0, 0, 0, 0, 1})
	s.Configure(V4(10, 0, 2, 15), V4(255, 255, 255, 0), V4(10, 0, 2, 2), true)
	s.AddAddr6(doc, 64, true, 0, 0, false)
	time.Sleep(120 * time.Millisecond)
	f.Fuzz(func(t *testing.T, p []byte) {
		if len(p) >= 20 && p[0]>>4 == 4 { // (with a right header, or nothing would get in)
			if h := int(p[0]&15) * 4; h >= 20 && h <= len(p) {
				copy(p[16:], []byte{10, 0, 2, 15})
				p[10], p[11] = 0, 0
				binary.BigEndian.PutUint16(p[10:], checksum(p[:h], 0))
			}
			s.Input(append([]byte{2, 0, 0, 0, 0, 1, 0x52, 0x55, 10, 0, 2, 2, 8, 0}, p...))
			return
		}
		if len(p) >= 40 {
			copy(p[24:40], doc.b[:])
			binary.BigEndian.PutUint16(p[4:], uint16(len(p)-40))
			if p[6] == protoICMPv6 && len(p) >= 48 {
				p[42], p[43] = 0, 0
				binary.BigEndian.PutUint16(p[42:], checksum(p[40:], pseudo(From16(p[8:]), doc, protoICMPv6, len(p)-40)))
			}
		}
		in6raw(s, p)
	})
}
