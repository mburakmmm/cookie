// Package virtio is the device setup and split virtqueue of VirtIO 1 for Cookie's kernel drivers (M06, ADR-0007). It is normal Go
// code in the runtime domain: the registers (on virtio-mmio or PCI), DMA frames and the interrupt top half
// come from the shim (shim/dev.go).
//
// Device-supplied data is not trusted: used-ring ids and lengths are
// checked against what is in flight; a protocol violation, or a device
// that reports DEVICE_NEEDS_RESET or drops DRIVER_OK, puts it out of
// service. A request that is merely slow is waited for, as Linux's
// virtio-blk does (blk-mq timeout -> BLK_EH_RESET_TIMER): under a slow
// emulator (serialised TCG) a healthy device can take longer than any
// fixed deadline (M07: the M06 CI failure).
package virtio

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"cookie/shim"
)

// Registers by their virtio-mmio offsets (virtio 1.2 §4.2.2); on PCI the
// transport finds the matching field (platform/virtio/transport.go).
const (
	regMagic          = 0x000
	regVersion        = 0x004
	regDeviceID       = 0x008
	regDeviceFeatures = 0x010
	regDevFeatSel     = 0x014
	regDriverFeatures = 0x020
	regDrvFeatSel     = 0x024
	regQueueSel       = 0x030
	regQueueNumMax    = 0x034
	regQueueNum       = 0x038
	regQueueReady     = 0x044
	regQueueNotify    = 0x050
	regStatus         = 0x070
	regQueueDescLo    = 0x080
	regQueueDescHi    = 0x084
	regQueueDriverLo  = 0x090
	regQueueDriverHi  = 0x094
	regQueueDeviceLo  = 0x0a0
	regQueueDeviceHi  = 0x0a4
	regConfigGen      = 0x0fc
	regConfig         = 0x100

	statusAck, statusDriver, statusDriverOK, statusFeaturesOK = 1, 2, 4, 8
	statusNeedsReset, statusFailed                            = 64, 128

	FeatureVersion1 = 1 << 32

	descNext, descWrite = 1, 2

	// Device ids.
	DeviceNet, DeviceBlock, DeviceRNG, DeviceGPU, DeviceInput = 1, 2, 4, 16, 18
)

var (
	ErrTimeout = errors.New("virtio: device failed (needs reset)")
	ErrDevice  = errors.New("virtio: device misbehaved (device reset)")
	ErrBroken  = errors.New("virtio: device is unusable")
)

// Device is one initialised virtio device.
type Device struct {
	Info     shim.Dev
	Features uint64
	events   *uint32
	mu       sync.Mutex
	queues   []*Queue
	broken   bool
	slow     uint64 // deadlines passed with the device healthy (Do)
	// poll diagnostics (watchdog): how each futex wait ended
	pollWakes, pollTimeouts, pollChanged uint64
}

func (d *Device) r32(off uintptr) uint32      { return d.Info.R32(off) }
func (d *Device) w32(off uintptr, v uint32)   { d.Info.W32(off, v) }
func (d *Device) Config32(off uintptr) uint32 { return d.r32(regConfig + off) }

// Config64 reads a 64-bit config field consistently (generation check).
func (d *Device) Config64(off uintptr) uint64 {
	for {
		g := d.r32(regConfigGen)
		v := uint64(d.Config32(off)) | uint64(d.Config32(off+4))<<32
		if d.r32(regConfigGen) == g {
			return v
		}
	}
}

// Config8 reads one byte of config space.
func (d *Device) Config8(off uintptr) byte {
	return d.Info.Config8(off)
}

// Open resets the device and negotiates features: VERSION_1 is required,
// only bits in want are accepted.
func Open(info shim.Dev, want uint64) (*Device, error) {
	d := &Device{Info: info}
	if d.r32(regMagic) != 0x74726976 || d.r32(regVersion) != 2 {
		return nil, fmt.Errorf("virtio: %#x is not a virtio 1 device", info.PA)
	}
	d.w32(regStatus, 0) // reset
	for i := 0; d.r32(regStatus) != 0; i++ {
		if i > 1000 {
			return nil, fmt.Errorf("virtio: %#x did not reset", info.PA)
		}
		time.Sleep(time.Millisecond)
	}
	d.w32(regStatus, statusAck)
	d.w32(regStatus, statusAck|statusDriver)
	var offered uint64
	for sel := uint32(0); sel < 2; sel++ {
		d.w32(regDevFeatSel, sel)
		offered |= uint64(d.r32(regDeviceFeatures)) << (32 * sel)
	}
	if offered&FeatureVersion1 == 0 {
		d.w32(regStatus, statusFailed)
		return nil, fmt.Errorf("virtio: %#x does not offer VERSION_1", info.PA)
	}
	d.Features = offered & (want | FeatureVersion1)
	for sel := uint32(0); sel < 2; sel++ {
		d.w32(regDrvFeatSel, sel)
		d.w32(regDriverFeatures, uint32(d.Features>>(32*sel)))
	}
	d.w32(regStatus, statusAck|statusDriver|statusFeaturesOK)
	if d.r32(regStatus)&statusFeaturesOK == 0 {
		d.w32(regStatus, statusFailed)
		return nil, fmt.Errorf("virtio: %#x refused features %#x", info.PA, d.Features)
	}
	d.events = shim.EnableDevIRQ(info.PA)
	if d.events == nil {
		d.w32(regStatus, statusFailed)
		return nil, fmt.Errorf("virtio: %#x: interrupt %d could not be enabled", info.PA, info.INTID)
	}
	registry.Lock()
	registry.devs = append(registry.devs, d)
	registry.Unlock()
	return d, nil
}

// Ready sets DRIVER_OK (after the queues are set up) and starts the
// completion goroutine.
func (d *Device) Ready() {
	d.w32(regStatus, statusAck|statusDriver|statusFeaturesOK|statusDriverOK)
	go d.poll()
}

// reset puts the device out of service (used after a protocol violation or
// a timeout: in-flight buffers may still be written by the device, so their
// DMA frames are never reused).
func (d *Device) reset(err error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.broken {
		return
	}
	d.broken = true
	d.w32(regStatus, 0)
	for _, q := range d.queues {
		q.failAll(err)
	}
}

// poll waits on the device's interrupt word and drains the used rings.
func (d *Device) poll() {
	for {
		seen := *(*uint32)(unsafe.Pointer(d.events))
		for _, q := range d.queues {
			if err := q.drain(); err != nil {
				d.reset(err)
				return
			}
		}
		d.mu.Lock()
		broken := d.broken
		d.mu.Unlock()
		if broken {
			return
		}
		// FUTEX_WAIT_PRIVATE on the event word, with a timeout as a safety
		// net against a lost interrupt (the rings are then polled again).
		ts := syscall.Timespec{Sec: 0, Nsec: 50_000_000}
		_, _, e := syscall.Syscall6(syscall.SYS_FUTEX, uintptr(unsafe.Pointer(d.events)), 0|128, uintptr(seen), uintptr(unsafe.Pointer(&ts)), 0, 0)
		switch e {
		case syscall.ETIMEDOUT:
			d.pollTimeouts++
		case syscall.EAGAIN:
			d.pollChanged++
		default:
			d.pollWakes++
		}
	}
}

// Buf is one DMA buffer of a request (PA, length; Write = device writes).
type Buf struct {
	PA    uintptr
	Len   uint32
	Write bool
}

type inflight struct {
	done     chan result
	writable uint32
	ordered  chan Completion // SubmitOrdered: completions in used-ring order
	token    int
}

// Completion reports one request of SubmitOrdered.
type Completion struct {
	Token int
	N     uint32
	Err   error
}

type result struct {
	n   uint32
	err error
}

// Queue is a split virtqueue with descriptor, avail and used rings in
// three DMA frames.
type Queue struct {
	d                    *Device
	idx, size            uint16
	desc, avail, used    uintptr // VAs
	free                 []uint16
	pend                 map[uint16]*inflight
	nextAvail            uint16
	lastUsed             uint16
	drained              uint32 // lastUsed for moved (atomic)
	notifyMu             sync.Mutex
	doCount, doNs, doMax uint64 // Do latency (watchdog diagnostics)
	cond                 *sync.Cond
}

// Queue sets up virtqueue idx with at most size entries (a power of two).
func (d *Device) Queue(idx uint16, size uint16) (*Queue, error) {
	d.w32(regQueueSel, uint32(idx))
	if d.r32(regQueueReady) != 0 {
		return nil, fmt.Errorf("virtio: queue %d already in use", idx)
	}
	max := d.r32(regQueueNumMax)
	if max == 0 {
		return nil, fmt.Errorf("virtio: queue %d not available", idx)
	}
	if uint32(size) > max {
		size = uint16(max)
	}
	if size > 256 {
		size = 256 // 16*256 B descriptors fit one page
	}
	for size&(size-1) != 0 {
		size &= size - 1
	}
	q := &Queue{d: d, idx: idx, size: size, pend: map[uint16]*inflight{}}
	q.cond = sync.NewCond(&q.notifyMu)
	var pas [3]uintptr
	for i, p := range []*uintptr{&q.desc, &q.avail, &q.used} {
		pa, va := shim.DMAAlloc()
		if pa == 0 {
			return nil, errors.New("virtio: out of DMA memory")
		}
		pas[i], *p = pa, va
	}
	for i := uint16(0); i < size; i++ {
		q.free = append(q.free, i)
	}
	d.w32(regQueueNum, uint32(size))
	for i, reg := range []uintptr{regQueueDescLo, regQueueDriverLo, regQueueDeviceLo} {
		d.w32(reg, uint32(pas[i]))
		d.w32(reg+4, uint32(uint64(pas[i])>>32))
	}
	d.w32(regQueueReady, 1)
	if d.r32(regQueueReady) != 1 {
		return nil, fmt.Errorf("virtio: queue %d cannot be enabled", idx)
	}
	d.queues = append(d.queues, q)
	return q, nil
}

func put16(va uintptr, v uint16) { *(*uint16)(unsafe.Pointer(va)) = v }
func get16(va uintptr) uint16    { return *(*uint16)(unsafe.Pointer(va)) }
func put32(va uintptr, v uint32) { *(*uint32)(unsafe.Pointer(va)) = v }
func get32(va uintptr) uint32    { return *(*uint32)(unsafe.Pointer(va)) }
func put64(va uintptr, v uint64) { *(*uint64)(unsafe.Pointer(va)) = v }

// doSpin is how long Do watches the ring before it sleeps.
const doSpin = 50 * time.Microsecond

// moved reports whether the device has completed requests since the last
// drain. A hint without the lock: drain decides.
func (q *Queue) moved() bool {
	return get16(q.used+2) != uint16(atomic.LoadUint32(&q.drained))
}

// Do submits a descriptor chain and waits for its completion (or timeout).
// It returns the number of bytes the device reports written.
func (q *Queue) Do(bufs []Buf, timeout time.Duration) (uint32, error) {
	start := time.Now()
	done, err := q.Submit(bufs)
	if err != nil {
		return 0, err
	}
	defer func() {
		ns := uint64(time.Since(start))
		q.d.mu.Lock()
		q.doCount++
		q.doNs += ns
		if ns > q.doMax {
			q.doMax = ns
		}
		q.d.mu.Unlock()
	}()
	// Most requests end sooner than the interrupt and the wake-up of this
	// goroutine take: watch the used ring first (M13). The interrupt still
	// comes and finds the ring drained.
	for end := start.Add(doSpin); time.Now().Before(end); {
		shim.Barrier()
		if q.moved() {
			if err := q.drain(); err != nil {
				q.d.reset(err)
			}
			select {
			case r := <-done:
				return r.n, r.err
			default: // another request's
			}
		}
	}
	for {
		select {
		case r := <-done:
			return r.n, r.err
		case <-time.After(timeout):
		}
		// Past the deadline: re-check the rings (a lost interrupt), then
		// the device itself. Only a device that says it failed is reset.
		if err := q.drain(); err != nil {
			q.d.reset(err)
		}
		if st := q.d.r32(regStatus); st&statusNeedsReset != 0 || st&statusDriverOK == 0 {
			q.d.reset(ErrTimeout)
		}
		q.d.mu.Lock()
		q.d.slow++
		q.d.mu.Unlock()
	}
}

// SlowRequests counts deadlines that passed while the device stayed healthy.
func (d *Device) SlowRequests() uint64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.slow
}

// Submit queues a descriptor chain; the channel receives its completion.
func (q *Queue) Submit(bufs []Buf) (<-chan result, error) { return q.submit(bufs, nil, 0) }

func (q *Queue) submit(bufs []Buf, ordered chan Completion, token int) (<-chan result, error) {
	if len(bufs) == 0 || len(bufs) > int(q.size) {
		return nil, errors.New("virtio: bad chain length")
	}
	q.notifyMu.Lock()
	for len(q.free) < len(bufs) {
		q.d.mu.Lock()
		broken := q.d.broken
		q.d.mu.Unlock()
		if broken {
			q.notifyMu.Unlock()
			return nil, ErrBroken
		}
		q.cond.Wait() // ring full: wait for completions
	}
	q.d.mu.Lock()
	if q.d.broken {
		q.d.mu.Unlock()
		q.notifyMu.Unlock()
		return nil, ErrBroken
	}
	q.d.mu.Unlock()
	ids := q.free[len(q.free)-len(bufs):]
	q.free = q.free[:len(q.free)-len(bufs)]
	var writable uint32
	for i, b := range bufs {
		dv := q.desc + uintptr(ids[i])*16
		put64(dv, uint64(b.PA))
		put32(dv+8, b.Len)
		flags := uint16(0)
		if b.Write {
			flags |= descWrite
			writable += b.Len
		}
		next := uint16(0)
		if i+1 < len(bufs) {
			flags |= descNext
			next = ids[i+1]
		}
		put16(dv+12, flags)
		put16(dv+14, next)
	}
	head := ids[0]
	in := &inflight{done: make(chan result, 1), writable: writable, ordered: ordered, token: token}
	q.pend[head] = in
	put16(q.avail+4+uintptr(q.nextAvail%q.size)*2, head)
	q.nextAvail++
	shim.Barrier() // ring entry before the index the device reads
	put16(q.avail+2, q.nextAvail)
	shim.Barrier()
	q.d.w32(regQueueNotify, uint32(q.idx))
	q.notifyMu.Unlock()
	return in.done, nil
}

// drain consumes the used ring; a malformed entry is a device error.
func (q *Queue) drain() error {
	q.notifyMu.Lock()
	defer q.notifyMu.Unlock()
	shim.Barrier()
	used := get16(q.used + 2)
	shim.Barrier() // the index before the entries it covers
	if uint16(used-q.lastUsed) > q.size {
		return fmt.Errorf("%w: used index jumped %d -> %d", ErrDevice, q.lastUsed, used)
	}
	defer func() { atomic.StoreUint32(&q.drained, uint32(q.lastUsed)) }()
	for q.lastUsed != used {
		e := q.used + 4 + uintptr(q.lastUsed%q.size)*8
		id, n := get32(e), get32(e+4)
		q.lastUsed++
		if id >= uint32(q.size) {
			return fmt.Errorf("%w: used id %d out of range", ErrDevice, id)
		}
		in := q.pend[uint16(id)]
		if in == nil {
			return fmt.Errorf("%w: used id %d not in flight", ErrDevice, id)
		}
		if n > in.writable {
			return fmt.Errorf("%w: device wrote %d > %d bytes", ErrDevice, n, in.writable)
		}
		delete(q.pend, uint16(id))
		for c := uint16(id); ; { // return the chain's descriptors
			dv := q.desc + uintptr(c)*16
			q.free = append(q.free, c)
			if get16(dv+12)&descNext == 0 {
				break
			}
			c = get16(dv + 14)
			if c >= q.size {
				return fmt.Errorf("%w: descriptor chain corrupted", ErrDevice)
			}
		}
		if in.ordered != nil {
			in.ordered <- Completion{Token: in.token, N: n} // buffered: never blocks the drain
		} else {
			in.done <- result{n: n}
		}
		q.cond.Broadcast()
	}
	return nil
}

func (q *Queue) failAll(err error) {
	for id, in := range q.pend {
		if in.ordered != nil {
			in.ordered <- Completion{Token: in.token, Err: err}
		} else {
			in.done <- result{err: err}
		}
		delete(q.pend, id)
	}
	q.cond.Broadcast()
}

// Find returns the devices with the given virtio device id.
func Find(id uint32) []shim.Dev {
	var out []shim.Dev
	for _, d := range shim.Devices() {
		if d.ID == id {
			out = append(out, d)
		}
	}
	return out
}

// SubmitOrdered queues a chain whose completion goes to ch (which must have
// room for every request submitted this way) in the order the device
// completes them: receive paths need the used-ring order preserved.
func (q *Queue) SubmitOrdered(bufs []Buf, ch chan Completion, token int) error {
	_, err := q.submit(bufs, ch, token)
	return err
}

var registry struct {
	sync.Mutex
	devs []*Device
}

// DumpState describes every open device and queue for a hang report (the
// kernel watchdog). It takes no driver lock, so it works while a driver is
// stuck holding one; the values are a racy but useful snapshot.
func DumpState() string {
	registry.Lock()
	devs := append([]*Device(nil), registry.devs...)
	registry.Unlock()
	var b strings.Builder
	for _, d := range devs {
		fmt.Fprintf(&b, "[virtio] dev pa=%#x id=%d status=%#x events=%d broken=%v slow=%d poll(wake=%d timeout=%d changed=%d)\n",
			d.Info.PA, d.Info.ID, d.r32(regStatus), *(*uint32)(unsafe.Pointer(d.events)), d.broken, d.slow, d.pollWakes, d.pollTimeouts, d.pollChanged)
		for _, q := range d.queues {
			heads := make([]uint16, 0, 8)
			for h := range q.pend {
				if len(heads) < 8 {
					heads = append(heads, h)
				}
			}
			if q.doCount > 0 {
				fmt.Fprintf(&b, "[virtio]   q%d do: n=%d avg=%dus max=%dus\n", q.idx, q.doCount, q.doNs/q.doCount/1000, q.doMax/1000)
			}
			fmt.Fprintf(&b, "[virtio]   q%d size=%d avail_idx=%d next_avail=%d used_idx=%d last_used=%d pend=%d free=%d avail_flags=%#x used_flags=%#x heads=%v\n",
				q.idx, q.size, get16(q.avail+2), q.nextAvail, get16(q.used+2), q.lastUsed, len(q.pend), len(q.free), get16(q.avail), get16(q.used), heads)
		}
	}
	return b.String()
}
