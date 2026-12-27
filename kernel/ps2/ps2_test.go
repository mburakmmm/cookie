package ps2

import (
	"fmt"
	"io"
	"strings"
	"testing"
	"time"
)

// model is a controller with a keyboard.
type model struct {
	out         []byte // for the driver
	ctr         byte
	cmd         byte
	sent        []byte // what the keyboard got
	deaf, mute  bool   // the controller takes nothing; the keyboard says nothing
	noTranslate bool
	resend      int // answers so many commands with "again"
}

func (m *model) write(command bool, c byte) bool {
	switch {
	case m.deaf:
		return false
	case command:
		if m.cmd = c; c == cmdReadCTR {
			m.out = append(m.out, m.ctr)
		}
	case m.cmd == cmdWriteCTR:
		m.cmd = 0
		if m.ctr = c; m.noTranslate {
			m.ctr &^= ctrTranslate
		}
	default:
		if m.sent = append(m.sent, c); m.mute {
		} else if m.resend > 0 {
			m.resend--
			m.out = append(m.out, kbdResend)
		} else {
			m.out = append(m.out, kbdAck)
		}
	}
	return true
}

func (m *model) read() (byte, bool) {
	if len(m.out) == 0 {
		return 0, false
	}
	c := m.out[0]
	m.out = m.out[1:]
	return c, true
}

func typed(bytes ...byte) string {
	var s strings.Builder
	kb := newKeyboard(&model{out: bytes}, io.Discard)
	kb.emit = func(t, c uint16, v int32) {
		if t == evKey {
			fmt.Fprintf(&s, "%d=%d ", c, v)
		} else if t == evMsc {
			fmt.Fprintf(&s, "%#x:", v)
		}
	}
	kb.take()
	return strings.TrimSpace(s.String())
}

func TestKeys(t *testing.T) {
	for _, c := range []struct {
		in   string
		want string
	}{
		{"\x1e\x9e", "0x1e:30=1 0x1e:30=0"},
		{"\xe0\x48\xe0\xc8", "0xc8:103=1 0xc8:103=0"},
		{"\xe0\x2a\xe0\x47\xe0\xc7\xe0\xaa", "0xc7:102=1 0xc7:102=0"},
		{"\xe1\x1d\x45\xe1\x9d\xc5\x1e", "0xc5:119=1 0xc5:119=0 0x1e:30=1"},
		{"\xe1\x1e\x45\x1e", "0x1e:30=1"},           // not Pause
		{"\x1e\xff\x00\x9e", "0x1e:30=1 0x1e:30=0"}, // keys were lost
		{"\xf2\xf1", "0x172:122=1 122=0 0x171:123=1 123=0"},
		{"\xfa\x1e", "0x7a:0x1e:30=1"},      // no command waits
		{"\x1e\x1e", "0x1e:30=1 0x1e:30=1"}, // too soon for a repeat
	} {
		if got := typed([]byte(c.in)...); got != c.want {
			t.Errorf("%x: %q, not %q", c.in, got, c.want)
		}
	}
}

func TestController(t *testing.T) {
	m := &model{out: []byte{1, 2, 3}, ctr: ctrKbdOff | ctrAuxIRQ}
	if err := newKeyboard(m, io.Discard).controller(); err != nil || m.ctr != ctrKbdIRQ|ctrAuxOff|ctrTranslate || len(m.out) != 0 || m.cmd != cmdKbdOn {
		t.Errorf("%v %+v", err, m)
	}
	if err := newKeyboard(&model{noTranslate: true}, io.Discard).controller(); err == nil || !strings.Contains(err.Error(), "translate") {
		t.Error(err)
	}
	if err := newKeyboard(&model{deaf: true}, io.Discard).controller(); err == nil {
		t.Error("a deaf controller")
	}
}

type hook struct {
	*model
	after func()
}

func (h hook) write(command bool, c byte) bool {
	ok := h.model.write(command, c)
	h.after()
	return ok
}

// TestCommand: keys typed while the keyboard answers are not lost, "again"
// is heard, and silence is an error, not a hang.
func TestCommand(t *testing.T) {
	run := func(m *model) (string, error) {
		var keys strings.Builder
		kb := newKeyboard(m, io.Discard)
		kb.emit = func(typ, c uint16, v int32) {
			if typ == evKey {
				fmt.Fprint(&keys, c, v, " ")
			}
		}
		kb.p = hook{m, func() { // the interrupt: a key, then the answer
			m.out = append([]byte{0x1e}, m.out...)
			kb.take()
		}}
		err := kb.command(kbdLEDs, 7)
		return keys.String(), err
	}
	m := &model{resend: 2}
	if keys, err := run(m); err != nil || fmt.Sprintf("%x", m.sent) != "ededed07" || !strings.HasPrefix(keys, "30 1") {
		t.Errorf("%v %x %q", err, m.sent, keys)
	}
	if _, err := run(&model{resend: 9}); err == nil {
		t.Error("a keyboard that refuses")
	}
	start := time.Now()
	if _, err := run(&model{mute: true}); err == nil || time.Since(start) > 5*time.Second {
		t.Error("a silent keyboard:", err, time.Since(start))
	}
}

func TestRate(t *testing.T) {
	for _, c := range [][4]uint32{{250, 33, 250, 33}, {251, 34, 500, 37}, {0, 0, 250, 33}, {9999, 9999, 1000, 500}} {
		if d, p := rate(c[0], c[1]); d != c[2] || p != c[3] {
			t.Error(c, d, p)
		}
	}
	if rateByte(1000, 500) != 0x7f || rateByte(250, 33) != 0 || rateByte(500, 100) != 0x2c {
		t.Error("rate byte")
	}
}
