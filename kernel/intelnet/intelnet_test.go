package intelnet

import (
	"bytes"
	"io"
	"math/rand"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"cookie/arch"
	"cookie/shim"
)

// The card's registers are ordinary memory here; card does its side. Not for
// -race: the detector does not see that registers order accesses.

var keep [][]byte

func area(n int) uintptr {
	b := make([]byte, n+shim.PageSize)
	keep = append(keep, b)
	return (uintptr(unsafe.Pointer(&b[0])) + shim.PageSize - 1) &^ (shim.PageSize - 1)
}

type card struct {
	reg    uintptr
	f      *family
	word   uint32
	stop   atomic.Bool
	noPHY  bool
	stuck  bool
	rxHead uint32
	txHead uint32
	sent   chan []byte
}

func newCard(f *family) *card {
	dmaAlloc = func() (uintptr, uintptr) { p := area(shim.PageSize); return p, p }
	h := &card{reg: area(0x20000), f: f, sent: make(chan []byte, 1000)}
	h.wr(regRAL, 0x12005452)
	h.wr(regRAH, 1<<31|0x5634)
	h.wr(regStatus, statLink|statFull|2<<6)
	return h
}

func (h *card) rd(r uintptr) uint32    { return arch.MMIORead32(h.reg + r) }
func (h *card) wr(r uintptr, v uint32) { arch.MMIOWrite32(h.reg+r, v) }
func (h *card) irq()                   { atomic.AddUint32(&h.word, 1) }

// run resets, answers for the PHY and sends.
func (h *card) run() {
	for !h.stop.Load() {
		if v := h.rd(regCtrl); v&ctrlReset != 0 && !h.stuck {
			h.wr(regCtrl, v&^ctrlReset)
		}
		if v := h.rd(regMDIC); v != 0 && v>>28&1 == 0 && !h.noPHY {
			h.wr(regMDIC, v|1<<28)
		}
		for h.rd(h.f.tx+0x28)&queueOn != 0 && h.txHead != h.rd(h.f.tx+0x18) {
			d := desc(uintptr(uint64(h.rd(h.f.tx))|uint64(h.rd(h.f.tx+4))<<32), h.txHead)
			b := bytesAt(uintptr(uint64(d[0])|uint64(d[1])<<32), int(d[2]&0xffff))
			h.sent <- bytes.Clone(b)
			atomic.StoreUint32(&d[3], d[3]|doneBit)
			h.txHead = (h.txHead + 1) % ringLen
		}
		time.Sleep(50 * time.Microsecond)
	}
}

// receive puts a frame into the next descriptor; false: there is none.
func (h *card) receive(b []byte, size, status uint32) bool {
	if h.rxHead == h.rd(h.f.rx+0x18) {
		return false
	}
	d := desc(uintptr(uint64(h.rd(h.f.rx))|uint64(h.rd(h.f.rx+4))<<32), h.rxHead)
	copy(bytesAt(uintptr(uint64(d[0])|uint64(d[1])<<32), bufSize), b)
	if h.f.advanced {
		d[3] = size
		atomic.StoreUint32(&d[2], status)
	} else {
		d[2] = size
		atomic.StoreUint32(&d[3], status)
	}
	h.rxHead = (h.rxHead + 1) % ringLen
	h.irq()
	return true
}

type host struct {
	in      chan []byte
	link    chan bool
	removed chan bool
}

func (h *host) Input(b []byte)                   { h.in <- bytes.Clone(b) }
func (h *host) Carrier(on bool, _ int, _ string) { h.link <- on }
func (h *host) Remove()                          { h.removed <- true }

func start(t *testing.T, f *family) (*card, *Card, *host) {
	h := newCard(f)
	go h.run()
	t.Cleanup(func() { h.stop.Store(true) })
	c := &Card{name: "test", log: io.Discard, f: f}
	if err := c.start(h.reg, 0x20000, true, func() *uint32 { return &h.word }); err != nil {
		t.Fatal(err)
	}
	if want := [6]byte{0x52, 0x54, 0, 0x12, 0x34, 0x56}; c.MAC != want {
		t.Fatalf("address %x", c.MAC)
	}
	up := &host{make(chan []byte, 1000), make(chan bool, 10), make(chan bool, 1)}
	c.up = up
	go c.run()
	return h, c, up
}

func each(t *testing.T, f func(*testing.T, *family)) {
	for _, m := range families {
		t.Run(m.name, func(t *testing.T) { f(t, m) })
	}
}

func get[T any](t *testing.T, c chan T, what string) (v T) {
	select {
	case v = <-c:
	case <-time.After(5 * time.Second):
		t.Fatal("no", what)
	}
	return
}

func TestFrames(t *testing.T) {
	each(t, func(t *testing.T, f *family) {
		h, c, up := start(t, f)
		if !get(t, up.link, "link") {
			t.Fatal("no cable")
		}
		r := rand.New(rand.NewSource(1))
		for i := 0; i < 3*ringLen; i++ { // around the rings
			b := make([]byte, 14+r.Intn(maxFrame-13))
			r.Read(b)
			for !h.receive(b, uint32(len(b)), 3) {
				time.Sleep(50 * time.Microsecond)
			}
			if got := get(t, up.in, "frame"); !bytes.Equal(got, b) {
				t.Fatalf("frame %d: %d bytes, not %d", i, len(got), len(b))
			}
			for c.Send(b) != nil {
				time.Sleep(50 * time.Microsecond)
			}
			got := get(t, h.sent, "frame sent")
			if !bytes.Equal(got[:len(b)], b) || len(got) != max(len(b), 60) {
				t.Fatalf("frame %d sent: %d bytes, not %d", i, len(got), len(b))
			}
		}
		if c.Send(make([]byte, maxFrame+1)) == nil {
			t.Error("a frame too large was sent")
		}
	})
}

// What a card must not say: it is dropped, and the next good frame comes.
func TestGarbage(t *testing.T) {
	each(t, func(t *testing.T, f *family) {
		h, c, up := start(t, f)
		good := bytes.Repeat([]byte{7}, 100)
		failed := uint32(1) << 8 // a CRC error
		if f.advanced {
			failed = 1 << 31
		}
		bad := [][2]uint32{{0, 3}, {13, 3}, {bufSize + 1, 3}, {0xffff, 3}, {100, 1}, {100, 3 | failed}}
		for _, x := range bad {
			h.receive(good, x[0], x[1])
		}
		h.receive(good, 100, 3)
		if got := get(t, up.in, "frame"); !bytes.Equal(got, good) || len(up.in) != 0 {
			t.Errorf("%d bytes, and %d more frames", len(got), len(up.in))
		}
		if n := c.Dropped.Load(); n != uint64(len(bad)) {
			t.Errorf("%d dropped, not %d", n, len(bad))
		}
	})
}

func TestFullAndCable(t *testing.T) {
	each(t, func(t *testing.T, f *family) {
		h, c, up := start(t, f)
		get(t, up.link, "link")
		h.stop.Store(true) // it sends nothing any more
		time.Sleep(20 * time.Millisecond)
		n := 0
		for ; c.Send(make([]byte, 60)) == nil; n++ {
		}
		if n != ringLen-1 {
			t.Errorf("%d frames fit", n)
		}
		h.wr(regStatus, statFull|2<<6)
		h.irq()
		if get(t, up.link, "word of the cable") {
			t.Error("the cable is still in")
		}
		h.wr(regStatus, ^uint32(0)) // pulled out of the machine
		h.irq()
		get(t, up.removed, "removal")
		if c.Send(make([]byte, 60)) == nil {
			t.Error("sent without a card")
		}
	})
}

func TestBroken(t *testing.T) {
	each(t, func(t *testing.T, f *family) {
		for what, spoil := range map[string]func(*card){
			"address":   func(h *card) { h.wr(regRAH, 0) },
			"PHY":       func(h *card) { h.noPHY = true },
			"reset":     func(h *card) { h.stuck = true },
			"interrupt": func(h *card) {},
		} {
			h := newCard(f)
			spoil(h)
			go h.run()
			c := &Card{name: "test", log: io.Discard, f: f}
			err := c.start(h.reg, 0x20000, true, func() *uint32 {
				if what == "interrupt" {
					return nil
				}
				return &h.word
			})
			h.stop.Store(true)
			if err == nil || !strings.Contains(err.Error(), what) {
				t.Errorf("%s: %v", what, err)
			}
		}
	})
}
