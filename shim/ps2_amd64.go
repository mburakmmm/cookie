package shim

import (
	"unsafe"

	"cookie/arch"
)

// The PC's keyboard controller (i8042), its first port only. The top half
// takes the bytes: the interrupt line may be level triggered, and drops only
// when they are read. kernel/ps2 does the rest.

const (
	ps2Data, ps2Status = 0x60, 0x64
	ps2Full, ps2Busy   = 1 << 0, 1 << 1 // a byte for us; the last one of ours is not taken yet
	ps2Aux             = 1 << 5         // the byte is of the second port
	ps2ISALine         = 1
	ps2RingSize        = 256
)

var (
	ps2Line         isaLine
	ps2Ring         [ps2RingSize]byte
	ps2In, ps2Out   uint32
	ps2Events       uint32 // bumped by every interrupt
	ps2Lost, ps2Bad uint64 // bytes that found the ring full, that were not the keyboard's
)

// ps2Drain takes what the controller has. The lock is held.
//
//go:nosplit
func ps2Drain() {
	for i := 0; i < 32; i++ {
		s := arch.In8(ps2Status)
		if s == 0xff || s&ps2Full == 0 {
			return
		}
		c := arch.In8(ps2Data)
		if s&ps2Aux != 0 {
			ps2Bad++
		} else if ps2In-ps2Out >= ps2RingSize {
			ps2Lost++
		} else {
			ps2Ring[ps2In&(ps2RingSize-1)] = c
			ps2In++
		}
	}
}

//go:nosplit
func ps2IRQ() {
	ps2Drain()
	ps2Events++
	wordMoved(uintptr(unsafe.Pointer(&ps2Events)))
}

// PS2Present: something answers at the controller's ports.
func PS2Present() bool { return arch.In8(ps2Status) != 0xff }

// PS2Open routes the keyboard's interrupt to the boot CPU. Returns the word
// it bumps, and whether there is one (else PS2Read has to be asked).
func PS2Open() (*uint32, bool) {
	d := apiLock()
	ok := ioapic.Base != 0 && ioapic.Route(ps2Line.gsi, vecPS2, ps2Line.level, ps2Line.low, lapic.ID())
	apiUnlock(d)
	return &ps2Events, ok
}

// PS2Read returns the next byte of the keyboard or controller, if any.
func PS2Read() (c byte, ok bool) {
	d := apiLock()
	ps2Drain()
	if ok = ps2In != ps2Out; ok {
		c = ps2Ring[ps2Out&(ps2RingSize-1)]
		ps2Out++
	}
	apiUnlock(d)
	return c, ok
}

// PS2Write sends a byte to the controller (command) or, through it, to the
// keyboard; false: it still has the last one.
func PS2Write(command bool, c byte) bool {
	d := apiLock()
	ok := arch.In8(ps2Status)&ps2Busy == 0
	if ok && command {
		arch.Out8(ps2Status, c)
	} else if ok {
		arch.Out8(ps2Data, c)
	}
	apiUnlock(d)
	return ok
}
