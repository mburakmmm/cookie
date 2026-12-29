package linux

import (
	"fmt"
	"math/bits"
	"time"
)

// /dev/input/eventN: Linux's evdev interface over an input device. The
// filtering (unchanged keys, zero motion, unknown codes), key repeat and
// packet rules are those of Linux's input core.

// InputDevice describes the driver below (virtio.Input).
type InputDevice struct {
	Name, Phys, Uniq string
	ID               [4]uint16
	Props            []byte
	Bits             map[int][]byte
	Abs              map[int][5]int32 // min, max, fuzz, flat, resolution
	// Status sends a LED change to the device (may block).
	Status func(typ, code uint16, value int32) error
	// Rate, if there is one: the device repeats keys by itself (events of
	// value 2). It returns the nearest delay and period (ms) it can do;
	// Status then gets a change as (EV_REP, delay, period).
	Rate func(delay, period uint32) (uint32, uint32)
	// Keys, if there is one, is EVIOCGKEYCODE's table: scan code to key.
	Keys   []uint16
	NoUniq bool // the device has no place for a serial number
}

const (
	inputMajor     = 13
	evSyn          = 0
	evKey          = 1
	evRel          = 2
	evAbs          = 3
	evMsc          = 4
	evSw           = 5
	evLed          = 0x11
	evSnd          = 0x12
	evRep          = 0x14
	evFF           = 0x15
	synDropped     = 3
	inputEventSize = 24
	evdevQueue     = 1024 // events waiting for one client

	absMTSlot, absMTFirst, absMTLast = 0x2f, 0x30, 0x3d
	absMTTracking                    = 0x39
)

// inputMax: the highest code of each event type.
var inputMax = map[int]int{0: 0x1f, evKey: 0x2ff, evRel: 0x0f, evAbs: 0x3f, evMsc: 7, evSw: 0x10, evLed: 0x0f, evSnd: 7, evRep: 1, evFF: 0x7f}

type inputDev struct {
	k       *Kernel
	n       int
	d       InputDevice
	bits    map[int][]byte
	state   map[int][]byte // EV_KEY, EV_SW, EV_LED, EV_SND
	abs     [0x40]int32
	slots   [][absMTLast - absMTFirst + 1]int32 // what each finger's axes are
	slot    int                                 // the one that is spoken of; abs has the one the clients know of
	limit   int                                 // events of a packet
	clients map[*evdevFile]bool
	grab    *evdevFile
	packet  []inputEvent // since the last SYN_REPORT
	rep     [2]uint32    // delay, period (ms)
	repKey  int
	gone    bool
	rateSet bool // the device does not know yet
	repTm   *time.Timer
	status  chan inputEvent
}

type inputEvent struct {
	real, mono time.Duration
	typ, code  uint16
	value      int32
}

type evdevFile struct {
	d       *inputDev
	f       *openFile
	q       []inputEvent
	clock   int
	revoked bool
}

func bitSet(b []byte, i int) bool { return i>>3 < len(b) && b[i>>3]>>(i&7)&1 != 0 }

func setBit(b []byte, i int, on bool) {
	if on {
		b[i>>3] |= 1 << (i & 7)
	} else {
		b[i>>3] &^= 1 << (i & 7)
	}
}

// AddInput registers an input device as the next /dev/input/eventN and
// returns the function that takes its events, in order.
func (k *Kernel) AddInput(d InputDevice) func(typ, code uint16, value int32) {
	emit, _ := k.AddInputDevice(d)
	return emit
}

// AddInputDevice is AddInput for a device that can be unplugged: remove
// takes it away. The number is the lowest free one.
func (k *Kernel) AddInputDevice(d InputDevice) (emit func(typ, code uint16, value int32), remove func()) {
	k.mu.Lock()
	defer k.mu.Unlock()
	i := &inputDev{k: k, d: d, bits: map[int][]byte{}, state: map[int][]byte{}, clients: map[*evdevFile]bool{}, status: make(chan inputEvent, 64), repKey: -1}
	types := make([]byte, 8)
	setBit(types, evSyn, true)
	for t, b := range d.Bits {
		if m, ok := inputMax[t]; ok && t != 0 {
			full := make([]byte, (m/64+1)*8)
			copy(full, b)
			i.bits[t] = full
			setBit(types, t, true)
		}
	}
	mt := 0
	for a := range d.Abs {
		if a >= absMTFirst && a <= absMTLast {
			mt++
		}
	}
	if m, ok := d.Abs[absMTSlot]; ok && m[1] >= 0 && m[1] < 256 {
		d.Abs[absMTTracking] = [5]int32{1: 0xffff} // (whatever the device says)
		i.slots = make([][absMTLast - absMTFirst + 1]int32, m[1]+1)
		for n := range i.slots {
			i.slots[n][absMTTracking-absMTFirst] = -1
		}
	}
	i.limit = 8 + len(d.Abs) - mt + mt*max(len(i.slots), 1) + ones(i.bits[evRel])
	if i.bits[evRep] != nil {
		i.rep = [2]uint32{250, 33}
	}
	i.bits[0] = types
	for _, t := range []int{evKey, evSw, evLed, evSnd} {
		i.state[t] = make([]byte, (inputMax[t]/64+1)*8)
	}
	for i.n < len(k.inputs) && k.inputs[i.n] != nil {
		i.n++
	}
	if i.n == len(k.inputs) {
		k.inputs = append(k.inputs, nil)
	}
	k.inputs[i.n] = i
	if k.devTm != nil {
		k.inputNode(k.devTm.root, i)
	}
	go func() {
		for e := range i.status {
			d.Status(e.typ, e.code, e.value)
		}
	}()
	fmt.Fprintf(k.log, "[linux] input: %s as event%d\n", d.Name, i.n)
	return func(typ, code uint16, value int32) {
		k.mu.Lock()
		defer k.mu.Unlock()
		if !i.gone {
			i.eventLocked(typ, code, value)
		}
	}, i.remove
}

func (k *Kernel) inputNode(d *inode, in *inputDev) {
	i := k.fs.newInode(sIFCHR|0600, 0, 0)
	i.rdev = inputMajor<<8 | uint32(64+in.n)
	k.fs.link(k.devDir(d, "input"), fmt.Sprintf("event%d", in.n), i)
}

// remove: who has it open reads ENODEV from now on.
func (i *inputDev) remove() {
	k := i.k
	k.mu.Lock()
	defer k.mu.Unlock()
	if i.gone {
		return
	}
	i.gone = true
	if i.repTm != nil {
		i.repTm.Stop()
	}
	i.repKey = -1
	close(i.status)
	k.inputs[i.n] = nil
	if k.devTm != nil {
		if d := k.devTm.root.ents["input"]; d != nil && d.ents[fmt.Sprintf("event%d", i.n)] != nil {
			k.fs.unlink(d, fmt.Sprintf("event%d", i.n))
		}
	}
	for c := range i.clients {
		c.revoked, c.q = true, nil
		k.fileChangedLocked(c.f)
	}
}

// eventLocked is input_handle_event.
func (i *inputDev) eventLocked(typ, code uint16, value int32) {
	if i.k.sleep.by != nil && wakes(typ, code, value) {
		i.k.wakeLocked(i.d.Name)
	}
	t, c := int(typ), int(code)
	if t == evSyn {
		if c == 0 && len(i.packet) > 0 {
			i.add(typ, code, value)
			i.flush()
		}
		return
	}
	if i.bits[t] == nil || t != evRep && !bitSet(i.bits[t], c) || c > inputMax[t] {
		return
	}
	switch t {
	case evKey:
		if value != 2 { // 2: repeat
			if bitSet(i.state[t], c) == (value != 0) {
				return
			}
			setBit(i.state[t], c, value != 0)
			i.repeat(c, value != 0)
		}
	case evSw, evLed, evSnd:
		if bitSet(i.state[t], c) == (value != 0) {
			return
		}
		setBit(i.state[t], c, value != 0)
		if t != evSw && i.d.Status != nil {
			select {
			case i.status <- inputEvent{typ: typ, code: code, value: value}:
			default: // the device does not keep up
			}
		}
	case evRel:
		if value == 0 {
			return
		}
	case evAbs:
		if c == absMTSlot && i.slots != nil { // told only with something about the finger
			if value >= 0 && int(value) < len(i.slots) {
				i.slot = int(value)
			}
			return
		}
		if c >= absMTFirst && c <= absMTLast {
			if i.slots == nil {
				break // each packet tells all fingers
			}
			at := &i.slots[i.slot][c-absMTFirst]
			if *at == value {
				return
			}
			*at = value
			if i.abs[absMTSlot] != int32(i.slot) {
				i.abs[absMTSlot] = int32(i.slot)
				i.add(evAbs, absMTSlot, int32(i.slot))
			}
			break
		}
		if i.abs[c] == value {
			return
		}
		i.abs[c] = value
	case evRep:
		if value < 0 || uint32(value) == i.rep[c] {
			return
		}
		i.rep[c] = uint32(value)
		i.rateSet = i.d.Rate != nil
	}
	i.add(typ, code, value)
}

func (i *inputDev) add(typ, code uint16, value int32) {
	i.packet = append(i.packet, inputEvent{typ: typ, code: code, value: value})
	if len(i.packet) >= i.limit && typ != evSyn { // no report in sight: Linux's limit
		i.packet = append(i.packet, inputEvent{value: 1})
		i.flush()
	}
}

func ones(b []byte) (n int) {
	for _, v := range b {
		n += bits.OnesCount8(v)
	}
	return
}

// rate rounds a rate just set to what the device can do and sends it.
func (i *inputDev) rate() {
	if !i.rateSet {
		return
	}
	i.rateSet = false
	i.rep[0], i.rep[1] = i.d.Rate(i.rep[0], i.rep[1])
	select {
	case i.status <- inputEvent{typ: evRep, code: uint16(i.rep[0]), value: int32(i.rep[1])}:
	default:
	}
}

func (i *inputDev) flush() {
	real, mono := time.Duration(wallNow().UnixNano()), time.Since(bootTime)
	for n := range i.packet {
		i.packet[n].real, i.packet[n].mono = real, mono
	}
	for c := range i.clients {
		if i.grab != nil && i.grab != c || c.revoked {
			continue
		}
		if len(c.q)+len(i.packet) > evdevQueue { // the client lost events: it reads the state anew
			c.q = append(c.q[:0], inputEvent{real: real, mono: mono, code: synDropped})
		}
		c.q = append(c.q, i.packet...)
		i.k.fileChangedLocked(c.f)
	}
	i.packet = i.packet[:0]
}

// repeat starts or stops the software key repeat.
func (i *inputDev) repeat(key int, down bool) {
	if !down {
		if i.repKey == key {
			i.repKey = -1
			i.repTm.Stop()
		}
		return
	}
	if i.repKey >= 0 {
		i.repTm.Stop()
		i.repKey = -1
	}
	if i.d.Rate != nil || i.rep[0] == 0 || i.rep[1] == 0 || i.bits[evRep] == nil {
		return
	}
	i.repKey = key
	var tm *time.Timer
	tm = time.AfterFunc(time.Duration(i.rep[0])*time.Millisecond, func() {
		i.k.mu.Lock()
		defer i.k.mu.Unlock()
		if i.repKey != key || i.repTm != tm {
			return
		}
		i.add(evKey, uint16(key), 2)
		i.add(evSyn, 0, 1)
		i.flush()
		if i.rep[1] != 0 {
			tm.Reset(time.Duration(i.rep[1]) * time.Millisecond)
		}
	})
	i.repTm = tm
}

func (i *inputDev) open(f *openFile) (chardev, int64) {
	c := &evdevFile{d: i, f: f}
	i.clients[c] = true
	return c, 0
}

func (c *evdevFile) closeFile(k *Kernel) {
	delete(c.d.clients, c)
	if c.d.grab == c {
		c.d.grab = nil
	}
}

func (c *evdevFile) seekable() bool { return false }
func (c *evdevFile) ready() uint32 {
	if c.revoked {
		return epollHup | epollErr
	}
	r := uint32(epollOut)
	if len(c.q) > 0 {
		r |= epollIn
	}
	return r
}

func (c *evdevFile) read(k *Kernel, t *Thread, f *openFile, buf, n uint64) int64 {
	if n != 0 && n < inputEventSize {
		return -EINVAL
	}
	for {
		if c.revoked {
			return -ENODEV
		}
		if len(c.q) > 0 || n == 0 {
			break
		}
		if f.flags&oNonblock != 0 {
			return -EAGAIN
		}
		if woken, _ := k.blockLocked(t, k.fdChange, -1); !woken {
			return k.restartOrEINTR(t, true)
		}
	}
	m := min(int(min(n, 1<<20)/inputEventSize), len(c.q))
	b := make([]byte, m*inputEventSize)
	for i, e := range c.q[:m] {
		at := e.real
		if c.clock != 0 {
			at = e.mono
		}
		o := b[i*inputEventSize:]
		put64(o, uint64(at/time.Second))
		put64(o[8:], uint64(at%time.Second/time.Microsecond))
		put16(o[16:], e.typ)
		put16(o[18:], e.code)
		put32(o[20:], uint32(e.value))
	}
	if m > 0 && k.copyOutLocked(t.p, buf, b) != nil {
		return -EFAULT
	}
	c.q = c.q[m:]
	return int64(len(b))
}

// write injects events, as on Linux: LEDs reach the device.
func (c *evdevFile) write(k *Kernel, t *Thread, f *openFile, buf, n uint64) int64 {
	if n != 0 && n < inputEventSize {
		return -EINVAL
	}
	if c.revoked {
		return -ENODEV
	}
	done := uint64(0)
	for ; done+inputEventSize <= n && done < 1<<16; done += inputEventSize {
		var b [inputEventSize]byte
		if k.copyInLocked(t.p, buf+done, b[:]) != nil {
			return -EFAULT
		}
		if c.d.grab == nil || c.d.grab == c {
			c.d.eventLocked(uint16(le32(b[16:])), uint16(le32(b[16:])>>16), int32(le32(b[20:])))
		}
	}
	c.d.rate()
	return int64(done)
}

func (c *evdevFile) ioctl(k *Kernel, t *Thread, f *openFile, cmd uint32, arg uint64) int64 {
	d := c.d
	if c.revoked {
		return -ENODEV
	}
	if cmd>>8&0xff != 'E' {
		return -EINVAL
	}
	nr, size, dir := int(cmd&0xff), int(cmd>>16&0x3fff), cmd>>30
	out := func(b []byte) int64 { // as many bytes as the caller has room for
		b = b[:min(len(b), size)]
		if k.copyOutLocked(t.p, arg, b) != nil {
			return -EFAULT
		}
		return int64(len(b))
	}
	fixed := func(b []byte) int64 {
		if k.copyOutLocked(t.p, arg, b) != nil {
			return -EFAULT
		}
		return 0
	}
	str := func(s string) int64 {
		return out(append([]byte(s), 0))
	}
	switch cmd { // fixed size
	case 0x80044501: // EVIOCGVERSION
		return fixed([]byte{1, 0, 1, 0})
	case 0x80084502: // EVIOCGID
		var b [8]byte
		for i, v := range d.d.ID {
			put16(b[2*i:], v)
		}
		return fixed(b[:])
	case 0x80084503, 0x40084503: // EVIOCGREP, EVIOCSREP
		if d.bits[evRep] == nil {
			return -ENOSYS
		}
		var b [8]byte
		if dir == 2 {
			put32(b[:], d.rep[0])
			put32(b[4:], d.rep[1])
			return fixed(b[:])
		}
		if k.copyInLocked(t.p, arg, b[:]) != nil {
			return -EFAULT
		}
		d.eventLocked(evRep, 0, int32(le32(b[:])))
		d.eventLocked(evRep, 1, int32(le32(b[4:])))
		d.rate()
		return 0
	case 0x80084504: // EVIOCGKEYCODE
		var b [8]byte
		if k.copyInLocked(t.p, arg, b[:]) != nil {
			return -EFAULT
		}
		scan := le32(b[:])
		if uint64(scan) >= uint64(len(d.d.Keys)) {
			return -EINVAL
		}
		put32(b[4:], uint32(d.d.Keys[scan]))
		return fixed(b[:])
	case 0x40044590: // EVIOCGRAB
		if arg != 0 {
			if d.grab != nil {
				return -EBUSY
			}
			d.grab = c
			return 0
		}
		if d.grab != c {
			return -EINVAL
		}
		d.grab = nil
		return 0
	case 0x40044591: // EVIOCREVOKE
		if arg != 0 {
			return -EINVAL
		}
		c.revoked, c.q = true, nil
		if d.grab == c {
			d.grab = nil
		}
		k.fileChangedLocked(c.f)
		return 0
	case 0x400445a0: // EVIOCSCLOCKID
		var b [4]byte
		if k.copyInLocked(t.p, arg, b[:]) != nil {
			return -EFAULT
		}
		switch clk := int(le32(b[:])); clk {
		case 0, 1, 7: // REALTIME, MONOTONIC, BOOTTIME (no suspend: the same)
			if clk != c.clock {
				c.clock, c.q = clk, nil
			}
			return 0
		}
		return -EINVAL
	}
	if dir != 2 {
		return -EINVAL
	}
	switch {
	case nr == 0x06:
		return str(d.d.Name)
	case nr == 0x07:
		return str(d.d.Phys)
	case nr == 0x08:
		if d.d.NoUniq {
			return -ENOENT
		}
		return str(d.d.Uniq)
	case nr == 0x09:
		b := make([]byte, 8)
		copy(b, d.d.Props)
		return out(b)
	case nr == 0x0a: // EVIOCGMTSLOTS: an axis, of every finger
		var b [4]byte
		if k.copyInLocked(t.p, arg, b[:]) != nil {
			return -EFAULT
		}
		c := le32(b[:])
		if d.slots == nil || c < absMTFirst || c > absMTLast {
			return -EINVAL
		}
		v := make([]byte, 4*max(min(len(d.slots), size/4-1), 0))
		for n := 0; n < len(v)/4; n++ {
			put32(v[4*n:], uint32(d.slots[n][c-absMTFirst]))
		}
		if k.copyOutLocked(t.p, arg+4, v) != nil {
			return -EFAULT
		}
		return 0
	case nr >= 0x18 && nr <= 0x1b: // EVIOCGKEY, GLED, GSND, GSW
		typ := []int{evKey, evLed, evSnd, evSw}[nr-0x18]
		if r := out(d.state[typ]); r < 0 {
			return r
		}
		q := c.q[:0]   // what is still queued of this type is in the state already
		empty := false // (a report at the front stays)
		for _, e := range c.q {
			report := e.typ == evSyn && e.code == 0
			if int(e.typ) == typ || report && empty {
				continue
			}
			q = append(q, e)
			empty = report
		}
		c.q = q
		return int64(min(size, len(d.state[typ])))
	case nr >= 0x20 && nr < 0x40: // EVIOCGBIT
		typ := nr - 0x20
		m, ok := inputMax[typ]
		if !ok || typ == evRep {
			return -EINVAL
		}
		b := d.bits[typ]
		if b == nil {
			b = make([]byte, (m/64+1)*8)
		}
		return out(b)
	case nr >= 0x40 && nr < 0x80: // EVIOCGABS
		if d.bits[evAbs] == nil {
			return -EINVAL
		}
		var b [24]byte
		put32(b[:], uint32(d.abs[nr-0x40]))
		for i, v := range d.d.Abs[nr-0x40] {
			put32(b[4+4*i:], uint32(v))
		}
		return min(out(b[:]), 0)
	}
	return -EINVAL
}
