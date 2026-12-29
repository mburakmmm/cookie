package acpi

import (
	"fmt"
	"path"
	"slices"
	"strings"
	"time"

	"cookie/kernel/linux"
)

// service is what goes on once everything is found.
type service struct {
	m        *Machine
	k        system
	supplies []supply
	shown    map[supply]bool
	lids     []*lid
	screens  map[string]func(note uint64)
	buttons  map[string]func()
	jobs     chan func()
	ask      time.Time // the supplies next
	look     time.Time // at the lids next
}

// system is the kernel, as far as this package needs it.
type system interface {
	AddDevice(linux.SysDevice)
	DeviceChanged(path []string)
	RemoveDevice(path []string)
	AddBacklight(linux.Backlight)
	AddInput(linux.InputDevice) func(typ, code uint16, value int32)
}

// supply is a battery or a charger.
type supply interface {
	where() string // in the firmware's names
	device() linux.SysDevice
	update(info bool) (changed bool) // asks the firmware
	there() bool                     // a battery may be taken out
}

type lid struct {
	path   string
	closed bool
	emit   func(typ, code uint16, value int32)
}

const (
	askEvery  = 5 * time.Second
	lookEvery = time.Second
)

func (s *service) add(p supply) {
	p.update(true)
	s.supplies = append(s.supplies, p)
	s.show(p, false)
}

// show tells the programs: a battery that is not in its place is no device.
func (s *service) show(p supply, changed bool) {
	if s.shown == nil {
		s.shown = map[supply]bool{}
	}
	switch d := p.device(); {
	case p.there() && !s.shown[p]:
		s.k.AddDevice(d)
	case !p.there() && s.shown[p]:
		s.k.RemoveDevice(d.Path)
	case p.there() && changed:
		s.k.DeviceChanged(d.Path)
	}
	s.shown[p] = p.there()
}

const busHost, evKey, evSw, keyPower = 0x19, 1, 5, 116

func (s *service) addLid(p string, n int) {
	l := &lid{path: p}
	l.emit = s.k.AddInput(linux.InputDevice{Name: "Lid Switch", Phys: "PNP0C0D/button/input0", ID: [4]uint16{busHost, 0, 5, 0},
		Bits: map[int][]byte{evSw: {1, 0, 0}}, NoUniq: true})
	s.lids = append(s.lids, l)
	s.lookAt(l)
}

func (s *service) lookAt(l *lid) {
	open := s.m.vm.Integer(l.path+"._LID", 1) != 0
	if l.closed == open {
		l.closed = !open
		l.emit(evSw, 0, map[bool]int32{true: 1}[l.closed])
		l.emit(0, 0, 0)
	}
}

func (s *service) addButton(p string, n int) {
	keys := make([]byte, 96)
	keys[keyPower/8] = 1 << (keyPower % 8)
	emit := s.k.AddInput(linux.InputDevice{Name: "Power Button", Phys: "PNP0C0C/button/input0", ID: [4]uint16{busHost, 0, 1, 0},
		Bits: map[int][]byte{evKey: keys}, NoUniq: true})
	if s.buttons == nil {
		s.buttons = map[string]func(){}
	}
	s.buttons[p] = func() {
		for _, v := range []int32{1, 0} {
			emit(evKey, keyPower, v)
			emit(0, 0, 0)
		}
	}
}

// tick deals with what is new.
func (s *service) tick(now time.Time) {
	m := s.m
	for range 16 {
		if m.ec == nil {
			break
		}
		q, err := m.ec.next()
		if err != nil {
			m.say("an event: %v", err)
		}
		if q == 0 {
			break
		}
		m.run(fmt.Sprintf("%s._Q%02X", m.ecPath, q))
	}
	all := now.After(s.ask)
	info := map[string]bool{}
	notes := m.notes
	m.notes = nil
	for _, n := range notes {
		if f := s.buttons[n.path]; f != nil && n.v == 0x80 {
			f()
		}
		for _, p := range s.supplies {
			if p.where() == n.path { // the others too: a charger that comes is news for the battery
				all = true
				info[n.path] = info[n.path] || n.v != 0x80
			}
		}
		if f := s.screens[n.path]; f != nil {
			f(n.v)
		}
		for _, l := range s.lids {
			if l.path == n.path {
				s.look = time.Time{}
			}
		}
	}
	if now.After(s.look) {
		s.look = now.Add(lookEvery)
		for _, l := range s.lids {
			s.lookAt(l)
		}
	}
	if all {
		s.ask = now.Add(askEvery)
		for _, p := range s.supplies {
			s.show(p, p.update(info[p.where()]))
		}
	}
}

// power is the device of a supply. order says how its values stand in its
// uevents, values gives them now ("": not known).
func power(name, id string, order []string, values func() map[string]string) linux.SysDevice {
	d := linux.SysDevice{Path: []string{"LNXSYSTM:00", "LNXSYBUS:00", id, "power_supply", name}, Class: "power_supply", Env: []string{"DEVTYPE=power_supply"}, Live: map[string]func() string{}}
	first := values()
	for _, n := range order {
		if _, ok := first[n]; ok {
			d.Live[n] = func() string { return values()[n] }
		}
	}
	d.EnvLive = func() []string {
		l, v := []string{"POWER_SUPPLY_NAME=" + name}, values()
		for _, n := range order {
			if v[n] != "" {
				l = append(l, "POWER_SUPPLY_"+strings.ToUpper(n)+"="+v[n])
			}
		}
		return l
	}
	return d
}

// short is the firmware's own name of a device, without the underscores
// that fill it: BAT1.
func short(p string) string { return strings.TrimRight(strings.TrimPrefix(path.Ext(p), "."), "_") }

func same(a, b map[string]string, names ...string) bool {
	return !slices.ContainsFunc(names, func(n string) bool { return a[n] != b[n] })
}
