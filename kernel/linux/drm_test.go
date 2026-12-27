package linux

import (
	"errors"
	"io"
	"sync/atomic"
	"testing"
)

type fakeDisplay struct {
	fail  atomic.Bool
	alive atomic.Int32 // resources of the device
}

func (f *fakeDisplay) Display() (int, int, int, error) { return 1280, 800, 0, nil }
func (f *fakeDisplay) Create(uint32, int, int, int, []uintptr) error {
	if f.fail.Load() {
		return errors.New("no")
	}
	f.alive.Add(1)
	return nil
}
func (f *fakeDisplay) Destroy(uint32) error                          { f.alive.Add(-1); return nil }
func (f *fakeDisplay) Scanout(int, uint32, int, int, int, int) error { return nil }
func (f *fakeDisplay) Update(uint32, int, int, int, int, int) error  { return nil }
func (f *fakeDisplay) Post(uint32, int, int, int, int, int) bool     { return true }

// A framebuffer never reaches past its buffer: the device would read other
// memory. (Linux's virtio_gpu accepts it and leaves the refusal to the host.)
func TestAddFBBounds(t *testing.T) {
	k, _ := testKernel(t)
	k.log = io.Discard
	fake := &fakeDisplay{}
	if err := k.AttachDisplay(fake); err != nil {
		t.Fatal(err)
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	c, _ := k.drm.open(&openFile{})
	df := c.(*drmFile)
	size := uint64(640 * 480 * 4)
	g := &drmGEM{id: 1, o: newShm(size), frames: make([]uintptr, size/pageSize), refs: 1}
	df.handles[1] = g
	for _, c := range []struct {
		name        string
		w, h, pitch int64
		handle      uint32
		want        int64
	}{
		{"whole", 640, 480, 2560, 1, 0},
		{"one row more", 640, 481, 2560, 1, -EINVAL},
		{"wider rows", 640, 480, 2564, 1, -EINVAL},
		{"rows overlap", 640, 480, 2556, 1, -EINVAL},
		{"odd pitch", 100, 100, 401, 1, -EINVAL},
		{"too small", 31, 480, 2560, 1, -EINVAL},
		{"too large", drmMaxSize + 1, 32, 4 * (drmMaxSize + 1), 1, -EINVAL},
		{"huge pitch", 32, 32, 1 << 32, 1, -EINVAL},
		{"no buffer", 640, 480, 2560, 2, -EINVAL},
	} {
		if _, e := df.addFB(c.w, c.h, c.pitch, drmFormatXRGB, c.handle); e != c.want {
			t.Errorf("%s: %d, want %d", c.name, e, c.want)
		}
	}
	if len(k.drm.fbs) != 1 || g.refs != 2 {
		t.Fatalf("%d framebuffers, %d references", len(k.drm.fbs), g.refs)
	}
	// What the device refuses is not kept.
	fake.fail.Store(true)
	if _, e := df.addFB(640, 480, 2560, drmFormatXRGB, 1); e != -EIO {
		t.Fatalf("refused by the device: %d", e)
	}
	k.drm.doLocked(func() error { return nil }) // what was queued has run
	if len(k.drm.fbs) != 1 || g.refs != 2 || fake.alive.Load() != 1 {
		t.Fatalf("after a refusal: %d framebuffers, %d references, %d at the device", len(k.drm.fbs), g.refs, fake.alive.Load())
	}
}
