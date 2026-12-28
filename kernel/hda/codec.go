package hda

import (
	"slices"
)

// A codec is a graph of widgets: converters (DAC, ADC), mixers, selectors
// and the pins that the plugs and speakers hang on. What each pin is for the
// firmware has written into its default configuration.

const (
	getParam, getSelect, getConnections = 0xf00, 0xf01, 0xf02
	getPinSense, getDefault, getSubsys  = 0xf09, 0xf1c, 0xf20
	setSelect, setPower, setStream      = 0x701, 0x705, 0x706
	setPin, setEAPD, setReset           = 0x707, 0x70c, 0x7ff
	setFormat, setAmp                   = 0x2, 0x3 // with 16 bits

	parVendor, parRevision, parNodes, parFunction    = 0x00, 0x02, 0x04, 0x05
	parWidget, parPin, parInAmp, parConns, parOutAmp = 0x09, 0x0c, 0x0d, 0x0e, 0x12

	kindDAC, kindADC, kindMixer, kindSelector, kindPin = 0, 1, 2, 3, 4

	wideIn, wideOut, wideOwnAmp, widePinInfo = 1 << 1, 1 << 2, 1 << 3, 1 << 7
	wideConns, wideDigital, widePower        = 1 << 8, 1 << 9, 1 << 10

	pinDetects, pinHeadphone, pinOut, pinIn, pinEAPD = 1 << 2, 1 << 3, 1 << 4, 1 << 5, 1 << 16

	devLineOut, devSpeaker, devHeadphone, devLineIn, devMic = 0, 1, 2, 8, 10

	maxWidgets = 256
	maxDepth   = 8
)

// commander sends a command to a node of a codec and gives the answer.
type commander func(node uint8, verb uint32, payload uint32) (uint32, error)

type widget struct {
	id            uint8
	kind          uint32
	caps          uint32
	pin, config   uint32
	inAmp, outAmp uint32
	conns         []uint8
}

type codec struct {
	do      commander
	vendor  uint32
	subsys  uint32
	fg      uint8
	widgets map[uint8]*widget
	order   []uint8
	err     error // the first that a command had
}

func (c *codec) cmd(node uint8, verb, payload uint32) uint32 {
	if c.err != nil {
		return 0
	}
	v, err := c.do(node, verb, payload)
	c.err = err
	return v
}

func (c *codec) param(node uint8, p uint32) uint32 { return c.cmd(node, getParam, p) }

// read learns the graph. nil without an error: no sound function.
func readCodec(do commander) (*codec, error) {
	c := &codec{do: do, widgets: map[uint8]*widget{}}
	c.vendor = c.param(0, parVendor)
	span := func(v uint32) (uint32, uint32) { return v >> 16 & 0xff, v & 0xff }
	first, n := span(c.param(0, parNodes))
	for i := first; i < first+n && i < maxWidgets && c.fg == 0; i++ {
		if c.param(uint8(i), parFunction)&0x7f == 1 {
			c.fg = uint8(i)
		}
	}
	if c.fg == 0 || c.err != nil {
		return nil, c.err
	}
	c.cmd(c.fg, setPower, 0)
	c.subsys = c.cmd(c.fg, getSubsys, 0)
	fgIn, fgOut := c.param(c.fg, parInAmp), c.param(c.fg, parOutAmp)
	first, n = span(c.param(c.fg, parNodes))
	for i := first; i < first+n && i < maxWidgets && c.err == nil; i++ {
		w := &widget{id: uint8(i), inAmp: fgIn, outAmp: fgOut}
		w.caps = c.param(w.id, parWidget)
		w.kind = w.caps >> 20 & 15
		if w.caps&widePower != 0 {
			c.cmd(w.id, setPower, 0)
		}
		if w.kind == kindPin {
			w.pin, w.config = c.param(w.id, parPin), c.cmd(w.id, getDefault, 0)
		}
		if w.caps&wideOwnAmp != 0 {
			w.inAmp, w.outAmp = c.param(w.id, parInAmp), c.param(w.id, parOutAmp)
		}
		if w.caps&wideConns != 0 {
			w.conns = c.connections(w.id)
		}
		c.widgets[w.id] = w
		c.order = append(c.order, w.id)
	}
	return c, c.err
}

// connections lists where a widget may take its sound from. An entry with the
// top bit is the end of a range that begins with the entry before.
func (c *codec) connections(id uint8) (l []uint8) {
	v := c.param(id, parConns)
	n, bits := v&0x7f, uint32(8)
	if v&0x80 != 0 {
		bits = 16
	}
	per := 32 / bits
	for i := uint32(0); i < n && c.err == nil; i += per {
		v := c.cmd(id, getConnections, i)
		for j := uint32(0); j < per && i+j < n; j++ {
			e := v >> (j * bits) & (1<<bits - 1)
			end := e>>(bits-1) != 0
			e &= 1<<(bits-1) - 1
			if e >= maxWidgets {
				continue
			}
			if end && len(l) > 0 {
				for x := uint32(l[len(l)-1]) + 1; x < e && len(l) < maxWidgets; x++ {
					l = append(l, uint8(x))
				}
			}
			l = append(l, uint8(e))
		}
	}
	return
}

func (w *widget) device() uint32 { return w.config >> 20 & 15 }
func (w *widget) used() bool     { return w.config>>30 != 1 } // something is connected
func (w *widget) fixed() bool    { return w.config>>30 >= 2 } // built in
func (w *widget) detects() bool {
	return w.pin&pinDetects != 0 && !w.fixed() && w.config>>8&1 == 0
}

// route is a way through the graph from where sound arrives (a pin, an ADC)
// to where it comes from (a DAC, a pin); via says which connection each
// widget but the last takes.
type route struct {
	nodes []*widget
	via   []int
	vol   *widget // whose amplifier is the volume; nil: none
	volIn bool    // it is the input amplifier, of connection volAt
	volAt int
	mute  bool // it can be silent
}

func (r *route) from() *widget { return r.nodes[len(r.nodes)-1] }
func (r *route) to() *widget   { return r.nodes[0] }

// find looks for the shortest route from w to a widget that good accepts.
func (c *codec) find(w *widget, good func(*widget) bool) *route {
	type step struct {
		w    *widget
		prev *step
		via  int
		n    int
	}
	seen := map[uint8]bool{w.id: true}
	for q := []*step{{w: w}}; len(q) > 0; q = q[1:] {
		s := q[0]
		if s.prev != nil && good(s.w) {
			r := &route{}
			for x := s; x != nil; x = x.prev {
				r.nodes = append(r.nodes, x.w)
				if x.prev != nil {
					r.via = append(r.via, x.via)
				}
			}
			slices.Reverse(r.nodes)
			slices.Reverse(r.via)
			return r
		}
		if s.n >= maxDepth || s.prev != nil && s.w.kind != kindMixer && s.w.kind != kindSelector {
			continue
		}
		for i, id := range s.w.conns {
			if n := c.widgets[id]; n != nil && !seen[id] {
				seen[id] = true
				q = append(q, &step{n, s, i, s.n + 1})
			}
		}
	}
	return nil
}

func ampSteps(a uint32) uint32 { return a >> 8 & 0x7f }

// volume chooses the amplifier of the route with most steps, the nearest to
// the converter among equals.
func (r *route) volume(output bool) {
	best := uint32(0)
	try := func(w *widget, in bool, at int, a uint32) {
		if n := ampSteps(a); n > best {
			best, r.vol, r.volIn, r.volAt, r.mute = n, w, in, at, a>>31 != 0
		}
	}
	for k := range r.nodes {
		i := k
		if output { // the converter is last
			i = len(r.nodes) - 1 - k
		}
		w := r.nodes[i]
		if w.caps&wideOut != 0 {
			try(w, false, 0, w.outAmp)
		}
		if w.caps&wideIn != 0 {
			at := 0
			if i < len(r.via) {
				at = r.via[i]
			} else if w.kind != kindPin {
				continue
			}
			try(w, true, at, w.inAmp)
		}
	}
}

func (r *route) amp() uint32 {
	switch {
	case r.vol == nil:
		return 0
	case r.volIn:
		return r.vol.inAmp
	}
	return r.vol.outAmp
}

// level sets an amplifier: both channels, or one.
func (c *codec) level(w *widget, in bool, at int, channels, gain uint32, mute bool) {
	v := gain&0x7f | channels<<12
	if in {
		v |= 1<<14 | uint32(at&15)<<8
	} else {
		v |= 1 << 15
	}
	if mute {
		v |= 1 << 7
	}
	c.cmd(w.id, setAmp, v)
}

const both = 3

// open lets sound through the route: connections chosen, amplifiers at 0 dB
// and not silent, the other inputs of mixers silent.
func (c *codec) open(r *route) {
	for i, w := range r.nodes {
		via := 0
		if i < len(r.via) {
			via = r.via[i]
			if len(w.conns) > 1 && w.kind != kindMixer {
				c.cmd(w.id, setSelect, uint32(via))
			}
		}
		if w.caps&wideOut != 0 {
			c.level(w, false, 0, both, w.outAmp&0x7f, false)
		}
		if w.caps&wideIn == 0 {
			continue
		}
		if w.kind == kindMixer {
			for j := range min(len(w.conns), 16) {
				if j != via {
					c.level(w, true, j, both, 0, true)
				}
			}
		}
		if i < len(r.via) || w.kind == kindPin {
			gain := w.inAmp & 0x7f
			if w.kind == kindPin {
				gain = 0 // the boost of a microphone: none
			}
			c.level(w, true, via, both, gain, false)
		}
	}
}

// enable switches a pin.
func (c *codec) enable(w *widget, output, on bool) {
	v := uint32(0)
	switch {
	case !on:
	case !output:
		v = 0x20
		if caps := w.pin >> 8 & 0xff; w.device() == devMic { // the voltage that it wants
			switch {
			case caps&(1<<4) != 0:
				v |= 4 // 80%
			case caps&(1<<2) != 0:
				v |= 2 // 50%
			}
		}
	default:
		v = 0x40
		if w.pin&pinHeadphone != 0 && w.device() == devHeadphone {
			v |= 0x80
		}
	}
	c.cmd(w.id, setPin, v)
	if output && w.pin&pinEAPD != 0 {
		c.cmd(w.id, setEAPD, map[bool]uint32{true: 2}[on])
	}
}

// plan is what of a codec we use.
type plan struct {
	speakers, phones []*route // phones: what is plugged in, headphones or a line
	mics             []*route // the built-in one last
}

func (c *codec) plan() (p plan) {
	dac := func(w *widget) bool { return w.kind == kindDAC && w.caps&wideDigital == 0 }
	for _, id := range c.order {
		w := c.widgets[id]
		if w.kind != kindPin || !w.used() || w.caps&wideDigital != 0 || w.pin&pinOut == 0 {
			continue
		}
		var to *[]*route
		switch w.device() {
		case devSpeaker:
			to = &p.speakers
		case devLineOut:
			if to = &p.phones; w.fixed() {
				to = &p.speakers
			}
		case devHeadphone:
			to = &p.phones
		default:
			continue
		}
		if r := c.find(w, dac); r != nil {
			r.volume(true)
			*to = append(*to, r)
		}
	}
	for _, id := range c.order {
		adc := c.widgets[id]
		if adc.kind != kindADC || adc.caps&wideDigital != 0 {
			continue
		}
		var l []*route
		for _, id := range c.order {
			w := c.widgets[id]
			if w.kind != kindPin || !w.used() || w.pin&pinIn == 0 || w.device() != devMic && w.device() != devLineIn {
				continue
			}
			if r := c.find(adc, func(x *widget) bool { return x == w }); r != nil {
				r.volume(false)
				l = append(l, r)
			}
		}
		if len(l) > len(p.mics) {
			p.mics = l
		}
	}
	order := func(r *route) int {
		switch w := r.from(); {
		case w.fixed():
			return 2
		case w.device() == devLineIn:
			return 1
		}
		return 0
	}
	slices.SortStableFunc(p.mics, func(a, b *route) int { return order(a) - order(b) })
	return
}
