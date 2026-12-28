package net

import (
	"bytes"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"
)

// radio is a link with a short queue, which carries whole bundles.
type radio struct {
	own, peer *Stack
	mu        sync.Mutex
	q         [][]byte
	most      int
	refused   bool
	bundle    int
	longest   int
}

func (r *radio) Send(f []byte) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.q = append(r.q, append([]byte{}, f...))
	r.longest = max(r.longest, len(r.q))
	if len(r.q) >= r.most {
		r.refused = true
		return fmt.Errorf("full: %w", ErrBusy)
	}
	return nil
}

func (r *radio) run(done chan bool) {
	for {
		select {
		case <-done:
			return
		default:
		}
		r.mu.Lock()
		n := min(len(r.q), r.bundle)
		l := r.q[:n]
		r.q = append([][]byte{}, r.q[n:]...)
		room := r.refused
		r.refused = false
		r.mu.Unlock()
		if n == 0 {
			time.Sleep(20 * time.Microsecond)
			continue
		}
		r.peer.Begin()
		for _, f := range l {
			r.peer.Input(f)
		}
		r.peer.End()
		if room {
			r.own.Room()
		}
	}
}

// Nothing is lost at a full queue, a bundle needs one acknowledgement, and
// the window grows for a program that reads.
func TestRadio(t *testing.T) {
	x, y := &radio{most: 40, bundle: 30}, &radio{most: 40, bundle: 30}
	a, b := New(x, [6]byte{2, 0, 0, 0, 0, 1}), New(y, [6]byte{2, 0, 0, 0, 0, 2})
	x.own, x.peer, y.own, y.peer = a, b, b, a
	done := make(chan bool)
	defer close(done)
	go x.run(done)
	go y.run(done)
	a.Configure(V4(10, 0, 2, 15), V4(255, 255, 255, 0), Any4, true)
	b.Configure(V4(10, 0, 2, 2), V4(255, 255, 255, 0), Any4, true)
	l := b.NewTCP()
	if err := l.Bind(Addr{Port: 7777}, false); err != nil {
		t.Fatal(err)
	}
	l.Listen(8)
	data := make([]byte, 6<<20)
	rand.Read(data)
	var wg sync.WaitGroup
	for range 3 {
		c := a.NewTCP()
		if err := c.Connect(Addr{IP: V4(10, 0, 2, 2), Port: 7777}); !errors.Is(err, ErrInProgress) {
			t.Fatal(err)
		}
		wait(t, "connect", c.Connected)
		var s *TCPConn
		wait(t, "accept", func() bool { s, _ = l.Accept(); return s != nil })
		wg.Go(func() {
			for rest := data; len(rest) > 0; {
				n, err := c.Write(rest)
				if rest = rest[n:]; err != nil && !errors.Is(err, ErrWouldBlock) {
					t.Error(err)
					return
				} else if err != nil {
					time.Sleep(20 * time.Microsecond)
				}
			}
			c.Shutdown(false, true)
		})
		wg.Go(func() {
			got, buf, late := []byte{}, make([]byte, 64<<10), time.Now().Add(30*time.Second)
			for time.Now().Before(late) {
				n, err := s.Read(buf)
				got = append(got, buf[:n]...)
				if n == 0 && err == nil {
					break
				} else if n == 0 {
					time.Sleep(20 * time.Microsecond)
				}
			}
			if !bytes.Equal(got, data) {
				t.Errorf("%d bytes", len(got))
			}
			s.s.mu.Lock()
			defer s.s.mu.Unlock()
			if s.rmax != tcpBufMost {
				t.Errorf("a window of %d", s.rmax)
			}
		})
	}
	wg.Wait()
	a.mu.Lock()
	sent, again := a.Stats.TxFrames, a.Stats.TCPRetransmits
	a.mu.Unlock()
	b.mu.Lock()
	acks := b.Stats.TxFrames
	b.mu.Unlock()
	if again != 0 || acks > sent/3 {
		t.Errorf("%d frames, %d said again, %d acknowledgements", sent, again, acks)
	}
	x.mu.Lock()
	if x.longest > x.most+12 { // (one more of each connection, and of each tick of the clock)
		t.Errorf("%d in the queue", x.longest)
	}
	x.mu.Unlock()
}

// What came after a gap is told to the peer, the newest first.
func TestHeld(t *testing.T) {
	c := &TCPConn{s: New(nil, [6]byte{}), rcvNxt: 0xfffffff0}
	if c.held() != nil {
		t.Error("nothing is held")
	}
	at := func(n uint32) uint32 { return c.rcvNxt + n }
	put := func(from, n uint32) { c.holdOutOfOrder(at(from), make([]byte, n)) }
	want := func(l ...uint32) {
		t.Helper()
		b := []byte{1, 1, 5, byte(2 + 4*len(l))}
		for _, n := range l {
			b = binary.BigEndian.AppendUint32(b, at(n))
		}
		if h := c.held(); !bytes.Equal(h, b) {
			t.Errorf("% x, not % x", h, b)
		}
	}
	put(10, 10)
	want(10, 20)
	put(20, 5) // over the end of the numbers
	want(10, 25)
	put(40, 5)
	want(40, 45, 10, 25)
	put(60, 5)
	put(80, 5)
	put(100, 5)
	want(100, 105, 10, 25, 40, 45, 60, 65)
	put(25, 15)
	want(10, 45, 60, 65, 80, 85, 100, 105)
}

// recorder notes the bare acknowledgements that say nothing new.
type recorder struct {
	Link
	last [6]byte // acknowledged up to, window
	same int
}

func (r *recorder) Send(f []byte) error {
	if len(f) == 14+20+20 && f[12] == 8 && f[13] == 0 && f[14+9] == 6 && f[14+20+13] == tcpACK {
		tcp := f[14+20:]
		now := [6]byte(append(append([]byte{}, tcp[8:12]...), tcp[14:16]...))
		if now == r.last {
			r.same++
		}
		r.last = now
	}
	return r.Link.Send(f)
}

// A program that reads does not make the peer hear the same twice: three of
// them mean a lost segment (RFC 5681). Also if the peer knows no scaled
// windows, and we may tell it of 64 KiB only.
func TestNoSameAck(t *testing.T) {
	for _, scaled := range []bool{true, false} {
		a, b := pair(t, 0)
		r := &recorder{Link: b.link}
		b.link = r
		l := b.NewTCP()
		if err := l.Bind(Addr{Port: 7777}, false); err != nil {
			t.Fatal(err)
		}
		l.Listen(1)
		c := a.NewTCP()
		c.Connect(Addr{IP: V4(10, 0, 2, 2), Port: 7777})
		wait(t, "connect", c.Connected)
		var s *TCPConn
		wait(t, "accept", func() bool { s, _ = l.Accept(); return s != nil })
		a.mu.Lock()
		c.scaled = scaled
		if !scaled {
			c.sndWnd = 65535
		}
		a.mu.Unlock()
		b.mu.Lock()
		s.scaled = scaled
		b.mu.Unlock()
		const size = 4 << 20
		go func() {
			for rest := make([]byte, size); len(rest) > 0; {
				n, _ := c.Write(rest)
				if rest = rest[n:]; n == 0 {
					time.Sleep(20 * time.Microsecond)
				}
			}
		}()
		got, buf := 0, make([]byte, 1000)
		wait(t, "the data", func() bool {
			for {
				n, _ := s.Read(buf)
				if got += n; n == 0 {
					return got == size
				}
			}
		})
		b.mu.Lock()
		if r.same > 2 {
			t.Errorf("scaled %v: %d acknowledgements said nothing new", scaled, r.same)
		}
		b.mu.Unlock()
	}
}

// censor drops what a stack sends while lost, and checks that data comes in
// pieces that fit together.
type censor struct {
	Link
	lost    bool
	began   bool
	next    uint32
	overlap int
}

func (l *censor) Send(f []byte) error {
	if l.lost {
		return nil
	}
	if f[12] == 8 && f[13] == 0 && f[14+9] == 6 {
		tcp := f[14+20 : 14+int(binary.BigEndian.Uint16(f[16:]))]
		if n := len(tcp) - int(tcp[12]>>4)*4; n > 0 {
			seq := binary.BigEndian.Uint32(tcp[4:])
			if l.began && seq != l.next {
				l.overlap++
			}
			l.began, l.next = true, seq+uint32(n)
		}
	}
	return l.Link.Send(f)
}

// The peer has no room, and the word that it has some again is lost: we ask.
// The question carries no data, or what follows would overlap with it.
func TestWindowProbe(t *testing.T) {
	a, b := pair(t, 0)
	la, lb := &censor{Link: a.link}, &censor{Link: b.link}
	a.link, b.link = la, lb
	l := b.NewTCP()
	if err := l.Bind(Addr{Port: 7777}, false); err != nil {
		t.Fatal(err)
	}
	l.Listen(1)
	c := a.NewTCP()
	c.Connect(Addr{IP: V4(10, 0, 2, 2), Port: 7777})
	wait(t, "connect", c.Connected)
	var s *TCPConn
	wait(t, "accept", func() bool { s, _ = l.Accept(); return s != nil })
	data := make([]byte, tcpBuf+100000)
	rand.Read(data)
	rest := data
	wait(t, "a full window", func() bool {
		n, _ := c.Write(rest)
		rest = rest[n:]
		a.mu.Lock()
		defer a.mu.Unlock()
		return len(rest) == 0 && c.sndWnd == 0 && c.sndUna == c.sndNxt
	})
	b.mu.Lock()
	lb.lost = true
	b.mu.Unlock()
	got, buf := []byte{}, make([]byte, 64<<10)
	read := func() bool {
		for {
			n, _ := s.Read(buf)
			if got = append(got, buf[:n]...); n == 0 {
				return len(got) == len(data)
			}
		}
	}
	read()
	time.Sleep(50 * time.Millisecond)
	b.mu.Lock()
	lb.lost = false
	b.mu.Unlock()
	wait(t, "the rest", read)
	if !bytes.Equal(got, data) {
		t.Error("other data")
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if la.overlap != 0 {
		t.Errorf("%d pieces do not fit", la.overlap)
	}
}
