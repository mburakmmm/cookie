package nvme

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"math/rand"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"cookie/arch"
	"cookie/shim"
)

// fake is a controller in ordinary memory, with a disk of 1 MiB. Its
// faults are what a broken one does. Not for -race: the detector does not see
// that registers put its accesses to memory in order.
type fake struct {
	t        *testing.T
	reg      uintptr
	disk     []byte
	word     uint32
	sq, cq   [2]uintptr
	head     [2]uint32 // of the submission queues
	tail     [2]uint32
	phase    [2]uint32
	enabled  bool
	fault    atomic.Int32
	garbage  *rand.Rand
	stop     chan struct{}
	finished sync.WaitGroup
	cmds     atomic.Uint32
}

const (
	good    = iota
	silent  // takes commands and never ends them
	failing // ends them with a status
	garbled // ends them with nonsense besides the answer
	dead    // reads as ones: taken out
	stuck   // silent, and does not reset
	quiet   // ends them without an interrupt
)

var keep [][]byte

func page() (uintptr, uintptr) {
	b := make([]byte, 2*shim.PageSize)
	pageMu.Lock()
	keep = append(keep, b)
	pageMu.Unlock()
	p := (uintptr(unsafe.Pointer(&b[0])) + shim.PageSize - 1) &^ (shim.PageSize - 1)
	return p, p
}

var pageMu sync.Mutex

func newFake(t *testing.T) *fake {
	dmaAlloc, dmaFree = page, func(uintptr) {}
	f := &fake{t: t, disk: make([]byte, 1<<20), stop: make(chan struct{}), garbage: rand.New(rand.NewSource(1))}
	regs := make([]byte, 4*shim.PageSize)
	pageMu.Lock()
	keep = append(keep, regs)
	pageMu.Unlock()
	f.reg = (uintptr(unsafe.Pointer(&regs[0])) + shim.PageSize - 1) &^ (shim.PageSize - 1)
	arch.MMIOWrite32(f.reg, 1<<24|1023) // ready within 1 s, queues of 1024
	arch.MMIOWrite32(f.reg+4, 1<<5)
	arch.MMIOWrite32(f.reg+regVersion, 0x10400)
	f.finished.Go(f.run)
	t.Cleanup(func() { close(f.stop); f.finished.Wait() })
	return f
}

func (f *fake) run() {
	for ; ; time.Sleep(20 * time.Microsecond) {
		select {
		case <-f.stop:
			return
		default:
		}
		if f.fault.Load() == dead {
			for r := uintptr(0); r < 0x40; r += 4 {
				arch.MMIOWrite32(f.reg+r, ^uint32(0))
			}
			continue
		}
		on := arch.MMIORead32(f.reg+regConfig)&ccEnable != 0
		if on != f.enabled {
			if !on && f.fault.Load() == stuck {
				continue
			}
			f.enabled = on
			f.head, f.tail, f.phase = [2]uint32{}, [2]uint32{}, [2]uint32{1, 1}
			for i := uintptr(0); i < 4; i++ {
				arch.MMIOWrite32(f.reg+regBells+4*i, 0)
			}
			f.sq[0], f.cq[0] = uintptr(arch.MMIORead32(f.reg+regSQ))|uintptr(arch.MMIORead32(f.reg+regSQ+4))<<32, uintptr(arch.MMIORead32(f.reg+regCQ))|uintptr(arch.MMIORead32(f.reg+regCQ+4))<<32
			v := uint32(0)
			if on {
				v = stReady
			}
			arch.MMIOWrite32(f.reg+regStatus, v)
		}
		if !on {
			continue
		}
		for q := range f.sq {
			for f.head[q] != arch.MMIORead32(f.reg+regBells+uintptr(q)*8) {
				var m command
				for i := range m {
					m[i] = arch.MMIORead32(f.sq[q] + uintptr(f.head[q])*64 + uintptr(i)*4)
				}
				f.head[q] = (f.head[q] + 1) % queueLen
				f.cmds.Add(1)
				f.serve(q, m)
			}
		}
	}
}

func (f *fake) answer(q int, id, st uint32) {
	e := f.cq[q] + uintptr(f.tail[q])*16
	arch.MMIOWrite32(e+8, f.head[q])
	arch.Barrier()
	arch.MMIOWrite32(e+12, id&0xffff|f.phase[q]<<16|st<<17)
	if f.tail[q]++; f.tail[q] == queueLen {
		f.tail[q], f.phase[q] = 0, f.phase[q]^1
	}
}

func (f *fake) serve(q int, m command) {
	mode := f.fault.Load()
	if q == 1 {
		switch mode {
		case silent, stuck:
			return
		case failing:
			f.answer(q, m[0]>>16, 2<<8|0x81) // unrecovered read error
			atomic.AddUint32(&f.word, 1)
			return
		case garbled:
			for i := f.garbage.Intn(3); i > 0; i-- {
				id := uint32(f.garbage.Intn(1 << 16))
				if id&0xffff >= queueLen-1 {
					f.answer(q, id, 0)
				}
			}
		}
	}
	at := func(i uint32) []byte { // the i-th page of the data
		a := uintptr(m[6]) | uintptr(m[7])<<32
		b := uintptr(m[8]) | uintptr(m[9])<<32
		n := (m[12]&0xffff + 1 + 7) / 8
		if i == 1 && n == 2 {
			a = b
		} else if i > 0 {
			a = uintptr(arch.MMIORead32(b+uintptr(i-1)*8)) | uintptr(arch.MMIORead32(b+uintptr(i-1)*8+4))<<32
		}
		return unsafe.Slice((*byte)(unsafe.Pointer(a)), shim.PageSize)
	}
	st := uint32(0)
	switch op := m[0] & 0xff; {
	case q == 0 && op == admIdentify:
		b := at(0)
		switch m[10] {
		case 1:
			copy(b[4:], "SERIAL              Fake disk")
			b[77], b[516] = 5, 1
		case 2:
			b[0] = 1
		case 0:
			binary.LittleEndian.PutUint64(b, uint64(len(f.disk)/512))
			binary.LittleEndian.PutUint32(b[128:], 9<<16)
		}
	case q == 0 && op == admCreateSQ:
		f.sq[1] = uintptr(m[6]) | uintptr(m[7])<<32
	case q == 0 && op == admCreateCQ:
		f.cq[1] = uintptr(m[6]) | uintptr(m[7])<<32
	case q == 0:
	case op == opRead || op == opWrite:
		d := f.disk[uint64(m[10])*512:][:(m[12]&0xffff+1)*512]
		for i := uint32(0); len(d) > 0; i++ {
			n := min(len(d), shim.PageSize)
			if op == opRead {
				copy(at(i), d[:n])
			} else {
				copy(d[:n], at(i))
			}
			d = d[n:]
		}
	}
	f.answer(q, m[0]>>16, st)
	if mode != quiet {
		atomic.AddUint32(&f.word, 1)
	}
}

func open(t *testing.T) (*fake, *Disk) {
	f := newFake(t)
	c := &Controller{name: "test", log: io.Discard, limit: 100 * time.Millisecond, slot: make(chan *slot, slots), Gone: make(chan struct{})}
	if err := c.start(f.reg, 3*shim.PageSize, true, func() *uint32 { return &f.word }); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.die("end of the test") })
	if len(c.Disks) != 1 || c.Model != "Fake disk" || c.Serial != "SERIAL" || c.Disks[0].Size() != 1<<20 {
		t.Fatalf("found %+v %q %q", c.Disks, c.Model, c.Serial)
	}
	return f, c.Disks[0]
}

func TestReadWrite(t *testing.T) {
	f, d := open(t)
	f.fault.Store(garbled)
	want := make([]byte, 1<<20)
	rand.New(rand.NewSource(2)).Read(want)
	var w sync.WaitGroup
	for g := 0; g < 8; g++ { // more than there are slots
		w.Go(func() {
			r := rand.New(rand.NewSource(int64(g)))
			for at, end := g<<17, (g+1)<<17; at < end; {
				n := min((r.Intn(100)+1)*512, end-at)
				if err := d.WriteAt(want[at:at+n], int64(at)); err != nil {
					t.Error(err)
				}
				at += n
			}
			if err := d.Flush(); err != nil {
				t.Error(err)
			}
		})
	}
	w.Wait()
	got := make([]byte, 1<<20)
	if err := d.ReadAt(got, 0); err != nil || !bytes.Equal(got, want) || !bytes.Equal(f.disk, want) {
		t.Fatal("not what was written", err)
	}
	for _, a := range [][2]int64{{1 << 20, 512}, {-512, 512}, {1, 512}, {0, 100}, {1<<20 - 512, 1024}} {
		if d.ReadAt(make([]byte, a[1]), a[0]) == nil || d.WriteAt(make([]byte, a[1]), a[0]) == nil {
			t.Errorf("access at %d of %d allowed", a[0], a[1])
		}
	}
}

func TestStatus(t *testing.T) {
	f, d := open(t)
	f.fault.Store(failing)
	var s status
	if err := d.ReadAt(make([]byte, 512), 0); !errors.As(err, &s) || s != 0x281 {
		t.Fatal(err)
	}
	f.fault.Store(good)
	if err := d.ReadAt(make([]byte, 512), 0); err != nil || d.c.Resets.Load() != 0 {
		t.Fatal(err)
	}
}

func TestTimeoutThenReset(t *testing.T) {
	f, d := open(t)
	f.fault.Store(silent)
	time.AfterFunc(150*time.Millisecond, func() { f.fault.Store(good) })
	var w sync.WaitGroup
	for i := range 6 { // all of them come through one or two resets
		w.Go(func() {
			if err := d.WriteAt(bytes.Repeat([]byte{byte(i + 1)}, 512), int64(i)*512); err != nil {
				t.Error(err)
			}
		})
	}
	w.Wait()
	for i := range 6 {
		if f.disk[i*512] != byte(i+1) {
			t.Error("lost", i)
		}
	}
	if n := d.c.Resets.Load(); n < 1 || n > 3 {
		t.Error("resets", n)
	}
}

func TestSilentForGood(t *testing.T) {
	f, d := open(t)
	f.fault.Store(silent)
	if err := d.ReadAt(make([]byte, 512), 0); !errors.Is(err, errTimeout) {
		t.Fatal(err)
	}
	f.fault.Store(stuck)
	if err := d.ReadAt(make([]byte, 512), 0); err == nil {
		t.Fatal("no error")
	}
	select {
	case <-d.c.Gone:
	case <-time.After(3 * time.Second):
		t.Fatal("a controller that does not reset is kept")
	}
	if err := d.Flush(); !errors.Is(err, ErrGone) {
		t.Fatal(err)
	}
}

func TestLostInterrupt(t *testing.T) {
	f, d := open(t)
	f.fault.Store(quiet)
	if err := d.ReadAt(make([]byte, 512), 0); err != nil || d.c.Resets.Load() != 0 {
		t.Fatal(err)
	}
}

func TestTakenOut(t *testing.T) {
	f, d := open(t)
	f.fault.Store(silent)
	time.AfterFunc(20*time.Millisecond, func() { f.fault.Store(dead) })
	done := make(chan error, 1)
	go func() { done <- d.ReadAt(make([]byte, 512), 0) }()
	select {
	case err := <-done:
		if !errors.Is(err, ErrGone) {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the read hangs")
	}
	<-d.c.Gone
	if err := d.WriteAt(make([]byte, 512), 0); !errors.Is(err, ErrGone) {
		t.Fatal(err)
	}
	d.c.Shutdown()
}

func FuzzNamespace(f *testing.F) {
	b := make([]byte, 4096)
	b[0], b[130] = 8, 9
	f.Add(b)
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) < 4096 {
			return
		}
		if d, err := namespace(b); err == nil && (d.Size() <= 0 || d.Size()%512 != 0) {
			t.Fatal(d.Size())
		}
	})
}
