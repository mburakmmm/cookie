// Package ahci drives SATA disks on AHCI controllers. Written from the AHCI
// 1.3.1 and ATA8-ACS specifications. One command at a time on each port;
// disks with 48-bit addresses and blocks of 512 bytes. Optical drives and
// port multipliers are not supported.
package ahci

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/bits"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"cookie/arch"
	"cookie/kernel/event"
	"cookie/shim"
)

// Version is this driver's own: a change to it needs a new one
// (scripts/driver-versions.sh, CHANGELOG.md).
const Version = "0.1.0"

const (
	classAHCI  = 0x010601
	sectorSize = 512
	dataPages  = 62 // 248 KiB in one command

	hbaCap, hbaCtl, hbaIRQ, hbaPorts = 0x00, 0x04, 0x08, 0x0c
	hbaCap2, hbaHandoff              = 0x24, 0x28
	ctlReset, ctlIRQ, ctlAHCI        = 1 << 0, 1 << 1, 1 << 31

	pxList, pxFIS, pxIRQ, pxIE    = 0x00, 0x08, 0x10, 0x14
	pxCmd, pxTask, pxSig          = 0x18, 0x20, 0x24
	pxLink, pxCtl, pxErr, pxIssue = 0x28, 0x2c, 0x30, 0x38

	cmdStart, cmdSpin, cmdPower      = 1 << 0, 1 << 1, 1 << 2
	cmdFIS, cmdFISRuns, cmdRuns      = 1 << 4, 1 << 14, 1 << 15
	irqTask, irqHostBus, irqHostData = 1 << 30, 1 << 29, 1 << 28
	irqInterface, irqConnect         = 1 << 27, 1<<6 | 1<<22
	irqBad                           = irqTask | irqHostBus | irqHostData | irqInterface
	irqWanted                        = irqBad | irqConnect | 1<<5 | 1<<3 | 7
	taskErr, taskDRQ, taskBusy       = 1 << 0, 1 << 3, 1 << 7

	sigDisk, sigOptical, sigMultiplier = 0x00000101, 0xeb140101, 0x96690101

	// A port's page: command list, received FIS, command table.
	offFIS, offTable, offRegions = 1024, 2048, 2048 + 0x80

	ataRead, ataWrite, ataFlush = 0x25, 0x35, 0xea
	ataIdentify, ataStandby     = 0xec, 0xe0
	linkUp                      = 3
)

var (
	ErrGone    = errors.New("ahci: the disk is gone")
	errTimeout = errors.New("ahci: no answer")
)

// taskError is what the disk says about a command that failed.
type taskError struct{ status, code uint8 }

func (e taskError) Error() string {
	return fmt.Sprintf("ahci: the disk reports status %#02x, error %#02x", e.status, e.code)
}

// Controller is an AHCI controller.
type Controller struct {
	name  string
	log   io.Writer
	reg   uintptr
	word  *uint32
	ports []*Port
	dead  atomic.Bool
}

// Port is one with a disk.
type Port struct {
	c      *Controller
	n      int
	reg    uintptr
	pa, va uintptr
	data   [dataPages]uintptr
	dataVA [dataPages]uintptr
	mu     sync.Mutex // one command
	irq    chan struct{}
	seen   atomic.Uint32 // interrupt causes since the last command began
	limit  time.Duration
	blocks int64
	gone   atomic.Bool
	Gone   chan struct{}
	Model  string
	Serial string
	Path   []string // below /sys/devices

	Revision string // of its firmware
	Resets   atomic.Uint32
}

// (for the tests)
var dmaAlloc, write32 = shim.DMAAlloc, arch.MMIOWrite32

func bytesAt(va uintptr, n int) []byte { return unsafe.Slice((*byte)(unsafe.Pointer(va)), n) }
func put32(va uintptr, v uint32)       { *(*uint32)(unsafe.Pointer(va)) = v }

func (c *Controller) rd(r uintptr) uint32    { return arch.MMIORead32(c.reg + r) }
func (c *Controller) wr(r uintptr, v uint32) { write32(c.reg+r, v) }
func (p *Port) rd(r uintptr) uint32          { return arch.MMIORead32(p.reg + r) }
func (p *Port) wr(r uintptr, v uint32)       { write32(p.reg+r, v) }

func (c *Controller) logf(f string, a ...any) {
	fmt.Fprintf(c.log, "[ahci] %s: "+f+"\n", append([]any{c.name}, a...)...)
}
func (p *Port) logf(f string, a ...any) { p.c.logf("port %d: "+f, append([]any{p.n}, a...)...) }

func wait(limit time.Duration, f func() bool) bool {
	for t := time.Now(); !f(); time.Sleep(time.Millisecond) {
		if time.Since(t) > limit {
			return f()
		}
	}
	return true
}

// Start finds the machine's controllers and returns the ports with disks.
func Start(log io.Writer) (out []*Port) {
	for _, d := range shim.PCIDevices() {
		if d.Class != classAHCI {
			continue
		}
		c := &Controller{name: d.Name(), log: log}
		reg, size, ok := d.Map(5)
		if err := c.start(reg, size, ok, d.Open); err != nil {
			c.logf("%v", err)
			continue
		}
		for _, p := range c.ports {
			p.Path = append(append([]string{"pci0000:00"}, d.Path()...), fmt.Sprintf("ata%d", p.n+1))
		}
		out = append(out, c.ports...)
	}
	return
}

func (c *Controller) start(reg, size uintptr, ok bool, open func() *uint32) error {
	if !ok || size < 0x100 {
		return errors.New("no registers")
	}
	c.reg = reg
	if c.rd(hbaCap2)&1 != 0 { // the firmware's own driver lets go
		c.wr(hbaHandoff, c.rd(hbaHandoff)|2)
		if !wait(2*time.Second, func() bool { return c.rd(hbaHandoff)&(1|1<<4) == 0 }) {
			c.logf("the firmware does not let go of the controller")
		}
	}
	implemented := c.rd(hbaPorts)
	c.wr(hbaCtl, c.rd(hbaCtl)|ctlAHCI)
	c.wr(hbaCtl, c.rd(hbaCtl)|ctlReset)
	if !wait(time.Second, func() bool { return c.rd(hbaCtl)&ctlReset == 0 }) {
		return errors.New("the reset does not end")
	}
	c.wr(hbaCtl, c.rd(hbaCtl)|ctlAHCI)
	c.wr(hbaPorts, implemented) // (what the firmware wrote there, a reset may take away)
	cap := c.rd(hbaCap)
	implemented = c.rd(hbaPorts)
	var try []*Port
	for n := 0; n < 32; n++ {
		if implemented>>n&1 == 0 || 0x180+uintptr(n)*0x80 > size {
			continue
		}
		p := &Port{c: c, n: n, reg: reg + 0x100 + uintptr(n)*0x80, irq: make(chan struct{}, 1), Gone: make(chan struct{}), limit: 30 * time.Second}
		p.wr(pxCmd, p.rd(pxCmd)|cmdSpin|cmdPower)
		try = append(try, p)
	}
	// A disk shows itself within a second.
	some := func(p *Port) bool { return p.rd(pxLink)&15 != 0 }
	time.Sleep(20 * time.Millisecond)
	wait(300*time.Millisecond, func() bool {
		for _, p := range try {
			if !some(p) {
				return false
			}
		}
		return true
	})
	for _, p := range try {
		if !some(p) {
			continue
		}
		if err := p.prepare(cap>>31 != 0); err != nil {
			p.logf("%v", err)
			continue
		}
		c.ports = append(c.ports, p)
	}
	if c.ports == nil {
		return errors.New("no disks")
	}
	c.wr(hbaIRQ, ^uint32(0))
	if c.word = open(); c.word == nil {
		return errors.New("no interrupt")
	}
	go c.interrupts()
	c.wr(hbaCtl, c.rd(hbaCtl)|ctlIRQ)
	var good []*Port
	for _, p := range c.ports {
		if err := p.identify(); err != nil {
			p.logf("%v", err)
			p.stop()
			continue
		}
		p.logf("%s, serial %s, %d MB", p.Model, p.Serial, p.Size()/1e6)
		good = append(good, p)
	}
	c.ports = good
	return nil
}

// prepare gives the port its memory and starts it.
func (p *Port) prepare(wide bool) error {
	if !wait(time.Second, func() bool { return p.rd(pxLink)&15 == linkUp }) {
		return fmt.Errorf("no link (%#x)", p.rd(pxLink))
	}
	if !p.stop() {
		return errors.New("it does not stop")
	}
	ok := true
	page := func() (pa, va uintptr) {
		pa, va = dmaAlloc()
		ok = ok && pa != 0 && (wide || uint64(pa)>>32 == 0)
		return
	}
	p.pa, p.va = page()
	for i := range p.data {
		p.data[i], p.dataVA[i] = page()
	}
	if !ok {
		return errors.New("no memory it can reach")
	}
	clear(bytesAt(p.va, shim.PageSize))
	for r, at := range map[uintptr]uintptr{pxList: p.pa, pxFIS: p.pa + offFIS} {
		p.wr(r, uint32(at))
		p.wr(r+4, uint32(uint64(at)>>32))
	}
	if err := p.run(); err != nil {
		return err
	}
	switch s := p.rd(pxSig); s {
	case sigDisk:
		return nil
	case sigOptical:
		p.stop()
		return errors.New("an optical drive: not supported")
	case sigMultiplier:
		p.stop()
		return errors.New("a port multiplier: not supported")
	default:
		p.stop()
		return fmt.Errorf("a device with signature %#x: not supported", s)
	}
}

// stop ends the port's work; it then no longer touches memory.
func (p *Port) stop() bool {
	p.wr(pxIE, 0)
	p.wr(pxCmd, p.rd(pxCmd)&^cmdStart)
	if !wait(500*time.Millisecond, func() bool { return p.rd(pxCmd)&cmdRuns == 0 }) {
		return false
	}
	p.wr(pxCmd, p.rd(pxCmd)&^cmdFIS)
	return wait(500*time.Millisecond, func() bool { return p.rd(pxCmd)&cmdFISRuns == 0 })
}

// run starts a stopped port once its device is ready.
func (p *Port) run() error {
	p.wr(pxErr, ^uint32(0))
	p.wr(pxIRQ, ^uint32(0))
	p.wr(pxCmd, p.rd(pxCmd)|cmdFIS)
	if !wait(10*time.Second, func() bool { return p.rd(pxTask)&(taskBusy|taskDRQ) == 0 }) { // (it may have to spin up)
		return fmt.Errorf("the device does not get ready (%#x)", p.rd(pxTask))
	}
	p.wr(pxErr, ^uint32(0))
	p.wr(pxCmd, p.rd(pxCmd)|cmdStart)
	p.wr(pxIE, irqWanted)
	return nil
}

// recover readies the port after a command that failed; hard: with a reset
// of the device.
func (p *Port) recover(hard bool) error {
	stopped := p.stop()
	if hard || !stopped || p.rd(pxTask)&(taskBusy|taskDRQ) != 0 {
		p.Resets.Add(1)
		p.logf("reset")
		p.wr(pxCtl, p.rd(pxCtl)&^15|1)
		time.Sleep(2 * time.Millisecond)
		p.wr(pxCtl, p.rd(pxCtl)&^15)
		if !wait(time.Second, func() bool { return p.rd(pxLink)&15 == linkUp }) {
			return ErrGone
		}
	}
	return p.run()
}

func (c *Controller) interrupts() {
	w := event.New(c.word)
	for {
		seen := atomic.LoadUint32(c.word)
		is := c.rd(hbaIRQ)
		if is == ^uint32(0) && c.rd(hbaCap) == ^uint32(0) {
			c.dead.Store(true)
			for _, p := range c.ports {
				p.die("the controller is gone")
			}
			return
		}
		for _, p := range c.ports {
			if is>>p.n&1 == 0 {
				continue
			}
			s := p.rd(pxIRQ)
			p.wr(pxIRQ, s)
			p.seen.Or(s)
			if s&irqConnect != 0 {
				p.wr(pxErr, 1<<26|1<<16) // (what holds the cause up)
			}
			select {
			case p.irq <- struct{}{}:
			default:
			}
			if s&irqConnect != 0 {
				go p.look()
			}
		}
		c.wr(hbaIRQ, is)
		if is == 0 {
			w.Wait(seen, time.Second)
		}
	}
}

// look: the link changed. If it does not come back the disk is gone; one
// that is plugged in later is not seen.
func (p *Port) look() {
	if !wait(2*time.Second, func() bool { return p.rd(pxLink)&15 == linkUp }) {
		p.die("the disk was unplugged")
	}
}

func (p *Port) die(why string) {
	if p.gone.Swap(true) {
		return
	}
	p.logf("%s", why)
	close(p.Gone)
}

// command runs one; the lock is held. The data is in the port's pages.
func (p *Port) command(op uint8, lba uint64, count uint16, n int, write bool) error {
	if p.gone.Load() {
		return ErrGone
	}
	t := p.va + offTable
	clear(bytesAt(t, 0x80))
	copy(bytesAt(t, 20), []byte{0x27, 0x80, op, 0, byte(lba), byte(lba >> 8), byte(lba >> 16), 0x40,
		byte(lba >> 24), byte(lba >> 32), byte(lba >> 40), 0, byte(count), byte(count >> 8)})
	regions := 0
	for ; n > 0; regions++ {
		l := min(n, shim.PageSize)
		e := p.va + offRegions + uintptr(regions)*16
		put32(e, uint32(p.data[regions]))
		put32(e+4, uint32(uint64(p.data[regions])>>32))
		put32(e+8, 0)
		put32(e+12, uint32(l-1))
		n -= l
	}
	flags := uint32(5 | regions<<16)
	if write {
		flags |= 1 << 6
	}
	put32(p.va, flags)
	put32(p.va+4, 0)
	put32(p.va+8, uint32(p.pa+offTable))
	put32(p.va+12, uint32(uint64(p.pa+offTable)>>32))
	select {
	case <-p.irq:
	default:
	}
	p.seen.Store(0)
	shim.Barrier()
	p.wr(pxIssue, 1)
	tm := time.NewTimer(p.limit)
	defer tm.Stop()
	for {
		task, bad := p.rd(pxTask), p.seen.Load()&irqBad
		if bad == 0 && p.rd(pxIssue)&1 == 0 {
			if task&taskErr == 0 {
				return nil
			}
			bad = irqTask
		}
		if bad != 0 {
			err := error(taskError{uint8(task), uint8(task >> 8)})
			if bad&irqTask == 0 {
				err = fmt.Errorf("ahci: transfer failed (causes %#x, link %#x)", bad, p.rd(pxErr))
			}
			if e := p.recover(bad&irqTask == 0); e != nil {
				p.die(e.Error())
			}
			return err
		}
		select {
		case <-p.irq:
		case <-p.Gone:
			return ErrGone
		case <-tm.C:
			if p.rd(pxIssue)&1 == 0 {
				p.logf("an interrupt was lost")
				continue
			}
			p.logf("command %#x does not end within %v", op, p.limit)
			if e := p.recover(true); e != nil {
				p.die(e.Error())
			}
			return errTimeout
		}
	}
}

// text of an IDENTIFY answer: the bytes of each word are swapped.
func text(b []byte) string {
	o := make([]byte, len(b))
	for i := 0; i+1 < len(b); i += 2 {
		o[i], o[i+1] = b[i+1], b[i]
	}
	return strings.TrimSpace(strings.Map(func(r rune) rune { // (what can be shown)
		if r < ' ' || r > '~' {
			return -1
		}
		return r
	}, string(o)))
}

func (p *Port) identify() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.command(ataIdentify, 0, 0, sectorSize, false); err != nil {
		return err
	}
	blocks, err := capacity(bytesAt(p.dataVA[0], sectorSize))
	if err != nil {
		return err
	}
	b := bytesAt(p.dataVA[0], sectorSize)
	p.blocks, p.Serial, p.Revision, p.Model = blocks, text(b[20:40]), text(b[46:54]), text(b[54:94])
	return nil
}

func capacity(b []byte) (int64, error) {
	w := func(i int) uint16 { return binary.LittleEndian.Uint16(b[2*i:]) }
	if w(83)>>14 != 1 || w(83)>>10&1 == 0 {
		return 0, errors.New("a disk without 48-bit addresses is not supported")
	}
	if w(106)>>14 == 1 && w(106)>>12&1 != 0 {
		if n := uint64(w(117)) | uint64(w(118))<<16; n*2 != sectorSize {
			return 0, fmt.Errorf("a disk with blocks of %d bytes is not supported", n*2)
		}
	}
	n := binary.LittleEndian.Uint64(b[200:])
	if n == 0 || bits.Len64(n) > 48 {
		return 0, fmt.Errorf("%d blocks: impossible", n)
	}
	return int64(n), nil
}

// SetLimit sets how long a command may take (0: as it is).
func (p *Port) SetLimit(d time.Duration) {
	if d > 0 {
		p.limit = d
	}
}

// Size is the capacity in bytes.
func (p *Port) Size() int64 { return p.blocks * sectorSize }

// again is command, once more if the disk had to be reset.
func (p *Port) again(op uint8, lba uint64, count uint16, n int, write bool) (err error) {
	for try := 0; try < 3; try++ {
		if err = p.command(op, lba, count, n, write); !errors.Is(err, errTimeout) {
			break
		}
	}
	return
}

func (p *Port) rw(b []byte, off int64, write bool) error {
	if off < 0 || off%sectorSize != 0 || len(b)%sectorSize != 0 || off > p.Size()-int64(len(b)) {
		return fmt.Errorf("ahci: access off=%d len=%d outside the disk", off, len(b))
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	op := uint8(ataRead)
	if write {
		op = ataWrite
	}
	for len(b) > 0 {
		n := min(len(b), dataPages*shim.PageSize)
		each := func(f func(page, part []byte)) {
			for i := 0; i*shim.PageSize < n; i++ {
				f(bytesAt(p.dataVA[i], shim.PageSize), b[i*shim.PageSize:n])
			}
		}
		if write {
			each(func(page, part []byte) { copy(page, part) })
		}
		if err := p.again(op, uint64(off/sectorSize), uint16(n/sectorSize), n, write); err != nil {
			return err
		}
		if !write {
			each(func(page, part []byte) { copy(part, page) })
		}
		b, off = b[n:], off+int64(n)
	}
	return nil
}

func (p *Port) ReadAt(b []byte, off int64) error  { return p.rw(b, off, false) }
func (p *Port) WriteAt(b []byte, off int64) error { return p.rw(b, off, true) }

// Flush makes what was written durable.
func (p *Port) Flush() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.again(ataFlush, 0, 0, 0, false)
}

// Shutdown parks the disk before the power goes.
func (p *Port) Shutdown() {
	p.mu.Lock() // (nothing more is started)
	if !p.gone.Load() {
		p.limit = 5 * time.Second
		p.command(ataStandby, 0, 0, 0, false)
	}
}
