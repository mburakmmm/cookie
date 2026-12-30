package linux

import (
	"unsafe"

	"cookie/shim"
)

// Shared anonymous memory (MAP_SHARED|MAP_ANONYMOUS): an shmObj holds the
// frames of one such mapping, shared by every address space that maps it
// (fork keeps it: the shim copies shared PTEs as they are). The frames
// stay allocated while any address space still maps any part of the
// object: each addrSpace keeps the set of objects its VMAs name
// (syncShm after every VMA change) and holds one reference per object,
// dropped after its page tables no longer point at the frames.

type shmObj struct {
	k        *Kernel // set once a control group is charged for a page of it
	size     uint64  // bytes; a fault on a page wholly past it is SIGBUS (as shmem)
	pages    map[int64]uintptr
	refs     int  // address spaces mapping it, plus one for a tmpfs inode that holds it
	inodeRef bool // a tmpfs inode's reference is still held
}

// (the host tests have their own)
var userFrame, userFrameBack = shim.UserFrameAlloc, shim.UserFrameFree

func newShm(size uint64) *shmObj { return &shmObj{size: size, pages: map[int64]uintptr{}} }

// frame returns the frame of page pg, allocating a zero page on first use
// (0 when no frame is left inside the user reserve).
func (o *shmObj) frame(pg int64) (pa uintptr, fresh bool) {
	if pa := o.pages[pg]; pa != 0 {
		return pa, false
	}
	pa = userFrame()
	if pa == 0 {
		return 0, false
	}
	o.pages[pg] = pa
	return pa, true
}

func (o *shmObj) release() {
	if o.refs--; o.refs > 0 {
		return
	}
	for pg, pa := range o.pages {
		if o.k != nil {
			o.k.cgShared(pa, -1)
		}
		userFrameBack(pa)
		delete(o.pages, pg)
	}
}

// syncShm brings the address space's references in line with its VMAs.
// Callers have already removed the PTEs of any range they dropped.
func (m *addrSpace) syncShm() {
	var now map[*shmObj]bool
	for _, v := range m.vmas {
		if v.shm != nil {
			if now == nil {
				now = map[*shmObj]bool{}
			}
			now[v.shm] = true
		}
	}
	for o := range now {
		if !m.shm[o] {
			o.refs++
		}
	}
	for o := range m.shm {
		if !now[o] {
			o.release()
		}
	}
	m.shm = now
}

// A tmpfs regular file mapped MAP_SHARED keeps its content in an shmObj
// from then on (inode.mem): read, write, truncate and every mapping use
// the same frames, so they stay coherent. The inode holds one reference
// while it is linked or open (dropInodeMem).

// toFrames moves i's content into frames (once). ENOMEM when no frame is
// left outside the kernel's reserve.
func (k *Kernel) toFrames(i *inode) int64 {
	if i.mem != nil {
		return 0
	}
	o := newShm(uint64(len(i.data)))
	for off := 0; off < len(i.data); off += pageSize {
		pa, _ := o.frame(int64(off / pageSize))
		if pa == 0 {
			o.refs = 1
			o.release()
			return -ENOMEM
		}
		copy(frameBytes(pa), i.data[off:min(len(i.data), off+pageSize)])
	}
	o.refs, o.inodeRef = 1, true
	i.mem, i.data = o, nil
	return 0
}

// dropInodeMem releases the inode's reference once it is neither linked
// nor open; mappings keep the frames until they go.
func dropInodeMem(i *inode) {
	if i.mem != nil && i.mem.inodeRef && i.nlink == 0 && i.openCount == 0 {
		i.mem.inodeRef = false
		i.mem.release()
	}
}

func frameBytes(pa uintptr) []byte {
	return unsafe.Slice((*byte)(unsafe.Pointer(shim.PhysToVirt(pa))), pageSize)
}

// memRead copies [off, off+n) of o (bounded by its size) into a new slice.
func (o *shmObj) read(off, n int64) []byte {
	end := min(int64(o.size), off+n)
	if off >= end {
		return nil
	}
	b := make([]byte, end-off)
	for p := off; p < end; {
		pg, po := p/pageSize, p%pageSize
		m := min(end-p, pageSize-po)
		if pa := o.pages[pg]; pa != 0 {
			copy(b[p-off:p-off+m], frameBytes(pa)[po:po+m])
		} // else: never written, reads as zero
		p += m
	}
	return b
}

// write stores b at off (the size is already grown to cover it).
func (o *shmObj) write(off int64, b []byte) int64 {
	for len(b) > 0 {
		pg, po := off/pageSize, off%pageSize
		pa, _ := o.frame(pg)
		if pa == 0 {
			return -ENOSPC
		}
		m := copy(frameBytes(pa)[po:], b)
		off, b = off+int64(m), b[m:]
	}
	return 0
}

// truncate sets the size; bytes past the new end read as zero if the file
// grows again. Frames past it are zeroed, not freed: other address spaces
// may still map them (Linux unmaps them from every mapping; a mapped page
// past EOF here reads zero instead of raising SIGBUS: documented gap).
func (o *shmObj) truncate(size uint64) {
	if size < o.size {
		for pg, pa := range o.pages {
			start := uint64(pg) * pageSize
			if start+pageSize <= size {
				continue
			}
			from := uint64(0)
			if size > start {
				from = size - start
			}
			clear(frameBytes(pa)[from:])
		}
	}
	o.size = size
}
