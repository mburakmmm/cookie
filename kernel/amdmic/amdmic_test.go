package amdmic

import (
	"encoding/binary"
	"math"
	"testing"
)

// chip does what the coprocessor does with the registers we write.
type chip struct {
	t    *testing.T
	m    map[uintptr]uint32
	ring []uint32
	pa   uint64
	pos  uint32
	at   int
	dead uintptr // a register that does not answer as it should
}

func (c *chip) read(at uintptr) uint32 {
	switch {
	case at == c.dead:
		return c.m[at]
	case at == regPosition:
		return c.pos
	case at == regReset && c.m[at] == 1:
		return resetDone
	case at == regDMA && c.m[at] == 1:
		return 1 | running
	case at == regPowerState && c.m[regPower] == 1:
		return 0
	}
	return c.m[at]
}

func (c *chip) write(at uintptr, v uint32) {
	if at == regDMA && v == 1 && c.dead != regDMA {
		if c.m[regEnable] != 1 || c.m[regReset] != 0 || c.m[regRing] != window || c.m[regRingSize] != hwBytes || c.m[atuBase] != tableInside|valid {
			c.t.Fatal("started without being set up")
		}
		for i := range uintptr(ringPages) {
			if got := uint64(c.m[table+i*8]) | uint64(c.m[table+i*8+4]&^uint32(valid))<<32; got != c.pa+uint64(i)*pageSize || c.m[table+i*8+4]&valid == 0 {
				c.t.Fatalf("page %d is at %#x", i, got)
			}
		}
		c.at = 0
	}
	c.m[at] = v
}

func (c *chip) hear(n int, v func(i int) uint32) {
	for i := range n * 2 {
		c.ring[c.at] = v(i)
		c.at = (c.at + 1) % len(c.ring)
	}
	c.pos += uint32(n * 8)
}

func TestMic(t *testing.T) {
	c := &chip{t: t, m: map[uintptr]uint32{regPowerState: 3}, ring: make([]uint32, hwBytes/4), pa: 0x1_2345_6000, pos: 0xfffffff0}
	m := open(c, c.pa, c.ring)
	ctl := m.controls()
	ctl[0].Set([]int{least, least + 6})
	get := func(f int) (int16, int16) {
		b := m.Pages()[f*4/pageSize][f*4%pageSize:]
		return int16(binary.LittleEndian.Uint16(b)), int16(binary.LittleEndian.Uint16(b[2:]))
	}
	for range 2 { // and once more after the end
		if err := m.Start(); err != nil {
			t.Fatal(err)
		}
		if p := m.Pos(); p != 0 {
			t.Fatal("begins at", p)
		}
		// A tone on top of something constant: only the tone comes through.
		total, tone := 0, func(f int) float64 { return 3000 * math.Sin(float64(f)*2*math.Pi/48) } // 1 kHz
		for round := range 100 {
			c.hear(777, func(i int) uint32 { return uint32(int32((tone(total+i/2) + 7000) * 65536)) })
			if p := m.Pos(); p != (total+777)%frames {
				t.Fatal(p, total)
			}
			for i := range 777 {
				l, r := get((total + i) % frames)
				want := tone(total + i)
				if total+i < settle {
					want = 0
				} else if total < 2*settle {
					continue
				}
				if math.Abs(float64(l)-want) > 100 || math.Abs(float64(r)-want*1.9953) > 200 {
					t.Fatalf("round %d frame %d: %d %d, not %v", round, i, l, r, want)
				}
			}
			total += 777
		}
		m.Stop()
		if c.m[regEnable] != 0 || c.m[regDMA] != 0 {
			t.Fatal("it still listens")
		}
	}
	m.Start()
	ctl[0].Set([]int{loudest, 99})
	c.hear(settle, func(int) uint32 { return 0 })
	c.hear(1, func(int) uint32 { return 0x70000000 })
	m.Pos()
	if l, r := get(settle); l != 32767 || r != 32767 {
		t.Fatal("too loud must be the loudest", l, r)
	}
	ctl[1].Set([]int{0})
	c.hear(1, func(int) uint32 { return 0x70000000 })
	m.Pos()
	if l, r := get(settle + 1); l != 0 || r != 0 || ctl[1].Get()[0] != 0 {
		t.Fatal("not silent", l, r)
	}
}

func TestDead(t *testing.T) {
	for _, dead := range []uintptr{regDMA, regPowerState} {
		c := &chip{t: t, m: map[uintptr]uint32{regPowerState: 3}, ring: make([]uint32, hwBytes/4), pa: 0x1000, dead: dead}
		if err := open(c, 0x1000, c.ring).Start(); err == nil {
			t.Fatalf("%#x: no error", dead)
		}
	}
}
