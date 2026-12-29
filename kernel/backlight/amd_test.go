package backlight

import "testing"

// chip has the registers as the description says: a change waits until the
// lock is given back.
type chip struct {
	t    *testing.T
	r    map[uintptr]uint32
	next uint32
	wait int
}

func (c *chip) read(at uintptr) uint32 {
	if at == regLock && c.wait > 0 {
		c.wait--
		return c.r[at] | lockPending
	}
	return c.r[at]
}

func (c *chip) write(at uintptr, v uint32) {
	switch at {
	case regCtl:
		if c.r[regLock]&(lockHeld|lockAlone) != lockHeld|lockAlone {
			c.t.Error("written without the lock")
		}
		c.next = v
		return
	case regLock:
		if c.r[at]&lockHeld != 0 && v&lockHeld == 0 {
			c.r[regCtl], c.wait = c.next, 3
		}
	default:
		c.t.Errorf("a write to %#x", at)
	}
	c.r[at] = v &^ lockPending
}

func TestLight(t *testing.T) {
	for _, period := range []uint32{0x000c0fa0, 0x0000ffff, 0x00000fa0, 0x00060024} {
		bits := period >> 16 & 15
		if bits == 0 {
			bits = 16
		}
		full := uint64(period&(1<<bits-1)) << 16 >> bits
		c := &chip{t: t, r: map[uintptr]uint32{regCtl: ctlOn | 1<<30 | uint32(full/2), regPeriod: period, regLock: 0x00010000}}
		l, err := open(c)
		if err != nil {
			t.Fatal(err)
		}
		if v := l.get(); v < 120 || v > 135 {
			t.Errorf("period %#x: half is %d", period, v)
		}
		for _, v := range []int{0, 1, 13, 128, 254, 255, 300, -5} {
			l.set(v)
			w := max(0, min(v, steps))
			if g := l.get(); g < w-2 || g > w+2 || w%255 == 0 && g != w {
				t.Errorf("period %#x: set %d, is %d", period, v, g)
			}
			if c.r[regCtl]>>30 != 3 || c.r[regLock] != 0x00010000|lockAlone {
				t.Errorf("other bits changed: %#x %#x", c.r[regCtl], c.r[regLock])
			}
		}
		if got := uint64(c.r[regCtl] & 0xffff); got != 0 {
			t.Errorf("off is %d", got)
		}
	}
	for _, r := range [][2]uint32{{0, 0x000c0fa0}, {ctlOn | 500, 0}, {0xffffffff, 0xffffffff}, {ctlOn | 1, 0x000c0fa0}, {500, 0x000c0fa0}} {
		if _, err := open(&chip{t: t, r: map[uintptr]uint32{regCtl: r[0], regPeriod: r[1]}}); err == nil {
			t.Errorf("%#x was taken", r)
		}
	}
}
