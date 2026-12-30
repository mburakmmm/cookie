package usb

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math/bits"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf16"
	"unsafe"

	"cookie/shim"
)

func load(p *uint32) uint32      { return atomic.LoadUint32(p) }
func put64(va uintptr, v uint64) { *(*uint64)(unsafe.Pointer(va)) = v }
func put32(va uintptr, v uint32) { *(*uint32)(unsafe.Pointer(va)) = v }
func page(va uintptr) []byte     { return unsafe.Slice((*byte)(unsafe.Pointer(va)), shim.PageSize) }

const (
	reqStatus, reqClear, reqSet, reqDescriptor, reqConfigure = 0, 1, 3, 6, 9
	descDevice, descConfig, descString, descInterface        = 1, 2, 3, 4
	descEndpoint, descCompanion                              = 5, 0x30

	dirIn                    = 0x80
	epControl, epBulk, epInt = 0, 2, 3
)

// Device is one that has an address.
type Device struct {
	h        *Host
	slot     int
	path     string // where it is plugged in: controller-port.port...
	rootPort int
	route    uint32
	depth    int
	speed    int
	parent   *Device // the hub it is on; nil: the controller
	port     int     // of the hub
	tt       *Device // the hub that translates for a slow device, and its port
	ttPort   int

	Vendor, Product, Release uint16
	Class                    uint8
	Maker, Name, Serial      string
	Interfaces               []Interface
	lang                     uint16 // of its texts
	desc                     []byte // the device descriptor
	forget                   func() // /sys/devices

	ctxPA, inPA, inVA, bufPA, bufVA uintptr
	eps                             [32]*endpoint // by context index
	ctl                             sync.Mutex    // one control transfer at a time
	cfg                             sync.Mutex    // the input context
	gone                            chan struct{}
	once                            sync.Once
	onGone                          []func()
}

// Interface is one of the device's functions, in one of its settings.
type Interface struct {
	Number, Class, Sub, Proto uint8
	Setting                   uint8  // 0: as it starts
	Extra                     []byte // the descriptors of its class
	Endpoints                 []Endpoint
}

// Endpoint as its descriptors say.
type Endpoint struct {
	Address, Kind uint8
	MaxPacket     int
	Interval      uint8
	Burst         uint8 // packets in one go, less one
}

type result struct {
	n    int
	err  error
	next uint64 // after an error: where the endpoint goes on
}

// transfer is one descriptor on an endpoint's ring.
type transfer struct {
	first, count int
	lens         []int
	control      bool
	short        int // of a control transfer: the length that came; -1: all
	done         func(result)
}

type endpoint struct {
	d    *Device
	id   int // context index
	addr uint8
	kind uint8
	r    ring
	mps  int
	pend []*transfer // guarded by the host's lock
	mu   sync.Mutex  // one user at a time
	iso  *isoStream  // instead of pend
}

// event: the host's lock is held.
func (ep *endpoint) event(e trb) {
	if ep.iso != nil {
		ep.iso.event(e)
		return
	}
	i, ok := ep.r.index(e.ptr)
	if !ok {
		return
	}
	for k, t := range ep.pend {
		at := i - t.first
		if at < 0 {
			at += ringLen - 1
		}
		if at >= t.count {
			continue
		}
		left, cc := int(e.status&0xffffff), e.status>>24
		n := 0
		for _, l := range t.lens[:at] {
			n += l
		}
		n += max(t.lens[at]-left, 0)
		if t.control && cc == ccShort && at < t.count-1 {
			t.short = n
			return // the status stage follows
		}
		ep.pend = append(ep.pend[:k:k], ep.pend[k+1:]...)
		if t.control && t.short >= 0 {
			n = t.short
		}
		switch cc {
		case ccSuccess, ccShort:
			t.done(result{n: n})
		case ccStall:
			t.done(result{n: n, err: ErrStall, next: ep.r.after(t.first, t.count)})
		default:
			t.done(result{n: n, err: fmt.Errorf("usb: transfer failed with code %d", cc), next: ep.r.after(t.first, t.count)})
		}
		return
	}
}

// submit queues blocks as one transfer. done is called with the host's lock
// held.
func (ep *endpoint) submit(blocks []trb, lens []int, control bool, done func(result)) (*transfer, error) {
	h := ep.d.h
	h.mu.Lock()
	if ep.d.isGone() || h.dead {
		h.mu.Unlock()
		return nil, ErrGone
	}
	t := &transfer{count: len(blocks), lens: lens, control: control, short: -1, done: done}
	for i, b := range blocks {
		at := ep.r.put(b)
		if i == 0 {
			t.first = at
		}
	}
	ep.pend = append(ep.pend, t)
	h.mu.Unlock()
	shim.Barrier()
	h.wr(h.bell+uintptr(ep.d.slot)*4, uint32(ep.id))
	return t, nil
}

// do is submit and the wait for it.
func (ep *endpoint) do(blocks []trb, lens []int, control bool, limit time.Duration) (int, error) {
	c := make(chan result, 1)
	t, err := ep.submit(blocks, lens, control, func(r result) { c <- r })
	if err != nil {
		return 0, err
	}
	tm := time.NewTimer(limit)
	defer tm.Stop()
	var r result
	select {
	case r = <-c:
	case <-tm.C:
		ep.d.h.command(cmdStopEP, 0, uint32(ep.d.slot)<<24|uint32(ep.id)<<16)
		ep.drop(t)
		select {
		case r = <-c: // (it came at the last moment, or stopping said how far it was)
		default:
		}
		if r.err != nil || r.n == 0 {
			r = result{err: ErrTimeout}
		}
		ep.d.h.command(cmdSetDequeue, ep.r.next(), uint32(ep.d.slot)<<24|uint32(ep.id)<<16)
		return r.n, r.err
	}
	if r.err != nil && !errors.Is(r.err, ErrGone) {
		ep.restart(r.next)
	}
	return r.n, r.err
}

func (ep *endpoint) drop(t *transfer) {
	ep.d.h.mu.Lock()
	for i, p := range ep.pend {
		if p == t {
			ep.pend = append(ep.pend[:i:i], ep.pend[i+1:]...)
			break
		}
	}
	ep.d.h.mu.Unlock()
}

// restart readies the controller's side of an endpoint that halted; next is
// what the failed transfer left.
func (ep *endpoint) restart(next uint64) {
	at := uint32(ep.d.slot)<<24 | uint32(ep.id)<<16
	ep.d.h.command(cmdResetEP, 0, at)
	ep.d.h.command(cmdSetDequeue, next, at)
}

func (d *Device) isGone() bool {
	select {
	case <-d.gone:
		return true
	default:
		return false
	}
}

// Gone is closed when the device is unplugged.
func (d *Device) Gone() <-chan struct{} { return d.gone }

// Path says where it is plugged in.
func (d *Device) Path() string { return d.path }

// Control runs a control transfer; data goes by the direction in typ.
func (d *Device) Control(typ, req uint8, value, index uint16, data []byte) (int, error) {
	if len(data) > shim.PageSize {
		return 0, errors.New("usb: control transfer too long")
	}
	d.ctl.Lock()
	defer d.ctl.Unlock()
	n := len(data)
	setup := trb{uint64(typ) | uint64(req)<<8 | uint64(value)<<16 | uint64(index)<<32 | uint64(n)<<48, 8, trbSetup<<10 | trbIDT}
	in := typ&dirIn != 0
	blocks, lens := []trb{setup}, []int{0}
	status := uint32(trbStatus<<10 | trbIOC | trbIn)
	if n > 0 {
		c := uint32(trbData<<10 | trbISP)
		if in {
			setup.ctrl |= 3 << 16
			c |= trbIn
			status &^= trbIn
		} else {
			setup.ctrl |= 2 << 16
			copy(page(d.bufVA), data)
		}
		blocks[0] = setup
		blocks, lens = append(blocks, trb{uint64(d.bufPA), uint32(n), c}), append(lens, n)
	}
	blocks, lens = append(blocks, trb{0, 0, status}), append(lens, 0)
	got, err := d.eps[1].do(blocks, lens, true, 5*time.Second)
	if err == nil && in {
		copy(data[:got], page(d.bufVA))
	}
	return got, err
}

// Buf is memory of a transfer: at most a page, and not across one's end.
type Buf struct {
	PA  uintptr
	Len int
}

// Transfer moves the buffers through a bulk or interrupt endpoint. An
// endpoint that halted works again after ClearHalt.
func (d *Device) Transfer(addr uint8, bufs []Buf, limit time.Duration) (int, error) {
	ep := d.endpoint(addr)
	if ep == nil {
		return 0, errors.New("usb: no such endpoint")
	}
	ep.mu.Lock()
	defer ep.mu.Unlock()
	blocks, lens := ep.blocks(bufs)
	return ep.do(blocks, lens, false, limit)
}

func (ep *endpoint) blocks(bufs []Buf) (blocks []trb, lens []int) {
	left := 0
	for _, b := range bufs {
		left += b.Len
	}
	for i, b := range bufs {
		left -= b.Len
		c := uint32(trbNormal<<10 | trbISP)
		if i < len(bufs)-1 {
			c |= trbChain
		} else {
			c |= trbIOC
		}
		blocks = append(blocks, trb{uint64(b.PA), uint32(b.Len) | uint32(min((left+ep.mps-1)/ep.mps, 31))<<17, c})
		lens = append(lens, b.Len)
	}
	return
}

func dci(addr uint8) int {
	i := int(addr&15) * 2
	if addr&dirIn != 0 {
		i++
	}
	return i
}

func (d *Device) endpoint(addr uint8) *endpoint {
	if addr&15 == 0 {
		return nil
	}
	return d.eps[dci(addr)]
}

// ClearHalt makes an endpoint that stalled start anew.
func (d *Device) ClearHalt(addr uint8) error {
	_, err := d.Control(0x02, reqClear, 0, uint16(addr), nil)
	return err
}

// Listen reads an interrupt or bulk endpoint until the device goes, with up
// to n transfers of size bytes under way: handle gets each, in order, on a
// goroutine of its own, and does not keep it.
func (d *Device) Listen(addr uint8, size, n int, handle func([]byte)) error {
	ep := d.endpoint(addr)
	if ep == nil || size <= 0 || size > 16*shim.PageSize || n > 16 {
		return errors.New("usb: no such endpoint")
	}
	type piece struct {
		bufs []Buf
		vas  []uintptr
	}
	parts, ok := make([]piece, n), true
	free := func() {
		for _, p := range parts {
			for _, b := range p.bufs {
				shim.DMAFree(b.PA)
			}
		}
	}
	for i := range parts {
		for left := size; left > 0 && ok; left -= shim.PageSize {
			pa, va := shim.DMAAlloc()
			if ok = pa != 0; ok {
				parts[i].bufs = append(parts[i].bufs, Buf{pa, min(left, shim.PageSize)})
				parts[i].vas = append(parts[i].vas, va)
			}
		}
	}
	if !ok {
		free()
		return errors.New("usb: out of memory")
	}
	type report struct {
		i int
		result
	}
	done := make(chan report, n)
	post := func(i int) error {
		b, l := ep.blocks(parts[i].bufs)
		_, err := ep.submit(b, l, false, func(r result) { done <- report{i, r} })
		return err
	}
	for i := 0; i < n; i++ {
		if err := post(i); err != nil {
			break
		}
	}
	d.whenGone(free)
	go func() {
		bad, whole := 0, make([]byte, 0, size)
		for {
			var r report
			select {
			case r = <-done:
			case <-d.gone:
				return
			}
			if r.err == nil {
				bad, whole = 0, whole[:0]
				for k, left := 0, min(r.n, size); left > 0; k++ {
					l := min(left, shim.PageSize)
					whole = append(whole, page(parts[r.i].vas[k])[:l]...)
					left -= l
				}
				handle(whole)
			} else {
				if bad++; bad > 8 {
					d.h.logf("%s: endpoint %#x: %v; given up", d.path, addr, r.err)
					return
				}
				time.Sleep(10 * time.Millisecond)
				d.goOn(ep, r.result)
			}
			if post(r.i) != nil {
				return
			}
		}
	}()
	return nil
}

// goOn makes an endpoint work again after a transfer that failed.
func (d *Device) goOn(ep *endpoint, r result) {
	ep.restart(r.next)
	if errors.Is(r.err, ErrStall) {
		d.ClearHalt(ep.addr)
	}
	d.h.wr(d.h.bell+uintptr(d.slot)*4, uint32(ep.id))
}

// whenGone runs f once the controller no longer touches the device's memory.
func (d *Device) whenGone(f func()) {
	d.h.mu.Lock()
	d.onGone = append(d.onGone, f)
	d.h.mu.Unlock()
}

// fail ends everything under way.
func (d *Device) fail() {
	d.once.Do(func() {
		d.h.mu.Lock()
		close(d.gone)
		for _, ep := range d.eps {
			if ep != nil {
				p := ep.pend
				ep.pend = nil
				for _, t := range p {
					t.done(result{err: ErrGone})
				}
			}
		}
		d.h.mu.Unlock()
	})
}

// remove takes a device away that was unplugged.
func (d *Device) remove() {
	d.fail()
	d.h.logf("%s: gone", d.path)
	if d.forget != nil {
		d.forget()
	}
	d.release()
}

func (d *Device) release() {
	if d.slot != 0 {
		if _, err := d.h.command(cmdDisableSlot, 0, uint32(d.slot)<<24); err != nil {
			return // the controller may still use the memory: it stays
		}
	}
	d.h.mu.Lock()
	if d.slot != 0 {
		d.h.slots[d.slot] = nil
		put64(d.h.dcbaa+uintptr(d.slot)*8, 0)
	}
	l := d.onGone
	d.onGone = nil
	d.h.mu.Unlock()
	for _, f := range l {
		f()
	}
	for _, ep := range d.eps {
		if ep != nil {
			ep.r.free()
		}
	}
	for _, p := range []*uintptr{&d.ctxPA, &d.inPA, &d.bufPA} {
		if *p != 0 {
			shim.DMAFree(*p)
			*p = 0
		}
	}
}

// in is context i of the input context (0: control, 1: slot, then the
// endpoints).
func (d *Device) in(i int) uintptr { return d.inVA + uintptr(i)*d.h.ctxSize }

func (d *Device) slotContext(entries int) {
	s := d.in(1)
	put32(s, d.route|uint32(d.speed)<<20|uint32(entries)<<27)
	put32(s+4, uint32(d.rootPort)<<16)
	if d.tt != nil {
		put32(s+8, uint32(d.tt.slot)|uint32(d.ttPort)<<8)
	}
}

func (d *Device) epContext(ep *endpoint, e Endpoint) {
	c := d.in(ep.id + 1)
	typ, burst := uint32(e.Kind), uint32(e.Burst)
	if e.Address&dirIn != 0 || e.Kind == epControl {
		typ += 4
	}
	if d.speed == speedHigh && e.Kind&1 != 0 { // (interrupt and isochronous)
		burst = uint32(e.MaxPacket >> 11 & 3)
	}
	mps := uint32(ep.mps)
	interval, average := uint32(0), uint32(3072)
	tries := uint32(3)
	switch {
	case e.Kind&1 != 0:
		if d.speed >= speedHigh || e.Kind == epIso {
			interval = uint32(min(max(int(e.Interval), 1), 16) - 1)
			if d.speed < speedHigh { // in milliseconds
				interval += 3
			}
		} else {
			interval = uint32(min(max(bits.Len(uint(max(e.Interval, 1)))+2, 3), 10))
		}
		average = mps
		if e.Kind == epIso { // what gets lost is not asked for again
			tries, average = 0, uint32(e.payload(d.speed))
		}
	case e.Kind == epControl:
		average = 8
	}
	put32(c, interval<<16)
	put32(c+4, tries<<1|typ<<3|burst<<8|mps<<16)
	put64(c+8, ep.r.next())
	esit := uint32(0)
	if e.Kind&1 != 0 {
		esit = mps * (burst + 1)
	}
	put32(c+16, average|esit<<16)
}

func (d *Device) inputCommand(cmd uint32, add uint32) error { return d.input(cmd, 0, add) }

func (d *Device) input(cmd, drop, add uint32) error {
	put32(d.inVA, drop)
	put32(d.inVA+4, add)
	shim.Barrier()
	_, err := d.h.command(cmd, uint64(d.inPA), uint32(d.slot)<<24)
	return err
}

// attach gives a new device an address, reads what it is and looks for its
// drivers. reset readies its port and says its speed.
func (h *Host) attach(d *Device, reset func() (int, error)) (*Device, error) {
	d.gone = make(chan struct{})
	h.resetMu.Lock()
	err := d.address(reset)
	h.resetMu.Unlock()
	if err == nil {
		err = d.describe()
	}
	if err != nil {
		d.fail()
		d.release()
		return nil, err
	}
	h.logf("%s: %04x:%04x %q %q speed %d", d.path, d.Vendor, d.Product, d.Maker, d.Name, d.speed)
	if h.found != nil {
		d.forget = h.found(d)
	}
	for i := range d.Interfaces {
		f := &d.Interfaces[i]
		if f.Setting != 0 {
			continue
		}
		if f.Class == classHub {
			err = startHub(d, f)
		} else if h.drivers == nil || !h.drivers(d, f) {
			h.logf("%s: no driver for interface %d, class %02x%02x%02x", d.path, f.Number, f.Class, f.Sub, f.Proto)
		}
		if err != nil {
			h.logf("%s: %v", d.path, err)
		}
	}
	return d, nil
}

func (d *Device) address(reset func() (int, error)) (err error) {
	h := d.h
	if d.speed, err = reset(); err != nil {
		return err
	}
	if p := d.parent; p != nil && d.speed < speedHigh {
		if p.speed == speedHigh {
			d.tt, d.ttPort = p, d.port
		} else {
			d.tt, d.ttPort = p.tt, p.ttPort
		}
	}
	var ctxVA uintptr
	d.ctxPA, ctxVA = shim.DMAAlloc()
	d.inPA, d.inVA = shim.DMAAlloc()
	d.bufPA, d.bufVA = shim.DMAAlloc()
	_ = ctxVA
	ep := &endpoint{d: d, id: 1}
	if !ep.r.init() || d.ctxPA == 0 || d.inPA == 0 || d.bufPA == 0 {
		return errors.New("usb: out of memory")
	}
	d.eps[1] = ep
	switch d.speed {
	case speedLow, speedFull:
		ep.mps = 8
	case speedHigh:
		ep.mps = 64
	default:
		ep.mps = 512
	}
	if d.slot, err = h.command(cmdEnableSlot, 0, 0); err != nil {
		d.slot = 0
		return err
	}
	h.mu.Lock()
	h.slots[d.slot] = d
	h.mu.Unlock()
	put64(h.dcbaa+uintptr(d.slot)*8, uint64(d.ctxPA))
	d.slotContext(1)
	d.epContext(ep, Endpoint{Kind: epControl})
	if err = d.inputCommand(cmdAddress, 3); err != nil {
		return fmt.Errorf("no address: %w", err)
	}
	time.Sleep(10 * time.Millisecond)
	if d.speed == speedFull { // it says how long its packets are
		b := make([]byte, 8)
		if _, err = d.Control(dirIn, reqDescriptor, descDevice<<8, 0, b); err != nil {
			return err
		}
		if m := int(b[7]); m != ep.mps && (m == 16 || m == 32 || m == 64) {
			ep.mps = m
			d.epContext(ep, Endpoint{Kind: epControl})
			return d.inputCommand(cmdEvaluate, 2)
		}
	}
	return nil
}

func (d *Device) str(i uint8, lang uint16) string {
	if i == 0 {
		return ""
	}
	b := make([]byte, 255)
	n, err := d.Control(dirIn, reqDescriptor, descString<<8|uint16(i), lang, b)
	if err != nil || n < 2 || b[1] != descString {
		return ""
	}
	var u []uint16
	for o := 2; o+1 < min(n, int(b[0])); o += 2 {
		u = append(u, binary.LittleEndian.Uint16(b[o:]))
	}
	return string(utf16.Decode(u))
}

// describe reads the descriptors and switches the first configuration on.
func (d *Device) describe() error {
	b := make([]byte, 18)
	if n, err := d.Control(dirIn, reqDescriptor, descDevice<<8, 0, b); err != nil || n < 18 {
		return fmt.Errorf("no device descriptor: %d bytes, %v", n, err)
	}
	le := binary.LittleEndian
	d.desc = b
	d.Vendor, d.Product, d.Release, d.Class = le.Uint16(b[8:]), le.Uint16(b[10:]), le.Uint16(b[12:]), b[4]
	lang := make([]byte, 4)
	if n, err := d.Control(dirIn, reqDescriptor, descString<<8, 0, lang); err == nil && n == 4 {
		l := le.Uint16(lang[2:])
		d.lang = l
		d.Maker, d.Name, d.Serial = d.str(b[14], l), d.str(b[15], l), d.str(b[16], l)
	}
	// The first configuration, unless only another one has something to drive.
	var value uint8
	for i := uint16(0); i < min(max(uint16(b[17]), 1), 8); i++ {
		head := make([]byte, 9)
		if n, err := d.Control(dirIn, reqDescriptor, descConfig<<8|i, 0, head); err != nil || n < 9 {
			if i > 0 {
				break
			}
			return fmt.Errorf("no configuration: %d bytes, %v", n, err)
		}
		conf := make([]byte, min(max(int(le.Uint16(head[2:])), 9), shim.PageSize))
		n, err := d.Control(dirIn, reqDescriptor, descConfig<<8|i, 0, conf)
		if err != nil {
			if i > 0 {
				break
			}
			return err
		}
		fs := parseConfig(conf[:n])
		if i == 0 || known(fs) {
			d.Interfaces, value = fs, head[5]
		}
		if known(fs) {
			break
		}
	}

	// Every endpoint, then the device's own switch.
	add, last := uint32(1), 1
	_, data := findNet(d.Interfaces)
	for i := range d.Interfaces {
		f := &d.Interfaces[i]
		if f.Setting != 0 && f != data {
			continue
		}
		for _, e := range f.Endpoints {
			i := dci(e.Address)
			if e.Kind != epBulk && e.Kind != epInt || i < 2 || d.eps[i] != nil || e.MaxPacket&0x7ff == 0 {
				continue
			}
			ep := &endpoint{d: d, id: i, addr: e.Address, kind: e.Kind, mps: e.MaxPacket & 0x7ff}
			if !ep.r.init() {
				return errors.New("usb: out of memory")
			}
			d.h.mu.Lock()
			d.eps[i] = ep
			d.h.mu.Unlock()
			d.epContext(ep, e)
			add, last = add|1<<i, max(last, i)
		}
	}
	d.slotContext(last)
	if err := d.inputCommand(cmdConfigure, add); err != nil {
		return err
	}
	_, err := d.Control(0, reqConfigure, uint16(value), 0, nil)
	return err
}

// known: there is a driver for one of these interfaces.
func known(fs []Interface) bool {
	for i := range fs {
		if f := &fs[i]; f.Setting == 0 && (f.Class == classHub || f.Class == classHID || isStorage(f)) {
			return true
		}
	}
	ctl, _ := findNet(fs)
	return ctl != nil
}

func isStorage(f *Interface) bool { return f.Class == classStorage && f.Sub == 6 && f.Proto == 0x50 }

// parseConfig reads a configuration's descriptors, whatever they hold.
func parseConfig(b []byte) (out []Interface) {
	var f *Interface
	for len(b) >= 2 && int(b[0]) >= 2 && int(b[0]) <= len(b) {
		c := b[:b[0]]
		b = b[b[0]:]
		switch {
		case c[1] == descInterface && len(c) >= 9:
			out = append(out, Interface{Number: c[2], Setting: c[3], Class: c[5], Sub: c[6], Proto: c[7]})
			f = &out[len(out)-1]
		case f == nil:
		case c[1] == descEndpoint && len(c) >= 7:
			f.Endpoints = append(f.Endpoints, Endpoint{Address: c[2] & 0x8f, Kind: c[3] & 3, MaxPacket: int(c[4]) | int(c[5])<<8, Interval: c[6]})
		case c[1] == descCompanion && len(c) >= 6 && len(f.Endpoints) > 0:
			f.Endpoints[len(f.Endpoints)-1].Burst = min(c[2], 15)
		default:
			f.Extra = append(f.Extra, c...)
		}
	}
	return
}
