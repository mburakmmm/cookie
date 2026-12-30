package usb

import (
	"errors"
	"sync/atomic"
	"time"

	"cookie/shim"
)

// Isochronous endpoints: the device sends in every service interval (125 us
// at best) what it has, with a guaranteed share of the bus and without
// repetition of what got lost. Only for data to us.
//
// Each block of the ring has a page of its own; what came in it goes to the
// handler in order, on a goroutine. The controller says for every block how
// much that was, but interrupts for every sixteenth only.

const (
	trbIsoch   = 5
	trbASAP    = 1 << 31
	trbQuiet   = 1 << 9 // an event without an interrupt
	epIso      = 1
	isoAhead   = 192 // blocks the controller has: 24 ms at 125 us
	isoQuiet   = 16
	isoSlots   = ringLen - 1
	isoRestart = 100 * time.Millisecond
)

type isoStream struct {
	ep     *endpoint
	size   int // most that comes in one interval
	pa, va [isoSlots]uintptr
	came   [isoSlots]int // guarded by the host's lock, as got
	got    int           // the block after the last that the controller has done
	at     int           // the next to look at
	wake   chan struct{}
	stop   chan struct{}
	ended  chan struct{}
	lost   atomic.Uint32 // blocks with an error
}

// event: the host's lock is held.
func (s *isoStream) event(e trb) {
	i, ok := s.ep.r.index(e.ptr)
	if ok && i < isoSlots {
		cc := e.status >> 24
		if s.came[i] = 0; cc == ccSuccess || cc == ccShort {
			s.came[i] = min(max(s.size-int(e.status&0xffffff), 0), s.size)
		} else {
			s.lost.Add(1)
		}
		s.got = (i + 1) % isoSlots
	} // (else: it ran out of blocks; new ones start it again)
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// post gives the controller n more blocks. The host's lock is held.
func (s *isoStream) post(n int) {
	r := &s.ep.r
	packets := uint32((s.size + s.ep.mps - 1) / s.ep.mps)
	for range n {
		c := uint32(trbIsoch<<10|trbASAP|trbISP|trbIOC) | (packets-1)<<16
		if r.at%isoQuiet != 0 {
			c |= trbQuiet
		}
		r.put(trb{uint64(s.pa[r.at]), uint32(s.size), c})
	}
}

func (s *isoStream) run(handle func([]byte)) {
	defer close(s.ended)
	d := s.ep.d
	h := d.h
	var came [isoSlots]int
	for {
		select {
		case <-s.wake:
		case <-time.After(isoRestart): // (a doorbell that came too late)
		case <-s.stop:
			return
		case <-d.gone:
			return
		}
		h.mu.Lock()
		n := (s.got - s.at + isoSlots) % isoSlots
		for i := range n {
			k := (s.at + i) % isoSlots
			came[i], s.came[k] = s.came[k], 0
		}
		h.mu.Unlock()
		shim.Barrier()
		for i := range n {
			if came[i] > 0 {
				handle(page(s.va[(s.at+i)%isoSlots])[:came[i]])
			}
		}
		h.mu.Lock()
		s.at = (s.at + n) % isoSlots
		if h.dead || d.isGone() {
			h.mu.Unlock()
			return
		}
		s.post(n)
		h.mu.Unlock()
		shim.Barrier()
		h.wr(h.bell+uintptr(d.slot)*4, uint32(s.ep.id))
	}
}

// configure has the controller know endpoint ep, or (drop) forget it.
func (d *Device) configure(ep *endpoint, e Endpoint, drop bool) error {
	d.cfg.Lock()
	defer d.cfg.Unlock()
	add, last := uint32(1), ep.id
	for i, o := range d.eps {
		if o != nil && i > 1 {
			last = max(last, i)
		}
	}
	d.slotContext(last)
	out := uint32(0)
	if drop {
		out = 1 << ep.id
	} else {
		d.epContext(ep, e)
		add |= 1 << ep.id
	}
	return d.input(cmdConfigure, out, add)
}

// ErrBandwidth: the bus has no room for the stream.
var ErrBandwidth = errors.New("usb: not enough room on the bus")

// Stream reads an isochronous endpoint of a setting that has been, or will
// be, chosen with SetInterface: begin is called between the two, for that.
// stop ends it.
func (d *Device) Stream(e Endpoint, begin func() error, handle func([]byte)) (stop func(), err error) {
	i, size := dci(e.Address), e.payload(d.speed)
	if e.Kind != epIso || e.Address&dirIn == 0 || i < 2 || size == 0 || size > shim.PageSize {
		return nil, errors.New("usb: no endpoint to stream from")
	}
	ep := &endpoint{d: d, id: i, addr: e.Address, kind: e.Kind, mps: e.MaxPacket & 0x7ff}
	s := &isoStream{ep: ep, size: size, wake: make(chan struct{}, 1), stop: make(chan struct{}), ended: make(chan struct{})}
	ep.iso = s
	free := func() {
		ep.r.free()
		for _, pa := range s.pa {
			if pa != 0 {
				shim.DMAFree(pa)
			}
		}
	}
	ok := ep.r.init()
	for i := range s.pa {
		if ok {
			s.pa[i], s.va[i] = shim.DMAAlloc()
			ok = s.pa[i] != 0
		}
	}
	if !ok {
		free()
		return nil, errors.New("usb: out of memory")
	}
	h := d.h
	h.mu.Lock()
	if d.isGone() || h.dead || d.eps[i] != nil {
		h.mu.Unlock()
		free()
		return nil, ErrGone
	}
	d.eps[i] = ep
	h.mu.Unlock()
	end := func() {
		if !d.isGone() {
			h.command(cmdStopEP, 0, uint32(d.slot)<<24|uint32(i)<<16)
			if d.configure(ep, e, true) != nil {
				return // the controller may still write there: the memory stays
			}
		}
		h.mu.Lock()
		if d.eps[i] == ep {
			d.eps[i] = nil
		}
		h.mu.Unlock()
		free()
	}
	if err = d.configure(ep, e, false); err != nil {
		h.mu.Lock()
		d.eps[i] = nil
		h.mu.Unlock()
		free()
		return nil, err
	}
	if err = begin(); err != nil {
		end()
		return nil, err
	}
	h.mu.Lock()
	s.post(isoAhead)
	h.mu.Unlock()
	shim.Barrier()
	h.wr(h.bell+uintptr(d.slot)*4, uint32(i))
	go s.run(handle)
	return func() {
		close(s.stop)
		<-s.ended
		if n := s.lost.Load(); n > 0 {
			h.logf("%s: %d pieces of the stream were lost", d.path, n)
		}
		end()
	}, nil
}

// payload is how much comes at most in one service interval.
func (e *Endpoint) payload(speed int) int {
	n := e.MaxPacket & 0x7ff
	switch {
	case speed == speedHigh:
		return n * (min(e.MaxPacket>>11&3, 2) + 1)
	case speed >= speedSuper:
		return n * (int(e.Burst) + 1)
	}
	return n
}
