// Package usb drives xHCI host controllers and what is on them: hubs,
// keyboards and mice, storage. Written from the xHCI 1.2, USB 2.0 and 3.2
// specifications.
package usb

import (
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"cookie/kernel/event"
	"cookie/shim"
)

// Version is this driver's own: a change to it needs a new one
// (scripts/driver-versions.sh, CHANGELOG.md).
const Version = "0.2.0"

const classXHCI = 0x0c0330

const (
	opCmd, opStatus, opPageSize, opCRCR = 0x00, 0x04, 0x08, 0x18
	opDCBAAP, opConfig, opPorts         = 0x30, 0x38, 0x400

	cmdRun, cmdReset, cmdIRQ      = 1 << 0, 1 << 1, 1 << 2
	stHalted, stFatal, stEvent    = 1 << 0, 1 << 2, 1 << 3
	stNotReady, stError           = 1 << 11, 1 << 12
	irMan, irMod, irSegs          = 0x20, 0x24, 0x28
	irTable, irDequeue            = 0x30, 0x38
	capLegacy, capProtocol        = 1, 2
	legacyFirmware, legacyOS      = 1 << 16, 1 << 24
	psConnect, psEnabled, psReset = 1 << 0, 1 << 1, 1 << 4
	psPower                       = 1 << 9
	psWarmReset                   = 1 << 31
	psChanges                     = 0x7f << 17
	psResetDone, psWarmDone       = 1 << 21, 1 << 19
	psKeep                        = psPower | 3<<14 | 7<<25 // the rest changes something when written as read

	speedFull, speedLow, speedHigh, speedSuper = 1, 2, 3, 4
)

var (
	ErrGone    = errors.New("usb: the device is gone")
	ErrStall   = errors.New("usb: the endpoint stalled")
	ErrTimeout = errors.New("usb: the device does not answer")
)

// Host is a controller.
type Host struct {
	name           string
	index          int      // among the controllers
	sys            []string // the PCI functions down to it
	log            io.Writer
	drivers        func(*Device, *Interface) bool
	found          func(*Device) func()
	numbers        [2]int // of devices so far, by bus
	op, run, bell  uintptr
	ctxSize        uintptr
	ports          int
	usb3           []bool // by port
	dcbaa          uintptr
	cmd, events    ring
	word           *uint32
	cmdMu, resetMu sync.Mutex // one command, one device without an address at a time
	mu             sync.Mutex // the rest
	cmdAt          int        // the command under way; -1: none
	cmdDone        chan trb
	slots          [256]*Device
	portMoved      []chan struct{}
	dead           bool
	busy           atomic.Int32 // ports being looked at, disks starting
}

func (h *Host) logf(f string, a ...any) { fmt.Fprintf(h.log, "[usb] "+f+"\n", a...) }

// Start starts every controller of the machine. drivers is asked for each
// interface of a new device, on a goroutine of the device's own hub; before,
// found is told of the device, and what it returns is called when it is gone.
func Start(log io.Writer, found func(*Device) func(), drivers func(*Device, *Interface) bool) (hosts []*Host) {
	for _, d := range shim.PCIDevices() {
		if d.Class != classXHCI {
			continue
		}
		h := &Host{name: d.Name(), index: len(hosts), sys: d.Path(), log: log, found: found, drivers: drivers, cmdAt: -1, cmdDone: make(chan trb, 1)}
		if err := h.start(d); err != nil {
			h.logf("%s: %v", h.name, err)
			continue
		}
		h.logf("%s: xHCI, %d ports", h.name, h.ports)
		hosts = append(hosts, h)
	}
	return
}

// Settle waits until everything that was plugged in is known, or limit.
func Settle(hosts []*Host, limit time.Duration) {
	time.Sleep(time.Duration(min(len(hosts), 1)) * 100 * time.Millisecond) // (a port says that something is there)
	for t := time.Now(); time.Since(t) < limit; time.Sleep(5 * time.Millisecond) {
		n := int32(0)
		for _, h := range hosts {
			n += h.busy.Load()
		}
		if n == 0 {
			return
		}
	}
}

// until waits for a register to have (value) the bits of mask.
func (h *Host) until(r uintptr, mask, value uint32, limit time.Duration) bool {
	for t := time.Now(); h.rd(r)&mask != value; time.Sleep(time.Millisecond) {
		if time.Since(t) > limit {
			return false
		}
	}
	return true
}

func (h *Host) start(d shim.PCIDev) error {
	base, size, ok := d.Map(0)
	if !ok || size < 0x1000 {
		return errors.New("no registers")
	}
	capLen := uintptr(h.rd(base) & 0xff)
	p1, p2, p3 := h.rd(base+4), h.rd(base+8), h.rd(base+0x10)
	h.op, h.bell, h.run = base+capLen, base+uintptr(h.rd(base+0x14)&^3), base+uintptr(h.rd(base+0x18)&^31)
	h.ports = int(p1 >> 24)
	if end := base + size; h.op+opPorts+uintptr(h.ports)*16 > end || h.bell+1024 > end || h.run+0x40 > end {
		return errors.New("the registers lie outside their window")
	}
	h.ctxSize = 32
	if p3&4 != 0 {
		h.ctxSize = 64
	}
	h.usb3 = make([]bool, h.ports+1)
	h.portMoved = make([]chan struct{}, h.ports+1)
	for i := range h.portMoved {
		h.portMoved[i] = make(chan struct{}, 1)
	}
	for c, i := uintptr(p3>>16)*4, 0; c != 0 && c+16 <= size && i < 64; i++ {
		v := h.rd(base + c)
		switch v & 0xff {
		case capLegacy: // the firmware's own driver lets go
			h.wr(base+c, v|legacyOS)
			if !h.until(base+c, legacyFirmware, 0, time.Second) {
				h.logf("%s: the firmware does not let go of the controller", h.name)
				h.wr(base+c, h.rd(base+c)&^legacyFirmware|legacyOS)
			}
			h.wr(base+c+4, h.rd(base+c+4)&^0xe011|7<<29) // no more SMIs
		case capProtocol:
			r := h.rd(base + c + 8)
			for p := int(r & 0xff); p > 0 && p < int(r&0xff)+int(r>>8&0xff) && p <= h.ports; p++ {
				h.usb3[p] = v>>24 >= 3
			}
		}
		if n := uintptr(v>>8&0xff) * 4; n != 0 {
			c += n
		} else {
			break
		}
	}

	h.wr(h.op+opCmd, h.rd(h.op+opCmd)&^(cmdRun|cmdIRQ))
	if !h.until(h.op+opStatus, stHalted, stHalted, 100*time.Millisecond) {
		return errors.New("it does not stop")
	}
	h.wr(h.op+opCmd, cmdReset)
	time.Sleep(time.Millisecond)
	if !h.until(h.op+opCmd, cmdReset, 0, 2*time.Second) || !h.until(h.op+opStatus, stNotReady, 0, 2*time.Second) {
		return errors.New("the reset does not end")
	}
	if h.rd(h.op+opPageSize)&1 == 0 {
		return errors.New("it does not take pages of 4 KiB")
	}
	page := func() (pa, va uintptr) {
		if pa, va = shim.DMAAlloc(); pa == 0 || p3&1 == 0 && pa>>32 != 0 {
			ok = false
		}
		return
	}
	h.wr(h.op+opConfig, min(p1&0xff, 255))
	dcPA, dcVA := page()
	tabPA, tabVA := page()
	ok = ok && h.cmd.init() && h.events.init()
	if !ok {
		return errors.New("no memory it can reach")
	}
	h.dcbaa = dcVA
	if n := int(p2>>21&31<<5 | p2>>27); n > 0 { // pages for its own use
		listPA, listVA := uintptr(0), uintptr(0)
		if listPA, listVA = page(); n > shim.PageSize/8 {
			return fmt.Errorf("it wants %d pages", n)
		}
		for i := 0; i < n && ok; i++ {
			pa, _ := page()
			put64(listVA+uintptr(i)*8, uint64(pa))
		}
		put64(dcVA, uint64(listPA))
	}
	if !ok {
		return errors.New("no memory it can reach")
	}
	h.wr64(h.op+opDCBAAP, uint64(dcPA))
	h.wr64(h.op+opCRCR, uint64(h.cmd.pa)|1)
	put64(tabVA, uint64(h.events.pa))
	put64(tabVA+8, ringLen)
	h.wr(h.run+irSegs, 1)
	h.wr64(h.run+irDequeue, uint64(h.events.pa))
	h.wr64(h.run+irTable, uint64(tabPA))
	h.wr(h.run+irMod, 160) // at most one interrupt in 40 us
	h.wr(h.run+irMan, 3)
	shim.Barrier()
	if h.word = d.Open(); h.word == nil {
		return errors.New("no interrupt")
	}
	go h.takeEvents()
	h.wr(h.op+opCmd, cmdRun|cmdIRQ)
	if !h.until(h.op+opStatus, stHalted, 0, 100*time.Millisecond) {
		return errors.New("it does not start")
	}
	for p := 1; p <= h.ports; p++ {
		if r := h.port(p); h.rd(r)&psPower == 0 {
			h.wr(r, h.rd(r)&psKeep|psPower)
		}
		h.busy.Add(1)
		go h.watchPort(p)
	}
	return nil
}

func (h *Host) port(p int) uintptr { return h.op + opPorts + uintptr(p-1)*16 }

// takeEvents hands out what the controller reports.
func (h *Host) takeEvents() {
	w := event.New(h.word)
	for {
		seen := load(h.word)
		h.wr(h.op+opStatus, stEvent)
		h.wr(h.run+irMan, 3)
		n := 0
		for ; ; n++ {
			b := trbAt(h.events.va, h.events.at)
			ctrl := load(&b.ctrl)
			if ctrl&trbCycle != h.events.cycle {
				break
			}
			shim.Barrier()
			e := trb{b.ptr, b.status, ctrl}
			if h.events.at++; h.events.at == ringLen {
				h.events.at, h.events.cycle = 0, h.events.cycle^1
			}
			h.handle(e)
			if n%64 == 63 { // room for more
				h.wr64(h.run+irDequeue, uint64(h.events.pa)+uint64(h.events.at)*16)
			}
		}
		h.wr64(h.run+irDequeue, uint64(h.events.pa)+uint64(h.events.at)*16|8)
		if s := h.rd(h.op + opStatus); s&(stFatal|stError) != 0 || s == ^uint32(0) {
			h.die(fmt.Sprintf("stopped with status %#x", s))
			return
		}
		if n == 0 { // (it may have ended while the pointer was on its way: look once a second)
			w.Wait(seen, time.Second)
		}
	}
}

// die: nothing on the controller will answer any more.
func (h *Host) die(why string) {
	h.mu.Lock()
	was := h.dead
	h.dead = true
	var all []*Device
	for _, d := range h.slots {
		if d != nil {
			all = append(all, d)
		}
	}
	h.mu.Unlock()
	if was {
		return
	}
	h.logf("%s: %s", h.name, why)
	for _, d := range all {
		d.fail()
	}
}

func (h *Host) handle(e trb) {
	switch e.ctrl >> 10 & 63 {
	case evCommand:
		h.mu.Lock()
		if i, ok := h.cmd.index(e.ptr); ok && i == h.cmdAt {
			h.cmdAt = -1
			h.cmdDone <- e
		}
		h.mu.Unlock()
	case evTransfer:
		h.mu.Lock()
		var ep *endpoint
		if d := h.slots[e.ctrl>>24]; d != nil {
			ep = d.eps[e.ctrl>>16&31]
		}
		if ep != nil {
			ep.event(e)
		}
		h.mu.Unlock()
	case evPort:
		if p := int(e.ptr >> 24 & 0xff); p > 0 && p <= h.ports {
			select {
			case h.portMoved[p] <- struct{}{}:
			default:
			}
		}
	}
}

// command runs one; the slot number is in the answer.
func (h *Host) command(typ uint32, ptr uint64, flags uint32) (slot int, err error) {
	h.cmdMu.Lock()
	defer h.cmdMu.Unlock()
	h.mu.Lock()
	if h.dead {
		h.mu.Unlock()
		return 0, ErrGone
	}
	h.cmdAt = h.cmd.put(trb{ptr, 0, typ<<10 | flags})
	h.mu.Unlock()
	shim.Barrier()
	h.wr(h.bell, 0)
	t := time.NewTimer(6 * time.Second) // (an address takes a silent device up to 5)
	defer t.Stop()
	select {
	case e := <-h.cmdDone:
		switch cc := e.status >> 24; cc {
		case ccSuccess:
			return int(e.ctrl >> 24), nil
		case ccStall:
			return 0, ErrStall
		case ccTransaction:
			return 0, ErrTimeout
		default:
			return 0, fmt.Errorf("usb: command %d failed with code %d", typ, cc)
		}
	case <-t.C:
		h.die(fmt.Sprintf("does not answer command %d", typ))
		return 0, ErrTimeout
	}
}

// watchPort looks after a port of the controller itself.
func (h *Host) watchPort(p int) {
	r := h.port(p)
	var d *Device
	failed := false // until it is unplugged
	var first sync.Once
	defer first.Do(func() { h.busy.Add(-1) })
	for {
		v := h.rd(r)
		if v == ^uint32(0) {
			return
		}
		h.wr(r, v&psKeep|v&psChanges)
		connected := v&psConnect != 0
		if d != nil && (!connected || v&psEnabled == 0 || v&(1<<17) != 0) {
			d.remove()
			d = nil
		}
		if !connected {
			failed = false
		}
		if connected && d == nil && !failed && h.stable(r) {
			var err error
			for try := 0; try < 3; try++ {
				if d, err = h.attach(&Device{h: h, rootPort: p, path: fmt.Sprintf("%s-%d", h.name, p)}, func() (int, error) { return h.resetPort(p, try > 0) }); err == nil || errors.Is(err, errUnplugged) {
					break
				}
			}
			if err != nil {
				failed = !errors.Is(err, errUnplugged)
				h.logf("%s-%d: %v", h.name, p, err)
			}
			continue // (what changed meanwhile)
		}
		first.Do(func() { h.busy.Add(-1) })
		select {
		case <-h.portMoved[p]:
		case <-time.After(5 * time.Second):
		}
		h.mu.Lock()
		dead := h.dead
		h.mu.Unlock()
		if dead {
			return
		}
	}
}

var errUnplugged = errors.New("usb: unplugged")

// stable: what was plugged in has been there for 100 ms without a break.
func (h *Host) stable(r uintptr) bool {
	for i := 0; i < 10; i++ {
		time.Sleep(10 * time.Millisecond)
		if v := h.rd(r); v&psConnect == 0 {
			return false
		} else if v&(1<<17) != 0 {
			h.wr(r, v&psKeep|1<<17)
			i = 0
		}
	}
	return true
}

// resetPort readies the port for a new device and returns its speed.
func (h *Host) resetPort(p int, again bool) (int, error) {
	r := h.port(p)
	if v := h.rd(r); !h.usb3[p] || v&psEnabled == 0 || again {
		bit, done := uint32(psReset), uint32(psResetDone)
		if h.usb3[p] {
			bit, done = psWarmReset, psWarmDone
		}
		h.wr(r, v&psKeep|psResetDone|psWarmDone)
		h.wr(r, h.rd(r)&psKeep|bit)
		if !h.until(r, done, done, time.Second) {
			return 0, errors.New("usb: the port's reset does not end")
		}
		h.wr(r, h.rd(r)&psKeep|psResetDone|psWarmDone)
		time.Sleep(20 * time.Millisecond)
	}
	v := h.rd(r)
	if v&psConnect == 0 {
		return 0, errUnplugged
	}
	if v&psEnabled == 0 {
		return 0, errors.New("usb: the port does not come up")
	}
	return int(v >> 10 & 15), nil
}
