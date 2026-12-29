package linux

import (
	"sync/atomic"
	"time"
)

// Page-cache fill without the kernel lock (M07R/M08, fine-grained
// locking, second step). Reading an uncached file page used to wait for
// the disk with k.mu held, stalling every other CPU's syscalls for the
// whole device request (execve of a large binary, cold reads). Now the
// read syscalls, execve and file-page faults first warm the cache with
// k.mu released:
//
//   - with k.mu held: map the wanted, uncached pages of a regular file to
//     disk blocks (bmap without allocation; extent and indirect blocks are
//     metadata, read under the lock as before), allocate their frames and
//     note the inode's data generation x.dgen;
//   - without k.mu: read the blocks into the frames (the device serializes
//     its own requests, virtio.Blk.mu);
//   - with k.mu again: if x.dgen is unchanged and the inode is alive, put
//     each page that is still uncached into the cache; otherwise, or for a
//     page another CPU cached meanwhile, free the frame.
//
// x.dgen moves with every change that could make the read bytes stale:
// a write (the page is cached, may be written back and evicted while the
// read runs), a truncate or extension, a release. Nothing outside these
// functions sees a half-read page, so the rest of the page cache is
// unchanged. A prefetch is only a cache warm-up: the caller then runs its
// usual locked path, which re-reads anything prefetch skipped or dropped,
// so correctness never depends on it.
//
// Callers must hold k.mu and nothing else that a k.mu holder might wait
// for (no addrSpace.mu), and must re-validate their own state afterwards,
// as for any syscall that blocks.

// prefetchMax bounds one prefetch (pages): a large read is warmed in
// steps, so a single call never pins many frames.
const prefetchMax = 32

var prefetchPages, prefetchDropped, prefetchNs atomic.Uint64 // [perf]

// prefetchLocked warms the cache for [off, off+n) of ino (k.mu held on
// entry and return; released while the disk is read).
func (k *Kernel) prefetchLocked(ino *inode, off, n int64) {
	x := ino.x
	if x == nil || !ino.isReg() || n <= 0 || off < 0 {
		return
	}
	fs := x.fs
	if fs.bs != pageSize || x.freed || fs.unmounted {
		return // 1 KiB/2 KiB blocks: the locked path (page1) as before
	}
	if off >= x.size {
		return
	}
	first := off / pageSize
	last := min((min(off+n, x.size)-1)/pageSize, first+prefetchMax-1)
	type want struct {
		pg  int64
		blk uint32
		c   *cpage
	}
	var ws []want
	for pg := first; pg <= last; pg++ {
		if x.pages[pg] != nil {
			continue
		}
		blk, err := fs.bmap(x, pg, false)
		if err != nil || blk == 0 || fs.meta[blk] != nil {
			continue // error, hole or a block newer in the journal: the locked path
		}
		ws = append(ws, want{pg: pg, blk: blk})
	}
	if len(ws) == 0 {
		return
	}
	for i := range ws {
		pa, va := k.cacheAlloc()
		if pa == 0 {
			for _, w := range ws[:i] {
				k.cacheFree(w.c)
			}
			return // no frame: the locked path reports it
		}
		ws[i].c = &cpage{pa: pa, va: va}
	}
	gen := x.dgen
	dev := fs.dev
	bs := fs.bs

	t0 := time.Now()
	k.mu.Unlock()
	var ioErr error
	for s := 0; s < len(ws) && ioErr == nil; {
		e := s + 1 // a run of consecutive disk blocks: one request
		for e < len(ws) && ws[e].blk == ws[e-1].blk+1 {
			e++
		}
		if e-s == 1 {
			ioErr = dev.ReadAt(pageBytes(ws[s].c), int64(ws[s].blk)*bs)
		} else {
			buf := make([]byte, int64(e-s)*pageSize)
			if ioErr = dev.ReadAt(buf, int64(ws[s].blk)*bs); ioErr == nil {
				for i := s; i < e; i++ {
					copy(pageBytes(ws[i].c), buf[int64(i-s)*pageSize:])
				}
			}
		}
		s = e
	}
	k.mu.Lock()
	prefetchNs.Add(uint64(time.Since(t0)))

	stale := ioErr != nil || x.dgen != gen || x.freed || fs.unmounted
	for _, w := range ws {
		if stale || x.pages[w.pg] != nil {
			k.cacheFree(w.c)
			prefetchDropped.Add(1)
			continue
		}
		if end := x.filled() - w.pg*pageSize; end < pageSize {
			clear(pageBytes(w.c)[end:]) // bytes past EOF read as zero
		}
		x.pages[w.pg] = w.c
		k.cacheAdd(x, w.pg, w.c)
		fs.io.dataR++
		prefetchPages.Add(1)
	}
}

// prefetchFaultLocked warms the cache around a fault at va on a file
// mapping (the fault-around window), before the locked fault path runs.
func (k *Kernel) prefetchFaultLocked(m *addrSpace, va uintptr) {
	i := m.find(va)
	if i < 0 {
		return
	}
	v := m.vmas[i]
	if v.file == nil || v.file.x == nil || v.shm != nil {
		return
	}
	win := uintptr(faultAroundPages * pageSize)
	lo, hi := max(pageDown(va)&^(win-1), v.start), min(pageDown(va)&^(win-1)+win, v.end)
	k.prefetchLocked(v.file, int64(v.off+uint64(lo-v.start)), int64(hi-lo))
}

// prefetchPinnedLocked is prefetchLocked for an inode held by no open
// file (execve's image and interpreter): it is pinned as an open would
// for the unlocked read, so an unlink meanwhile cannot free it.
func (k *Kernel) prefetchPinnedLocked(ino *inode, n int64) {
	if ino.x == nil || !ino.isReg() {
		return
	}
	ino.openCount++
	for off := int64(0); off < min(n, ino.x.size) && !ino.x.freed; off += prefetchMax * pageSize {
		k.prefetchLocked(ino, off, prefetchMax*pageSize)
	}
	ino.openCount--
	if ino.openCount == 0 {
		k.fileClosed(ino)
	}
}
