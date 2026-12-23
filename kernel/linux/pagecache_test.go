package linux

import "testing"

// CLOCK reclaim: referenced pages get a second chance, dirty pages and
// pages of MAP_SHARED inodes are never taken, stale entries are dropped.
func TestPageCacheReclaim(t *testing.T) {
	k := &Kernel{}
	var freed []uintptr
	k.pc.freeFn = func(pa uintptr) { freed = append(freed, pa) }
	a := &extInode{pages: map[int64]*cpage{}}
	sh := &extInode{pages: map[int64]*cpage{}, shared: true}
	add := func(x *extInode, pg int64, pa uintptr) *cpage {
		c := &cpage{pa: pa}
		x.pages[pg] = c
		k.pc.pages++
		k.cacheAdd(x, pg, c)
		return c
	}
	add(a, 0, 1)
	add(a, 1, 2).ref = true
	add(a, 2, 3).dirty = true
	add(sh, 0, 4)
	add(a, 3, 5)
	gone := add(a, 4, 6)
	delete(a.pages, 4) // freed by truncate meanwhile
	_ = gone
	k.pc.pages--
	if n := k.pc.reclaimable(); n != 3 {
		t.Fatalf("reclaimable %d, want 3 (pages 0, 1, 3)", n)
	}
	if n := k.sweepLocked(2); n != 2 {
		t.Fatalf("first sweep freed %d", n)
	}
	if len(freed) != 2 || freed[0] != 1 || freed[1] != 5 {
		t.Fatalf("freed %v: want the unreferenced clean pages 1 and 5 first", freed)
	}
	if a.pages[1] == nil {
		t.Fatal("referenced page taken before the unreferenced ones")
	}
	if n := k.sweepLocked(10); n != 1 || a.pages[1] != nil {
		t.Fatalf("second sweep: freed %d, page 1 still cached %v", n, a.pages[1] != nil)
	}
	if a.pages[2] == nil || sh.pages[0] == nil {
		t.Fatal("a dirty or MAP_SHARED page was evicted")
	}
	if k.pc.pages != 2 || k.pc.evicted != 3 {
		t.Fatalf("pages %d evicted %d", k.pc.pages, k.pc.evicted)
	}
	for _, r := range k.pc.ring {
		if r.x.pages[r.pg] != r.c {
			t.Fatal("stale entry kept in the ring")
		}
	}
}
