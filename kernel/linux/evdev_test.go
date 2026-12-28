package linux

import (
	"fmt"
	"io"
	"testing"
)

// Fingers in slots, by the rules of Linux's input-mt: a slot is only told
// when something about it changes, and each has its own old values.
func TestEvdevSlots(t *testing.T) {
	k, _ := testKernel(t)
	k.log = io.Discard
	emit := k.AddInput(InputDevice{Name: "pad", Bits: map[int][]byte{evAbs: {3, 0, 0, 0, 0, 0x80, 0x60, 2}},
		Abs: map[int][5]int32{0: {0, 100}, 1: {0, 100}, 0x2f: {0, 4}, 0x35: {0, 100}, 0x36: {0, 100}, 0x39: {0, 65535}}})
	in := k.inputs[0]
	c := &evdevFile{d: in, f: &openFile{}}
	in.clients[c] = true
	packet := func(ev ...int32) string {
		for i := 0; i < len(ev); i += 2 {
			emit(evAbs, uint16(ev[i]), ev[i+1])
		}
		emit(0, 0, 0)
		s := ""
		for _, e := range c.q {
			s += fmt.Sprintf("%x=%d ", e.code, e.value)
		}
		c.q = nil
		return s
	}
	for i, w := range []struct{ got, want string }{
		{packet(0x2f, 0, 0x39, 7, 0x35, 10, 0x36, 20, 0x2f, 1, 0x39, 8, 0x35, 10, 0x36, 20, 0, 10), "39=7 35=10 36=20 2f=1 39=8 35=10 36=20 0=10 0=0 "},
		{packet(0x2f, 0, 0x39, 7, 0x35, 10, 0x36, 20, 0x2f, 1, 0x39, 8, 0x35, 11, 0x36, 20, 0, 10), "35=11 0=0 "},
		{packet(0x2f, 0, 0x35, 10, 0x2f, 1, 0x35, 11), ""},
		{packet(0x2f, 0, 0x39, -1, 0x2f, 9, 0x2f, 1), "2f=0 39=-1 0=0 "},
	} {
		if w.got != w.want {
			t.Errorf("packet %d: %s, not %s", i, w.got, w.want)
		}
	}
	if in.slots[1][0x39-0x30] != 8 || in.slots[2][0x39-0x30] != -1 {
		t.Error(in.slots)
	}
}
