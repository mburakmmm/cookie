package linux

import (
	"bytes"
	"sync"
	"testing"
	"time"
)

// gateDev stops the first read after arm until release: the test then
// acts while a prefetch has k.mu released.
type gateDev struct {
	BlockDevice
	mu       sync.Mutex
	armed    bool
	entered  chan struct{}
	released chan struct{}
}

func (d *gateDev) arm() {
	d.mu.Lock()
	d.armed, d.entered, d.released = true, make(chan struct{}), make(chan struct{})
	d.mu.Unlock()
}

func (d *gateDev) ReadAt(p []byte, off int64) error {
	d.mu.Lock()
	stop := d.armed
	d.armed = false
	d.mu.Unlock()
	if stop {
		close(d.entered)
		<-d.released
	}
	return d.BlockDevice.ReadAt(p, off)
}

func coldMount(t *testing.T, img string) (*ext4Harness, *gateDev) {
	h := mountTest(t, img)
	g := &gateDev{BlockDevice: h.fs.dev}
	h.fs.dev = g
	return h, g
}

// prefetchAsync runs prefetchLocked as a syscall would (k.mu held around
// it) and returns once the prefetch is inside its unlocked disk read.
func prefetchAsync(t *testing.T, h *ext4Harness, g *gateDev, f func()) <-chan struct{} {
	done := make(chan struct{})
	g.arm()
	go func() {
		h.k.mu.Lock()
		f()
		h.k.mu.Unlock()
		close(done)
	}()
	select {
	case <-g.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("prefetch never reached the disk")
	}
	return done
}

func TestPrefetchUnlocked(t *testing.T) {
	img := mkfsExt4(t, 4096, "64M")
	h := mountTest(t, img)
	data := pattern(64*1024, 11)
	h.create(h.root, "f", sIFREG|0644, data)
	h.create(h.root, "g", sIFREG|0644, pattern(40000, 12))
	h.unmount()
	h.f.Close()

	t.Run("fills the cache with the lock released", func(t *testing.T) {
		h, g := coldMount(t, img)
		defer h.f.Close()
		f := h.dir().ents["f"]
		done := prefetchAsync(t, h, g, func() { h.k.prefetchLocked(f, 0, 64*1024) })
		if !h.k.mu.TryLock() {
			t.Fatal("k.mu held during the disk read")
		}
		h.k.mu.Unlock()
		close(g.released)
		<-done
		if len(f.x.pages) != 16 {
			t.Fatalf("cached %d pages, want 16", len(f.x.pages))
		}
		if !bytes.Equal(h.read(f), data) {
			t.Fatal("prefetched data wrong")
		}
	})

	t.Run("a write meanwhile drops the stale pages", func(t *testing.T) {
		h, g := coldMount(t, img)
		defer h.f.Close()
		f := h.dir().ents["f"]
		before := prefetchDropped.Load()
		done := prefetchAsync(t, h, g, func() { h.k.prefetchLocked(f, 0, 64*1024) })
		h.k.mu.Lock()
		nb := pattern(100, 99)
		if e := h.k.writeAt(f, 2*pageSize+10, nb); e < 0 {
			t.Fatalf("write: %d", e)
		}
		// The written page goes to the disk and leaves the cache: only
		// the generation tells the prefetch its bytes may be stale.
		if err := h.fs.sync(); err != nil {
			t.Fatal(err)
		}
		for pg, c := range f.x.pages {
			h.k.cacheFree(c)
			delete(f.x.pages, pg)
		}
		h.k.mu.Unlock()
		close(g.released)
		<-done
		if len(f.x.pages) != 0 || prefetchDropped.Load()-before != 16 {
			t.Fatalf("stale prefetch kept: %d pages cached, %d dropped", len(f.x.pages), prefetchDropped.Load()-before)
		}
		want := append([]byte(nil), data...)
		copy(want[2*pageSize+10:], nb)
		if !bytes.Equal(h.read(f), want) {
			t.Fatal("read after the racing write is wrong")
		}
		h.unmount()
	})

	t.Run("an unlink meanwhile frees the inode once the pin drops", func(t *testing.T) {
		h, g := coldMount(t, img)
		defer h.f.Close()
		gi := h.dir().ents["g"]
		done := prefetchAsync(t, h, g, func() { h.k.prefetchPinnedLocked(gi, 1<<40) })
		h.k.mu.Lock()
		h.remove(h.root, "g")
		if gi.x.freed {
			t.Fatal("pinned inode freed during the prefetch")
		}
		h.k.mu.Unlock()
		close(g.released)
		<-done
		if !gi.x.freed || len(gi.x.pages) != 0 {
			t.Fatalf("after the pin: freed=%v cached=%d", gi.x.freed, len(gi.x.pages))
		}
		h.unmount()
		fsck(t, img)
	})
}
