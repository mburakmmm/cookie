package acpi

import (
	"fmt"
	"path"
	"slices"
	"strings"
	"sync/atomic"

	"cookie/kernel/linux"
)

// Screens whose light the firmware sets (ACPI 6.5, appendix B), and the
// keys for it, which the firmware tells of the same way.

// Native: another driver sets the light of the screen that is built in. The
// firmware's way is then left alone; the keys still work.
var Native func() bool

func (m *Machine) screens() (l []string) {
	for _, p := range m.vm.Devices() {
		if m.vm.Has(p+"._BCL") && m.vm.Has(p+"._BCM") {
			l = append(l, p)
		}
	}
	return
}

const (
	keyDown, keyUp = 224, 225
	noteUp         = 0x86
	noteDown       = 0x87
	noteOff        = 0x88
	noteCycle      = 0x85
)

func (s *service) addScreens() {
	l := s.m.screens()
	if len(l) == 0 {
		return
	}
	s.screens = map[string]func(uint64){}
	keys := make([]byte, 96)
	for _, k := range []int{227, 241, 242, 243, keyUp, keyDown, 244, 245} { // (as Linux has them)
		keys[k/8] |= 1 << (k % 8)
	}
	emit := s.k.AddInput(linux.InputDevice{Name: "Video Bus", Phys: "LNXVIDEO/video/input0", ID: [4]uint16{busHost, 0, 6, 0},
		Bits: map[int][]byte{evKey: keys}, NoUniq: true})
	press := func(v uint64) {
		k := map[uint64]uint16{noteCycle: 243, noteUp: keyUp, noteDown: keyDown, noteOff: 244, 0x89: 245}[v]
		if k == 0 {
			return
		}
		for _, d := range []int32{1, 0} {
			emit(evKey, k, d)
			emit(0, 0, 0)
		}
	}
	native := Native != nil && Native()
	n := 0
	for _, p := range l {
		s.screens[p] = press
		if up := strings.TrimSuffix(p, path.Ext(p)); s.m.vm.Has(up + "._DOS") {
			s.m.run(up+"._DOS", uint64(4)) // the keys are ours: the firmware shall not act on them
		}
		if native {
			continue
		}
		if s.addScreen(p, n) {
			n++
		}
	}
}

func (s *service) addScreen(p string, n int) bool {
	m := s.m
	v, err := m.vm.Eval(p + "._BCL")
	if err != nil {
		m.say("%v", err)
		return false
	}
	levels, _ := numbers(v)
	if len(levels) < 4 { // the first two are for when it is plugged in, and when not
		return false
	}
	first := levels[0]
	levels = slices.Clone(levels[2:])
	slices.Sort(levels)
	levels = slices.Compact(levels)
	top := len(levels) - 1
	if levels[top] > 100 {
		m.say("%s: levels above 100", p)
		return false
	}
	at := func(level uint64) int64 {
		i, _ := slices.BinarySearch(levels, level)
		return int64(min(i, top))
	}
	// Programs read this while the kernel is locked: the firmware is not asked
	// then.
	now := &atomic.Int64{}
	now.Store(at(m.vm.Integer(p+"._BQC", first)))
	s.k.AddBacklight(linux.Backlight{Name: fmt.Sprintf("acpi_video%d", n), Kind: "firmware", Path: []string{"LNXSYSTM:00", "LNXSYBUS:00", fmt.Sprintf("LNXVIDEO:%02x", n)},
		Max: top, Get: func() int { return int(now.Load()) },
		Set: func(v int) {
			v = max(0, min(v, top))
			s.do(func() {
				m.run(p+"._BCM", levels[v])
				now.Store(at(m.vm.Integer(p+"._BQC", levels[v])))
			})
		}})
	return true
}

// do runs f on the service's goroutine: the firmware's code is run by one at
// a time.
func (s *service) do(f func()) {
	done := make(chan struct{})
	s.jobs <- func() { f(); close(done) }
	<-done
}
