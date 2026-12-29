package acpi

import (
	"fmt"
	"strconv"
	"strings"
	"sync/atomic"

	"cookie/kernel/linux"
)

// The values and their names are those of Linux's power_supply class
// (Documentation/ABI/testing/sysfs-class-power).

type charger struct {
	m    *Machine
	path string
	id   string
	now  atomic.Pointer[map[string]string]
}

func newCharger(m *Machine, p string, n int) *charger {
	return &charger{m: m, path: p, id: fmt.Sprintf("ACPI0003:%02x", n)}
}

func (c *charger) there() bool               { return true }
func (c *charger) where() string             { return c.path }
func (c *charger) values() map[string]string { return *c.now.Load() }
func (c *charger) device() linux.SysDevice {
	return power(short(c.path), c.id, []string{"type", "online"}, c.values)
}

func (c *charger) update(bool) bool {
	v := map[string]string{"type": "Mains", "online": ""}
	n, err := c.m.vm.Eval(c.path + "._PSR")
	if err != nil {
		c.m.say("%v", err)
	}
	if n, ok := n.(uint64); ok {
		v["online"] = "0"
		if n != 0 {
			v["online"] = "1"
		}
	}
	old := c.now.Swap(&v)
	return old != nil && !same(*old, v, "online")
}

const unknown = 0xffffffff

// info is _BIX or _BIF: what the battery is.
type info struct {
	charge                    bool // counted in mAh, not mWh
	design, full, volts, warn uint64
	cycles                    uint64
	model, serial, kind, oem  string
}

type battery struct {
	m    *Machine
	path string
	id   string
	i    info
	in   bool // it is in its place
	now  atomic.Pointer[map[string]string]
}

func newBattery(m *Machine, p string, n int) *battery {
	return &battery{m: m, path: p, id: fmt.Sprintf("PNP0C0A:%02x", n)}
}

func (b *battery) there() bool               { return b.in }
func (b *battery) where() string             { return b.path }
func (b *battery) values() map[string]string { return *b.now.Load() }

var batteryOrder = []string{"type", "status", "present", "technology", "cycle_count", "voltage_min_design", "voltage_now", "current_now", "power_now",
	"charge_full_design", "charge_full", "charge_now", "energy_full_design", "energy_full", "energy_now", "capacity", "capacity_level",
	"model_name", "manufacturer", "serial_number"}

func (b *battery) device() linux.SysDevice { return power(short(b.path), b.id, batteryOrder, b.values) }

// numbers takes the integers and strings of a package apart.
func numbers(v any) (n []uint64, s []string) {
	l, _ := v.([]any)
	for _, e := range l {
		switch e := e.(type) {
		case uint64:
			n = append(n, e&unknown)
			s = append(s, strconv.FormatUint(e, 10))
		case string:
			n = append(n, unknown)
			s = append(s, clean(e))
		case []byte:
			n = append(n, unknown)
			s = append(s, clean(string(e)))
		default:
			n = append(n, unknown)
			s = append(s, "")
		}
	}
	return
}

func clean(s string) string {
	s, _, _ = strings.Cut(s, "\x00")
	return strings.Map(func(r rune) rune {
		if r < ' ' || r > '~' {
			return -1
		}
		return r
	}, s[:min(len(s), 64)])
}

func (b *battery) ask() {
	vm := b.m.vm
	b.i = info{design: unknown, full: unknown, volts: unknown, cycles: unknown, warn: unknown}
	if vm.Has(b.path + "._BIX") {
		if v, err := vm.Eval(b.path + "._BIX"); err != nil {
			b.m.say("%v", err)
		} else if n, s := numbers(v); len(n) >= 20 {
			b.i = info{charge: n[1] == 1, design: n[2], full: n[3], volts: n[5], warn: n[6], cycles: n[8], model: s[16], serial: s[17], kind: s[18], oem: s[19]}
			return
		}
	}
	if v, err := vm.Eval(b.path + "._BIF"); err != nil {
		b.m.say("%v", err)
	} else if n, s := numbers(v); len(n) >= 13 {
		b.i = info{charge: n[0] == 1, design: n[1], full: n[2], volts: n[4], warn: n[5], model: s[9], serial: s[10], kind: s[11], oem: s[12]}
	}
}

func (b *battery) update(anew bool) bool {
	vm := b.m.vm
	in := vm.Status(b.path)&hasBattery != 0
	if in && (anew || !b.in) {
		b.ask()
		if !vm.Has(b.path + "._BTP") {
			b.i.warn = unknown // (as on Linux, which says "Low" only where it can set the point)
		}
	}
	b.in = in
	state, rate, left, volts := uint64(0), uint64(unknown), uint64(unknown), uint64(unknown)
	if in {
		v, err := vm.Eval(b.path + "._BST")
		if err != nil {
			b.m.say("%v", err)
		} else if n, _ := numbers(v); len(n) >= 4 {
			state, rate, left, volts = n[0], n[1], n[2], n[3]
		}
	}
	v := describe(b.i, in, state, rate, left, volts)
	old := b.now.Swap(&v)
	return old != nil && !same(*old, v, "status", "present", "capacity", "capacity_level")
}

// describe gives the values as Linux's battery.c does.
func describe(i info, in bool, state, rate, left, volts uint64) map[string]string {
	v := map[string]string{"type": "Battery", "present": "0"}
	amount, flow := "energy", "power_now"
	if i.charge {
		amount, flow = "charge", "current_now"
	}
	micro := func(n uint64) string {
		if n == unknown || !in {
			return ""
		}
		return strconv.FormatUint(n*1000, 10)
	}
	if rate&0x8000 != 0 && rate>>16 == 0xffff && i.charge { // firmware that means it with a sign
		rate = -rate & 0xffff
	}
	v["voltage_min_design"], v["voltage_now"], v[flow] = micro(i.volts), micro(volts), micro(rate)
	v[amount+"_full_design"], v[amount+"_full"], v[amount+"_now"] = micro(i.design), micro(i.full), micro(left)
	v["model_name"], v["manufacturer"], v["serial_number"] = i.model, i.oem, i.serial
	v["status"], v["technology"], v["cycle_count"], v["capacity"], v["capacity_level"] = "", "", "", "", ""
	if !in {
		v["model_name"], v["manufacturer"], v["serial_number"] = "", "", ""
		return v
	}
	v["present"] = "1"
	if i.cycles != unknown {
		v["cycle_count"] = strconv.FormatUint(i.cycles, 10)
	}
	full := i.full
	if full == unknown || full == 0 {
		full = i.design
	}
	known := full != unknown && full != 0 && left != unknown
	charged := state == 0 && known && (left == full || left >= i.design)
	switch {
	case state&1 != 0:
		v["status"] = "Discharging"
	case state&2 != 0:
		v["status"] = "Charging"
	case charged:
		v["status"] = "Full"
	default:
		v["status"] = "Not charging"
	}
	v["technology"] = "Unknown"
	for _, t := range [][2]string{{"NICD", "NiCd"}, {"NIMH", "NiMH"}, {"LION", "Li-ion"}, {"LI-ION", "Li-ion"}, {"LIP", "Li-poly"}} {
		if strings.HasPrefix(strings.ToUpper(i.kind), t[0]) {
			v["technology"] = t[1]
			break
		}
	}
	if known {
		v["capacity"] = strconv.FormatUint(left*100/full, 10)
	}
	switch {
	case state&4 != 0:
		v["capacity_level"] = "Critical"
	case left != unknown && i.warn != unknown && left <= i.warn:
		v["capacity_level"] = "Low"
	case charged:
		v["capacity_level"] = "Full"
	default:
		v["capacity_level"] = "Normal"
	}
	return v
}
