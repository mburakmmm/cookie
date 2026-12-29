package linux

import (
	"math"
	"strings"
	"testing"
)

func TestLoad(t *testing.T) {
	k := &Kernel{}
	for range 12 { // a minute
		k.addLoad(2)
	}
	if math.Abs(k.load[0]-2*(1-math.Exp(-1))) > .001 || math.Abs(k.load[2]-2*(1-math.Exp(-1./15))) > .001 {
		t.Error(k.load)
	}
	for range 1000 {
		k.addLoad(0)
	}
	if k.load[0] > .001 {
		t.Error(k.load)
	}
	if s := procLoadavg(k, nil); !strings.HasPrefix(s, "0.00 ") || len(strings.Fields(s)) != 5 {
		t.Error(s)
	}
}
