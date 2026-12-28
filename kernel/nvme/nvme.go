// Package nvme drives NVMe disks on PCI Express. Written from the NVM
// Express Base (1.4) and NVM Command Set specifications. One queue of I/O,
// blocks of 512 bytes, the namespaces that are there at the start.
package nvme

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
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
	classNVMe  = 0x010802
	sectorSize = 512
	queueLen   = 64
	slots      = 4  // requests at a time
	slotPages  = 62 // 248 KiB in one
	maxNS      = 16

	regCap, regVersion, regMask, regConfig = 0x00, 0x08, 0x0c, 0x14
	regStatus, regQueues, regSQ, regCQ     = 0x1c, 0x24, 0x28, 0x30
	regBells                               = 0x1000

	ccEnable                        = 1 << 0
	ccSizes                         = 6<<16 | 4<<20 // 64 and 16 bytes
	ccShutdown                      = 1 << 14
	stReady, stFatal                = 1 << 0, 1 << 1
	stShutMask, stShutDone          = 3 << 2, 2 << 2
	admCreateSQ, admCreateCQ        = 1, 5
	admIdentify, admFeatures        = 6, 9
	opFlush, opWrite, opRead        = 0, 1, 2
	statusInvalidOpcode, statusCrit = 0x001, 0x7ff
)

var (
	ErrGone    = errors.New("nvme: the disk is gone")
	errReset   = errors.New("nvme: the controller was reset")
	errTimeout = errors.New("nvme: no answer")
)

// status is the error a command ended with (type << 8 | code).
type status uint16

func (s status) Error() string { return fmt.Sprintf("nvme: status %d/%#02x", s>>8&7, uint8(s)) }

type command [16]uint32

type completion struct {
	result uint32
	err    error
}

// queue is a pair of rings.
type queue struct {
	id             int
	sqPA, sqVA     uintptr
	cqPA, cqVA     uintptr
	tail, head     uint32
	phase          uint32
	pend           [queueLen]chan completion // by command id
	free           chan uint16
	bellSQ, bellCQ uintptr
}

type slot struct {
	data   [slotPages]uintptr
	va     [slotPages]uintptr
	listPA uintptr
	listVA uintptr
}

// Controller is an NVMe controller.
type Controller struct {
	name, Model, Serial string
	Revision            string   // of its firmware
	Path                []string // below /sys/devices
	log                 io.Writer
	limit               time.Duration // for a command
	reg, size           uintptr
	stride              uintptr
	word                *uint32
	timeout             time.Duration // to become ready
	most                int           // bytes in one command
	mu                  sync.Mutex    // queues
	admin, io           queue
	slot                chan *slot
	users               sync.RWMutex // a reset waits for the requests under way
	epoch               atomic.Uint32
	gone                atomic.Bool
	Gone                chan struct{}
	Disks               []*Disk
	Resets              atomic.Uint32
}

// Disk is a namespace.
type Disk struct {
	c        *Controller
	NS       uint32
	blocks   int64
	readOnly bool
}

func (c *Controller) logf(f string, a ...any) {
	fmt.Fprintf(c.log, "[nvme] %s: "+f+"\n", append([]any{c.name}, a...)...)
}
func (c *Controller) rd(r uintptr) uint32    { return arch.MMIORead32(c.reg + r) }
func (c *Controller) wr(r uintptr, v uint32) { arch.MMIOWrite32(c.reg+r, v) }
func (c *Controller) wr64(r uintptr, v uint64) {
	c.wr(r, uint32(v))
	c.wr(r+4, uint32(v>>32))
}

// (for the tests)
var dmaAlloc, dmaFree = shim.DMAAlloc, shim.DMAFree

func bytesAt(va uintptr, n int) []byte { return unsafe.Slice((*byte)(unsafe.Pointer(va)), n) }

// Start finds the machine's controllers. One that does not work is
// reported and left out.
func Start(log io.Writer) (out []*Controller) {
	for _, d := range shim.PCIDevices() {
		if d.Class != classNVMe {
			continue
		}
		c := &Controller{name: d.Name(), log: log, limit: 30 * time.Second, slot: make(chan *slot, slots), Gone: make(chan struct{})}
		reg, size, ok := d.Map(0)
		if err := c.start(reg, size, ok, d.Open); err != nil {
			c.logf("%v", err)
			if c.reg != 0 {
				c.disable()
			}
			continue
		}
		c.logf("%s, serial %s, %d namespaces", c.Model, c.Serial, len(c.Disks))
		c.Path = append([]string{"pci0000:00"}, d.Path()...)
		out = append(out, c)
	}
	return
}

func (c *Controller) start(reg, size uintptr, ok bool, open func() *uint32) error {
	c.reg, c.size = reg, size
	if !ok || c.size < regBells+16 {
		c.reg = 0
		return errors.New("no registers")
	}
	lo, hi := c.rd(regCap), c.rd(regCap+4)
	if lo == ^uint32(0) {
		return ErrGone
	}
	c.stride = 4 << (hi & 15)
	c.timeout = time.Duration(lo>>24+1) * 500 * time.Millisecond
	if hi>>16&15 != 0 { // the smallest page it takes
		return errors.New("it does not take pages of 4 KiB")
	}
	if hi>>5&1 == 0 {
		return errors.New("it does not have the NVM command set")
	}
	if lo&0xffff+1 < queueLen {
		return fmt.Errorf("its queues are too short: %d", lo&0xffff+1)
	}
	if regBells+4*c.stride > c.size {
		return errors.New("the doorbells lie outside its registers")
	}
	for i, q := range []*queue{&c.admin, &c.io} {
		q.id = i
		q.sqPA, q.sqVA = dmaAlloc()
		q.cqPA, q.cqVA = dmaAlloc()
		q.bellSQ = c.reg + regBells + uintptr(2*i)*c.stride
		q.bellCQ = q.bellSQ + c.stride
		q.free = make(chan uint16, queueLen)
		if q.sqPA == 0 || q.cqPA == 0 {
			return errors.New("out of memory")
		}
	}
	for i := 0; i < slots; i++ {
		s := &slot{}
		s.listPA, s.listVA = dmaAlloc()
		ok = s.listPA != 0
		for k := range s.data {
			s.data[k], s.va[k] = dmaAlloc()
			ok = ok && s.data[k] != 0
		}
		if !ok {
			return errors.New("out of memory")
		}
		c.slot <- s
	}
	if err := c.disable(); err != nil {
		return err
	}
	if c.word = open(); c.word == nil {
		return errors.New("no interrupt")
	}
	go c.interrupts()
	if err := c.enable(); err != nil {
		return err
	}
	return c.identify()
}

// disable stops the controller; it then no longer touches memory.
func (c *Controller) disable() error {
	c.wr(regConfig, c.rd(regConfig)&^ccEnable)
	return c.ready(0)
}

func (c *Controller) ready(want uint32) error {
	for t := time.Now(); ; time.Sleep(time.Millisecond) {
		s := c.rd(regStatus)
		switch {
		case s == ^uint32(0):
			return ErrGone
		case s&stReady == want:
			return nil
		case s&stFatal != 0 && want != 0:
			return errors.New("the controller reports a fatal error")
		case time.Since(t) > c.timeout:
			return fmt.Errorf("the controller does not get ready (status %#x)", s)
		}
	}
}

// enable starts the disabled controller with empty queues.
func (c *Controller) enable() error {
	c.mu.Lock()
	for _, q := range []*queue{&c.admin, &c.io} {
		clear(bytesAt(q.sqVA, shim.PageSize))
		clear(bytesAt(q.cqVA, shim.PageSize))
		q.tail, q.head, q.phase = 0, 0, 1
		for len(q.free) > 0 {
			<-q.free
		}
		for i := 0; i < queueLen-1; i++ {
			q.pend[i] = nil
			q.free <- uint16(i)
		}
	}
	c.mu.Unlock()
	c.wr(regQueues, (queueLen-1)<<16|(queueLen-1))
	c.wr64(regSQ, uint64(c.admin.sqPA))
	c.wr64(regCQ, uint64(c.admin.cqPA))
	shim.Barrier()
	c.wr(regConfig, ccEnable|ccSizes)
	if err := c.ready(stReady); err != nil {
		return err
	}
	if _, err := c.do(&c.admin, command{admFeatures, 10: 7, 11: 0}); err != nil { // one queue each way
		return fmt.Errorf("queues: %w", err)
	}
	cq := command{admCreateCQ, 10: (queueLen-1)<<16 | 1, 11: 3} // whole, with interrupt 0
	cq.address(c.io.cqPA, 0)
	if _, err := c.do(&c.admin, cq); err != nil {
		return fmt.Errorf("completion queue: %w", err)
	}
	sq := command{admCreateSQ, 10: (queueLen-1)<<16 | 1, 11: 1<<16 | 1}
	sq.address(c.io.sqPA, 0)
	if _, err := c.do(&c.admin, sq); err != nil {
		return fmt.Errorf("submission queue: %w", err)
	}
	return nil
}

func (m *command) address(a, b uintptr) {
	m[6], m[7] = uint32(a), uint32(uint64(a)>>32)
	m[8], m[9] = uint32(b), uint32(uint64(b)>>32)
}

// do runs one command to its end.
func (c *Controller) do(q *queue, m command) (uint32, error) {
	if c.gone.Load() {
		return 0, ErrGone
	}
	id := <-q.free
	done := make(chan completion, 1)
	c.mu.Lock()
	epoch := c.epoch.Load()
	q.pend[id] = done
	m[0] |= uint32(id) << 16
	*(*command)(unsafe.Pointer(q.sqVA + uintptr(q.tail)*64)) = m
	q.tail = (q.tail + 1) % queueLen
	shim.Barrier()
	arch.MMIOWrite32(q.bellSQ, q.tail)
	c.mu.Unlock()
	t := time.NewTimer(c.limit)
	defer t.Stop()
	select {
	case r := <-done:
		return r.result, r.err
	case <-t.C:
	}
	// The interrupt may have been lost: look before giving up.
	c.reap()
	select {
	case r := <-done:
		c.logf("an interrupt was lost")
		return r.result, r.err
	default:
	}
	c.logf("command %#x does not end within %v", m[0]&0xff, c.limit)
	if c.epoch.Load() != epoch {
		return 0, errReset
	}
	return 0, errTimeout
}

func (c *Controller) interrupts() {
	w := event.New(c.word)
	for !c.gone.Load() {
		seen := atomic.LoadUint32(c.word)
		if c.reap() == 0 {
			if s := c.rd(regStatus); s == ^uint32(0) || c.rd(regVersion) == 0 { // (nothing there reads as ones, on some machines as zeros)
				c.die("the disk was taken out")
				return
			}
			w.Wait(seen, 2*time.Second)
		}
	}
}

// reap takes the completions that have come.
func (c *Controller) reap() (n int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, q := range []*queue{&c.admin, &c.io} {
		k := 0
		for ; ; k++ {
			e := q.cqVA + uintptr(q.head)*16
			w := atomic.LoadUint32((*uint32)(unsafe.Pointer(e + 12)))
			if w>>16&1 != q.phase {
				break
			}
			shim.Barrier()
			result := *(*uint32)(unsafe.Pointer(e))
			if q.head++; q.head == queueLen {
				q.head, q.phase = 0, q.phase^1
			}
			id := w & 0xffff
			if id >= queueLen || q.pend[id] == nil {
				continue // (an answer nobody waits for)
			}
			r := completion{result: result}
			if s := status(w >> 17 & statusCrit); s != 0 {
				r.err = s
			}
			q.pend[id] <- r
			q.pend[id] = nil
			q.free <- uint16(id)
		}
		if k > 0 && c.reg != 0 {
			arch.MMIOWrite32(q.bellCQ, q.head)
		}
		n += k
	}
	return
}

// fail ends every command that waits. The lock is held.
func (c *Controller) fail(err error) {
	for _, q := range []*queue{&c.admin, &c.io} {
		for i, p := range q.pend {
			if p != nil {
				p <- completion{err: err}
				q.pend[i] = nil
				q.free <- uint16(i)
			}
		}
	}
}

func (c *Controller) die(why string) {
	if c.gone.Swap(true) {
		return
	}
	c.logf("%s", why)
	c.mu.Lock()
	c.fail(ErrGone)
	c.mu.Unlock()
	close(c.Gone)
}

// reset starts the controller anew after a command that did not end; seen
// is the epoch of that command, so that one reset serves all who wait.
func (c *Controller) reset(seen uint32) {
	c.users.Lock()
	defer c.users.Unlock()
	if c.gone.Load() || c.epoch.Load() != seen {
		return
	}
	c.logf("reset")
	c.Resets.Add(1)
	err := c.disable()
	if err != nil {
		c.die(err.Error()) // (it may still use the memory: that stays its own)
		return
	}
	c.mu.Lock()
	c.epoch.Add(1)
	c.fail(errReset)
	c.mu.Unlock()
	if err := c.enable(); err != nil {
		c.die(err.Error())
	}
}

func (c *Controller) identify() error {
	pa, va := dmaAlloc()
	if pa == 0 {
		return errors.New("out of memory")
	}
	b := bytesAt(va, shim.PageSize)
	ask := func(what, ns uint32) error {
		clear(b)
		m := command{admIdentify, ns, 10: what}
		m.address(pa, 0)
		_, err := c.do(&c.admin, m)
		return err
	}
	if err := ask(1, 0); err != nil {
		if errors.Is(err, errTimeout) {
			return err // (the page may still be written to: it is not given back)
		}
		dmaFree(pa)
		return fmt.Errorf("identify: %w", err)
	}
	c.Serial, c.Model, c.Revision = text(b[4:24]), text(b[24:64]), text(b[64:72])
	c.most = slotPages * shim.PageSize
	if n := b[77]; n != 0 && n < 20 {
		c.most = min(c.most, shim.PageSize<<n)
	}
	count := min(binary.LittleEndian.Uint32(b[516:]), 1024)
	var list []uint32
	if err := ask(2, 0); err == nil {
		for i := 0; i < shim.PageSize && len(list) < maxNS; i += 4 {
			if n := binary.LittleEndian.Uint32(b[i:]); n != 0 {
				list = append(list, n)
			} else {
				break
			}
		}
	} else { // before version 1.1
		for n := uint32(1); n <= min(count, maxNS); n++ {
			list = append(list, n)
		}
	}
	for _, n := range list {
		if err := ask(0, n); err != nil {
			c.logf("namespace %d: %v", n, err)
			continue
		}
		d, err := namespace(b)
		if err != nil {
			c.logf("namespace %d: %v", n, err)
			continue
		}
		d.c, d.NS = c, n
		c.Disks = append(c.Disks, d)
	}
	dmaFree(pa)
	return nil
}

// text is what of b can be shown.
func text(b []byte) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < ' ' || r > '~' {
			return -1
		}
		return r
	}, string(b)))
}

// namespace reads the answer to Identify Namespace.
func namespace(b []byte) (*Disk, error) {
	size := binary.LittleEndian.Uint64(b)
	if size == 0 {
		return nil, errors.New("inactive")
	}
	i := b[26]&15 | b[26]>>5&3<<4
	f := binary.LittleEndian.Uint32(b[128+4*int(i):])
	if f>>16&0xff != 9 || f&0xffff != 0 {
		return nil, fmt.Errorf("blocks of %d bytes with %d of metadata are not supported", uint64(1)<<(f>>16&31), f&0xffff)
	}
	if size >= 1<<50 {
		return nil, fmt.Errorf("%d blocks: impossible", size)
	}
	return &Disk{blocks: int64(size), readOnly: b[99]&1 != 0}, nil
}

// SetLimit sets how long a command may take (0: as it is).
func (c *Controller) SetLimit(d time.Duration) {
	if d > 0 {
		c.limit = d
	}
}

// Size is the capacity in bytes.
func (d *Disk) Size() int64 { return d.blocks * sectorSize }

// IsReadOnly: the disk says so.
func (d *Disk) IsReadOnly() bool { return d.readOnly }

// request runs one I/O command, again after a reset.
func (d *Disk) request(op uint32, p []byte, off int64) (err error) {
	c := d.c
	s := <-c.slot
	defer func() { c.slot <- s }()
	if op == opWrite {
		for i := 0; i*shim.PageSize < len(p); i++ {
			copy(bytesAt(s.va[i], shim.PageSize), p[i*shim.PageSize:])
		}
	}
	m := command{op, d.NS}
	if len(p) > 0 {
		lba := uint64(off / sectorSize)
		m[10], m[11], m[12] = uint32(lba), uint32(lba>>32), uint32(len(p)/sectorSize-1)
		second := uintptr(0)
		if n := (len(p) + shim.PageSize - 1) / shim.PageSize; n == 2 {
			second = s.data[1]
		} else if n > 2 {
			for i := 1; i < n; i++ {
				*(*uint64)(unsafe.Pointer(s.listVA + uintptr(i-1)*8)) = uint64(s.data[i])
			}
			second = s.listPA
		}
		m.address(s.data[0], second)
	}
	for try := 0; try < 3; try++ {
		c.users.RLock()
		epoch := c.epoch.Load()
		_, err = c.do(&c.io, m)
		c.users.RUnlock()
		if errors.Is(err, errTimeout) {
			c.reset(epoch)
			err = errTimeout
			continue
		}
		if !errors.Is(err, errReset) {
			break
		}
	}
	if err == nil && op == opRead {
		for i := 0; i*shim.PageSize < len(p); i++ {
			copy(p[i*shim.PageSize:], bytesAt(s.va[i], shim.PageSize))
		}
	}
	return
}

func (d *Disk) rw(op uint32, p []byte, off int64) error {
	if off < 0 || off%sectorSize != 0 || len(p)%sectorSize != 0 || off > d.Size()-int64(len(p)) {
		return fmt.Errorf("nvme: access off=%d len=%d outside the disk", off, len(p))
	}
	for len(p) > 0 {
		n := min(len(p), d.c.most)
		if err := d.request(op, p[:n], off); err != nil {
			return err
		}
		p, off = p[n:], off+int64(n)
	}
	return nil
}

func (d *Disk) ReadAt(p []byte, off int64) error { return d.rw(opRead, p, off) }

func (d *Disk) WriteAt(p []byte, off int64) error {
	if d.readOnly {
		return errors.New("nvme: the disk is read-only")
	}
	return d.rw(opWrite, p, off)
}

// Flush makes what was written durable.
func (d *Disk) Flush() error {
	if d.readOnly {
		return nil
	}
	return d.request(opFlush, nil, 0)
}

// Shutdown tells the controller that the power goes.
func (c *Controller) Shutdown() {
	if c.gone.Load() {
		return
	}
	c.users.Lock() // (nothing more is started)
	c.wr(regConfig, c.rd(regConfig)&^(3<<14)|ccShutdown)
	for t := time.Now(); c.rd(regStatus)&stShutMask != stShutDone && time.Since(t) < 5*time.Second; {
		time.Sleep(time.Millisecond)
	}
}
