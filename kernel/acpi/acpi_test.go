package acpi

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"cookie/kernel/linux"
)

// pcFake is a machine with an EC that behaves as the specification says:
// bytes are taken and given one at a time, each some polls later.
type pcFake struct {
	reg    [256]byte
	events []byte
	in     []byte // of the command so far
	out    []byte
	busy   int
	lock   uint32
	owned  bool
	bare   int // accesses without the global lock
	freed  int
	dead   bool
	ports  []uint16
}

func (p *pcFake) port(at uint16, width int, write bool, v uint32) uint32 {
	if at != 0x62 && at != 0x66 {
		p.ports = append(p.ports, at)
		return 0
	}
	if at == 0x66 && !write {
		if p.dead {
			return 0xff
		}
		s := uint32(0)
		if p.busy > 0 {
			p.busy--
			s |= ecBusy
		} else if len(p.out) > 0 {
			s |= ecFull
		}
		if len(p.events) > 0 {
			s |= ecEvent
		}
		return s
	}
	if p.lock&2 == 0 {
		p.bare++
	}
	if !write {
		if len(p.out) == 0 {
			return 0
		}
		b := p.out[0]
		p.out = p.out[1:]
		return uint32(b)
	}
	if p.busy > 0 {
		panic("a byte before the last one was taken")
	}
	p.busy = 3
	if at == 0x66 {
		p.in = nil
	}
	p.in = append(p.in, byte(v))
	switch {
	case len(p.in) == 1 && p.in[0] == ecNext:
		p.out = append(p.out, p.events[0])
		p.events = p.events[1:]
	case len(p.in) == 2 && p.in[0] == ecRead:
		p.out = append(p.out, p.reg[p.in[1]])
	case len(p.in) == 3 && p.in[0] == ecWrite:
		p.reg[p.in[1]] = p.in[2]
	}
	return 0
}

func (p *pcFake) memory(pa uint64, width int, write bool, v uint64) (uint64, error) { return 0, nil }
func (p *pcFake) pci(way []uint64, reg uint64, width int, write bool, v uint32) (uint32, error) {
	if slices.Equal(way, []uint64{0, 0x140003}) && reg == 0 {
		return 0x790e1022, nil
	}
	return 0xffffffff, nil
}
func (p *pcFake) firmwareLock() *uint32 { return &p.lock }
func (p *pcFake) unlocked()             { p.freed++ }

func (p *pcFake) set16(at int, v ...uint16) {
	for i, v := range v {
		binary.LittleEndian.PutUint16(p.reg[at+2*i:], v)
	}
}

type kernelFake struct {
	changed, input []string
	lights         []linux.Backlight
}

func (k *kernelFake) AddDevice(d linux.SysDevice) {
	k.DeviceChanged([]string{"+" + d.Path[len(d.Path)-1]})
}
func (k *kernelFake) AddBacklight(b linux.Backlight) { k.lights = append(k.lights, b) }
func (k *kernelFake) RemoveDevice(p []string)        { k.DeviceChanged([]string{"-" + p[len(p)-1]}) }
func (k *kernelFake) DeviceChanged(p []string)       { k.changed = append(k.changed, p[len(p)-1]) }
func (k *kernelFake) AddInput(d linux.InputDevice) func(typ, code uint16, value int32) {
	return func(typ, code uint16, value int32) {
		if typ != 0 {
			k.input = append(k.input, fmt.Sprintf("%s %d %d %d", d.Name, typ, code, value))
		}
	}
}

type laptopTest struct {
	*service
	fake *kernelFake
	log  *bytes.Buffer
	pc   *pcFake
}

func laptop(t *testing.T) laptopTest {
	b, err := os.ReadFile("testdata/laptop.aml")
	if err != nil {
		t.Fatal(err)
	}
	p := &pcFake{}
	p.reg[0x10] = 2 // a battery, no charger, the lid is open
	p.reg[0x20] = 1
	minus := -1200
	p.set16(0x21, uint16(minus), 2000, 11400, 4000, 3600)
	copy(p.reg[0x40:], "TEST1\x00")
	log := &bytes.Buffer{}
	m := open([][]byte{b}, p, log)
	if !m.wanted() {
		t.Fatal("nothing found")
	}
	m.start()
	k := &kernelFake{}
	return laptopTest{m.attach(k), k, log, p}
}

func (s laptopTest) of(i int) map[string]string {
	return s.supplies[i].(interface{ values() map[string]string }).values()
}

func TestLaptop(t *testing.T) {
	s := laptop(t)
	if n := s.m.vm.Integer(`\OSYS`, 0); n != 2015 {
		t.Error("OSYS", n)
	}
	if n := s.m.vm.Integer(`\_SB.PCI0.LPC0.DEVI`, 0); n != 0x790e {
		t.Errorf("PCI %#x", n)
	}
	if len(s.supplies) != 2 || len(s.lids) != 1 || len(s.buttons) != 1 {
		t.Fatalf("%d supplies, %d lids", len(s.supplies), len(s.lids))
	}
	want := map[string]string{"type": "Battery", "status": "Discharging", "present": "1", "technology": "Li-ion", "cycle_count": "0", "voltage_min_design": "11550000",
		"voltage_now": "11400000", "current_now": "1200000", "charge_full_design": "4000000", "charge_full": "3600000", "charge_now": "2000000",
		"capacity": "55", "capacity_level": "Normal", "model_name": "TEST1", "manufacturer": "Nobody", "serial_number": "00123"}
	got := s.of(1)
	for n, v := range want {
		if got[n] != v {
			t.Errorf("%s: %q, not %q", n, got[n], v)
		}
	}
	if len(got) != len(want) {
		t.Errorf("%v", got)
	}
	if s.of(0)["online"] != "0" {
		t.Error("the charger is there")
	}
	// The charger comes: the EC says so.
	now := time.Now()
	s.tick(now)
	s.pc.reg[0x10] |= 1
	s.pc.reg[0x20] = 2
	s.tick(now) // nobody said anything yet, and it is not time to ask
	if s.of(0)["online"] != "0" {
		t.Error("asked too early")
	}
	s.pc.events = []byte{0x23, 0x31, 0x99} // (nothing is there for 0x99)
	s.tick(now)
	if s.of(0)["online"] != "1" || s.of(1)["status"] != "Charging" || s.pc.reg[0x48] != 5 {
		t.Errorf("%v %v %d", s.of(0), s.of(1), s.pc.reg[0x48])
	}
	// Without a word, after some seconds.
	s.pc.set16(0x23, 3600)
	s.pc.reg[0x20] = 0
	s.tick(now.Add(askEvery + time.Second))
	if v := s.of(1); v["status"] != "Full" || v["capacity"] != "100" || v["capacity_level"] != "Full" {
		t.Error(v)
	}
	// The lid closes, the button is pressed, the battery is taken out.
	s.pc.reg[0x10] |= 4
	s.pc.events = []byte{0x15, 0x30}
	s.tick(now)
	if !s.lids[0].closed || s.m.vm.Integer(`\SEEN`, 0) != 1 {
		t.Error("the lid or the button")
	}
	s.pc.reg[0x10] &^= 2
	s.pc.events = []byte{0x22}
	s.tick(now)
	if v := s.of(1); v["present"] != "0" || v["status"] != "" || v["charge_now"] != "" {
		t.Error(v)
	}
	if w := []string{"+ACAD", "+BAT1", "ACAD", "BAT1", "BAT1", "-BAT1"}; !slices.Equal(s.fake.changed, w) {
		t.Error(s.fake.changed)
	}
	if w := []string{"Power Button 1 116 1", "Power Button 1 116 0", "Lid Switch 5 0 1"}; !slices.Equal(s.fake.input, w) {
		t.Error(s.fake.input)
	}
	if s.pc.bare != 0 || s.pc.lock != 0 {
		t.Errorf("%d accesses without the lock, which is now %d", s.pc.bare, s.pc.lock)
	}
	if s.log.Len() > 0 {
		t.Error(s.log)
	}
	// The EC stops: this costs time a few times, and then none.
	s.pc.dead, ecPatience = true, 20*time.Millisecond
	for i := range 6 {
		s.tick(now.Add(time.Duration(i+3) * askEvery))
	}
	at := time.Now()
	s.tick(now.Add(time.Hour))
	if time.Since(at) > 100*time.Millisecond || !strings.Contains(s.log.String(), "does not answer") {
		t.Error("a dead EC", time.Since(at), s.log)
	}
}

func TestTakenPorts(t *testing.T) {
	p := &pcFake{}
	m := &Machine{b: p}
	for _, c := range []struct {
		at    uint64
		width int
		reach []uint16
	}{{0x20, 16, nil}, {0x1f, 16, []uint16{0x1f}}, {0x70, 8, nil}, {0xcf8, 32, []uint16{0xcf9}}, {0xcfe, 8, nil}, {0x80, 32, []uint16{0x80}},
		{0x72, 8, []uint16{0x72}}, {0xcd6, 16, []uint16{0xcd6}}, {0x3f8, 32, []uint16{0x3f8}}} {
		p.ports = nil
		if err := m.Write(1, nil, c.at, c.width, 1); err != nil || !slices.Equal(p.ports, c.reach) {
			t.Errorf("port %#x: %#x %v", c.at, p.ports, err)
		}
	}
	if _, err := m.Read(1, nil, 0xffff, 16); err == nil {
		t.Error("beyond the last port")
	}
}

func TestDescribe(t *testing.T) {
	i := info{design: 50000, full: 45000, volts: 11100, warn: 3000, cycles: 12, kind: "LION"}
	for _, c := range []struct {
		state, left             uint64
		status, percent, degree string
	}{{1, 22500, "Discharging", "50", "Normal"}, {1, 2900, "Discharging", "6", "Low"}, {5, 500, "Discharging", "1", "Critical"}, {2, 45000, "Charging", "100", "Normal"},
		{0, 45000, "Full", "100", "Full"}, {0, 30000, "Not charging", "66", "Normal"}, {1, unknown, "Discharging", "", "Normal"}} {
		v := describe(i, true, c.state, unknown, c.left, 12000)
		if v["status"] != c.status || v["capacity"] != c.percent || v["capacity_level"] != c.degree || v["power_now"] != "" || v["energy_full"] != "45000000" {
			t.Errorf("%+v: %v", c, v)
		}
	}
}

// memory of a machine whose tables are looked at here, not on it.
type pcMemory struct {
	pcFake
	mem   map[uint64]byte
	wrote []string
}

func (p *pcMemory) memory(pa uint64, width int, write bool, v uint64) (uint64, error) {
	r := uint64(0)
	for i := range width / 8 {
		if write {
			p.mem[pa+uint64(i)] = byte(v >> (8 * i))
		}
		r |= uint64(p.mem[pa+uint64(i)]) << (8 * i)
	}
	if write {
		p.wrote = append(p.wrote, fmt.Sprintf("%#x/%d=%#x", pa, width, v))
	}
	return r, nil
}

// The tables of a real machine, if there are any here (AML_TABLES, a
// directory with DSDT and SSDT1...): what is found, and what it asks of the
// machine before.
func TestRealTables(t *testing.T) {
	dir := os.Getenv("AML_TABLES")
	b, err := os.ReadFile(dir + "/DSDT")
	if dir == "" || err != nil {
		t.Skip("no AML_TABLES")
	}
	tables := [][]byte{b}
	for i := 1; ; i++ {
		if b, err = os.ReadFile(fmt.Sprintf("%s/SSDT%d", dir, i)); err != nil {
			break
		}
		tables = append(tables, b)
	}
	log, k := &bytes.Buffer{}, &kernelFake{}
	p := &pcMemory{mem: map[uint64]byte{}}
	m := open(tables, p, log)
	at := time.Now()
	m.start()
	s := m.attach(k)
	t.Logf("%d tables, %v, EC %s, ports %#x", len(tables), time.Since(at), m.ecPath, slices.Compact(p.ports))
	t.Log("memory written:", p.wrote)
	for i, x := range s.supplies {
		t.Log(x.where(), s.supplies[i].(interface{ values() map[string]string }).values())
	}
	for q := range 256 {
		s.m.run(fmt.Sprintf("%s._Q%02X", m.ecPath, q))
	}
	t.Log("notes", m.notes, k.changed, k.input)
	t.Log(log)
}
