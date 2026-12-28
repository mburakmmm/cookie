package usb

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"

	"cookie/kernel/linux"
	"cookie/shim"
)

// Network adapters of the standard classes (USB CDC): ECM, one Ethernet
// frame in each transfer, and NCM, several in a block (NCM 1.0, 16-bit
// format). Adapters and telephones that speak RNDIS or a maker's own
// protocol are not driven.

const (
	classComm, classData   = 2, 0x0a
	subECM, subNCM         = 6, 0x0d
	netFrameMax            = 1514
	ncmMost                = 16 << 10 // bytes in a block that comes
	packetFilter           = 0x0e     // for us, broadcast, multicast: all of them
	reqSetFilter           = 0x43
	reqNTBParams           = 0x80
	reqNTBSize             = 0x86
	noteLink, noteSpeed    = 0x00, 0x2a
	ncmHeader, ncmPointers = 0x484d434e, 0x304d434e // "NCMH", "NCM0"
)

// function is what the driver needs of a device (for the tests: *Device).
type function interface {
	Control(typ, req uint8, value, index uint16, data []byte) (int, error)
	Listen(addr uint8, size, n int, handle func([]byte)) error
	Writer(addr uint8, size, n int) (func(p []byte) error, error)
	SetInterface(number, setting uint8) error
	Text(i uint8) string
}

// netCard is one adapter.
type netCard struct {
	d       function
	name    string
	log     func(string, ...any)
	ctl     uint8 // interface numbers
	data    uint8
	setting uint8
	in, out Endpoint
	note    Endpoint
	mac     [6]byte
	ncm     bool
	// NCM: what it says of the blocks it takes.
	most, div, rem, align int
	seq                   uint16
	mu                    sync.Mutex
	queue                 chan []byte
	gone                  <-chan struct{}
	nic                   interface {
		Input([]byte)
		Carrier(bool, int, string)
	}
	on    bool
	speed int
}

// findNet looks for an adapter among the device's interfaces.
func findNet(fs []Interface) (ctl, data *Interface) {
	for i := range fs {
		c := &fs[i]
		if c.Setting != 0 || c.Class != classComm || c.Sub != subECM && c.Sub != subNCM {
			continue
		}
		want := -1
		for x := c.Extra; len(x) >= 2 && x[0] >= 2 && int(x[0]) <= len(x); x = x[x[0]:] {
			if x[1] == 0x24 && x[0] >= 5 && x[2] == 6 { // union: this interface and that of the data
				want = int(x[4])
			}
		}
		for k := range fs {
			if f := &fs[k]; int(f.Number) == want && f.Class == classData && len(f.Endpoints) >= 2 {
				return c, f
			}
		}
	}
	return nil, nil
}

func newNet(d function, ctl, data *Interface) (*netCard, error) {
	c := &netCard{d: d, ctl: ctl.Number, data: data.Number, setting: data.Setting, ncm: ctl.Sub == subNCM, queue: make(chan []byte, 64), on: true}
	for x := ctl.Extra; len(x) >= 2 && x[0] >= 2 && int(x[0]) <= len(x); x = x[x[0]:] {
		if x[1] == 0x24 && x[0] >= 13 && x[2] == 0x0f { // Ethernet: its address is a text
			b, err := hex.DecodeString(strings.TrimSpace(d.Text(x[3])))
			if err != nil || len(b) != 6 || b[0]&1 != 0 || [6]byte(b) == [6]byte{} {
				return nil, fmt.Errorf("usb: network adapter without a valid address (%q)", d.Text(x[3]))
			}
			c.mac = [6]byte(b)
		}
	}
	if c.mac == [6]byte{} {
		return nil, errors.New("usb: network adapter without an address")
	}
	for _, e := range data.Endpoints {
		if e.Kind == epBulk && e.Address&dirIn != 0 {
			c.in = e
		} else if e.Kind == epBulk {
			c.out = e
		}
	}
	for _, e := range ctl.Endpoints {
		if e.Kind == epInt && e.Address&dirIn != 0 {
			c.note = e
		}
	}
	if c.in.Address == 0 || c.out.Address == 0 {
		return nil, errors.New("usb: network adapter without endpoints for data")
	}
	if c.ncm {
		if err := c.parameters(); err != nil {
			return nil, err
		}
		c.on = false // it says when there is a cable
	}
	return c, nil
}

// parameters agrees on the blocks of NCM.
func (c *netCard) parameters() error {
	b := make([]byte, 28)
	n, err := c.d.Control(0xa1, reqNTBParams, 0, uint16(c.ctl), b)
	if err != nil || n < 28 {
		return fmt.Errorf("usb: NCM parameters: %d bytes, %v", n, err)
	}
	le := binary.LittleEndian
	in := le.Uint32(b[4:])
	c.most, c.div, c.rem, c.align = int(min(le.Uint32(b[16:]), ncmMost)), int(le.Uint16(b[20:])), int(le.Uint16(b[22:])), int(le.Uint16(b[24:]))
	if b[2]&1 == 0 || in < 2048 || c.most < 2048 {
		return fmt.Errorf("usb: NCM parameters make no sense: %x", b)
	}
	if c.align < 4 || c.align&(c.align-1) != 0 || c.align > 1024 {
		c.align = 4
	}
	if c.div < 1 || c.div > 1024 || c.rem >= c.div {
		c.div, c.rem = 1, 0
	}
	if in > ncmMost {
		var s [4]byte
		le.PutUint32(s[:], ncmMost)
		if _, err := c.d.Control(0x21, reqNTBSize, 0, uint16(c.ctl), s[:]); err != nil {
			return fmt.Errorf("usb: NCM block size: %w", err)
		}
	}
	return nil
}

// start opens the adapter once the kernel knows it.
func (c *netCard) start() error {
	if err := c.d.SetInterface(c.data, c.setting); err != nil {
		return fmt.Errorf("usb: network adapter: %w", err)
	}
	if _, err := c.d.Control(0x21, reqSetFilter, packetFilter, uint16(c.ctl), nil); err != nil && !errors.Is(err, ErrStall) { // (NCM need not have it)
		return fmt.Errorf("usb: packet filter: %w", err)
	}
	size := 2048
	if c.ncm {
		size = ncmMost
	}
	if err := c.d.Listen(c.in.Address, size, 8, c.receive); err != nil {
		return err
	}
	if c.note.Address != 0 {
		if err := c.d.Listen(c.note.Address, 64, 1, c.notice); err != nil {
			return err
		}
	}
	write, err := c.d.Writer(c.out.Address, max(c.most, 2048), 8)
	if err != nil {
		return err
	}
	go c.send(write)
	return nil
}

// receive takes what one transfer brought.
func (c *netCard) receive(b []byte) {
	if !c.ncm {
		if len(b) >= 14 && len(b) <= netFrameMax+4 {
			c.nic.Input(b)
		}
		return
	}
	frames(b, c.nic.Input)
}

// frames calls f with every frame of an NCM block, whatever the block holds.
func frames(b []byte, f func([]byte)) {
	le := binary.LittleEndian
	if len(b) < 12 || le.Uint32(b) != ncmHeader || le.Uint16(b[4:]) != 12 {
		return
	}
	if n := int(le.Uint16(b[8:])); n >= 12 && n < len(b) {
		b = b[:n]
	}
	at := int(le.Uint16(b[10:]))
	for tables := 0; at != 0 && tables < 32; tables++ {
		if at < 12 || at+16 > len(b) || le.Uint32(b[at:]) != ncmPointers {
			return
		}
		n := int(le.Uint16(b[at+4:]))
		if n < 16 || at+n > len(b) {
			return
		}
		for p := b[at+8 : at+n]; len(p) >= 4; p = p[4:] {
			i, l := int(le.Uint16(p)), int(le.Uint16(p[2:]))
			if i == 0 || l == 0 {
				break
			}
			if i+l <= len(b) && l >= 14 && l <= netFrameMax+4 {
				f(b[i : i+l])
			}
		}
		at = int(le.Uint16(b[at+6:]))
	}
}

// block wraps frames for NCM: as many of l as fit.
func (c *netCard) block(l [][]byte) (b []byte, n int) {
	table := 8 + 4*(len(l)+1)
	b = make([]byte, 12, c.most)
	up := func(at, div, rem int) int { return at + ((rem-at%div)+div)%div }
	var where []int
	for _, f := range l {
		at := up(len(b), c.div, c.rem)
		if up(at+len(f), c.align, 0)+table > c.most {
			break
		}
		b = append(append(b, make([]byte, at-len(b))...), f...)
		where = append(where, at, len(f))
		n++
	}
	le := binary.LittleEndian
	at := up(len(b), c.align, 0)
	b = append(b, make([]byte, at-len(b)+8+4*(n+1))...)
	le.PutUint32(b, ncmHeader)
	le.PutUint16(b[4:], 12)
	le.PutUint16(b[6:], c.seq)
	le.PutUint16(b[8:], uint16(len(b)))
	le.PutUint16(b[10:], uint16(at))
	le.PutUint32(b[at:], ncmPointers)
	le.PutUint16(b[at+4:], uint16(8+4*(n+1)))
	for i, v := range where {
		le.PutUint16(b[at+8+2*i:], uint16(v))
	}
	c.seq++
	return b, n
}

var errNetFull = errors.New("usb: the network adapter does not keep up")

// Send queues a frame; one that finds the queue full is lost.
func (c *netCard) Send(frame []byte) error {
	if len(frame) > netFrameMax {
		return errors.New("usb: frame too large")
	}
	f := append(make([]byte, 0, 60), frame...)
	for len(f) < 60 {
		f = append(f, 0)
	}
	select {
	case c.queue <- f:
		return nil
	default:
		return errNetFull
	}
}

func (c *netCard) send(write func([]byte) error) {
	fails := 0
	for {
		var l [][]byte
		select {
		case <-c.gone:
			return
		case f := <-c.queue:
			l = append(l, f)
		}
		for c.ncm && len(l) < 16 && len(c.queue) > 0 {
			l = append(l, <-c.queue)
		}
		for len(l) > 0 {
			b, n := l[0], 1
			if c.ncm {
				if b, n = c.block(l); n == 0 {
					n = 1 // (it cannot carry it)
				}
			}
			l = l[n:]
			err := write(b)
			if errors.Is(err, ErrGone) {
				return
			}
			if err != nil {
				if fails++; fails == 1 {
					c.log("%s: sending: %v", c.name, err)
				}
			} else {
				fails = 0
			}
		}
	}
}

// notice: the cable, or its speed, has changed.
func (c *netCard) notice(b []byte) {
	if len(b) < 8 || b[0] != 0xa1 {
		return
	}
	switch b[1] {
	case noteLink:
		on := b[2] != 0
		if on != c.on {
			c.on = on
			c.log("%s: %s", c.name, map[bool]string{true: "cable plugged in", false: "no cable"}[on])
		}
	case noteSpeed:
		if len(b) < 16 {
			return
		}
		c.speed = int(binary.LittleEndian.Uint32(b[8:]) / 1e6)
	default:
		return
	}
	c.nic.Carrier(c.on, c.speed, "full")
}

// startNet makes the adapter the kernel's.
func startNet(k *linux.Kernel, d *Device) error {
	ctl, data := findNet(d.Interfaces)
	if ctl == nil {
		return errors.New("usb: network adapter without its interface for data")
	}
	c, err := newNet(d, ctl, data)
	if err != nil {
		return err
	}
	c.name, c.gone, c.log = d.path, d.gone, d.h.logf
	nic := k.AddNIC(c, c.mac, linux.NICInfo{Path: d.sysPath(c.ctl), Attrs: map[string]string{
		"bInterfaceNumber": fmt.Sprintf("%02x", ctl.Number), "bInterfaceClass": fmt.Sprintf("%02x", ctl.Class),
		"bInterfaceSubClass": fmt.Sprintf("%02x", ctl.Sub), "bInterfaceProtocol": fmt.Sprintf("%02x", ctl.Proto)}})
	d.whenGone(nic.Remove)
	c.nic = nic
	if !c.on {
		nic.Carrier(false, 0, "")
	}
	d.h.logf("%s: network adapter (%s), %x", d.path, map[bool]string{true: "NCM", false: "ECM"}[c.ncm], c.mac)
	return c.start()
}

// bus is the number that Linux gives the part of the controller that d is on,
// and the number of the root port there: a controller is two buses, one for
// USB 2 and one for USB 3, each with ports of its own.
func (d *Device) bus() (bus, port int) {
	three := func(p int) bool { return p < len(d.h.usb3) && d.h.usb3[p] }
	for p := 1; p <= d.rootPort; p++ {
		if three(p) == three(d.rootPort) {
			port++
		}
	}
	bus = 2*d.h.index + 1
	if three(d.rootPort) {
		bus++
	}
	return bus, port
}

// sysPath is where Linux's /sys/devices has the interface.
func (d *Device) sysPath(number uint8) []string {
	_, ports, _ := strings.Cut(d.path, "-")
	bus, port := d.bus()
	p := []string{"pci0000:00"}
	p = append(p, d.h.sys...)
	p = append(p, fmt.Sprintf("usb%d", bus))
	l := strings.Split(ports, ".")
	l[0] = fmt.Sprint(port)
	ports = strings.Join(l, ".")
	for i := range l {
		p = append(p, fmt.Sprintf("%d-%s", bus, strings.Join(l[:i+1], ".")))
	}
	return append(p, fmt.Sprintf("%d-%s:1.%d", bus, ports, number))
}

// SetInterface chooses an alternate setting.
func (d *Device) SetInterface(number, setting uint8) error {
	_, err := d.Control(1, 11, uint16(setting), uint16(number), nil)
	return err
}

// Text is one of the device's strings.
func (d *Device) Text(i uint8) string { return d.str(i, d.lang) }

// writer sends through a bulk endpoint, with several transfers under way.
type writer struct {
	d    *Device
	ep   *endpoint
	pas  [][]uintptr // by transfer
	vas  [][]uintptr
	free chan int
	done chan sent
}

type sent struct {
	i int
	result
}

// Writer opens a bulk endpoint for transfers of up to size bytes, n at a
// time. What it returns is for one goroutine; it queues p, and reports the
// error of an earlier one.
func (d *Device) Writer(addr uint8, size, n int) (func(p []byte) error, error) {
	ep := d.endpoint(addr)
	if ep == nil || ep.kind != epBulk {
		return nil, errors.New("usb: no such endpoint")
	}
	w := &writer{d: d, ep: ep, free: make(chan int, n), done: make(chan sent, 2*n)}
	for i := range n {
		var pas, vas []uintptr
		for left := size; left > 0; left -= shim.PageSize {
			pa, va := shim.DMAAlloc()
			if pa == 0 {
				return nil, errors.New("usb: out of memory")
			}
			d.whenGone(func() { shim.DMAFree(pa) })
			pas, vas = append(pas, pa), append(vas, va)
		}
		w.pas, w.vas = append(w.pas, pas), append(w.vas, vas)
		w.free <- i
	}
	return w.write, nil
}

// slot waits for a transfer that is over.
func (w *writer) slot() (i int, err error) {
	for {
		select {
		case r := <-w.done:
			if r.err != nil && !errors.Is(r.err, ErrGone) {
				w.d.goOn(w.ep, r.result)
				err = r.err
			}
			if r.i >= 0 {
				w.free <- r.i
			}
			continue
		default:
		}
		select {
		case i = <-w.free:
			return i, err
		case r := <-w.done:
			w.done <- r // (there is room for two of each transfer)
		case <-w.d.gone:
			return 0, ErrGone
		}
	}
}

func (w *writer) write(p []byte) error {
	i, err := w.slot()
	if errors.Is(err, ErrGone) {
		return err
	}
	var bufs []Buf
	for k, pa := range w.pas[i] {
		if at := k * shim.PageSize; at < len(p) {
			bufs = append(bufs, Buf{pa, copy(page(w.vas[i][k]), p[at:])})
		}
	}
	if len(p)%w.ep.mps == 0 { // a transfer ends with a packet that is not full
		b, l := w.ep.blocks(bufs)
		if _, err := w.ep.submit(b, l, false, func(r result) {
			if r.err != nil && !errors.Is(r.err, ErrGone) {
				w.done <- sent{-1, r}
			}
		}); err != nil {
			return err
		}
		bufs = []Buf{{w.pas[i][0], 0}}
	}
	b, l := w.ep.blocks(bufs)
	if _, e := w.ep.submit(b, l, false, func(r result) { w.done <- sent{i, r} }); e != nil {
		return e
	}
	return err
}
