// Package acpi drives what a PC's firmware describes only in bytecode: the
// battery, the charger, the lid, the power button of some machines, and the
// embedded controller (EC) through which all of them speak. kernel/aml runs
// the bytecode; this is the machine for it.
//
// There are no interrupts: one goroutine asks the EC five times a second
// whether it has something to tell, and the battery every few seconds. A
// machine without any of these devices gets no goroutine, and the boot
// argument cookie.acpi=off leaves all of this out.
package acpi

import (
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"cookie/kernel/aml"
	"cookie/kernel/linux"
)

// Version is this driver's own: a change to it needs a new one
// (scripts/driver-versions.sh, CHANGELOG.md).
const Version = "0.1.1"

// board is what the bytecode may reach.
type board interface {
	port(at uint16, width int, write bool, v uint32) uint32
	memory(pa uint64, width int, write bool, v uint64) (uint64, error)
	pci(way []uint64, reg uint64, width int, write bool, v uint32) (uint32, error)
	firmwareLock() *uint32
	unlocked()
}

// Machine is the firmware's side of this PC.
type Machine struct {
	b      board
	log    io.Writer
	vm     *aml.Machine
	ec     *ec
	ecPath string
	locks  int
	told   int // lines of the log so far
	notes  []note
}

type note struct {
	path string
	v    uint64
}

// windows are the systems that the firmware may take us for: it was tested
// with these, and turns things off for one that it does not know. Linux
// answers the same.
var windows = []string{"Windows 2000", "Windows 2001", "Windows 2001 SP1", "Windows 2001.1", "Windows 2001 SP2", "Windows 2001.1 SP1",
	"Windows 2006", "Windows 2006.1", "Windows 2006 SP1", "Windows 2006 SP2", "Windows 2009", "Windows 2012", "Windows 2013", "Windows 2015",
	"Windows 2016", "Windows 2017", "Windows 2017.2", "Windows 2018", "Windows 2018.2", "Windows 2019", "Windows 2020", "Windows 2021", "Windows 2022"}

// open loads the tables. Nothing of the machine is touched but by what the
// tables do while they load (which is to read).
func open(tables [][]byte, b board, log io.Writer) *Machine {
	m := &Machine{b: b, log: log}
	m.vm = aml.New(m, func(s string) bool { return slices.Contains(windows, s) })
	for i, t := range tables {
		if err := m.vm.Load(t); err != nil {
			m.say("table %d: %v", i, err)
		}
	}
	return m
}

func (m *Machine) say(f string, a ...any) {
	if m.told++; m.told <= 40 {
		fmt.Fprintf(m.log, "[acpi] "+f+"\n", a...)
	}
}

// Log is what the bytecode's interpreter has to say.
func (m *Machine) Log(s string) { m.say("%s", s) }

// Notify is the bytecode telling us of a device; it is dealt with once the
// method that does it has ended.
func (m *Machine) Notify(path string, v uint64) {
	if len(m.notes) < 256 {
		m.notes = append(m.notes, note{path, v})
	}
}

// Ports of the system's own devices: the bytecode of old firmware pokes at
// them for older systems. As on Linux, such a write does nothing and such a
// read gives 0.
func taken(at uint64, width int) bool {
	for _, r := range [][2]uint64{{0, 0x0f}, {0x20, 0x21}, {0x40, 0x43}, {0x70, 0x71}, {0x81, 0x83}, {0x87, 0x87}, {0x89, 0x8b}, {0x8f, 0x8f},
		{0xa0, 0xa1}, {0xc0, 0xdf}, {0x4d0, 0x4d1}, {0xcf8, 0xcf8}, {0xcfa, 0xcff}} {
		if at <= r[1] && at+uint64(width/8) > r[0] {
			return true
		}
	}
	return false
}

func (m *Machine) access(space uint8, dev []uint64, at uint64, width int, write bool, v uint64) (uint64, error) {
	switch space {
	case aml.SystemMemory:
		return m.b.memory(at, width, write, v)
	case aml.SystemIO:
		if width > 32 || at+uint64(width/8) > 1<<16 {
			return 0, errors.New("no such port")
		}
		if taken(at, width) { // the rest of it, byte by byte: firmware writes 4 bytes to port 0x80
			r := uint32(0)
			for i := range uint64(width / 8) {
				if !taken(at+i, 8) {
					r |= m.b.port(uint16(at+i), 8, write, uint32(v>>(8*i))) << (8 * i)
				}
			}
			return uint64(r), nil
		}
		return uint64(m.b.port(uint16(at), width, write, uint32(v))), nil
	case aml.PCIConfig:
		if width > 32 || at+uint64(width/8) > 4096 {
			return 0, errors.New("no such register")
		}
		r, err := m.b.pci(dev, at, width, write, uint32(v))
		return uint64(r), err
	case aml.EC:
		if m.ec == nil {
			return 0, errors.New("no embedded controller")
		}
		r := uint64(0)
		for i := range width / 8 {
			if at+uint64(i) > 0xff {
				return 0, errors.New("beyond the embedded controller's registers")
			}
			b, err := m.ec.access(uint8(at)+uint8(i), write, uint8(v>>(8*i)))
			if err != nil {
				return 0, err
			}
			r |= uint64(b) << (8 * i)
		}
		return r, nil
	}
	return 0, fmt.Errorf("address space %d is not there", space)
}

func (m *Machine) Read(space uint8, dev []uint64, at uint64, width int) (uint64, error) {
	return m.access(space, dev, at, width, false, 0)
}

func (m *Machine) Write(space uint8, dev []uint64, at uint64, width int, v uint64) error {
	_, err := m.access(space, dev, at, width, true, v)
	return err
}

// Lock is the lock that is shared with the firmware's own code (ACPI 5.2.10.1:
// bit 1 taken, bit 0 somebody waits).
func (m *Machine) Lock(take bool) {
	w := m.b.firmwareLock()
	if w == nil {
		return
	}
	const waits, owned = 1, 2
	if !take {
		if m.locks--; m.locks > 0 {
			return
		}
		m.locks = 0
		for {
			old := atomic.LoadUint32(w)
			if atomic.CompareAndSwapUint32(w, old, old&^(waits|owned)) {
				if old&waits != 0 {
					m.b.unlocked()
				}
				return
			}
		}
	}
	if m.locks++; m.locks > 1 {
		return
	}
	for end := time.Now().Add(time.Second); ; time.Sleep(200 * time.Microsecond) {
		old := atomic.LoadUint32(w)
		if old&owned == 0 && atomic.CompareAndSwapUint32(w, old, old&^waits|owned) {
			return
		}
		if time.Now().After(end) {
			m.say("the firmware keeps the global lock; going on without it")
			return
		}
	}
}

// run evaluates a method if it is there.
func (m *Machine) run(path string, args ...any) {
	if m.vm.Has(path) {
		if _, err := m.vm.Eval(path, args...); err != nil {
			m.say("%v", err)
		}
	}
}

// The status of a device.
const present, working, hasBattery = 1, 8, 16

// start does what the firmware expects of a system before it uses a device:
// the EC is announced, and every device that is there initialized.
func (m *Machine) start() {
	for _, p := range m.vm.Find("PNP0C09") {
		if m.vm.Status(p)&present == 0 {
			continue
		}
		data, cmd := ecPorts(m.vm, p)
		if taken(uint64(data), 8) || taken(uint64(cmd), 8) {
			continue
		}
		m.ec, m.ecPath = &ec{b: m.b, data: data, cmd: cmd, shared: m.vm.Integer(p+"._GLK", 0) != 0, lock: m.Lock}, p
		m.run(p+"._REG", uint64(aml.EC), uint64(1))
		break
	}
	m.run(`\_INI`)
	m.run(`\_SB._INI`)
	off := []string(nil)
	for _, p := range m.vm.Devices() { // those that hold others come first
		if slices.ContainsFunc(off, func(o string) bool { return strings.HasPrefix(p, o+".") }) {
			continue
		}
		s := m.vm.Status(p)
		if s&present != 0 {
			m.run(p + "._INI")
		} else if s&working == 0 {
			off = append(off, p) // (what works without being there may hold what is there)
		}
	}
}

// attach finds the devices that this package drives.
func (m *Machine) attach(k system) *service {
	s := &service{m: m, k: k, jobs: make(chan func(), 8)}
	there := func(ids ...string) (l []string) {
		for _, p := range m.vm.Find(ids...) {
			if m.vm.Status(p)&present != 0 {
				l = append(l, p)
			}
		}
		return
	}
	for i, p := range there("ACPI0003") {
		s.add(newCharger(m, p, i))
	}
	for i, p := range there("PNP0C0A") {
		s.add(newBattery(m, p, i))
	}
	for i, p := range there("PNP0C0D") {
		s.addLid(p, i)
	}
	for i, p := range there("PNP0C0C") {
		s.addButton(p, i)
	}
	s.addScreens()
	return s
}

// wanted: the machine has something for this package. (The status is asked
// for later: it may need the EC.)
func (m *Machine) wanted() bool {
	return len(m.vm.Find("PNP0C0A", "ACPI0003", "PNP0C0D")) > 0 || len(m.screens()) > 0
}

// Microphones, if set, is called when the firmware says that microphones hang
// on the processor's audio device itself.
var Microphones func()

// listens: that device has a method of AMD's of its own, which says it.
func (m *Machine) listens() bool {
	for _, p := range m.vm.Devices() {
		if m.vm.Has(p+"._WOV") && m.vm.Integer(p+"._WOV", 0) != 0 {
			return true
		}
	}
	return false
}

// Start looks into the tables; found is called when there is a device that
// this package drives.
func Start(k *linux.Kernel, log io.Writer, found func()) {
	b, tables := hardware()
	if len(tables) == 0 {
		return
	}
	go func() {
		m := open(tables, b, log)
		if !m.wanted() {
			return
		}
		m.start()
		found()
		if Microphones != nil && m.listens() {
			Microphones()
		}
		s := m.attach(k)
		tick := time.Tick(200 * time.Millisecond)
		for {
			select {
			case <-tick:
				s.tick(time.Now())
			case f := <-s.jobs:
				f()
			}
		}
	}()
}
