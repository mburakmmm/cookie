package linux

import (
	"io"
	"math/rand"
	"testing"
	"unsafe"

	"cookie/shim"
)

func anyHW() (h hwParams) {
	for m := range h.masks {
		for w := range h.masks[m] {
			h.masks[m][w] = maxU32
		}
	}
	for i := range h.in {
		h.in[i].max = maxU32
	}
	return
}

func exact(h *hwParams, p int, v uint32) bool { return h.at(p).min <= v && v <= h.at(p).max }

// Whatever is asked for, refine leaves exactly what is asked for and
// possible: compared with all configurations, one by one.
func TestSoundRefine(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for n := range 300 {
		h := anyHW()
		var asked []int
		for _, p := range []int{hwPeriodSize, hwPeriods, hwBufferSize} {
			if r.Intn(2) == 0 {
				continue
			}
			lo := uint32(r.Intn(map[int]int{hwPeriodSize: 9000, hwPeriods: 40, hwBufferSize: 40000}[p]))
			*h.at(p) = between(lo, lo+uint32(r.Intn(3))*lo/2)
			asked = append(asked, p)
		}
		was := h
		ok := h.refine()
		found := false
		for per := uint32(periodMin); per <= bufferMax/2 && !found; per++ {
			for k := uint32(2); k <= 32; k++ {
				b := per * k
				if b < bufferMin || b > bufferMax || !exact(&was, hwPeriodSize, per) || !exact(&was, hwPeriods, k) || !exact(&was, hwBufferSize, b) {
					continue
				}
				found = true
				if ok && (!exact(&h, hwPeriodSize, per) || !exact(&h, hwPeriods, k) || !exact(&h, hwBufferSize, b)) {
					t.Fatalf("%d: %v lost %d*%d", n, asked, per, k)
				}
			}
		}
		if found && !ok {
			t.Fatalf("%d: %v: refused, though possible: %+v", n, asked, was.in)
		}
		if h = was; ok && h.choose() {
			per, k, b := h.at(hwPeriodSize), h.at(hwPeriods), h.at(hwBufferSize)
			if per.min != per.max || k.min != k.max || b.min != b.max || per.min*k.min != b.min || !found {
				t.Fatalf("%d: chose %+v %+v %+v", n, *per, *k, *b)
			}
		} else if found && ok {
			t.Logf("%d: %v possible, and nothing chosen", n, asked)
		}
	}
}

func FuzzSoundParams(f *testing.F) {
	f.Add(make([]byte, hwParamsSize))
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) < hwParamsSize {
			return
		}
		h := parseHW(b)
		if h.choose() {
			if n := h.at(hwBufferSize).min; n < bufferMin || n > bufferMax || h.at(hwPeriodSize).min == 0 {
				t.Fatalf("%+v", h.in)
			}
		}
		h.put(b)
	})
}

type fakeRing struct{ pages [][]byte }

func (r *fakeRing) Pages() [][]byte { return r.pages }
func (r *fakeRing) Start() error    { return nil }
func (r *fakeRing) Stop()           {}
func (r *fakeRing) Pos() int        { return 0 }

// give: what the card records arrives in the program's buffer, also around
// its end; mix: what programs play is added and cut off at the most.
func TestSoundFrames(t *testing.T) {
	k := &Kernel{fs: newVFS(), procs: map[int]*Process{}, fdChange: make(chan struct{}), log: io.Discard}
	k.AttachSound(SoundCard{ID: "T", Play: &fakeRing{}, Capture: &fakeRing{}})
	k.mu.Lock()
	defer k.mu.Unlock()
	open := func(minor uint32) *pcmFile {
		c, e := k.sound.open(&openFile{}, minor)
		if e != 0 {
			t.Fatal(e)
		}
		p := c.(*pcmFile)
		p.buf = &shmObj{refs: 1, size: 2 * pageSize, pages: map[int64]uintptr{}}
		for i := range int64(2) {
			p.buf.pages[i] = testFrame(t)
		}
		p.size, p.period, p.boundary, p.availMin, p.stop = 2000, 500, 2000<<40, 1, 2000
		p.state = pcmRunning
		return p
	}
	rec := open(24)
	next, seen := uint16(0), uint16(0)
	for i, n := range []int{700, 900, 1, 1300, 2000, 333} {
		b := make([]byte, n*soundFrame)
		for j := 0; j < len(b); j += 2 {
			put16(b[j:], next)
			next++
		}
		rec.d.give(b)
		if a := rec.avail(); a != uint64(n) || rec.state != map[bool]int{true: pcmXrun, false: pcmRunning}[n == 2000] {
			t.Fatalf("step %d: %d frames, state %d", i, a, rec.state)
		}
		rec.state = pcmRunning
		rec.each(rec.appl, rec.avail(), func(_ uint64, b []byte) {
			for j := 0; j < len(b); j += 2 {
				if le16(b[j:]) != seen {
					t.Fatalf("step %d: %d, not %d", i, le16(b[j:]), seen)
				}
				seen++
			}
		})
		rec.appl = rec.hw
	}
	var l []*pcmFile
	for range 3 {
		p := open(16)
		p.each(0, 2000, func(i uint64, b []byte) {
			for j := 0; j < len(b); j += 4 {
				put16(b[j:], 15000)
				put16(b[j+2:], uint16(0xffff-uint16(i)-uint16(j/4)))
			}
		})
		p.appl = 1500
		l = append(l, p)
	}
	l[2].appl = 100
	l[2].stop = 1 << 62 // goes on without data
	l[1].appl, l[1].state = 200, pcmDraining
	out, acc := make([]byte, 400*soundFrame), make([]int32, 800)
	l[0].d.mix(acc, out)
	for i, want := range map[int]int16{0: 32767, 199: 32767, 200: 30000, 399: 30000} {
		if v := int16(le16(out[i*4:])); v != want {
			t.Errorf("left at %d: %d, not %d", i, v, want)
		}
	}
	if v := int16(le16(out[4*10+2:])); v != -11*3 {
		t.Errorf("right at 10: %d", v)
	}
	if l[0].hw != 400 || l[1].state != pcmSetup || l[2].state != pcmRunning {
		t.Errorf("after: %d, %d, %d", l[0].hw, l[1].state, l[2].state)
	}
	for range 3 { // 1500 frames there, 1600 played: the end
		l[0].d.mix(acc, out)
	}
	if v := int16(le16(out[399*4:])); l[0].state != pcmXrun || l[0].hw != 1600 || v != 15000 {
		t.Errorf("state %d at %d: %d", l[0].state, l[0].hw, v)
	}
}

var testFrames [][]byte

func testFrame(t *testing.T) uintptr {
	b := make([]byte, pageSize)
	testFrames = append(testFrames, b)
	return uintptr(unsafe.Pointer(&b[0])) - shim.PhysToVirt(0)
}
