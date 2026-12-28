// Package ps2 drives the keyboard on a PC's keyboard controller (i8042), as
// most laptops have it inside: scan code set 2, translated to set 1 by the
// controller. The second port (a mouse) is off.
package ps2

import (
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"cookie/kernel/event"
	"cookie/kernel/linux"
	"cookie/shim"
)

// Version is this driver's own: a change to it needs a new one
// (scripts/driver-versions.sh, CHANGELOG.md).
const Version = "0.1.0"

const (
	cmdReadCTR, cmdWriteCTR = 0x20, 0x60 // to the controller
	cmdAuxOff               = 0xa7
	cmdKbdOff, cmdKbdOn     = 0xad, 0xae
	ctrKbdIRQ, ctrAuxIRQ    = 1 << 0, 1 << 1
	ctrKbdOff, ctrAuxOff    = 1 << 4, 1 << 5
	ctrTranslate            = 1 << 6

	kbdLEDs, kbdRate, kbdOn = 0xed, 0xf3, 0xf4 // to the keyboard
	kbdAck, kbdResend       = 0xfa, 0xfe

	evKey, evMsc, evLed, evRep = 1, 4, 0x11, 0x14
	mscScan                    = 4
	repDelay, repPeriod        = 250, 33 // ms
)

// port is the controller; for the tests, a model of it.
type port interface {
	write(command bool, c byte) bool
	read() (byte, bool)
}

type hardware struct{}

func (hardware) write(command bool, c byte) bool { return shim.PS2Write(command, c) }
func (hardware) read() (byte, bool)              { return shim.PS2Read() }

type keyboard struct {
	p     port
	log   io.Writer
	emit  func(typ, code uint16, value int32)
	dec   decoder
	down  [768 / 8]byte
	mu    sync.Mutex // one command at a time
	reply chan byte  // of the command under way

	want sync.Mutex
	busy bool // a command waits for its answer

	leds  byte
	delay atomic.Int64 // before a held key repeats (ns)
	last  uint16       // the key pressed last, and until when its repeats do not count
	until time.Time
}

// Start finds the keyboard and adds it as an input device. false: there is
// no controller.
func Start(k *linux.Kernel, log io.Writer) (bool, error) {
	if !shim.PS2Present() {
		return false, nil
	}
	kb := newKeyboard(hardware{}, log)
	if err := kb.controller(); err != nil {
		return true, err
	}
	word, irq := shim.PS2Open()
	kb.emit = k.AddInput(kb.device())
	go kb.run(word, irq)
	return true, kb.start()
}

func newKeyboard(p port, log io.Writer) *keyboard {
	kb := &keyboard{p: p, log: log, reply: make(chan byte, 4)}
	kb.delay.Store(repDelay * int64(time.Millisecond))
	return kb
}

func (kb *keyboard) write(command bool, c byte) error {
	for t := time.Now(); !kb.p.write(command, c); time.Sleep(100 * time.Microsecond) {
		if time.Since(t) > 250*time.Millisecond {
			return errors.New("ps2: the keyboard controller does not take commands")
		}
	}
	return nil
}

// controller sets the controller up; nothing else reads it yet. It is not
// tested or reset: some laptops do not survive that.
func (kb *keyboard) controller() error {
	get := func() (byte, error) {
		if err := kb.write(true, cmdReadCTR); err != nil {
			return 0, err
		}
		for t := time.Now(); time.Since(t) < 250*time.Millisecond; time.Sleep(100 * time.Microsecond) {
			if c, ok := kb.p.read(); ok {
				return c, nil
			}
		}
		return 0, errors.New("ps2: the keyboard controller does not answer")
	}
	for _, c := range []byte{cmdKbdOff, cmdAuxOff} {
		if err := kb.write(true, c); err != nil {
			return err
		}
	}
	time.Sleep(time.Millisecond)
	for i := 0; i < 64; i++ { // what was typed before
		if _, ok := kb.p.read(); !ok {
			break
		}
	}
	ctr, err := get()
	if err != nil {
		return err
	}
	ctr = ctr&^(ctrAuxIRQ|ctrKbdOff) | ctrKbdIRQ | ctrAuxOff | ctrTranslate
	if err := errors.Join(kb.write(true, cmdWriteCTR), kb.write(false, ctr)); err != nil {
		return err
	}
	if got, err := get(); err != nil || got&ctrTranslate == 0 {
		return fmt.Errorf("ps2: the controller does not translate (%#x, %v)", got, err)
	}
	return kb.write(true, cmdKbdOn)
}

// start tells the keyboard to begin. One that does not answer may still
// send keys: that is an error to report only.
func (kb *keyboard) start() error {
	return errors.Join(kb.command(kbdLEDs, 0), kb.command(kbdRate, rateByte(repDelay, repPeriod)), kb.command(kbdOn))
}

// command sends bytes to the keyboard, each acknowledged.
func (kb *keyboard) command(bytes ...byte) error {
	kb.mu.Lock()
	defer kb.mu.Unlock()
	for _, c := range bytes {
		if err := kb.send(c); err != nil {
			return err
		}
	}
	return nil
}

func (kb *keyboard) send(c byte) error {
	for try := 0; try < 3; try++ {
		for len(kb.reply) > 0 {
			<-kb.reply
		}
		kb.expect(true)
		if err := kb.write(false, c); err != nil {
			kb.expect(false)
			return err
		}
		select {
		case r := <-kb.reply:
			if r == kbdAck {
				return nil
			}
		case <-time.After(500 * time.Millisecond):
			kb.expect(false)
			return fmt.Errorf("ps2: the keyboard does not answer command %#x", c)
		}
	}
	return fmt.Errorf("ps2: the keyboard refuses command %#x", c)
}

func (kb *keyboard) expect(on bool) {
	kb.want.Lock()
	kb.busy = on
	kb.want.Unlock()
}

// run takes the bytes. As long as no interrupt has come it looks by itself
// too; a machine whose interrupt never comes types all the same.
func (kb *keyboard) run(word *uint32, irq bool) {
	var ev *event.Waiter
	if irq {
		ev = event.New(word)
	}
	seen, proven, told := uint32(0), false, false
	poll := 20 * time.Millisecond
	for {
		if ev != nil {
			now := atomic.LoadUint32(word)
			proven = proven || now != 0
			seen = now
		}
		got := kb.take()
		if got && !proven && ev != nil && atomic.LoadUint32(word) == 0 && !told {
			told = true
			fmt.Fprintln(kb.log, "[ps2] no interrupt from the keyboard: it is asked 100 times a second")
		}
		if told {
			poll = 10 * time.Millisecond
		}
		switch {
		case ev == nil:
			time.Sleep(10 * time.Millisecond)
		case proven:
			ev.Wait(seen, time.Hour)
		default:
			ev.Wait(seen, poll)
		}
	}
}

// take handles every byte that is there.
func (kb *keyboard) take() (any bool) {
	for {
		c, ok := kb.p.read()
		if !ok {
			return any
		}
		any = true
		if c == kbdAck || c == kbdResend {
			kb.want.Lock()
			busy := kb.busy
			kb.busy = false
			kb.want.Unlock()
			if busy {
				kb.reply <- c
				continue
			}
		}
		if scan, key, ok := korean(c); ok && kb.dec.prefix == 0 {
			kb.emit(evMsc, mscScan, scan)
			for _, v := range []int32{1, 0} {
				kb.emit(evKey, key, v)
				kb.emit(0, 0, 0)
			}
			continue
		}
		scan, key, down, ok := kb.dec.next(c)
		if !ok {
			continue
		}
		kb.emit(evMsc, mscScan, scan)
		if key != 0 {
			v := int32(0)
			bit := byte(1) << (key & 7)
			if down {
				if v = 1; kb.down[key>>3]&bit == 0 {
					kb.last, kb.until = key, time.Now().Add(time.Duration(kb.delay.Load()/2))
				} else if key != kb.last || time.Now().After(kb.until) {
					v = 2 // the keyboard repeats by itself (too soon: one of those that send a press twice)
				}
				kb.down[key>>3] |= bit
			} else {
				kb.down[key>>3] &^= bit
			}
			kb.emit(evKey, key, v)
		}
		kb.emit(0, 0, 0)
	}
}

// device describes it as Linux's atkbd does.
func (kb *keyboard) device() linux.InputDevice {
	keys, table := make([]byte, 96), make([]uint16, 512)
	copy(table, plain[:])
	copy(table[128:], extended[:])
	table[scanPause] = keyPause
	for _, b := range []byte{byteHanja, byteHangul} {
		scan, key, _ := korean(b)
		table[scan] = key
	}
	for _, k := range table {
		if k != 0 && k != keyNone {
			keys[k>>3] |= 1 << (k & 7)
		}
	}
	return linux.InputDevice{Name: "AT Translated Set 2 keyboard", Phys: "isa0060/serio0/input0", ID: [4]uint16{0x11, 1, 1, 0xab41},
		Bits:   map[int][]byte{evKey: keys, evMsc: {1 << mscScan}, evLed: {7}, evRep: {3}},
		Status: kb.status, Rate: rate, Keys: table, NoUniq: true}
}

// status: a light, or the rate of repetition, changes.
func (kb *keyboard) status(typ, code uint16, value int32) error {
	var err error
	switch typ {
	case evLed: // Num Lock 0, Caps Lock 1, Scroll Lock 2; the keyboard's order is Scroll, Num, Caps
		bit := [...]byte{2, 4, 1}[code%3]
		if kb.leds &^= bit; value != 0 {
			kb.leds |= bit
		}
		err = kb.command(kbdLEDs, kb.leds)
	case evRep:
		kb.delay.Store(int64(code) * int64(time.Millisecond))
		err = kb.command(kbdRate, rateByte(uint32(code), uint32(value)))
	}
	if err != nil {
		fmt.Fprintf(kb.log, "[ps2] %v\n", err)
	}
	return err
}

// tenths: how often a keyboard can repeat, in tenths of a character per
// second, by the low five bits of its rate byte (the PS/2 reference manual).
var tenths = [32]uint32{300, 267, 240, 218, 200, 185, 171, 160, 150, 133, 120, 109, 100, 92, 86, 80, 75, 67, 60, 55, 50, 46, 43, 40, 37, 33, 30, 27, 25, 23, 21, 20}

// period in ms, in the numbers Linux gives (two are not the nearest).
func period(i int) uint32 {
	switch i {
	case 22:
		return 232
	case 30:
		return 470
	}
	return (10000 + tenths[i]/2) / tenths[i]
}

func rateIndex(d, p uint32) (delay, i uint32) {
	delay = min(max((d+249)/250, 1), 4) - 1
	for i < 31 && period(int(i)) < p {
		i++
	}
	return
}

// rate: the shortest delay and period (ms) not below those asked for.
func rate(d, p uint32) (uint32, uint32) {
	delay, i := rateIndex(d, p)
	return (delay + 1) * 250, period(int(i))
}

func rateByte(d, p uint32) byte {
	delay, i := rateIndex(d, p)
	return byte(delay<<5 | i)
}
