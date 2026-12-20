package net

import (
	"bytes"
	"crypto/rand"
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
	a.Configure(IP{10, 0, 2, 15}, IP{255, 255, 255, 0}, IP{10, 0, 2, 2}, true)
	b.Configure(IP{10, 0, 2, 2}, IP{255, 255, 255, 0}, IP{}, true)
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
	if _, err := cl.SendTo([]byte("query"), &Addr{IP{10, 0, 2, 2}, 53}); err != nil {
		t.Fatal(err)
	}
	wait(t, "datagram", srv.Readable)
	buf := make([]byte, 3)
	n, full, from, err := srv.RecvFrom(buf)
	if err != nil || n != 3 || full != 5 || from.IP != (IP{10, 0, 2, 15}) || from.Port != cl.LocalAddr().Port {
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
	if err := c.Connect(Addr{IP{10, 0, 2, 2}, 7777}); !errors.Is(err, ErrInProgress) {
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
	c.Connect(Addr{IP{10, 0, 2, 2}, 9})
	wait(t, "refused", func() bool { return c.st() == stClosed })
	if err := c.Pending(); !errors.Is(err, ErrConnRefused) {
		t.Errorf("want ECONNREFUSED, got %v", err)
	}
	u := a.NewTCP()
	u.Connect(Addr{IP{10, 0, 2, 99}, 80}) // nobody answers ARP
	wait(t, "unreachable", func() bool { return u.st() == stClosed })
	if err := u.Pending(); !errors.Is(err, ErrHostUnreach) {
		t.Errorf("want EHOSTUNREACH, got %v", err)
	}
}

func TestLoopback(t *testing.T) {
	s := New(nil, [6]byte{})
	s.SetLoopback(true)
	l := s.NewTCP()
	l.Bind(Addr{IP{127, 0, 0, 1}, 80}, false)
	l.Listen(1)
	c := s.NewTCP()
	c.Connect(Addr{IP{127, 0, 0, 1}, 80})
	wait(t, "loopback connect", c.Connected)
	var srv *TCPConn
	wait(t, "accept", func() bool { srv, _ = l.Accept(); return srv != nil })
	c.Write([]byte("ping"))
	buf := make([]byte, 8)
	wait(t, "data", func() bool { n, _ := srv.Read(buf); return n == 4 })
	if c.Connect(Addr{IP{127, 0, 0, 1}, 80}) != ErrIsConn {
		t.Error("connect twice")
	}
}

func (c *TCPConn) st() int { c.s.mu.Lock(); defer c.s.mu.Unlock(); return c.state }
