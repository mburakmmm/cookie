package hda

import (
	"errors"
	"fmt"
	"io"
	"math/rand"
	"slices"
	"strings"
	"testing"
)

// model is a codec made of a description, one widget a line:
// id kind caps[,own amp in,out] pin config: conns
type model struct {
	params map[uint8]map[uint32]uint32
	conns  map[uint8][]uint32
	state  map[uint8]map[uint32]uint32 // what was set, by verb
	amps   map[string]uint32
	sense  map[uint8]bool
	n      int
	fault  int // the command that gets no answer
}

type node struct {
	id, kind, caps uint32
	in, out        uint32
	pin, config    uint32
	conns          []uint32
}

func build(vendor uint32, l []node) *model {
	m := &model{params: map[uint8]map[uint32]uint32{}, conns: map[uint8][]uint32{}, state: map[uint8]map[uint32]uint32{}, amps: map[string]uint32{}, sense: map[uint8]bool{}}
	first, last := l[0].id, l[len(l)-1].id
	m.params[0] = map[uint32]uint32{parVendor: vendor, parNodes: 1<<16 | 1}
	m.params[1] = map[uint32]uint32{parFunction: 1, parNodes: first<<16 | (last - first + 1)}
	for _, n := range l {
		c := n.kind<<20 | n.caps | 1
		if n.in != 0 {
			c |= wideIn | wideOwnAmp
		}
		if n.out != 0 {
			c |= wideOut | wideOwnAmp
		}
		if len(n.conns) > 0 {
			c |= wideConns
		}
		m.params[uint8(n.id)] = map[uint32]uint32{parWidget: c, parPin: n.pin, parInAmp: n.in, parOutAmp: n.out, parConns: uint32(len(n.conns)), getDefault: n.config}
		m.conns[uint8(n.id)] = n.conns
	}
	return m
}

func (m *model) do(node uint8, verb, payload uint32) (uint32, error) {
	if m.n++; m.n == m.fault {
		return 0, errors.New("no answer")
	}
	switch verb {
	case getParam:
		return m.params[node][payload], nil
	case getDefault:
		return m.params[node][getDefault], nil
	case getConnections:
		v := uint32(0)
		for i := uint32(0); i < 4 && payload+i < uint32(len(m.conns[node])); i++ {
			v |= m.conns[node][payload+i] << (8 * i)
		}
		return v, nil
	case getPinSense:
		if m.sense[node] {
			return 1 << 31, nil
		}
		return 0, nil
	case setAmp:
		for _, s := range []struct {
			bit  uint32
			name string
		}{{13, "L"}, {12, "R"}} {
			if payload>>s.bit&1 == 0 {
				continue
			}
			if payload>>15&1 != 0 {
				m.amps[fmt.Sprintf("%02x out %s", node, s.name)] = payload & 0xff
			}
			if payload>>14&1 != 0 {
				m.amps[fmt.Sprintf("%02x in%d %s", node, payload>>8&15, s.name)] = payload & 0xff
			}
		}
		return 0, nil
	}
	if m.state[node] == nil {
		m.state[node] = map[uint32]uint32{}
	}
	m.state[node][verb] = payload
	return 0, nil
}

const (
	dacAmp = 0x80025757 // 0 dB at 0x57 of 0x57, steps of 0.75 dB
	mixAmp = 0x80000000 // only mute
	micAmp = 0x002f0300 // the boost: 3 steps
	adcAmp = 0x80023f17
)

// notebook is wired like the Realtek codecs of notebooks: two DACs, mixers,
// a speaker, a plug for headphones, a built-in microphone and one in the
// plug, selectors before the ADCs.
func notebook() *model {
	return build(0x10ec0255, []node{
		{id: 2, kind: kindDAC, out: dacAmp}, {id: 3, kind: kindDAC, out: dacAmp},
		{id: 4, kind: kindVendorForTest}, {id: 5, kind: kindVendorForTest},
		{id: 6, kind: kindDAC, caps: wideDigital},
		{id: 7, kind: kindADC, in: adcAmp, conns: []uint32{0x24}}, {id: 8, kind: kindADC, in: adcAmp, conns: []uint32{0x23}},
		{id: 9, kind: kindVendorForTest}, {id: 10, kind: kindVendorForTest}, {id: 11, kind: kindMixer, in: 0x80051f17, conns: []uint32{0x12, 0x18, 0x19}},
		{id: 12, kind: kindMixer, in: mixAmp, conns: []uint32{2, 11}}, {id: 13, kind: kindMixer, in: mixAmp, conns: []uint32{3, 11}},
		{id: 0x12, kind: kindPin, in: micAmp, pin: pinIn, config: 0x90a60130},
		{id: 0x14, kind: kindPin, out: mixAmp, pin: pinOut | pinEAPD, config: 0x90170110, conns: []uint32{12}},
		{id: 0x18, kind: kindPin, in: micAmp, pin: pinIn | pinDetects | 1<<12, config: 0x411111f0},
		{id: 0x19, kind: kindPin, in: micAmp, pin: pinIn | pinDetects | 1<<12, config: 0x02a11020},
		{id: 0x1e, kind: kindPin, caps: wideDigital, pin: pinOut, config: 0x411111f0, conns: []uint32{6}},
		{id: 0x21, kind: kindPin, out: mixAmp, pin: pinOut | pinDetects | pinHeadphone | pinEAPD, config: 0x0221101f, conns: []uint32{12, 13}},
		{id: 0x23, kind: kindMixer, in: mixAmp, conns: []uint32{0x18, 0x19, 0x12, 11}},
		{id: 0x24, kind: kindSelector, conns: []uint32{0x12, 0x19}},
	})
}

const kindVendorForTest = 15

func setup(t *testing.T, m *model) *card {
	co, err := readCodec(m.do)
	if err != nil || co == nil {
		t.Fatal(co, err)
	}
	c := &card{name: "test", log: io.Discard, codec: co, plan: co.plan(), on: true, recOn: true, poke: make(chan struct{}, 1), changed: func(string) {}, play: &stream{}, rec: &stream{}}
	if err := c.setup(); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestNotebook(t *testing.T) {
	m := notebook()
	c := setup(t, m)
	if len(c.plan.speakers) != 1 || len(c.plan.phones) != 1 || len(c.plan.mics) != 2 {
		t.Fatalf("%+v", c.plan)
	}
	want := func(when string, amps map[string]uint32, pins map[uint8]uint32) {
		t.Helper()
		for k, v := range amps {
			if m.amps[k] != v {
				t.Errorf("%s: amplifier %s is %#x, not %#x", when, k, m.amps[k], v)
			}
		}
		for k, v := range pins {
			if m.state[k][setPin] != v {
				t.Errorf("%s: pin %#x is %#x, not %#x", when, k, m.state[k][setPin], v)
			}
		}
	}
	level := uint32(0x57 * 2 / 3)
	want("at first", map[string]uint32{"02 out L": level, "02 out R": level, "0c in0 L": 0, "0c in1 L": 0x80, "14 out L": 0, "07 in0 L": 0x3f * 2 / 3},
		map[uint8]uint32{0x14: 0x40, 0x21: 0xc0, 0x12: 0x20, 0x19: 0})
	if s := m.state[2]; s[setStream] != 0x10 || s[setFormat] != format {
		t.Errorf("DAC %v", s)
	}
	if m.state[0x14][setEAPD] != 2 {
		t.Error("the speaker's own amplifier is off")
	}
	if m.state[7][setStream] != 0x20 {
		t.Error("the ADC has no stream")
	}
	m.sense[0x21] = true
	if !c.look() {
		t.Error("headphones not seen")
	}
	c.apply()
	want("with headphones", nil, map[uint8]uint32{0x14: 0, 0x21: 0xc0})
	if m.state[0x14][setEAPD] != 0 {
		t.Error("the speaker goes on")
	}
	m.sense[0x19] = true
	c.look()
	c.apply()
	want("with a headset", nil, map[uint8]uint32{0x12: 0, 0x19: 0x24})
	if m.state[0x24][setSelect] != 1 {
		t.Error("the selector is not at the plug")
	}
	s := c.describe()
	var names []string
	for _, e := range s.Controls {
		names = append(names, e.Name)
	}
	if got := strings.Join(names, ", "); got != "Master Playback Volume, Master Playback Switch, Capture Volume, Capture Switch, Headphone Jack, Mic Jack" {
		t.Error(got)
	}
	s.Controls[0].Set([]int{0x57, 0})
	s.Controls[1].Set([]int{0})
	c.apply()
	want("silent", map[string]uint32{"02 out L": 0xd7, "02 out R": 0x80}, nil)
	if g := s.Controls[0].Get(); !slices.Equal(g, []int{0x57, 0}) {
		t.Error(g)
	}
	if d := decibels(dacAmp); int32(d[2]) != -6525 || d[3] != 75 {
		t.Error(d)
	}
}

// A command without an answer at any place: no more is asked for, and it is
// an error.
func TestNoAnswer(t *testing.T) {
	m := notebook()
	setup(t, m)
	for i := 1; i <= m.n; i += 3 {
		x := notebook()
		x.fault = i
		co, err := readCodec(x.do)
		if err == nil && co != nil {
			c := &card{log: io.Discard, codec: co, plan: co.plan()}
			err = c.setup()
		}
		if err == nil {
			t.Fatalf("command %d", i)
		}
	}
}

// Codecs that say nonsense: loops, ranges to nowhere, no end.
func TestNonsense(t *testing.T) {
	r := rand.New(rand.NewSource(7))
	for n := range 3000 {
		m, sense := notebook(), r.Intn(3)
		for range 1 + r.Intn(12) {
			id := uint8(r.Intn(0x26))
			if r.Intn(2) == 0 && m.params[id] != nil {
				m.params[id][[]uint32{parNodes, parFunction, parWidget, parPin, parInAmp, parOutAmp, parConns, getDefault}[r.Intn(8)]] = r.Uint32()
			} else {
				l := make([]uint32, r.Intn(130))
				for i := range l {
					l[i] = uint32(r.Intn(256))
				}
				m.conns[id] = l
			}
		}
		m.sense[0x21] = sense == 0
		co, err := readCodec(m.do)
		if err != nil {
			t.Fatal(n, err)
		}
		if co == nil {
			continue
		}
		c := &card{log: io.Discard, codec: co, plan: co.plan(), play: &stream{}, rec: &stream{}, poke: make(chan struct{}, 1)}
		if len(c.outputs()) == 0 {
			c.play = nil
		}
		if len(c.plan.mics) == 0 {
			c.rec = nil
		}
		if err := c.setup(); err != nil {
			t.Fatal(n, err)
		}
		for _, e := range c.describe().Controls {
			if v := e.Get(); len(v) != e.Count || slices.Max(v) > e.Max || slices.Min(v) < 0 {
				t.Fatalf("%d: %s %v of %d", n, e.Name, v, e.Max)
			}
		}
	}
}
