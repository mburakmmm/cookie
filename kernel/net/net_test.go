package net

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"testing"
	"time"
)

// wire connects two stacks; frames are delivered asynchronously (as from
// a NIC). drop drops every n-th frame in each direction (0: none).
type wire struct {
	peer *Stack
	drop int
	n    int
	q    chan []byte
}

func (w *wire) Send(f []byte) error {
	w.n++
	if w.drop > 0 && w.n%w.drop == 0 {
		return nil
	}
	w.q <- append([]byte(nil), f...)
	return nil
}

func pair(t *testing.T, drop int) (*Stack, *Stack) {
	wa := &wire{drop: drop, q: make(chan []byte, 4096)}
	wb := &wire{drop: drop, q: make(chan []byte, 4096)}
	a := New(wa, [6]byte{2, 0, 0, 0, 0, 1})
	b := New(wb, [6]byte{2, 0, 0, 0, 0, 2})
	wa.peer, wb.peer = b, a
	go func() {
		for f := range wa.q {
			b.Input(f)
		}
	}()
	go func() {
		for f := range wb.q {
			a.Input(f)
		}
	}()
	a.Configure(V4(10, 0, 2, 15), V4(255, 255, 255, 0), V4(10, 0, 2, 2), true)
	b.Configure(V4(10, 0, 2, 2), V4(255, 255, 255, 0), Any4, true)
	return a, b
}

func wait(t *testing.T, what string, cond func() bool) {
	deadline := time.Now().Add(20 * time.Second)
	for !cond() {
		if time.Now().After(deadline) {
			t.Fatalf("timeout waiting for %s", what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestUDPAndARP(t *testing.T) {
	a, b := pair(t, 0)
	srv := b.NewUDP()
	if err := srv.Bind(Addr{Port: 53}); err != nil {
		t.Fatal(err)
	}
	cl := a.NewUDP()
	if _, err := cl.SendTo([]byte("query"), &Addr{IP: V4(10, 0, 2, 2), Port: 53}); err != nil {
		t.Fatal(err)
	}
	wait(t, "datagram", srv.Readable)
	buf := make([]byte, 3)
	n, full, from, err := srv.RecvFrom(buf)
	if err != nil || n != 3 || full != 5 || from.IP != (V4(10, 0, 2, 15)) || from.Port != cl.LocalAddr().Port {
		t.Fatalf("recvfrom: %d %d %v %v", n, full, from, err)
	}
	if err := (b.NewUDP()).Bind(Addr{Port: 53}); !errors.Is(err, ErrAddrInUse) {
		t.Errorf("double bind: %v", err)
	}
	a.mu.Lock()
	arp := a.Stats.ARPRequests
	a.mu.Unlock()
	if arp != 1 {
		t.Errorf("ARP requests %d", arp)
	}
}

func transfer(t *testing.T, drop int, size int) {
	a, b := pair(t, drop)
	l := b.NewTCP()
	if err := l.Bind(Addr{Port: 7777}, false); err != nil {
		t.Fatal(err)
	}
	l.Listen(4)
	c := a.NewTCP()
	if err := c.Connect(Addr{IP: V4(10, 0, 2, 2), Port: 7777}); !errors.Is(err, ErrInProgress) {
		t.Fatal(err)
	}
	wait(t, "connect", c.Connected)
	var s *TCPConn
	wait(t, "accept", func() bool { s, _ = l.Accept(); return s != nil })
	data := make([]byte, size)
	rand.Read(data)
	got := make([]byte, 0, size)
	sent := 0
	buf := make([]byte, 8192)
	deadline := time.Now().Add(60 * time.Second)
	for len(got) < size {
		if sent < size {
			if n, err := c.Write(data[sent:]); err == nil {
				sent += n
				if sent == size {
					c.Shutdown(false, true)
				}
			}
		}
		if n, err := s.Read(buf); err == nil && n > 0 {
			got = append(got, buf[:n]...)
		}
		if time.Now().After(deadline) {
			t.Fatalf("stalled at %d/%d", len(got), size)
		}
		time.Sleep(time.Millisecond)
	}
	if !bytes.Equal(got, data) {
		t.Fatal("data corrupted")
	}
	wait(t, "EOF", func() bool { n, err := s.Read(buf); return n == 0 && err == nil })
	a.mu.Lock()
	rt := a.Stats.TCPRetransmits
	a.mu.Unlock()
	if drop > 0 && rt == 0 {
		t.Error("loss without retransmissions")
	}
	s.Close()
	c.Close()
	wait(t, "both sides closed", func() bool { return c.st() == stTimeWait || c.st() == stClosed })
}

func TestTCPTransfer(t *testing.T)         { transfer(t, 0, 1<<20) }
func TestTCPTransferWithLoss(t *testing.T) { transfer(t, 20, 256<<10) }

func TestTCPRefusedAndUnreachable(t *testing.T) {
	a, _ := pair(t, 0)
	c := a.NewTCP()
	c.Connect(Addr{IP: V4(10, 0, 2, 2), Port: 9})
	wait(t, "refused", func() bool { return c.st() == stClosed })
	if err := c.Pending(); !errors.Is(err, ErrConnRefused) {
		t.Errorf("want ECONNREFUSED, got %v", err)
	}
	u := a.NewTCP()
	u.Connect(Addr{IP: V4(10, 0, 2, 99), Port: 80}) // nobody answers ARP
	wait(t, "unreachable", func() bool { return u.st() == stClosed })
	if err := u.Pending(); !errors.Is(err, ErrHostUnreach) {
		t.Errorf("want EHOSTUNREACH, got %v", err)
	}
}

func TestLoopback(t *testing.T) {
	s := New(nil, [6]byte{})
	s.SetLoopback(true)
	l := s.NewTCP()
	l.Bind(Addr{IP: V4(127, 0, 0, 1), Port: 80}, false)
	l.Listen(1)
	c := s.NewTCP()
	c.Connect(Addr{IP: V4(127, 0, 0, 1), Port: 80})
	wait(t, "loopback connect", c.Connected)
	var srv *TCPConn
	wait(t, "accept", func() bool { srv, _ = l.Accept(); return srv != nil })
	c.Write([]byte("ping"))
	buf := make([]byte, 8)
	wait(t, "data", func() bool { n, _ := srv.Read(buf); return n == 4 })
	if c.Connect(Addr{IP: V4(127, 0, 0, 1), Port: 80}) != ErrIsConn {
		t.Error("connect twice")
	}
}

func (c *TCPConn) st() int { c.s.mu.Lock(); defer c.s.mu.Unlock(); return c.state }

// IPv6: link-local addresses from the MACs after DAD, neighbor discovery,
// TCP and UDP over IPv6, ::1, dual-stack sockets and IPV6_V6ONLY.
func TestIPv6(t *testing.T) {
	a, b := pair(t, 0)
	a.SetLoopback(true)
	lla := func(s *Stack) IP { return eui64(IP{[16]byte{0: 0xfe, 1: 0x80}}, s.MAC) }
	wait(t, "DAD", func() bool {
		for _, s := range []*Stack{a, b} {
			s.mu.Lock()
			ok := s.local6(lla(s))
			s.mu.Unlock()
			if !ok {
				return false
			}
		}
		return true
	})
	if got := lla(a).String(); got != "fe80::ff:fe00:1" {
		t.Fatalf("EUI-64 link-local %s", got)
	}
	// UDP a -> b over link-local (neighbor discovery first).
	srv := b.NewUDP6()
	if err := srv.Bind(Addr{IP: Any6, Port: 53}); err != nil {
		t.Fatal(err)
	}
	cl := a.NewUDP6()
	if _, err := cl.SendTo([]byte("q6"), &Addr{IP: lla(b), Port: 53}); err != nil {
		t.Fatal(err)
	}
	buf := make([]byte, 16)
	var from Addr
	wait(t, "UDP over IPv6", func() bool {
		n, _, f, err := srv.RecvFrom(buf)
		from = f
		return err == nil && n == 2
	})
	if from.IP != lla(a) {
		t.Fatalf("from %v", from.IP)
	}
	// TCP over IPv6, accepted by a dual-stack listener.
	l := b.NewTCP6()
	l.Bind(Addr{IP: Any6, Port: 80}, false)
	l.Listen(4)
	c := a.NewTCP6()
	if err := c.Connect(Addr{IP: lla(b), Port: 80}); !errors.Is(err, ErrInProgress) {
		t.Fatal(err)
	}
	var sc *TCPConn
	wait(t, "TCP accept over IPv6", func() bool { sc, _ = l.Accept(); return sc != nil })
	if sc.maxMSS() != 1440 || !sc.V6 {
		t.Fatalf("accepted: mss %d v6 %v", sc.maxMSS(), sc.V6)
	}
	// The same dual-stack listener takes IPv4, seen IPv4-mapped.
	c4 := a.NewTCP()
	c4.Connect(Addr{IP: V4(10, 0, 2, 2), Port: 80})
	var sc4 *TCPConn
	wait(t, "IPv4 on a dual-stack listener", func() bool { sc4, _ = l.Accept(); return sc4 != nil })
	if !sc4.remote.IP.Is4() || sc4.remote.IP != V4(10, 0, 2, 15) {
		t.Fatalf("v4 peer %v", sc4.remote.IP)
	}
	// Bind conflicts: :: (dual) against 0.0.0.0; V6ONLY lets both bind.
	u4 := a.NewUDP()
	u4.Bind(Addr{IP: Any4, Port: 5000})
	u6 := a.NewUDP6()
	if err := u6.Bind(Addr{IP: Any6, Port: 5000}); !errors.Is(err, ErrAddrInUse) {
		t.Fatalf("dual-stack :: over 0.0.0.0: %v", err)
	}
	u6o := a.NewUDP6()
	u6o.V6Only = true
	if err := u6o.Bind(Addr{IP: Any6, Port: 5000}); err != nil {
		t.Fatalf("v6only :: next to 0.0.0.0: %v", err)
	}
	if err := u6o.Connect(Addr{IP: V4(10, 0, 2, 2), Port: 9}); !errors.Is(err, ErrNetUnreach) {
		t.Fatalf("v6only to an IPv4 peer: %v", err)
	}
	// ::1 loopback.
	lo := a.NewTCP6()
	lo.Bind(Addr{IP: Loopback6, Port: 81}, false)
	lo.Listen(1)
	lc := a.NewTCP6()
	lc.Connect(Addr{IP: Loopback6, Port: 81})
	wait(t, "::1", func() bool { x, _ := lo.Accept(); return x != nil })
	// No global route without a router.
	if err := a.NewTCP6().Connect(Addr{IP: From16([]byte{0x20, 1, 0xd, 0xb8, 15: 1}), Port: 80}); !errors.Is(err, ErrNetUnreach) {
		t.Fatalf("global without a router: %v", err)
	}
	// The same with UDP, though nothing is sent; and it tells which address
	// it would use, until it is let go.
	u := a.NewUDP6()
	if err := u.Connect(Addr{IP: From16([]byte{0x20, 1, 0xd, 0xb8, 15: 1}), Port: 80}); !errors.Is(err, ErrNetUnreach) {
		t.Fatalf("UDP, global without a router: %v", err)
	}
	if err := u.Connect(Addr{IP: lla(b), Port: 80}); err != nil || u.LocalAddr().IP != lla(a) {
		t.Fatalf("UDP connect: %v, from %v", err, u.LocalAddr().IP)
	}
	if u.Connect(Addr{}); !u.LocalAddr().IP.IsZero() {
		t.Fatalf("after letting go: %v", u.LocalAddr().IP)
	}
}

// A Router Advertisement: default router, on-link prefix and a SLAAC
// address (EUI-64) that becomes usable after DAD.
func TestSLAAC(t *testing.T) {
	a, _ := pair(t, 0)
	router := From16([]byte{0xfe, 0x80, 15: 2})
	ra := make([]byte, 16+32+8)
	ra[0], ra[4] = icmp6RA, 64
	ra[6], ra[7] = 0x07, 0x08 // router lifetime 1800 s
	o := ra[16:]
	o[0], o[1], o[2], o[3] = ndOptPrefix, 4, 64, 0xc0 // L, A
	copy(o[4:], []byte{0, 1, 0x51, 0x80})             // valid 86400
	copy(o[8:], []byte{0, 0, 0x38, 0x40})             // preferred 14400
	copy(o[16:], []byte{0xfe, 0xc0})
	ra[48], ra[49] = ndOptSLLA, 1
	copy(ra[50:], []byte{0x52, 0x55, 10, 0, 2, 2})
	binary.BigEndian.PutUint16(ra[2:], checksum(ra, pseudo(router, allNodes, protoICMPv6, len(ra))))
	p := make([]byte, 40+len(ra))
	p[0], p[6], p[7] = 0x60, protoICMPv6, 255
	binary.BigEndian.PutUint16(p[4:], uint16(len(ra)))
	copy(p[8:], router.b[:])
	copy(p[24:], allNodes.b[:])
	copy(p[40:], ra)
	a.mu.Lock()
	a.ip6Input(p, []byte{0x52, 0x55, 10, 0, 2, 2})
	a.mu.Unlock()
	want := eui64(From16([]byte{0xfe, 0xc0}), a.MAC)
	wait(t, "SLAAC address", func() bool { a.mu.Lock(); defer a.mu.Unlock(); return a.local6(want) })
	var dflt bool
	for _, r := range a.Routes6() {
		if r.Plen == 0 && r.Gw == router && r.Proto == 9 {
			dflt = true
		}
	}
	if !dflt {
		t.Fatalf("no default route via the router: %+v", a.Routes6())
	}
	a.mu.Lock()
	src, ok := a.srcFor(From16([]byte{0x20, 1, 0xd, 0xb8, 15: 1}), Way{})
	a.mu.Unlock()
	if ok != nil || src != want {
		t.Fatalf("source for a global destination: %v %v", src, ok)
	}
	if want.String() != "fec0::ff:fe00:1" || Scope6(want) != 200 {
		t.Fatalf("%s scope %d", want, Scope6(want))
	}
}

// Raw sockets between two stacks: a ping, the copies each side sees, the
// filter, the bound address, a whole packet of the caller, the queue's limit.
func TestRaw(t *testing.T) {
	a, b := pair(t, 0)
	gw := V4(10, 0, 2, 2)
	c, all := a.NewRaw(protoICMP, false), b.NewRaw(protoICMP, false)
	other := b.NewRaw(protoICMP, false)
	if err := other.Bind(V4(1, 2, 3, 4)); !errors.Is(err, ErrAddrNotAvail) {
		t.Fatal("bind to a foreign address:", err)
	}
	echo := func(n int) []byte {
		m := make([]byte, 8+n)
		m[0], m[5] = 8, 7
		binary.BigEndian.PutUint16(m[2:], checksum(m, 0))
		return m
	}
	if err := c.SendTo(echo(4), nil); !errors.Is(err, ErrDestAddrReq) {
		t.Fatal("no destination:", err)
	}
	c.Set(func(c *RawConn) { c.TTL = 5 })
	if err := c.SendTo(echo(100), &gw); err != nil {
		t.Fatal(err)
	}
	wait(t, "the reply", func() bool { return c.NextSize() == 128 })
	buf := make([]byte, 200)
	n, _, from, hop, _ := c.Recv(buf, false)
	if n != 128 || from != gw || hop != 64 || buf[20] != 0 || !bytes.Equal(buf[24:n], echo(100)[4:]) {
		t.Fatalf("reply: %d %v %d %x", n, from, hop, buf[:n])
	}
	if n, _, from, hop, _ = all.Recv(buf, false); n != 128 || hop != 5 || from != V4(10, 0, 2, 15) || buf[20] != 8 {
		t.Fatalf("the peer's copy of the request: %d %v %d", n, from, hop)
	}
	if err := c.SendTo(make([]byte, 65516), &gw); !errors.Is(err, ErrMsgSize) {
		t.Fatal("over the MTU:", err)
	}
	// A damaged checksum: raw sockets see it (as on Linux), nobody answers.
	bad := echo(0)
	bad[2] ^= 1
	c.SendTo(bad, &gw)
	wait(t, "the bad request", func() bool { return all.NextSize() == 28 })
	all.Recv(buf, false)
	// The filter and connect.
	all.Set(func(c *RawConn) { c.Filter[0] = 1 << 8 })
	h := a.NewRaw(ProtoRaw, false)
	p := ip4Packet(V4(9, 9, 9, 9), gw, protoICMP, 3, 0, append([]byte{13}, make([]byte, 7)...))
	c.SendTo(echo(0), &gw)
	if err := h.SendTo(p, &gw); err != nil {
		t.Fatal(err)
	}
	wait(t, "the whole packet", func() bool { return all.NextSize() >= 0 })
	if _, _, from, hop, _ := all.Recv(buf, false); from != V4(9, 9, 9, 9) || hop != 3 || buf[20] != 13 {
		t.Fatal("whole packet, or the filter:", from, hop, buf[20])
	}
	// Nobody reads: the queue stays bounded.
	for i := 0; i < 3000; i++ {
		h.SendTo(p, &gw)
		if i%200 == 0 {
			time.Sleep(time.Millisecond)
		}
	}
	wait(t, "a full queue", func() bool { b.mu.Lock(); defer b.mu.Unlock(); return b.Stats.Dropped > 0 })
	b.mu.Lock()
	q := all.qbytes
	b.mu.Unlock()
	if q > rawQueueMax {
		t.Fatal("queue:", q)
	}
	for _, x := range []*RawConn{all, other} {
		x.Close()
	}
	if _, _, n := b.Counts(); n != 0 {
		t.Fatal("sockets left:", n)
	}
}

// A Read or Write that would block announces no change: a blocked caller
// tries again at every announcement and would otherwise wake itself for ever.
func TestWouldBlockIsQuiet(t *testing.T) {
	s := New(nil, [6]byte{})
	s.SetLoopback(true)
	l := s.NewTCP()
	at := Addr{IP: V4(127, 0, 0, 1), Port: 7000}
	if err := l.Bind(at, false); err != nil {
		t.Fatal(err)
	}
	if err := l.Listen(1); err != nil {
		t.Fatal(err)
	}
	c := s.NewTCP()
	if err := c.Connect(at); err != nil && !errors.Is(err, ErrInProgress) {
		t.Fatal(err)
	}
	p, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	// The stack's timer announces every 50 ms as well, so count: of many
	// calls at most a few may see one.
	announced := func(f func()) (n int) {
		for i := 0; i < 1000; i++ {
			select {
			case <-s.Changed():
			default:
			}
			f()
			select {
			case <-s.Changed():
				n++
			default:
			}
		}
		return n
	}
	b := make([]byte, 4096)
	if n := announced(func() {
		if _, err := p.Read(b); !errors.Is(err, ErrWouldBlock) {
			t.Fatalf("empty read: %v", err)
		}
	}); n > 100 {
		t.Fatalf("%d of 1000 empty reads announced a change", n)
	}
	if n := announced(func() {
		if _, err := c.Write([]byte("x")); err != nil {
			t.Fatal(err)
		}
		if _, err := p.Read(b); err != nil {
			t.Fatal(err)
		}
	}); n != 1000 {
		t.Fatalf("only %d of 1000 transfers announced a change", n)
	}
	for err = nil; err == nil; _, err = c.Write(b) {
	}
	if n := announced(func() {
		if _, err := c.Write(b); !errors.Is(err, ErrWouldBlock) {
			t.Fatalf("write to a full buffer: %v", err)
		}
	}); n > 100 {
		t.Fatalf("%d of 1000 blocked writes announced a change", n)
	}
}

func readyOf(l *TCPConn) []*TCPConn { l.s.mu.Lock(); defer l.s.mu.Unlock(); return l.ready }

// TestKeepAlive: a connection that says nothing asks whether the peer is
// there; it ends when the peer is not, and lives on when it is.
func TestKeepAlive(t *testing.T) {
	a, b := pair(t, 0)
	l := b.NewTCP()
	l.SetKeep(func(k *Keep) { k.Count = 7 })
	if err := l.Bind(Addr{Port: 7}, false); err != nil {
		t.Fatal(err)
	}
	l.Listen(4)
	c := a.NewTCP()
	c.Connect(Addr{IP: V4(10, 0, 2, 2), Port: 7})
	wait(t, "a connection", func() bool { return c.st() == stEstablished && len(readyOf(l)) == 1 })
	if p := readyOf(l)[0]; p.KeepNow().Count != 7 {
		t.Error("it is not set as the socket that listened")
	}
	c.SetKeep(func(k *Keep) { *k = Keep{true, 200 * time.Millisecond, 100 * time.Millisecond, 3} })
	time.Sleep(1200 * time.Millisecond)
	if c.st() != stEstablished {
		t.Fatalf("ended though the peer answers: %v", c.Pending())
	}
	if c.s.mu.Lock(); c.probed > 1 || time.Since(c.heard) > 400*time.Millisecond {
		t.Errorf("%d probes, heard %v ago", c.probed, time.Since(c.heard))
	}
	c.s.mu.Unlock()
	b.mu.Lock() // the peer is gone without a word
	b.link.(*wire).drop = 1
	b.mu.Unlock()
	wait(t, "the end", func() bool { return c.st() == stClosed })
	if err := c.Pending(); !errors.Is(err, ErrTimedOut) {
		t.Errorf("want ETIMEDOUT, got %v", err)
	}
}
