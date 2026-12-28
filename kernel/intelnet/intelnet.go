// Package intelnet drives two families of Intel's Gigabit network cards on
// PCI Express, written from the datasheets of the 82574 and 82576: what
// Linux drives with e1000e and igb. One queue each way, no offloads. Tried
// on QEMU's 82574L and 82576 only; other members of the families have PHYs
// and memories that want more, and are left alone.
package intelnet

import (
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"cookie/arch"
	"cookie/kernel/event"
	"cookie/kernel/linux"
	"cookie/shim"
)

// Version is this driver's own: a change to it needs a new one
// (scripts/driver-versions.sh, CHANGELOG.md).
const Version = "0.1.0"

const (
	ringLen  = 256 // descriptors of 16 bytes: a page
	bufSize  = 2048
	maxFrame = 1514

	regCtrl, regStatus, regEERD = 0x0000, 0x0008, 0x0014
	regICR, regIMS, regIMC      = 0x00c0, 0x00d0, 0x00d8
	regMDIC                     = 0x0020
	regRCtl, regTCtl, regTIPG   = 0x0100, 0x0400, 0x0410
	regMTA, regRAL, regRAH      = 0x5200, 0x5400, 0x5404
	regSWSM                     = 0x5b50
	ctrlLinkUp, ctrlReset       = 1 << 6, 1 << 26
	statLink, statFull          = 1 << 1, 1 << 0
	rctlOn, rctlAllMulti        = 1 << 1, 1 << 4
	rctlBroadcast, rctlStripCRC = 1 << 15, 1 << 26
	tctlOn, tctlPad             = 1 << 1, 1 << 3
	queueOn                     = 1 << 25
	causes                      = 1<<0 | 1<<2 | 1<<4 | 1<<6 | 1<<7 // sent, link, receive: few left, overrun, timer
	doneBit                     = 1
	txWhole, txCRC, txReport    = 1 << 0, 1 << 1, 1 << 3
	advData, advDescriptor      = 3 << 20, 1 << 29
)

// family is what differs.
type family struct {
	name     string
	rx, tx   uintptr // the registers of the first queues
	advanced bool    // the format of descriptors
}

var families = map[uint16]*family{
	0x10d3: {"82574L", 0x2800, 0x3800, false},
	0x10c9: {"82576", 0xc000, 0xe000, true},
}

// Card is one that works.
type Card struct {
	name     string
	log      io.Writer
	f        *family
	reg      uintptr
	word     *uint32
	MAC      [6]byte
	up       upper
	rxPA, rx uintptr
	txPA, tx uintptr
	rxBuf    [ringLen]buffer
	txBuf    [ringLen]buffer
	mu       sync.Mutex // sending
	tail     uint32
	clean    uint32 // the oldest that is on its way
	gone     atomic.Bool
	Dropped  atomic.Uint64
}

// upper is the kernel's side (*linux.NIC).
type upper interface {
	Input([]byte)
	Carrier(on bool, speed int, duplex string)
	Remove()
}

type buffer struct{ pa, va uintptr }

// (for the tests)
var dmaAlloc = shim.DMAAlloc

func (c *Card) rd(r uintptr) uint32    { return arch.MMIORead32(c.reg + r) }
func (c *Card) wr(r uintptr, v uint32) { arch.MMIOWrite32(c.reg+r, v) }
func (c *Card) logf(f string, a ...any) {
	fmt.Fprintf(c.log, "[net] %s: "+f+"\n", append([]any{c.name}, a...)...)
}

func bytesAt(va uintptr, n int) []byte { return unsafe.Slice((*byte)(unsafe.Pointer(va)), n) }

// Attach starts the machine's cards and gives them to the kernel.
func Attach(k *linux.Kernel, log io.Writer) (cards []*Card) {
	for _, d := range shim.PCIDevices() {
		f := families[d.Device]
		if d.Vendor != 0x8086 || f == nil {
			if d.Vendor == 0x8086 && d.Class>>8 == 0x0200 {
				fmt.Fprintf(log, "[net] %s: no driver for this Intel network card, %04x\n", d.Name(), d.Device)
			}
			continue
		}
		k.UseDriver("intelnet", Version)
		c := &Card{name: d.Name(), log: log, f: f}
		reg, size, ok := d.Map(0)
		if err := c.start(reg, size, ok, d.OpenMSI); err != nil {
			c.logf("%v", err)
			continue
		}
		c.logf("Intel %s, %x", f.name, c.MAC)
		c.up = k.AddNIC(c, c.MAC, linux.NICInfo{Path: append([]string{"pci0000:00"}, d.Path()...),
			Attrs: map[string]string{"vendor": "0x8086", "device": fmt.Sprintf("%#04x", d.Device)}})
		go c.run()
		cards = append(cards, c)
	}
	return
}

func (c *Card) start(reg, size uintptr, ok bool, open func() *uint32) error {
	if !ok || size < 0x10000 {
		return errors.New("no registers")
	}
	c.reg = reg
	c.wr(regIMC, ^uint32(0))
	c.wr(regRCtl, 0)
	c.wr(regTCtl, 0)
	time.Sleep(10 * time.Millisecond)
	c.wr(regCtrl, c.rd(regCtrl)|ctrlReset)
	time.Sleep(10 * time.Millisecond)
	for t := time.Now(); c.rd(regCtrl)&ctrlReset != 0; time.Sleep(time.Millisecond) {
		if time.Since(t) > time.Second {
			return errors.New("the reset does not end")
		}
	}
	c.wr(regIMC, ^uint32(0))
	lo, hi := c.rd(regRAL), c.rd(regRAH) // the card read its address from its memory
	c.MAC = [6]byte{byte(lo), byte(lo >> 8), byte(lo >> 16), byte(lo >> 24), byte(hi), byte(hi >> 8)}
	if c.MAC == [6]byte{} || c.MAC[0]&1 != 0 || hi>>31 == 0 {
		return fmt.Errorf("no address of its own (%x)", c.MAC)
	}
	page := func() (b buffer) {
		if ok {
			b.pa, b.va = dmaAlloc()
			ok = b.pa != 0
		}
		return
	}
	r, t := page(), page()
	c.rxPA, c.rx, c.txPA, c.tx = r.pa, r.va, t.pa, t.va
	for i := 0; i < ringLen; i += 2 {
		r, t = page(), page()
		c.rxBuf[i], c.rxBuf[i+1] = r, buffer{r.pa + bufSize, r.va + bufSize}
		c.txBuf[i], c.txBuf[i+1] = t, buffer{t.pa + bufSize, t.va + bufSize}
	}
	if !ok {
		return errors.New("out of memory")
	}
	if c.word = open(); c.word == nil {
		return errors.New("no interrupt")
	}
	c.wr(regCtrl, c.rd(regCtrl)|ctrlLinkUp)
	// The PHY agrees on a speed anew: its register 0, by the MDI interface.
	c.wr(regMDIC, 1<<26|1<<21|0<<16|0x1200)
	for t := time.Now(); c.rd(regMDIC)>>28&1 == 0; time.Sleep(100 * time.Microsecond) {
		if time.Since(t) > 100*time.Millisecond {
			return errors.New("the PHY does not answer")
		}
	}
	for i := uintptr(0); i < 128; i++ {
		c.wr(regMTA+i*4, 0)
	}
	for i := range c.rxBuf {
		c.empty(uint32(i))
	}
	rx, tx := c.f.rx, c.f.tx
	c.wr(rx, uint32(c.rxPA))
	c.wr(rx+4, uint32(uint64(c.rxPA)>>32))
	c.wr(rx+8, shim.PageSize)
	if c.f.advanced {
		c.wr(rx+0x0c, 1<<25|bufSize>>10) // one buffer each
	}
	c.wr(rx+0x10, 0)
	c.wr(rx+0x28, c.rd(rx+0x28)|queueOn)
	c.wr(tx, uint32(c.txPA))
	c.wr(tx+4, uint32(uint64(c.txPA)>>32))
	c.wr(tx+8, shim.PageSize)
	c.wr(tx+0x10, 0)
	c.wr(tx+0x18, 0)
	c.wr(tx+0x28, c.rd(tx+0x28)|queueOn)
	c.wr(regTIPG, 8|8<<10|6<<20)
	c.wr(regTCtl, tctlOn|tctlPad|15<<4|63<<12)
	c.wr(regRCtl, rctlOn|rctlAllMulti|rctlBroadcast|rctlStripCRC)
	shim.Barrier()
	c.wr(rx+0x18, ringLen-1)
	return nil
}

func desc(ring uintptr, i uint32) *[4]uint32 {
	return (*[4]uint32)(unsafe.Pointer(ring + uintptr(i)*16))
}

// empty readies a receive descriptor.
func (c *Card) empty(i uint32) {
	d, b := desc(c.rx, i), c.rxBuf[i].pa
	d[0], d[1], d[2], d[3] = uint32(b), uint32(uint64(b)>>32), 0, 0
}

// run serves the card until it is gone.
func (c *Card) run() {
	w := event.New(c.word)
	next, link := uint32(0), uint32(0xffffffff)
	c.wr(regIMS, causes)
	for {
		seen := atomic.LoadUint32(c.word)
		c.rd(regICR) // (reading it clears it)
		st := c.rd(regStatus)
		if st == ^uint32(0) {
			c.gone.Store(true)
			c.logf("the card is gone")
			c.up.Remove()
			return
		}
		if st := st & (statLink | statFull | 3<<6); st != link {
			link = st
			speed, duplex := [4]int{10, 100, 1000, 1000}[st>>6&3], "half"
			if st&statFull != 0 {
				duplex = "full"
			}
			if st&statLink != 0 {
				c.logf("cable plugged in, %d Mbit/s %s duplex", speed, duplex)
			} else {
				c.logf("no cable")
			}
			c.up.Carrier(st&statLink != 0, speed, duplex)
		}
		n := next
		for ; ; next = (next + 1) % ringLen {
			d := desc(c.rx, next)
			st, size := atomic.LoadUint32(&d[3]), uint32(0)
			bad := false
			if c.f.advanced { // status and error, length and VLAN
				st, size = atomic.LoadUint32(&d[2]), d[3]&0xffff
				bad = st&2 == 0 || st>>31 != 0
			} else { // length and checksum; status, errors, VLAN
				size = d[2] & 0xffff
				bad = st&2 == 0 || st>>8&0x97 != 0
			}
			if st&doneBit == 0 {
				break
			}
			shim.Barrier()
			if c.f.advanced {
				size = d[3] & 0xffff
			} else {
				size = d[2] & 0xffff
			}
			if bad || size < 14 || size > bufSize {
				c.Dropped.Add(1)
			} else {
				c.up.Input(bytesAt(c.rxBuf[next].va, int(size)))
			}
			c.empty(next)
			if (next+1)%32 == 0 { // give them back in bunches: one always stays ours
				shim.Barrier()
				c.wr(c.f.rx+0x18, next)
			}
		}
		if n != next {
			shim.Barrier()
			c.wr(c.f.rx+0x18, (next+ringLen-1)%ringLen)
			continue
		}
		w.Wait(seen, time.Second)
	}
}

var errFull = errors.New("the network card does not keep up")

// Send transmits one frame. It does not wait: a frame that finds the ring
// full is lost, as on a busy wire.
func (c *Card) Send(frame []byte) error {
	if len(frame) > maxFrame {
		return errors.New("frame too large")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.gone.Load() {
		return errFull
	}
	for c.clean != c.tail {
		d := desc(c.tx, c.clean)
		if atomic.LoadUint32(&d[3])&doneBit == 0 {
			break
		}
		c.clean = (c.clean + 1) % ringLen
	}
	next := (c.tail + 1) % ringLen
	if next == c.clean {
		c.Dropped.Add(1)
		return errFull
	}
	b := c.txBuf[c.tail]
	n := copy(bytesAt(b.va, bufSize), frame)
	if n < 60 {
		clear(bytesAt(b.va+uintptr(n), 60-n))
		n = 60
	}
	d := desc(c.tx, c.tail)
	d[0], d[1] = uint32(b.pa), uint32(uint64(b.pa)>>32)
	cmd := uint32(txWhole|txCRC|txReport) << 24
	if c.f.advanced {
		d[2] = uint32(n) | advData | advDescriptor | cmd
		d[3] = uint32(n) << 14
	} else {
		d[2] = uint32(n) | cmd
		d[3] = 0
	}
	c.tail = next
	shim.Barrier()
	c.wr(c.f.tx+0x18, next)
	return nil
}
