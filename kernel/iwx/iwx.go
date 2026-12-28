// Package iwx drives Intel's Wi-Fi 6 card AX200 on PCI Express.
//
// There is no datasheet for it: the registers, the order of things and the
// firmware's messages were learned from OpenBSD's iwx(4), whose licence and
// copyright notices are in NOTICE. The card does nothing without Intel's
// firmware, a file of the system (/lib/firmware).
package iwx

import (
	"encoding/binary"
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
	"cookie/kernel/wlan"
	"cookie/shim"
)

// Version is this driver's own: a change to it needs a new one
// (scripts/driver-versions.sh, CHANGELOG.md).
const Version = "0.2.0"

// The registers (CSR), those reached through a window (PRPH), and bits.
const (
	regConfig, regCoalesce, regInt = 0x000, 0x004, 0x008
	regReset, regControl, regRev   = 0x020, 0x024, 0x028
	regGIO, regContext, regGP1Clr  = 0x03c, 0x040, 0x05c
	regMailbox, regShadow, regLTR  = 0x088, 0x0a8, 0x0d4
	regChicken, regHPET, regLink   = 0x100, 0x240, 0x250
	regPrphWAddr, regPrphRAddr     = 0x444, 0x448
	regPrphWData, regPrphRData     = 0x44c, 0x450
	regMemRAddr, regMemRData       = 0x40c, 0x41c
	regWrite                       = 0x460  // the next command; the queue's number is above
	regRxFree                      = 0x1c80 // the end of the empty buffers
	regFHCause, regFHMask          = 0x2800, 0x2804
	regHWCause, regHWMask          = 0x2808, 0x280c
	regAutomask                    = 0x2810
	regVectorRx, regVector         = 0x2880, 0x2890

	confReady, confPrepare = 1 << 22, 1 << 27
	confWakeL1A, confPME   = 1 << 19, 1 << 28
	confPhyMask            = 0xfc0f | 1<<8 | 1<<9 // step and dash of the MAC and the radio

	ctlClock, ctlInitDone  = 1 << 0, 1 << 2
	ctlAccess, ctlSleeping = 1 << 3, 1 << 4
	ctlRFKillWake          = 1 << 26
	ctlRadioOn             = 1 << 27 // clear: a switch has turned the radio off

	resetSoft, resetMasterOff, resetStopMaster = 1 << 7, 1 << 8, 1 << 9

	prphChick, prphRun       = 0xa05c00, 0xa05c44
	prphPersist, prphProtect = 0xa03440, 0xa04d00
	prphRxDMA, prphRxStatus  = 0xa09820, 0xa09808
	chickMSIX                = 1 << 25

	// causes of interrupts
	fhQueue0, fhQueue1, fhError = 1 << 0, 1 << 1, 1 << 21
	fhAll                       = fhQueue0 | fhQueue1 | 1<<16 | 1<<17 | 1<<19 | fhError
	hwAlive, hwWakeup, hwFatal  = 1 << 0, 1 << 1, 1 << 3
	hwSoftware2, hwTooHot       = 1 << 5, 1 << 6
	hwRFKill, hwSoftware        = 1 << 7, 1 << 25
	hwError                     = 1 << 29
	hwAll                       = hwAlive | hwWakeup | hwFatal | 1<<2 | hwSoftware2 | hwTooHot | hwRFKill | 1<<8 | hwSoftware | 1<<26 | 1<<27 | hwError | 1<<30
)

const (
	rxLen     = 512 // buffers of a page
	rxPosted  = rxLen - 8
	cmdLen    = 256 // commands to the firmware on their way
	tfdSize   = 256
	maxFile   = 8 << 20
	aliveCode = 0x01
	aliveOK   = 0xcafe
)

type model struct{ name, firmware string }

var models = map[uint16]model{0x2723: {"Wi-Fi 6 AX200", "iwlwifi-cc-a0-77.ucode"}}

// Card is one that works.
type Card struct {
	Address [6]byte

	name string
	log  io.Writer
	fw   *firmware
	reg  uintptr
	word *uint32

	context, contextPA uintptr
	free, freePA       uintptr // empty buffers for the card: address and number
	used, usedPA       uintptr // the numbers of the full ones
	stat, statPA       uintptr // how many have been full
	cmd, cmdPA         uintptr
	buf                [rxLen]struct{ pa, va uintptr }
	rxAt, rxFree       uint32

	fhMask, hwMask uint32
	alive          chan error
	dead           atomic.Bool

	sending    sync.Mutex
	out, outPA uintptr // the command on its way
	cmdAt      uint32
	replies    chan reply
	ready      chan struct{}

	tx, rx             uint32 // antennas
	has5GHz, regulated bool
	allowed            []uint8       // channels
	widths             map[uint8]int // how wide each may be, MHz

	tx1, tx2 txQueue        // for what has no class, and for data that has
	undo     []func() error // what it takes to leave the channel
	ordered  uint8          // the classes that come in bundles
	chosen   atomic.Uint32  // the rate of our data, in the firmware's way
	heard    atomic.Uint32  // and that of the network's
	together atomic.Uint32  // the longest message made of several; 0: none
	longest  atomic.Uint32  // that the network takes
	hasAX    bool

	station *wlan.Station
	nic     atomic.Pointer[linux.NIC]

	scanning sync.Mutex
	scanned  chan bool
	found    sync.Mutex
	networks map[[6]byte]wlan.Network // while it searches
}

func (c *Card) logf(f string, a ...any) {
	fmt.Fprintf(c.log, "[wifi] %s: "+f+"\n", append([]any{c.name}, a...)...)
}
func (c *Card) rd(r uintptr) uint32       { return arch.MMIORead32(c.reg + r) }
func (c *Card) wr(r uintptr, v uint32)    { arch.MMIOWrite32(c.reg+r, v) }
func (c *Card) set(r uintptr, m uint32)   { c.wr(r, c.rd(r)|m) }
func (c *Card) unset(r uintptr, m uint32) { c.wr(r, c.rd(r)&^m) }

func bytesAt(va uintptr, n int) []byte { return unsafe.Slice((*byte)(unsafe.Pointer(va)), n) }

// poll waits until the bits of mask read as want.
func (c *Card) poll(r uintptr, want, mask uint32, limit time.Duration) bool {
	for end := time.Now().Add(limit); ; time.Sleep(20 * time.Microsecond) {
		late := time.Now().After(end)
		if c.rd(r)&mask == want {
			return true
		}
		if late {
			return false
		}
	}
}

// Attach starts the machine's cards. It takes a second or two.
func Attach(k *linux.Kernel, log io.Writer) (cards []*Card) {
	for _, d := range shim.PCIDevices() {
		if d.Vendor != 0x8086 || d.Class>>8 != 0x0280 {
			continue
		}
		m, ok := models[d.Device]
		if !ok {
			fmt.Fprintf(log, "[wifi] %s: no driver for this Intel card, %04x\n", d.Name(), d.Device)
			continue
		}
		k.UseDriver("iwx", Version) // (also without its firmware: Settings tells of that)
		c := &Card{name: d.Name(), log: log, alive: make(chan error, 1), replies: make(chan reply, 4), ready: make(chan struct{}, 1), scanned: make(chan bool, 1)}
		b, err := k.ReadFirmware(m.firmware, maxFile)
		if err == nil {
			c.fw, err = parseFirmware(b)
		}
		if err != nil {
			c.logf("%s: %v", m.name, err)
			continue
		}
		reg, size, ok := d.Map(0)
		if !ok || size < 0x4000 {
			c.logf("no registers")
			continue
		}
		c.reg = reg
		c.attach()
		if err = c.start(d.Open); err == nil {
			err = c.setup()
		}
		if err != nil {
			c.logf("%s: %v", m.name, err)
			c.stop()
			continue
		}
		c.logf("%s, firmware %s, %d channels", m.name, c.fw.name, len(c.allowed))
		c.register(k, &d)
		cards = append(cards, c)
	}
	return
}

func (c *Card) start(open func() *uint32) error {
	if c.rd(regRev) == ^uint32(0) {
		return errors.New("the card does not answer")
	}
	if err := c.memory(); err != nil {
		return err
	}
	if err := c.wake(); err != nil {
		return err
	}
	if c.word = open(); c.word == nil {
		return errors.New("no interrupt")
	}
	c.vectors()
	if c.rd(regControl)&ctlRadioOn == 0 {
		c.logf("the radio is switched off")
	}
	go c.interrupts()
	return c.load()
}

// memory takes what the card and we share.
func (c *Card) memory() error {
	page := func(pa, va *uintptr) bool { *pa, *va = shim.DMAAlloc(); return *pa != 0 }
	ok := page(&c.contextPA, &c.context) && page(&c.freePA, &c.free) && page(&c.usedPA, &c.used) && page(&c.statPA, &c.stat) && page(&c.outPA, &c.out) && c.queueMemory()
	for i := range c.buf {
		ok = ok && page(&c.buf[i].pa, &c.buf[i].va)
	}
	if c.cmdPA, c.cmd = shim.DMARun(cmdLen * tfdSize / shim.PageSize); !ok || c.cmdPA == 0 {
		return errors.New("out of memory")
	}
	// The firmware's parts: the card fetches them itself.
	le, at := binary.LittleEndian, bytesAt(c.context, shim.PageSize)
	for i, l := range [][]section{c.fw.umac, c.fw.lmac, c.fw.paging} {
		for k, s := range l {
			pa, va := shim.DMARun((uintptr(len(s.data)) + shim.PageSize - 1) / shim.PageSize)
			if pa == 0 {
				return errors.New("no memory for the firmware")
			}
			copy(bytesAt(va, len(s.data)), s.data)
			le.PutUint64(at[192+8*(maxImages*i+k):], uint64(pa))
		}
	}
	c.fw.lmac, c.fw.umac, c.fw.paging = nil, nil, nil
	return nil
}

// wake gets the card from whoever had it, resets it and starts its clock.
func (c *Card) wake() error {
	ready := func() bool {
		c.set(regConfig, confReady)
		if !c.poll(regConfig, confReady, confReady, 50*time.Microsecond) {
			return false
		}
		c.set(regMailbox, 0x20) // the system is alive
		return true
	}
	if ok := ready(); !ok {
		c.set(regLink, 1<<31)
		time.Sleep(time.Millisecond)
		for try := 0; try < 10 && !ok; try++ {
			c.set(regConfig, confPrepare)
			for end := time.Now().Add(150 * time.Millisecond); !ok && time.Now().Before(end); time.Sleep(200 * time.Microsecond) {
				ok = ready()
			}
		}
		if !ok {
			return errors.New("the card is not ready")
		}
	}
	if v := c.prphRaw(prphPersist); v != 0xa5a5a5a0 && v&(1<<12) != 0 {
		if c.prphRaw(prphProtect)&(1<<12) != 0 {
			return errors.New("the card does not let itself be reset")
		}
		c.setPrphRaw(prphPersist, v&^(1<<12))
	}
	c.set(regReset, resetSoft)
	time.Sleep(5 * time.Millisecond)
	return c.clock()
}

func (c *Card) clock() error {
	c.set(regChicken, 1<<23)
	c.set(regHPET, 0xffff<<16)
	c.set(regConfig, confWakeL1A)
	c.set(regGIO, 1<<1) // no L0s
	c.set(regControl, ctlInitDone)
	if !c.poll(regControl, ctlClock, ctlClock, 25*time.Millisecond) {
		return errors.New("the card's clock does not start")
	}
	return nil
}

// vectors sends all causes to the one interrupt.
func (c *Card) vectors() {
	c.prph(func() { c.setPrphRaw(prphChick, chickMSIX) })
	c.wr(regFHMask, ^uint32(0))
	c.wr(regHWMask, ^uint32(0))
	const keep = 1 << 7 // (it is not cleared by itself)
	for i := uintptr(0); i < 2; i++ {
		arch.MMIOWrite8(c.reg+regVectorRx+i, keep)
	}
	for _, i := range []uintptr{0, 1, 3, 5, 0x10, 0x11, 0x12, 0x15, 0x16, 0x17, 0x18, 0x29, 0x2a, 0x2b, 0x2d, 0x2e} {
		arch.MMIOWrite8(c.reg+regVector+i, keep)
	}
}

func (c *Card) mask(fh, hw uint32) {
	atomic.StoreUint32(&c.fhMask, fh)
	atomic.StoreUint32(&c.hwMask, hw)
	c.wr(regFHMask, ^fh)
	c.wr(regHWMask, ^hw)
}

func (c *Card) prphRaw(a uint32) uint32 {
	c.wr(regPrphRAddr, a&0xfffff|3<<24)
	return c.rd(regPrphRData)
}
func (c *Card) setPrphRaw(a, v uint32) {
	c.wr(regPrphWAddr, a&0xfffff|3<<24)
	c.wr(regPrphWData, v)
}

// prph keeps the card awake while f uses its inner registers.
func (c *Card) prph(f func()) error {
	c.set(regControl, ctlAccess)
	defer c.unset(regControl, ctlAccess)
	time.Sleep(2 * time.Microsecond)
	if !c.poll(regControl, ctlClock, ctlClock|ctlSleeping, 150*time.Millisecond) {
		return errors.New("the card does not wake up")
	}
	f()
	return nil
}

// load has the card fetch its firmware and waits for its first message.
func (c *Card) load() error {
	c.wr(regInt, ^uint32(0))
	c.wr(regGP1Clr, 1<<1)
	c.wr(regGP1Clr, 1<<2)
	c.wr(regInt, ^uint32(0))
	if err := c.clock(); err != nil {
		return err
	}
	rev, phy := c.rd(regRev), c.fw.phy
	c.wr(regConfig, c.rd(regConfig)&^confPhyMask|rev&0xf|phy&3<<10|phy>>2&3<<14|phy>>4&3<<12)
	arch.MMIOWrite8(c.reg+regCoalesce, 0x40)
	c.set(regShadow, 0x800fffff)

	le, x := binary.LittleEndian, bytesAt(c.context, shim.PageSize)
	const size = 192 + 3*8*maxImages + 64
	le.PutUint16(x[0:], uint16(rev))
	le.PutUint16(x[4:], size/4)
	le.PutUint32(x[8:], 1<<8|9<<4|4<<9) // long descriptors, 2^9 buffers, of 4 KiB
	le.PutUint64(x[24:], uint64(c.freePA))
	le.PutUint64(x[32:], uint64(c.usedPA))
	le.PutUint64(x[40:], uint64(c.statPA))
	le.PutUint64(x[48:], uint64(c.cmdPA))
	x[56] = 8 - 3 // 2^8 commands
	for i := 0; i < rxPosted; i++ {
		c.post(uint32(i))
	}
	shim.Barrier()
	c.mask(fhAll, hwAlive|hwFatal|hwSoftware|hwSoftware2|hwError)
	c.wr(regContext, uint32(c.contextPA))
	c.wr(regContext+4, uint32(uint64(c.contextPA)>>32))
	if err := c.prph(func() {
		c.wr(regLTR, 0x88fa88fa) // it bears a delay of 250 us
		c.setPrphRaw(prphRun, 1)
	}); err != nil {
		return err
	}
	select {
	case err := <-c.alive:
		if err == nil {
			c.mask(fhAll, hwAll)
		}
		return err
	case <-time.After(2 * time.Second):
		return fmt.Errorf("the firmware does not start (control %#x, causes %#x %#x, buffers %d)", c.rd(regControl), c.rd(regFHCause), c.rd(regHWCause), *(*uint16)(unsafe.Pointer(c.stat)))
	}
}

// post gives the card buffer n as the next empty one.
func (c *Card) post(n uint32) {
	*(*uint64)(unsafe.Pointer(c.free + uintptr(c.rxFree%rxLen)*8)) = uint64(c.buf[n].pa) | uint64(n)
	c.rxFree++
}

func (c *Card) interrupts() {
	w := event.New(c.word)
	for !c.dead.Load() {
		seen := atomic.LoadUint32(c.word)
		if !c.causes() {
			w.Wait(seen, 2*time.Second)
		}
	}
}

func (c *Card) causes() bool {
	fh, hw := c.rd(regFHCause), c.rd(regHWCause)
	if fh == ^uint32(0) && hw == ^uint32(0) {
		c.fail(errors.New("the card is gone"))
		return false
	}
	c.wr(regFHCause, fh)
	c.wr(regHWCause, hw)
	fh, hw = fh&atomic.LoadUint32(&c.fhMask), hw&atomic.LoadUint32(&c.hwMask)
	if hw&hwAlive != 0 { // it has set up its queues
		c.wr(regRxFree, 8)
		c.wr(regRxFree, c.rxFree%rxLen&^7)
	}
	if fh&(fhQueue0|fhQueue1) != 0 {
		c.receive()
	}
	if fh&fhError != 0 || hw&(hwFatal|hwSoftware|hwSoftware2|hwError) != 0 {
		c.fail(fmt.Errorf("the firmware has stopped (causes %#x %#x)", fh, hw))
	}
	c.wr(regAutomask, 1)
	return fh|hw != 0
}

func (c *Card) fail(err error) {
	if c.dead.Swap(true) {
		return
	}
	select {
	case c.alive <- err:
	default:
	}
	c.answered(reply{err: err})
	c.logf("%v", err)
	go c.unregister() // (whoever noticed may hold what that needs)
}

// receive takes the buffers that are full.
func (c *Card) receive() {
	full := uint32(atomic.LoadUint32((*uint32)(unsafe.Pointer(c.stat)))) & (rxLen - 1)
	shim.Barrier()
	if n := c.nic.Load(); n != nil && c.rxAt != full {
		n.Begin()
		defer n.End()
	}
	for c.rxAt != full {
		n := *(*uint32)(unsafe.Pointer(c.used + uintptr(c.rxAt)*4)) & 0xfff
		c.rxAt = (c.rxAt + 1) % rxLen
		if n >= rxLen {
			continue
		}
		c.packets(bytesAt(c.buf[n].va, shim.PageSize))
		c.post(n)
	}
	shim.Barrier()
	c.wr(regRxFree, c.rxFree%rxLen&^7)
}

// packets takes the messages of one buffer: length and flags, code, group,
// index, queue, data; each starts at a multiple of 64.
func (c *Card) packets(b []byte) {
	le := binary.LittleEndian
	for len(b) >= 8 {
		head := le.Uint32(b)
		n := int(head & 0x3fff) // (with the 4 bytes after the length)
		if head == 0x55550000 || n < 4 || 4+n > len(b) || b[4]|b[5]|b[6]|b[7]&0x7f == 0 {
			return
		}
		if d := b[8 : 4+n]; b[7] == 0 { // an answer, of the queue of commands
			r := reply{at: b[6], data: append([]byte{}, d...)}
			if b[5]&failed != 0 {
				r.err = fmt.Errorf("the firmware refuses command %#x:%#x", b[5]&^failed, b[4])
			}
			c.answered(r)
		} else {
			c.message(b[5], b[4], d, head)
		}
		b = b[min((4+n+63)&^63, len(b)):]
	}
}

func (c *Card) message(group, code uint8, d []byte, head uint32) {
	le := binary.LittleEndian
	if group == groupData && code == msgRate {
		c.rate(d)
	}
	if group > groupLong {
		return
	}
	switch code {
	case msgInitComplete:
		select {
		case c.ready <- struct{}{}:
		default:
		}
	case msgFrame:
		c.frame(d, head&headStripped != 0)
	case msgTransmit:
		c.sent(d)
	case msgBundleSent:
		c.bundleSent(d)
	case msgGaveUp:
		if len(d) >= 8 && c.station != nil {
			c.station.Release(d[0]&15, uint16(le.Uint32(d[4:])&0xfff))
		}
	case msgScanDone:
		select {
		case c.scanned <- len(d) >= 8 && d[6] == 1:
		default:
		}
	case aliveCode:
		var err error
		if len(d) < 116 {
			err = fmt.Errorf("the firmware's first message has %d bytes", len(d))
		} else if s := le.Uint16(d); s != aliveOK {
			err = fmt.Errorf("the firmware says it cannot run (%#x)", s)
		} else {
			c.logf("the firmware runs: LMAC %d.%x, UMAC %d.%x", le.Uint32(d[4:]), le.Uint32(d[8:]), le.Uint32(d[100:]), le.Uint32(d[104:]))
		}
		select {
		case c.alive <- err:
		default:
		}
	}
}

// stop turns the card off; it then no longer touches memory.
func (c *Card) stop() {
	c.dead.Store(true)
	c.wr(regFHMask, ^uint32(0))
	c.wr(regHWMask, ^uint32(0))
	c.prph(func() { c.setPrphRaw(prphRxDMA, 0) })
	c.set(regReset, resetStopMaster)
	c.poll(regReset, resetMasterOff, resetMasterOff, 100*time.Millisecond)
	c.unset(regControl, ctlInitDone)
	c.set(regReset, resetSoft)
	time.Sleep(5 * time.Millisecond)
}
