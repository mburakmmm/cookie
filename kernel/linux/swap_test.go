package linux

import (
	"bytes"
	"encoding/binary"
	"math/rand/v2"
	"testing"
)

func swapHead(last uint32, bad ...uint32) []byte {
	b := make([]byte, pageSize)
	copy(b[pageSize-10:], "SWAPSPACE2")
	binary.LittleEndian.PutUint32(b[1024:], 1)
	binary.LittleEndian.PutUint32(b[1028:], last)
	binary.LittleEndian.PutUint32(b[1032:], uint32(len(bad)))
	for i, n := range bad {
		if 1536+4*i+4 <= pageSize {
			binary.LittleEndian.PutUint32(b[1536+4*i:], n)
		}
	}
	return b
}

func TestSwapHeader(t *testing.T) {
	if n, bad, ok := swapHeader(swapHead(99, 3, 99)); !ok || n != 100 || len(bad) != 2 {
		t.Fatal(n, bad, ok)
	}
	other := swapHead(99)
	copy(other[pageSize-10:], "SWAP-SPACE")
	two := swapHead(99)
	two[1024] = 2
	for i, b := range [][]byte{nil, make([]byte, pageSize), other, two, swapHead(0), swapHead(1 << swapSlotBits), swapHead(1<<32 - 1),
		swapHead(99, 0), swapHead(99, 100), swapHead(99, make([]uint32, 638)...), swapHead(99)[:pageSize-1]} {
		if _, _, ok := swapHeader(b); ok {
			t.Error("accepted", i)
		}
	}
	huge := swapHead(99)
	binary.LittleEndian.PutUint32(huge[1032:], 1<<32-1)
	if _, _, ok := swapHeader(huge); ok {
		t.Error("accepted 2^32-1 bad pages")
	}
}

func FuzzSwapHeader(f *testing.F) {
	f.Add(swapHead(99, 3, 99))
	f.Fuzz(func(t *testing.T, b []byte) {
		if n, bad, ok := swapHeader(b); ok && n < 1<<20 {
			newSwapArea(n, bad)
		}
	})
}

func TestSwapPlaces(t *testing.T) {
	const pages = 200
	a, err := newSwapArea(pages, []uint32{5, 64, 5, 199})
	if err != nil || a.usable != pages-1-3 {
		t.Fatal(err, a.usable)
	}
	if _, err := newSwapArea(3, []uint32{1, 2}); err == nil {
		t.Error("an area without a usable page")
	}
	seen := map[uint32]bool{}
	for {
		n, ok := a.alloc()
		if !ok {
			break
		}
		if n == 0 || n == 5 || n == 64 || n >= 199 || seen[n] {
			t.Fatal("place", n)
		}
		seen[n] = true
	}
	if uint32(len(seen)) != a.usable || a.used != a.usable {
		t.Fatal(len(seen), a.used)
	}
	for i := 0; i < 5000; i++ {
		for n := range seen { // (any)
			a.release(n)
			delete(seen, n)
			break
		}
		if n, ok := a.alloc(); !ok || seen[n] {
			t.Fatal(n, ok)
		} else {
			seen[n] = true
		}
	}
	a.release(7)
	if a.leaving = true; true {
		if _, ok := a.alloc(); ok {
			t.Error("a place of an area that is being left")
		}
	}
}

func TestSwapSeal(t *testing.T) {
	a, _ := newSwapArea(100, nil)
	b, _ := newSwapArea(100, nil)
	a.slots[0], b.slots[0] = make([]swapSlot, swapChunk), make([]swapSlot, swapChunk)
	page := bytes.Repeat([]byte("a page. "), pageSize/8)
	x, y := bytes.Clone(page), bytes.Clone(page)
	a.seal(3, x)
	a.seal(4, y)
	if bytes.Equal(x, page) || bytes.Equal(x, y) {
		t.Fatal("two pages with the same content look the same on the disk")
	}
	if err := a.open(4, *a.slot(3), bytes.Clone(x)); err == nil {
		t.Error("opened at another place")
	}
	if err := a.open(3, *a.slot(3), bytes.Clone(y)); err == nil {
		t.Error("opened another page")
	}
	*b.slot(3) = *a.slot(3)
	if err := b.open(3, *b.slot(3), bytes.Clone(x)); err == nil {
		t.Error("opened with another key")
	}
	bad := bytes.Clone(x)
	bad[rand.IntN(pageSize)] ^= 1
	if err := a.open(3, *a.slot(3), bad); err != errSwapSum {
		t.Error("a changed bit:", err)
	}
	old := *a.slot(3)
	z := bytes.Clone(page)
	a.seal(3, z)
	if err := a.open(3, *a.slot(3), bytes.Clone(x)); err == nil {
		t.Error("opened what was there before")
	}
	if err := a.open(3, old, x); err != nil || !bytes.Equal(x, page) {
		t.Error(err)
	}
}

func TestSwapWhere(t *testing.T) {
	a := &swapArea{extents: []swapExtent{{0, 4, 4096 * 100}, {4, 1, 4096 * 7}, {5, 10, 4096 * 500}}}
	for _, c := range []struct{ n, page, run uint32 }{{0, 100, 4}, {3, 103, 1}, {4, 7, 1}, {5, 500, 10}, {14, 509, 1}} {
		if off, run := a.where(c.n); off != int64(c.page)*pageSize || run != c.run {
			t.Error(c, off/pageSize, run)
		}
	}
}

func TestSwapTable(t *testing.T) {
	var s swapTable
	want := map[uintptr]uint32{}
	for range 20000 {
		va := uintptr(rand.IntN(3000)) << 12
		h := []uint32{0, swapZero, swapHeld | 5, 1<<swapSlotBits | 9}[rand.IntN(4)]
		s.set(va, h)
		if want[va] = h; h == 0 {
			delete(want, va)
		}
	}
	out := int64(0)
	for va, h := range want {
		if out += int64(b2i(isOut(h))); s.get(va) != h {
			t.Fatal(va, h, s.get(va))
		}
	}
	if s.n.Load() != int64(len(want)) || s.out != out || len(s.list(0, 3000<<12)) != len(want) {
		t.Fatal(s.n.Load(), len(want), s.out, out)
	}
	last := uintptr(0)
	for _, e := range s.list(700<<12, 900<<12) {
		if e.va < 700<<12 || e.va >= 1600<<12 || e.va < last || want[e.va] != e.h {
			t.Fatal(e)
		}
		last = e.va
	}
	for va := range want {
		s.set(va, 0)
	}
	if len(s.dirs) != 0 || s.n.Load() != 0 || s.out != 0 || s.has(0, 3000) {
		t.Error("something is left")
	}
}
