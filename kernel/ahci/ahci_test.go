package ahci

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

// fake is a controller in ordinary memory with a disk of 1 MiB at port 2.
// Not for -race: the detector does not see that registers put its accesses
// to memory in order.
type fake struct {
	reg, port uintptr
	disk      []byte
	word      uint32
	fault     atomic.Int32
	resets    atomic.Int32
	stop      chan struct{}
	finished  sync.WaitGroup
}

const (
	good = iota
	silent
	failing
	unplugged
	dead
)

var (
	keep   [][]byte
	pageMu sync.Mutex
)

func memory(pages int) uintptr {
	b := make([]byte, (pages+1)*shim.PageSize)
	pageMu.Lock()
	keep = append(keep, b)
	pageMu.Unlock()
	return (uintptr(unsafe.Pointer(&b[0])) + shim.PageSize - 1) &^ (shim.PageSize - 1)
}

func (f *fake) rd(r uintptr) uint32    { return arch.MMIORead32(f.port + r) }
func (f *fake) wr(r uintptr, v uint32) { arch.MMIOWrite32(f.port+r, v) }

func newFake(t *testing.T) *fake {
	dmaAlloc = func() (uintptr, uintptr) { p := memory(1); return p, p }
	f := &fake{reg: memory(1), disk: make([]byte, 1<<20), stop: make(chan struct{})}
	f.port = f.reg + 0x100 + 2*0x80
	arch.MMIOWrite32(f.reg+hbaCap, 1<<31)
	arch.MMIOWrite32(f.reg+hbaPorts, 1<<2|1<<3)
	write32 = func(at uintptr, v uint32) {
		switch p := (*atomic.Uint32)(unsafe.Pointer(at)); at {
		case f.port + pxIRQ, f.port + pxErr, f.reg + hbaIRQ: // writing a one clears it
			p.And(^v)
		case f.port + pxIssue:
			p.Or(v)
		default:
			p.Store(v)
		}
	}
	f.wr(pxLink, 0x123)
	f.wr(pxSig, sigDisk)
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
		mode := f.fault.Load()
		if mode == dead {
			for r := uintptr(0); r < 0x300; r += 4 {
				arch.MMIOWrite32(f.reg+r, ^uint32(0))
			}
			atomic.AddUint32(&f.word, 1)
			continue
		}
		if c := arch.MMIORead32(f.reg + hbaCtl); c&ctlReset != 0 {
			arch.MMIOWrite32(f.reg+hbaCtl, c&^ctlReset)
		}
		if mode == unplugged && f.rd(pxLink) != 0 {
			f.wr(pxLink, 0)
			f.interrupt(1 << 22)
			continue
		}
		if f.rd(pxCtl)&15 == 1 {
			f.resets.Add(1)
			f.wr(pxIssue, 0)
			f.wr(pxTask, 0x50)
			for f.rd(pxCtl)&15 == 1 {
				time.Sleep(10 * time.Microsecond)
			}
		}
		c := f.rd(pxCmd)
		want := c &^ (cmdRuns | cmdFISRuns)
		if c&cmdStart != 0 {
			want |= cmdRuns
		}
		if c&cmdFIS != 0 {
			want |= cmdFISRuns
		}
		if want != c {
			f.wr(pxCmd, want)
		}
		if c&cmdStart == 0 {
			f.wr(pxIssue, 0)
			continue
		}
		if f.rd(pxIssue)&1 != 0 && mode != silent && mode != unplugged {
			f.serve(mode)
		}
	}
}

func (f *fake) interrupt(cause uint32) {
	(*atomic.Uint32)(unsafe.Pointer(f.port + pxIRQ)).Or(cause)
	(*atomic.Uint32)(unsafe.Pointer(f.reg + hbaIRQ)).Or(1 << 2)
	atomic.AddUint32(&f.word, 1)
}

func (f *fake) serve(mode int32) {
	if mode == failing {
		f.wr(pxTask, 0x4051) // uncorrectable
		f.interrupt(irqTask)
		for f.rd(pxCmd)&cmdStart != 0 {
			time.Sleep(10 * time.Microsecond)
		}
		f.wr(pxTask, 0x50)
		f.wr(pxIssue, 0)
		return
	}
	list := uintptr(f.rd(pxList)) | uintptr(f.rd(pxList+4))<<32
	head := arch.MMIORead32(list)
	table := uintptr(arch.MMIORead32(list+8)) | uintptr(arch.MMIORead32(list+12))<<32
	c := unsafe.Slice((*byte)(unsafe.Pointer(table)), 20)
	lba := int(c[4]) | int(c[5])<<8 | int(c[6])<<16
	var d []byte
	if n := int(c[12]) | int(c[13])<<8; c[2] == ataRead || c[2] == ataWrite {
		d = f.disk[lba*512:][:n*512]
	} else if c[2] == ataIdentify {
		d = make([]byte, 512)
		copy(d[20:], "ESIRLA              ")
		copy(d[54:], "aFekd si k                              ")
		binary.LittleEndian.PutUint16(d[2*83:], 1<<14|1<<10)
		binary.LittleEndian.PutUint64(d[200:], uint64(len(f.disk)/512))
	}
	for i := uintptr(0); i < uintptr(head>>16); i++ {
		e := table + 0x80 + 16*i
		p := unsafe.Slice((*byte)(unsafe.Pointer(uintptr(arch.MMIORead32(e))|uintptr(arch.MMIORead32(e+4))<<32)), arch.MMIORead32(e+12)&0x3fffff+1)
		if head>>6&1 != 0 {
			d = d[copy(d, p):]
		} else {
			d = d[copy(p, d):]
		}
	}
	arch.Barrier()
	f.wr(pxTask, 0x50)
	f.wr(pxIssue, 0)
	f.interrupt(1)
}

func open(t *testing.T) (*fake, *Port) {
	f := newFake(t)
	c := &Controller{name: "test", log: io.Discard}
	if err := c.start(f.reg, 0x1000, true, func() *uint32 { return &f.word }); err != nil {
		t.Fatal(err)
	}
	if len(c.ports) != 1 || c.ports[0].n != 2 || c.ports[0].Model != "Fake disk" || c.ports[0].Serial != "SERIAL" || c.ports[0].Size() != 1<<20 {
		t.Fatalf("found %+v", c.ports)
	}
	c.ports[0].SetLimit(100 * time.Millisecond)
	return f, c.ports[0]
}

func TestReadWrite(t *testing.T) {
	f, d := open(t)
	want := make([]byte, 1<<20)
	rand.New(rand.NewSource(2)).Read(want)
	var w sync.WaitGroup
	for g := 0; g < 4; g++ {
		w.Go(func() {
			r := rand.New(rand.NewSource(int64(g)))
			for at, end := g<<18, (g+1)<<18; at < end; {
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
	if n := d.Resets.Load(); n != 0 {
		t.Error("resets", n)
	}
}

func TestError(t *testing.T) {
	f, d := open(t)
	f.fault.Store(failing)
	var s taskError
	if err := d.ReadAt(make([]byte, 512), 0); !errors.As(err, &s) || s.status&1 == 0 {
		t.Fatal(err)
	}
	f.fault.Store(good)
	if err := d.ReadAt(make([]byte, 512), 0); err != nil {
		t.Fatal(err)
	}
}

func TestTimeoutThenReset(t *testing.T) {
	f, d := open(t)
	f.fault.Store(silent)
	time.AfterFunc(150*time.Millisecond, func() { f.fault.Store(good) })
	if err := d.WriteAt(bytes.Repeat([]byte{7}, 512), 512); err != nil || f.disk[512] != 7 {
		t.Fatal(err)
	}
	if n := f.resets.Load(); n < 1 || n > 2 || uint32(n) != d.Resets.Load() {
		t.Error("resets", n, d.Resets.Load())
	}
	f.fault.Store(silent)
	if err := d.ReadAt(make([]byte, 512), 0); !errors.Is(err, errTimeout) {
		t.Fatal(err)
	}
}

func TestUnplugged(t *testing.T) {
	for _, how := range []int32{unplugged, dead} {
		f, d := open(t)
		f.fault.Store(silent)
		d.SetLimit(time.Minute)
		time.AfterFunc(20*time.Millisecond, func() { f.fault.Store(how) })
		done := make(chan error, 1)
		go func() { done <- d.ReadAt(make([]byte, 512), 0) }()
		select {
		case err := <-done:
			if err == nil {
				t.Fatal("no error")
			}
		case <-time.After(6 * time.Second):
			t.Fatal("the read hangs", how)
		}
		if err := d.Flush(); !errors.Is(err, ErrGone) {
			t.Fatal(err)
		}
		d.Shutdown()
	}
}

func FuzzCapacity(f *testing.F) {
	f.Add(make([]byte, 512))
	f.Fuzz(func(t *testing.T, b []byte) {
		if len(b) < 512 {
			return
		}
		if n, err := capacity(b); err == nil && (n <= 0 || n*512 <= 0) {
			t.Fatal(n)
		}
		text(b[54:94])
	})
}
