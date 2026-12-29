package net

import (
	"encoding/binary"
	"testing"
)

type cable struct{ sent int }

func (w *cable) Send([]byte) error { w.sent++; return nil }

func TestRoutesAndTun(t *testing.T) {
	w := &cable{}
	s := New(w, [6]byte{2, 0, 0, 0, 0, 1})
	defer s.Close()
	s.Configure(V4(10, 0, 2, 15), V4(255, 255, 255, 0), V4(10, 0, 2, 2), true)
	a := s.NewTun("a")
	if a.AddAddr(IfAddr{IP: V4(10, 9, 0, 1), Plen: 24}) != nil || a.Index != 3 {
		t.Fatal("address", a.Index)
	}
	way := func(d IP, dev int) (string, IP) {
		s.mu.Lock()
		defer s.mu.Unlock()
		p, e := s.route(d, Way{Dev: dev})
		ok := e == nil
		switch {
		case !ok:
			return "-", IP{}
		case p.tun != nil:
			return p.tun.name, p.src
		}
		return p.hop.String(), p.src
	}
	want := func(d IP, dev int, w string, src IP) {
		t.Helper()
		if g, from := way(d, dev); g != w || from != src {
			t.Errorf("%v dev %d: %s from %v, not %s from %v", d, dev, g, from, w, src)
		}
	}
	eth, tun := V4(10, 0, 2, 15), V4(10, 9, 0, 1)
	want(V4(10, 9, 0, 7), 0, "10.0.2.2", eth) // down
	a.SetUp(true)
	want(V4(10, 9, 0, 7), 0, "a", tun)
	want(V4(10, 9, 1, 7), 0, "10.0.2.2", eth)
	want(V4(10, 9, 0, 7), IfCard, "10.0.2.2", eth)
	want(V4(8, 8, 8, 8), 3, "a", tun) // bound to it: taken to be a neighbor, as Linux
	add := func(r Route) error { return s.AddRoute(r, false, true, false, true) }
	if e := add(Route{Dst: V4(100, 64, 0, 0), Plen: 10, Ifindex: 3}); e != nil {
		t.Fatal(e)
	}
	if e := add(Route{Dst: V4(100, 64, 0, 0), Plen: 10, Ifindex: 3}); e != ErrExist {
		t.Error(e)
	}
	if e := add(Route{Dst: V4(1, 2, 3, 0), Plen: 24, Gw: V4(4, 4, 4, 4), Ifindex: 2}); e != ErrNetUnreach {
		t.Error(e)
	}
	if e := add(Route{Dst: V4(1, 2, 3, 0), Plen: 24, Gw: V4(10, 0, 2, 9), Ifindex: 2}); e != nil {
		t.Error(e)
	}
	want(V4(100, 127, 1, 1), 0, "a", tun)
	want(V4(100, 128, 1, 1), 0, "10.0.2.2", eth)
	want(V4(1, 2, 3, 4), 0, "10.0.2.9", eth)
	add(Route{Dst: Any4, Ifindex: 3, Metric: 5})
	want(V4(8, 8, 8, 8), 0, "10.0.2.2", eth)
	s.SetMetric(9)
	want(V4(8, 8, 8, 8), 0, "a", tun)
	// An echo that comes in is answered through it.
	m := []byte{8, 0, 0, 0, 0, 1, 0, 1}
	binary.BigEndian.PutUint16(m[2:], checksum(m, 0))
	if e := a.Input(ip4Packet(V4(10, 9, 0, 7), tun, protoICMP, 64, 0, m), false, 0, 0); e != nil {
		t.Fatal(e)
	}
	p := a.Output()
	if len(p) != 28 || p[20] != 0 || From4(p[16:]) != V4(10, 9, 0, 7) || a.Output() != nil {
		t.Fatalf("answer % x", p)
	}
	// The transport's checksum that is left to the stack.
	u := s.NewUDP()
	u.Bind(Addr{IP: tun, Port: 53})
	d := []byte{0, 9, 0, 53, 0, 10, 0, 0, 'h', 'i'}
	src := V4(10, 9, 0, 7)
	sum := ^checksum(nil, pseudo(src, tun, protoUDP, len(d)))
	binary.BigEndian.PutUint16(d[6:], sum)
	if e := a.Input(ip4Packet(src, tun, protoUDP, 64, 0, d), true, 20, 6); e != nil || !u.Readable() {
		t.Error("udp", e, s.Stats.BadChecksum)
	}
	a.SetUp(false)
	want(V4(100, 127, 1, 1), 0, "10.0.2.2", eth)
	if n := len(s.Routes()); n != 1 {
		t.Error(n, "routes")
	}
	a.Remove()
	if len(s.Tuns()) != 0 || a.Input(m, false, 0, 0) != ErrIO {
		t.Error("removed")
	}
	six := From16([]byte{0xfd, 1, 15: 1})
	b := s.NewTun("b")
	b.SetUp(true)
	b.AddAddr(IfAddr{IP: six, Plen: 64})
	want(From16([]byte{0xfd, 1, 15: 9}), 0, "b", six)
	want(From16([]byte{0x20, 1, 15: 9}), 0, "-", IP{})
}

// TestRules: the way by rules, marks and tables, as Tailscale sets them.
func TestRules(t *testing.T) {
	s := New(&cable{}, [6]byte{2, 0, 0, 0, 0, 1})
	defer s.Close()
	s.Configure(V4(10, 0, 2, 15), V4(255, 255, 255, 0), V4(10, 0, 2, 2), true)
	a := s.NewTun("a")
	a.SetUp(true)
	a.AddAddr(IfAddr{IP: V4(100, 64, 0, 1), Plen: 32})
	add := func(r Route) {
		t.Helper()
		if e := s.AddRoute(r, false, true, false, true); e != nil {
			t.Fatal(r, e)
		}
	}
	add(Route{Dst: Any4, Ifindex: a.Index, Table: 52})
	add(Route{Dst: V4(9, 9, 0, 0), Plen: 16, Type: RouteThrow, Table: 52})
	add(Route{Dst: V4(9, 8, 0, 0), Plen: 16, Type: RouteProhibit, Table: 52})
	rule := func(r Rule) {
		t.Helper()
		if _, e := s.AddRule(r, false, true); e != nil {
			t.Fatal(r, e)
		}
	}
	rule(Rule{Prio: 5210, Mark: 0x80000, Mask: 0xff0000, Table: TableMain, Action: RuleTable, Suppress: -1})
	rule(Rule{Prio: 5270, Table: 52, Action: RuleTable, Suppress: -1})
	eth, tun := V4(10, 0, 2, 15), V4(100, 64, 0, 1)
	for _, c := range []struct {
		dst  IP
		mark uint32
		src  IP
		err  error
	}{
		{V4(8, 8, 8, 8), 0, tun, nil}, {V4(8, 8, 8, 8), 0x80000, eth, nil}, {V4(8, 8, 8, 8), 0x180001, tun, nil}, {V4(8, 8, 8, 8), 0x80001, eth, nil},
		{V4(9, 9, 1, 1), 0, eth, nil}, {V4(9, 8, 1, 1), 0, IP{}, ErrAccess},
	} {
		s.mu.Lock()
		src, e := s.srcFor(c.dst, Way{Mark: c.mark})
		s.mu.Unlock()
		if e != c.err || e == nil && src != c.src {
			t.Errorf("%v mark %#x: from %v, %v; not %v, %v", c.dst, c.mark, src, e, c.src, c.err)
		}
	}
	if _, e := s.AddRule(Rule{Prio: 5270, Table: 52, Action: RuleTable, Suppress: -1}, false, true); e != ErrExist {
		t.Error("twice:", e)
	}
	if _, e := s.DelRule(func(r Rule) bool { return r.Table == 52 }); e != nil {
		t.Error(e)
	}
	if n := len(s.Rules()); n != 4 {
		t.Error(n, "rules")
	}
}
