// Package hda drives sound controllers of the High Definition Audio kind,
// written from Intel's specification (revision 1.0a): the sound of nearly
// every PC. It plays on speakers and headphones, records from a microphone,
// and switches when something is plugged in. It uses no interrupts: the
// position of the card is read by the clock, by the mixer in kernel/linux.
//
// Tried on QEMU's controllers and codecs only. Not there: sound over HDMI
// and DisplayPort, digital plugs, more than two channels, microphones that
// hang on another chip than the codec (many newer notebooks), and what some
// codecs want besides the standard.
package hda

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"sync"
	"time"
	"unsafe"

	"cookie/arch"
	"cookie/kernel/linux"
	"cookie/shim"
)

// Version is this driver's own: a change to it needs a new one
// (scripts/driver-versions.sh, CHANGELOG.md).
const Version = "0.1.0"

const (
	regCaps, regCtl, regWake, regState    = 0x00, 0x08, 0x0c, 0x0e
	regIntCtl                             = 0x20
	regCORBLow, regCORBHigh               = 0x40, 0x44
	regCORBWrite, regCORBRead             = 0x48, 0x4a
	regCORBCtl, regCORBSize               = 0x4c, 0x4e
	regRIRBLow, regRIRBHigh, regRIRBWrite = 0x50, 0x54, 0x58
	regRIRBCount, regRIRBCtl, regRIRBSts  = 0x5a, 0x5c, 0x5d
	regRIRBSize, regDMALow                = 0x5e, 0x70
	regStreams, streamSize                = 0x80, 0x20
	sCtl, sSts, sPos, sLen, sLast, sFmt   = 0x00, 0x03, 0x04, 0x08, 0x0c, 0x12
	sListLow, sListHigh                   = 0x18, 0x1c
	streamReset, streamRun                = 1 << 0, 1 << 1
	format                                = 0x0011 // 48000 Hz, 16 bits, two channels
	ringPages                             = 16
	pageSize                              = shim.PageSize
	wideAddress                           = 1 << 0
	answerTime                            = 200 * time.Millisecond
	lookEvery                             = 500 * time.Millisecond // for plugs
)

// (for the tests)
var (
	dmaAlloc = shim.DMAAlloc
	dmaRun   = shim.DMARun
)

type card struct {
	name       string
	log        io.Writer
	reg        uintptr
	wide       bool
	mu         sync.Mutex // the command rings
	corb, rirb uintptr
	corbN      uint32
	rirbN      uint32
	rirbAt     uint32
	codec      *codec
	plan       plan
	play, rec  *stream

	poke     chan struct{}
	want     sync.Mutex // what the programs set: below
	volume   [2]int
	on       bool
	gain     [2]int
	recOn    bool
	plugged  bool // headphones
	micThere bool
	changed  func(string)
}

func (c *card) rd8(r uintptr) uint8      { return arch.MMIORead8(c.reg + r) }
func (c *card) rd16(r uintptr) uint16    { return arch.MMIORead16(c.reg + r) }
func (c *card) rd32(r uintptr) uint32    { return arch.MMIORead32(c.reg + r) }
func (c *card) wr8(r uintptr, v uint8)   { arch.MMIOWrite8(c.reg+r, v) }
func (c *card) wr16(r uintptr, v uint16) { arch.MMIOWrite16(c.reg+r, v) }
func (c *card) wr32(r uintptr, v uint32) { arch.MMIOWrite32(c.reg+r, v) }
func (c *card) logf(f string, a ...any) {
	fmt.Fprintf(c.log, "[sound] %s: "+f+"\n", append([]any{c.name}, a...)...)
}
func word(va uintptr) *uint32 { return (*uint32)(unsafe.Pointer(va)) }
func until(d time.Duration, f func() bool) bool {
	for t := time.Now(); !f(); time.Sleep(50 * time.Microsecond) {
		if time.Since(t) > d {
			return f()
		}
	}
	return true
}

// Attach starts the machine's controllers and gives the first that a speaker
// or a plug hangs on to the kernel. That of a graphics card has only HDMI.
func Attach(k *linux.Kernel, log io.Writer) {
	taken := false
	for _, d := range shim.PCIDevices() {
		if d.Class>>8 != 0x0403 {
			continue
		}
		k.UseDriver("hda", Version)
		c := &card{name: d.Name(), log: log, on: true, recOn: true, poke: make(chan struct{}, 1)}
		if d.Vendor == 0x1022 || d.Vendor == 0x1002 { // AMD: see what the processor has in its caches
			d.SetConfig8(0x42, 0x07, 0x02)
		}
		reg, size, ok := d.Map(0)
		if err := c.start(reg, size, ok, d.Master); err != nil {
			c.logf("%v", err)
			continue
		}
		if c.codec == nil {
			c.logf("nothing here that we can play on (HDMI is not supported)")
			continue
		}
		if taken {
			c.logf("a second sound card: not used")
			continue
		}
		taken = true
		s := c.describe()
		s.Path = append([]string{"pci0000:00"}, d.Path()...)
		c.changed = k.SoundChanged
		k.AttachSound(s)
		go c.watch()
	}
}

func (c *card) start(reg, size uintptr, ok bool, master func()) error {
	if !ok || size < regStreams {
		return errors.New("no registers")
	}
	c.reg = reg
	master()
	c.wr32(regCtl, 0)
	if !until(100*time.Millisecond, func() bool { return c.rd32(regCtl)&1 == 0 }) {
		return errors.New("does not reset")
	}
	time.Sleep(time.Millisecond)
	c.wr32(regCtl, 1)
	if !until(100*time.Millisecond, func() bool { return c.rd32(regCtl)&1 != 0 }) {
		return errors.New("does not come out of reset")
	}
	time.Sleep(2 * time.Millisecond) // codecs have 521 us to say that they are there
	caps := c.rd16(regCaps)
	outs, ins, both := int(caps>>12), int(caps>>8&15), int(caps>>3&31)
	if caps == 0xffff || uintptr(regStreams+(outs+ins+both)*streamSize) > size {
		return fmt.Errorf("strange registers (%04x)", caps)
	}
	c.wide = caps&wideAddress != 0
	c.wr32(regIntCtl, 0)
	c.wr32(regDMALow, 0)
	if err := c.rings(); err != nil {
		return err
	}
	there := c.rd16(regState)
	for a := uint32(0); a < 15; a++ {
		if there>>a&1 == 0 {
			continue
		}
		co, err := readCodec(func(node uint8, verb, payload uint32) (uint32, error) { return c.command(a, node, verb, payload) })
		if err != nil {
			c.logf("codec %d: %v", a, err)
			if err = c.rings(); err != nil {
				return err
			}
			continue
		}
		if co == nil {
			continue
		}
		p := co.plan()
		c.logf("codec %d %08x (%08x): %d speaker(s), %d plug(s), %d microphone(s)", a, co.vendor, co.subsys, len(p.speakers), len(p.phones), len(p.mics))
		if c.codec == nil && len(p.speakers)+len(p.phones)+len(p.mics) > 0 {
			c.codec, c.plan = co, p
		}
	}
	if c.codec == nil {
		return nil
	}
	var err error
	if len(c.plan.speakers)+len(c.plan.phones) > 0 && outs+both > 0 {
		n := ins // the outputs come after the inputs
		if c.play, err = c.stream(n, 1, outs == 0); err != nil {
			return err
		}
	}
	if len(c.plan.mics) > 0 && ins > 0 {
		if c.rec, err = c.stream(0, 2, false); err != nil {
			return err
		}
	}
	return c.setup()
}

// rings starts the two rings of commands and answers.
func (c *card) rings() error {
	c.wr8(regCORBCtl, 0)
	c.wr8(regRIRBCtl, 0)
	until(10*time.Millisecond, func() bool { return c.rd8(regCORBCtl)&2 == 0 && c.rd8(regRIRBCtl)&2 == 0 })
	if c.corb == 0 {
		pa, va := dmaAlloc()
		if pa == 0 {
			return errors.New("no memory")
		}
		if !c.wide && pa+pageSize > 1<<32 {
			return errors.New("no memory below 4 GiB, which this controller wants")
		}
		c.corb, c.rirb = va, va+2048
		c.wr32(regCORBLow, uint32(pa))
		c.wr32(regCORBHigh, uint32(uint64(pa)>>32))
		c.wr32(regRIRBLow, uint32(pa+2048))
		c.wr32(regRIRBHigh, uint32(uint64(pa)>>32))
	}
	entries := func(r uintptr) uint32 {
		v := c.rd8(r)
		for s := uint8(2); ; s-- {
			if v>>(4+s)&1 != 0 || s == 0 {
				c.wr8(r, v&^3|s)
				return []uint32{2, 16, 256}[s]
			}
		}
	}
	c.corbN, c.rirbN = entries(regCORBSize), entries(regRIRBSize)
	c.wr16(regCORBWrite, 0)
	c.wr16(regCORBRead, 1<<15) // reset; some want the bit taken back, some never show it
	until(time.Millisecond, func() bool { return c.rd16(regCORBRead)&(1<<15) != 0 })
	c.wr16(regCORBRead, 0)
	until(time.Millisecond, func() bool { return c.rd16(regCORBRead)&(1<<15) == 0 })
	c.wr16(regRIRBWrite, 1<<15)
	c.rirbAt = 0
	c.wr16(regRIRBCount, 1)
	c.wr8(regRIRBSts, 5)
	shim.Barrier()
	// The flag of an answer (bit 0) goes nowhere, as all interrupts are
	// off, but it is what says that there is one.
	c.wr8(regRIRBCtl, 3)
	c.wr8(regCORBCtl, 2)
	return nil
}

// command sends one and waits for its answer.
func (c *card) command(codec uint32, node uint8, verb, payload uint32) (uint32, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	v := codec<<28 | uint32(node)<<20
	if verb < 16 {
		v |= verb<<16 | payload&0xffff
	} else {
		v |= verb<<8 | payload&0xff
	}
	at := (uint32(c.rd16(regCORBWrite)) + 1) % c.corbN
	*word(c.corb + uintptr(at)*4) = v
	shim.Barrier()
	c.wr16(regCORBWrite, uint16(at))
	for t := time.Now(); ; {
		w := uint32(c.rd16(regRIRBWrite)) % c.rirbN
		shim.Barrier()
		for c.rirbAt != w {
			c.rirbAt = (c.rirbAt + 1) % c.rirbN
			p := c.rirb + uintptr(c.rirbAt)*8
			answer, more := *word(p), *word(p + 4)
			c.wr8(regRIRBSts, 5)
			if more&(1<<4) == 0 && more&15 == codec { // not one that nobody asked for
				return answer, nil
			}
		}
		if time.Since(t) > answerTime {
			return 0, fmt.Errorf("no answer to %08x", v)
		}
		time.Sleep(20 * time.Microsecond)
	}
}

// ---------------------------------------------------------------------------
// Streams
// ---------------------------------------------------------------------------

type stream struct {
	c     *card
	r     uintptr
	tag   uint32
	ctl   uint32
	pages [][]byte
	list  uintptr // PA of the list of pieces
}

func (c *card) stream(n int, tag uint32, output bool) (*stream, error) {
	s := &stream{c: c, r: regStreams + uintptr(n)*streamSize, tag: tag, ctl: tag << 20}
	if output { // one of those that go both ways
		s.ctl |= 1 << 19
	}
	pa, va := dmaRun(ringPages)
	list, listVA := dmaAlloc()
	if pa == 0 || list == 0 || !c.wide && (pa+ringPages*pageSize > 1<<32 || list+pageSize > 1<<32) {
		return nil, errors.New("no memory for the sound")
	}
	s.list = list
	for i := uintptr(0); i < ringPages; i++ {
		s.pages = append(s.pages, unsafe.Slice((*byte)(unsafe.Pointer(va+i*pageSize)), pageSize))
		at := uint64(pa + i*pageSize)
		for j, v := range []uint32{uint32(at), uint32(at >> 32), pageSize, 0} {
			*word(listVA + i*16 + uintptr(j)*4) = v
		}
	}
	return s, nil
}

func (s *stream) Pages() [][]byte { return s.pages }

func (s *stream) Start() error {
	c := s.c
	s.Stop()
	c.wr32(s.r+sCtl, streamReset)
	if !until(10*time.Millisecond, func() bool { return c.rd32(s.r+sCtl)&streamReset != 0 }) {
		return errors.New("the stream does not reset")
	}
	c.wr32(s.r+sCtl, 0)
	if !until(10*time.Millisecond, func() bool { return c.rd32(s.r+sCtl)&streamReset == 0 }) {
		return errors.New("the stream does not come out of reset")
	}
	c.wr32(s.r+sCtl, s.ctl)
	c.wr32(s.r+sLen, ringPages*pageSize)
	c.wr16(s.r+sLast, ringPages-1)
	c.wr16(s.r+sFmt, format)
	c.wr32(s.r+sListLow, uint32(s.list))
	c.wr32(s.r+sListHigh, uint32(uint64(s.list)>>32))
	shim.Barrier()
	c.wr32(s.r+sCtl, s.ctl|streamRun)
	return nil
}

func (s *stream) Stop() {
	s.c.wr32(s.r+sCtl, s.ctl)
	until(10*time.Millisecond, func() bool { return s.c.rd32(s.r+sCtl)&streamRun == 0 })
}

func (s *stream) Pos() int { return int(s.c.rd32(s.r+sPos)%(ringPages*pageSize)) / 4 }

// ---------------------------------------------------------------------------
// The codec
// ---------------------------------------------------------------------------

func (c *card) outputs() []*route { return slices.Concat(c.plan.speakers, c.plan.phones) }

// setup opens all routes. All converters get the same stream; which pin is
// on says where it is heard.
func (c *card) setup() error {
	co := c.codec
	for _, r := range c.outputs() {
		co.open(r)
		co.cmd(r.from().id, setStream, 1<<4)
		co.cmd(r.from().id, setFormat, format)
		c.volume = [2]int{int(r.amp() & 0x7f), int(r.amp() & 0x7f)}
	}
	if l := c.outputs(); len(l) > 0 { // two thirds of what the first can do
		n := int(ampSteps(l[0].amp())) * 2 / 3
		c.volume = [2]int{n, n}
	}
	if len(c.plan.mics) > 0 {
		r := c.plan.mics[0]
		co.cmd(r.to().id, setStream, 2<<4)
		co.cmd(r.to().id, setFormat, format)
		n := int(ampSteps(r.amp())) * 2 / 3
		c.gain = [2]int{n, n}
	}
	c.look()
	c.apply()
	return co.err
}

// there: something is plugged into a pin, as far as it can tell.
func (c *card) there(w *widget) bool {
	return !w.detects() || c.codec.cmd(w.id, getPinSense, 0)>>31 != 0
}

// look sees what is plugged in; true: something else than before.
func (c *card) look() bool {
	plugged, mic := false, false
	for _, r := range c.plan.phones {
		plugged = plugged || r.to().detects() && c.there(r.to())
	}
	for _, r := range c.plan.mics {
		mic = mic || r.from().detects() && c.there(r.from())
	}
	c.want.Lock()
	defer c.want.Unlock()
	if plugged == c.plugged && mic == c.micThere {
		return false
	}
	c.plugged, c.micThere = plugged, mic
	return true
}

// apply gives the codec what is wanted.
func (c *card) apply() {
	c.want.Lock()
	volume, on, gain, recOn, plugged, mic := c.volume, c.on, c.gain, c.recOn, c.plugged, c.micThere
	c.want.Unlock()
	co := c.codec
	all := c.outputs()
	for i, r := range all {
		speaker := i < len(c.plan.speakers)
		co.enable(r.to(), true, !(speaker && plugged) && (on || r.mute))
		if r.vol == nil {
			continue
		}
		most := int(ampSteps(all[0].amp()))
		for ch, v := range volume {
			n := int(ampSteps(r.amp()))
			if most > 0 {
				n = (v*n + most/2) / most
			}
			co.level(r.vol, r.volIn, r.volAt, 2>>ch, uint32(n), !on)
		}
	}
	if len(c.plan.mics) == 0 {
		return
	}
	pick := c.plan.mics[len(c.plan.mics)-1]
	for _, r := range c.plan.mics {
		if mic && r.from().detects() && c.there(r.from()) {
			pick = r
			break
		}
	}
	for _, r := range c.plan.mics {
		co.enable(r.from(), false, r == pick)
	}
	co.open(pick)
	if pick.vol != nil {
		for ch, v := range gain {
			co.level(pick.vol, pick.volIn, pick.volAt, 2>>ch, uint32(min(v, int(ampSteps(pick.amp())))), !recOn)
		}
	}
}

// watch does what the programs ask for, and looks at the plugs.
func (c *card) watch() {
	detects := slices.ContainsFunc(c.outputs(), func(r *route) bool { return r.to().detects() }) ||
		slices.ContainsFunc(c.plan.mics, func(r *route) bool { return r.from().detects() })
	for {
		var tick <-chan time.Time
		if detects {
			tick = time.After(lookEvery)
		}
		select {
		case <-c.poke:
			c.apply()
		case <-tick:
			if c.look() {
				c.apply()
				c.changed("Headphone Jack")
				c.changed("Mic Jack")
			}
		}
		if err := c.codec.err; err != nil { // a command got lost: once more from the beginning
			c.logf("%v", err)
			c.codec.err = nil
			c.mu.Lock()
			err = c.rings()
			c.mu.Unlock()
			if err != nil {
				return
			}
			time.Sleep(time.Second)
		}
	}
}

// ---------------------------------------------------------------------------
// The mixer's elements
// ---------------------------------------------------------------------------

// decibels is the scale of an amplifier, in ALSA's form: the least, and the
// step, in hundredths; the lowest is not silence.
func decibels(a uint32) []uint32 {
	step := (a>>16&0x7f + 1) * 25
	least := -int32(a&0x7f) * int32(step)
	return []uint32{1, 8, uint32(least), step}
}

func (c *card) describe() linux.SoundCard {
	names := map[uint32]string{0x1af4: "QEMU", 0x10ec: "Realtek", 0x14f1: "Conexant", 0x1013: "Cirrus Logic", 0x111d: "IDT", 0x1106: "VIA", 0x11d4: "Analog Devices", 0x8086: "Intel"}
	maker := names[c.codec.vendor>>16]
	if maker == "" {
		maker = "Unknown"
	}
	name := fmt.Sprintf("%s %04X", maker, c.codec.vendor&0xffff)
	s := linux.SoundCard{ID: "Generic", Driver: "HDA-Cookie", Name: "HD Audio", Long: "HD Audio at " + c.name + ", " + name, Mixer: name,
		Components: fmt.Sprintf("HDA:%08x,%08x", c.codec.vendor, c.codec.subsys), PCM: name + " Analog"}
	if c.play != nil {
		s.Play = c.play
	}
	if c.rec != nil {
		s.Capture = c.rec
	}
	get := func(f func() []int) func() []int {
		return func() []int { c.want.Lock(); defer c.want.Unlock(); return f() }
	}
	set := func(f func(v []int)) func([]int) {
		return func(v []int) {
			c.want.Lock()
			f(v)
			c.want.Unlock()
			select {
			case c.poke <- struct{}{}:
			default:
			}
		}
	}
	number := func(b bool) int { return map[bool]int{true: 1}[b] }
	add := func(name string, count, most int, tlv []uint32, g func() []int, st func([]int)) {
		s.Controls = append(s.Controls, &linux.SoundControl{Name: name, Count: count, Max: most, Bool: most == 1 && tlv == nil, TLV: tlv, Get: get(g), Set: set(st)})
	}
	if l := c.outputs(); c.play != nil {
		if a := l[0].amp(); a != 0 {
			add("Master Playback Volume", 2, int(ampSteps(a)), decibels(a), func() []int { return c.volume[:] }, func(v []int) { copy(c.volume[:], v) })
		}
		add("Master Playback Switch", 1, 1, nil, func() []int { return []int{number(c.on)} }, func(v []int) { c.on = v[0] != 0 })
	}
	if c.rec != nil {
		if a := c.plan.mics[0].amp(); a != 0 {
			add("Capture Volume", 2, int(ampSteps(a)), decibels(a), func() []int { return c.gain[:] }, func(v []int) { copy(c.gain[:], v) })
		}
		add("Capture Switch", 1, 1, nil, func() []int { return []int{number(c.recOn)} }, func(v []int) { c.recOn = v[0] != 0 })
	}
	jack := func(name string, v *bool) {
		s.Controls = append(s.Controls, &linux.SoundControl{Name: name, Card: true, Bool: true, Count: 1, Max: 1, Get: get(func() []int { return []int{number(*v)} })})
	}
	if slices.ContainsFunc(c.plan.phones, func(r *route) bool { return r.to().detects() }) {
		jack("Headphone Jack", &c.plugged)
	}
	if slices.ContainsFunc(c.plan.mics, func(r *route) bool { return r.from().detects() }) {
		jack("Mic Jack", &c.micThere)
	}
	return s
}
