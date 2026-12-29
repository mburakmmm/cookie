package acpi

import (
	"errors"
	"time"

	"cookie/kernel/aml"
)

// ec is the embedded controller: 256 registers and a queue of events behind
// two ports (ACPI chapter 12).
type ec struct {
	b         board
	data, cmd uint16
	shared    bool // with the firmware, under the global lock
	lock      func(take bool)
	bad       int // times that it did not answer, one after the other
}

const (
	ecFull, ecBusy, ecEvent = 1 << 0, 1 << 1, 1 << 5 // status: a byte for us, one not taken yet, an event
	ecRead, ecWrite, ecNext = 0x80, 0x81, 0x84
)

var ecPatience = 500 * time.Millisecond

var errEC = errors.New("the embedded controller does not answer")

// ecPorts reads the two ports from _CRS: the data port first.
func ecPorts(vm *aml.Machine, path string) (data, cmd uint16) {
	v, _ := vm.Eval(path + "._CRS")
	b, _ := v.([]byte)
	var l []uint16
	for len(b) > 0 {
		n := int(b[0]&7) + 1
		if b[0]&0x80 != 0 {
			if len(b) < 3 {
				break
			}
			n = 3 + int(b[1]) + int(b[2])<<8
		}
		if n > len(b) {
			break
		}
		switch {
		case b[0] == 0x47:
			l = append(l, uint16(b[2])|uint16(b[3])<<8)
		case b[0] == 0x4b:
			l = append(l, uint16(b[1])|uint16(b[2])<<8)
		}
		b = b[n:]
	}
	if len(l) < 2 {
		return 0x62, 0x66 // what everyone has
	}
	return l[0], l[1]
}

func (e *ec) status() uint8 { return uint8(e.b.port(e.cmd, 8, false, 0)) }

// wait until the bits of the status are as they should be. It mostly takes
// some 10 to 100 us, sometimes a few ms.
func (e *ec) wait(mask, want uint8) error {
	for n, at := 0, time.Now(); ; n++ {
		if e.status()&mask == want {
			return nil
		}
		if d := time.Since(at); d > ecPatience {
			return errEC
		} else if d > 100*time.Microsecond {
			time.Sleep(min(d/4, time.Millisecond))
		}
	}
}

func (e *ec) put(port uint16, v uint8) error {
	if err := e.wait(ecBusy, 0); err != nil {
		return err
	}
	e.b.port(port, 8, true, uint32(v))
	return nil
}

func (e *ec) get() (uint8, error) {
	if err := e.wait(ecFull, ecFull); err != nil {
		return 0, err
	}
	return uint8(e.b.port(e.data, 8, false, 0)), nil
}

// do sends a command with its bytes, and takes an answer.
func (e *ec) do(answer bool, cmd uint8, bytes ...uint8) (v uint8, err error) {
	if e.bad >= 5 {
		return 0, errEC // (every attempt takes half a second)
	}
	if e.shared {
		e.lock(true)
		defer e.lock(false)
	}
	for range 3 {
		for n := 0; n < 16 && e.status()&ecFull != 0; n++ {
			e.b.port(e.data, 8, false, 0) // an answer that nobody took
		}
		err = e.put(e.cmd, cmd)
		for _, b := range bytes {
			if err == nil {
				err = e.put(e.data, b)
			}
		}
		if err == nil && answer {
			v, err = e.get()
		} else if err == nil {
			err = e.wait(ecBusy, 0)
		}
		if err == nil {
			e.bad = 0
			return v, nil
		}
	}
	e.bad++
	return 0, err
}

func (e *ec) access(at uint8, write bool, v uint8) (uint8, error) {
	if write {
		return e.do(false, ecWrite, at, v)
	}
	return e.do(true, ecRead, at)
}

// next is the number of an event that the EC has for us; 0: none.
func (e *ec) next() (uint8, error) {
	if e.bad >= 5 || e.status()&ecEvent == 0 {
		return 0, nil
	}
	return e.do(true, ecNext)
}
