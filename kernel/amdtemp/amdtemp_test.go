package amdtemp

import "testing"

func TestMilli(t *testing.T) {
	for _, c := range []struct {
		v    uint32
		want int
	}{
		{0, 0}, {400 << 21, 50000}, {(400+392)<<21 | rangeSel, 50000}, {(401+392)<<21 | tjSel, 50125},
		{400<<21 | 1<<16, 50000}, {2047 << 21, 255875},
	} {
		if got := milli(c.v); got != c.want {
			t.Errorf("milli(%#x) = %d, want %d", c.v, got, c.want)
		}
	}
}
