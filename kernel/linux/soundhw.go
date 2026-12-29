package linux

import "math/bits"

// The hardware parameters of ALSA: a program and the kernel narrow a set of
// configurations together. Some parameters are masks, the others intervals
// that depend on each other by arithmetic.

const (
	hwAccess, hwFormat, hwSubformat = 0, 1, 2
	hwFirst                         = 8 // of the intervals
	hwSampleBits                    = 8
	hwFrameBits                     = 9
	hwChannels                      = 10
	hwRate                          = 11
	hwPeriodTime                    = 12
	hwPeriodSize                    = 13
	hwPeriodBytes                   = 14
	hwPeriods                       = 15
	hwBufferTime                    = 16
	hwBufferSize                    = 17
	hwBufferBytes                   = 18
	hwTick                          = 19

	hwParamsSize = 608

	accessMmap, accessRW = 0, 3 // interleaved
	formatS16            = 2
	soundRate            = 48000
	soundFrame           = 4 // bytes: two channels of 16 bits

	periodMin, bufferMin = 256, 1024 // frames: the mixer looks every few ms
	bufferMax            = 131072

	// mmap, valid while mapped, interleaved, blocks, pause
	pcmInfo = 0x1 | 0x2 | 0x100 | 0x10000 | 0x80000
)

const maxU32 = ^uint32(0)

type interval struct {
	min, max         uint32
	openMin, openMax bool
	integer, empty   bool
}

func between(a, b uint32) interval { return interval{min: a, max: b} }

// narrow makes i the part of it that is in v too; ok: something is left.
func (i *interval) narrow(v interval) (changed, ok bool) {
	was := *i
	if i.empty {
		return false, false
	}
	if i.min < v.min || i.min == v.min && !i.openMin && v.openMin {
		i.min, i.openMin = v.min, v.openMin
	}
	if i.max > v.max || i.max == v.max && !i.openMax && v.openMax {
		i.max, i.openMax = v.max, v.openMax
	}
	i.integer = i.integer || v.integer
	if i.integer {
		if i.openMin && i.min < maxU32 {
			i.min, i.openMin = i.min+1, false
		}
		if i.openMax && i.max > 0 {
			i.max, i.openMax = i.max-1, false
		}
	} else if !i.openMin && !i.openMax && i.min == i.max {
		i.integer = true
	}
	if i.min > i.max || i.min == i.max && (i.openMin || i.openMax) {
		i.empty = true
		return true, false
	}
	return *i != was, true
}

// scale is a*b/k, rounded down; rest: something was lost.
func scale(a, b, k uint32) (v uint32, rest bool) {
	if k == 0 {
		return maxU32, false
	}
	hi, lo := bits.Mul64(uint64(a), uint64(b))
	if hi != 0 || lo/uint64(k) > uint64(maxU32) {
		return maxU32, false
	}
	return uint32(lo / uint64(k)), lo%uint64(k) != 0
}

// product is a*b/k.
func product(a, b interval, k uint32) interval {
	var c interval
	var lost bool
	c.min, lost = scale(a.min, b.min, k)
	c.openMin = lost || a.openMin || b.openMin
	c.max, lost = scale(a.max, b.max, k)
	if c.openMax = a.openMax || b.openMax; lost {
		c.max, c.openMax = c.max+1, true
	}
	c.integer = k == 1 && a.integer && b.integer
	return c
}

// quotient is a*k/b.
func quotient(a interval, k uint32, b interval) interval {
	var c interval
	var lost bool
	c.min, lost = scale(a.min, k, b.max)
	c.openMin = lost || a.openMin || b.openMax
	if b.min == 0 {
		c.max = maxU32
		return c
	}
	c.max, lost = scale(a.max, k, b.min)
	if c.openMax = a.openMax || b.openMin; lost {
		c.max, c.openMax = c.max+1, true
	}
	return c
}

// hwParams is struct snd_pcm_hw_params.
type hwParams struct {
	flags                          uint32
	masks                          [3][8]uint32
	in                             [12]interval
	rmask, cmask, info             uint32
	msbits, rateNum, rateDen, fifo uint32
}

func parseHW(b []byte) (h hwParams) {
	h.flags = le32(b)
	for m := range h.masks {
		for w := range h.masks[m] {
			h.masks[m][w] = le32(b[4+m*32+w*4:])
		}
	}
	for i := range h.in {
		o := b[260+i*12:]
		f := le32(o[8:])
		h.in[i] = interval{le32(o), le32(o[4:]), f&1 != 0, f&2 != 0, f&4 != 0, f&8 != 0}
	}
	h.rmask = le32(b[512:])
	return
}

// put writes what may have changed back over the caller's bytes.
func (h *hwParams) put(b []byte) {
	for m := range h.masks {
		for w := range h.masks[m] {
			put32(b[4+m*32+w*4:], h.masks[m][w])
		}
	}
	for i, v := range h.in {
		o, f := b[260+i*12:], uint32(0)
		for n, on := range []bool{v.openMin, v.openMax, v.integer, v.empty} {
			if on {
				f |= 1 << n
			}
		}
		put32(o, v.min)
		put32(o[4:], v.max)
		put32(o[8:], f)
	}
	for i, v := range []uint32{h.rmask, h.cmask, h.info, h.msbits, h.rateNum, h.rateDen} {
		put32(b[512+i*4:], v)
	}
	put64(b[536:], uint64(h.fifo))
}

func (h *hwParams) at(p int) *interval { return &h.in[p-hwFirst] }

// hwCan is what we can do.
var hwCan = map[int]interval{
	hwSampleBits: between(16, 16), hwFrameBits: between(32, 32), hwChannels: between(2, 2), hwRate: between(soundRate, soundRate),
	hwPeriodSize: {min: periodMin, max: bufferMax / 2, integer: true}, hwPeriods: {min: 2, max: 32, integer: true},
	hwBufferSize: {min: bufferMin, max: bufferMax, integer: true}, hwPeriodBytes: between(periodMin*soundFrame, bufferMax/2*soundFrame),
	hwBufferBytes: between(bufferMin*soundFrame, bufferMax*soundFrame),
}

// refine leaves of h what is possible; false: nothing is.
func (h *hwParams) refine() bool {
	was := *h
	h.info, h.fifo = pcmInfo, 0
	for m, can := range [3]uint32{1<<accessMmap | 1<<accessRW, 1 << formatS16, 1} {
		h.masks[m][0] &= can
		for w := 1; w < 8; w++ {
			h.masks[m][w] = 0
		}
		if h.masks[m][0] == 0 {
			return false
		}
	}
	for p := hwFirst; p < hwTick; p++ {
		if c, there := hwCan[p]; there {
			if _, ok := h.at(p).narrow(c); !ok {
				return false
			}
		}
	}
	const us = 1000000
	for again, n := true, 0; again && n < 100; n++ {
		again = false
		v := func(p int) interval { return *h.at(p) }
		for _, r := range []struct {
			p int
			f func() interval
		}{
			{hwPeriods, func() interval { return quotient(v(hwBufferSize), 1, v(hwPeriodSize)) }},
			{hwPeriodSize, func() interval { return quotient(v(hwBufferSize), 1, v(hwPeriods)) }},
			{hwPeriodSize, func() interval { return quotient(v(hwPeriodBytes), 8, v(hwFrameBits)) }},
			{hwPeriodSize, func() interval { return product(v(hwPeriodTime), v(hwRate), us) }},
			{hwBufferSize, func() interval { return product(v(hwPeriodSize), v(hwPeriods), 1) }},
			{hwBufferSize, func() interval { return quotient(v(hwBufferBytes), 8, v(hwFrameBits)) }},
			{hwBufferSize, func() interval { return product(v(hwBufferTime), v(hwRate), us) }},
			{hwPeriodBytes, func() interval { return product(v(hwPeriodSize), v(hwFrameBits), 8) }},
			{hwBufferBytes, func() interval { return product(v(hwBufferSize), v(hwFrameBits), 8) }},
			{hwPeriodTime, func() interval { return quotient(v(hwPeriodSize), us, v(hwRate)) }},
			{hwBufferTime, func() interval { return quotient(v(hwBufferSize), us, v(hwRate)) }},
		} {
			changed, ok := h.at(r.p).narrow(r.f())
			if !ok {
				return false
			}
			again = again || changed
		}
	}
	h.msbits, h.rateNum, h.rateDen = 16, soundRate, 1
	h.cmask = 0
	for m := range h.masks {
		if h.masks[m] != was.masks[m] {
			h.cmask |= 1 << m
		}
	}
	for i := range h.in {
		if h.in[i] != was.in[i] {
			h.cmask |= 1 << (hwFirst + i)
		}
	}
	h.rmask = 0
	return true
}

// choose picks one configuration: the first access, the shortest period,
// the longest buffer.
func (h *hwParams) choose() bool {
	if !h.refine() {
		return false
	}
	h.masks[hwAccess][0] &= -h.masks[hwAccess][0]
	least := func(v interval) interval {
		m := v.min
		if v.openMin {
			m++
		}
		if !v.integer && v.openMin { // (all that is between m-1 and m)
			return interval{min: v.min, max: m, openMin: true, openMax: true}
		}
		return between(m, m)
	}
	for _, p := range []int{hwChannels, hwRate, hwPeriodTime} {
		if h.at(p).narrow(least(*h.at(p))); !h.refine() {
			return false
		}
	}
	b := h.at(hwBufferSize)
	b.min = b.max
	if !h.refine() {
		return false
	}
	p := h.at(hwPeriodSize)
	if p.max = p.min; !h.refine() {
		return false
	}
	t := h.at(hwTick)
	t.max = t.min
	return h.at(hwBufferSize).min == h.at(hwBufferSize).max
}
