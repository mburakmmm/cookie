package linux

import (
	"errors"
	"fmt"
	"unsafe"
)

// volume is what every mounted disk file system shares: the page cache of
// regular files, read-ahead and the bookkeeping the VFS relies on (open
// unlinked inodes, bind mounts, writeback). ext2FS (ext2/3/4) and fatFS
// (vfat) embed it and supply the layout through volumeOps.
type volume struct {
	volumeOps
	name      string // for messages
	k         *Kernel
	dev       BlockDevice
	bs        int64 // block size: the unit bmap returns
	inodes    map[uint32]*inode
	orphans   map[uint32]*inode // unlinked, still open: freed when closed
	readOnly  bool
	devID     uint32
	errs      int
	unmounted bool
	meta      map[uint32][]byte // ext4 journal: metadata changed since the last commit
	io        ext2IO
	fat       *fatFS // set on vfat: names, modes and times have its rules (vfat.go)
	noHoles   bool   // every block below the size is allocated (vfat)
	maxSize   int64  // largest file (0: by the block map, maxFile)

	// failed is the error after which nothing more is written: what the
	// disk holds and what memory holds no longer agree, so the volume is
	// read-only and every later sync reports an error (abort).
	failed error
}

// volumeOps is the on-disk format behind a volume (k.mu held throughout).
type volumeOps interface {
	// bmap maps file block fb to a disk block (0: a hole), allocating it
	// when alloc is set.
	bmap(x *extInode, fb int64, alloc bool) (uint32, error)
	// freeFrom frees the blocks of x from file block keep on.
	freeFrom(x *extInode, keep int64)
	// extend grows x to size; the new bytes read as zero.
	extend(x *extInode, size int64) error
	loadDir(i *inode) error
	// adopt gives a new inode created in dir its on-disk identity.
	adopt(dir, i *inode) error
	// release frees an unlinked inode that is neither open nor mapped.
	release(i *inode)
	orphanAdd(i *inode)
	writeLinkTarget(x *extInode, target string) error
	sync() error
	fsync(i *inode) error
	unmount() error
	setClean(ro bool) error
	statfs() []byte
	// makeRoom: blocks are free now that were not before.
	makeRoom() bool
}

func newVolume(k *Kernel, dev BlockDevice, devID uint32, ro bool) volume {
	return volume{k: k, dev: dev, devID: devID, readOnly: ro, inodes: map[uint32]*inode{},
		orphans: map[uint32]*inode{}, meta: map[uint32][]byte{}}
}

// abort stops all writing to the volume after an error that leaves the
// order or the durability of what was written unknown (a failed metadata
// write, journal commit or device flush), as a jbd2 abort does.
func (fs *volume) abort(err error) error {
	if fs.failed == nil {
		fs.failed = err
		fs.readOnly = true
		fs.errs++
		fmt.Fprintf(fs.k.log, "[linux] I/O error: %v: file system has been set read-only\n", err)
	}
	return err
}

// dataError notes that data of x could not be written: fsync of the file
// reports it until a later writeback succeeds (its pages stay dirty).
func (fs *volume) dataError(x *extInode, err error) {
	if x.werr == nil {
		fmt.Fprintf(fs.k.log, "[linux] inode %d: data not written: %v\n", x.no, err)
	}
	x.werr = err
}

// unwritten returns the data error of any file (sync, syncfs).
func (fs *volume) unwritten() error {
	for _, i := range fs.inodes {
		if i.x.werr != nil {
			return i.x.werr
		}
	}
	return nil
}

// maxFile is the largest size of x: what its block map can address and
// i_blocks can count.
func (fs *volume) maxFile(x *extInode) int64 {
	if fs.maxSize != 0 {
		return fs.maxSize
	}
	if x.isExt {
		return (1<<32 - 1) * fs.bs
	}
	p := fs.bs / 4
	tree := 12 + p + p*p + p*p*p
	count := (1<<32 - 1) / (fs.bs / 512)
	if rest := count - 12 - p - p*p; rest > 0 { // less the indirect blocks it takes
		count -= 1 + 1 + p + 1 + (rest+p*p-1)/(p*p) + (rest+p-1)/p
	}
	return min(tree, count) * fs.bs
}

// ext2IO counts device requests by kind (M07.5 evidence; [perf] lines).
type ext2IO struct {
	dataR, dataW, indR, indW, inoR, inoW, inoSkip, metaW, raReqs, jW uint64
}

type cpage struct {
	pa, va uintptr
	dirty  bool
	ref    bool // used since the reclaim clock last passed (pagecache.go)
}

// dropPages empties the page cache of an unmounted volume.
func (fs *volume) dropPages() {
	for _, i := range fs.inodes {
		for pg, c := range i.x.pages {
			fs.k.cacheFree(c)
			delete(i.x.pages, pg)
		}
	}
}

// page returns the cached page pg of x, reading it from disk once.
func (fs *volume) page(x *extInode, pg int64) (*cpage, error) {
	if c := x.pages[pg]; c != nil {
		c.ref = true
		return c, nil
	}
	if pg == 0 || x.pages[pg-1] != nil {
		if c := fs.readAhead(x, pg); c != nil {
			return c, nil
		}
		// I/O error or no frame: the single-page path below reports it
	}
	return fs.page1(x, pg)
}

// raPages bounds read-ahead (pages, one device request). The page cache
// has no eviction yet, so it stays small and only follows sequential
// access (the previous page is cached, or the first page of the file).
const raPages = 8

// pageRun returns the disk block page pg starts at when every block of it
// below EOF is allocated, contiguous and not newer in the journal.
func (fs *volume) pageRun(x *extInode, pg int64) (uint32, bool) {
	per := pageSize / fs.bs
	first := uint32(0)
	for b := int64(0); b < per && (pg*per+b)*fs.bs < x.size; b++ {
		blk, err := fs.bmap(x, pg*per+b, false)
		if err != nil || blk == 0 || fs.meta[blk] != nil {
			return 0, false
		}
		if b == 0 {
			first = blk
		} else if blk != first+uint32(b) {
			return 0, false
		}
	}
	return first, first != 0
}

// readAhead fills page pg and the uncached pages after it, up to raPages
// and EOF, whose blocks follow pg's on the disk, with one device read. It
// returns pg's page, or nil after any error or when pg itself is not
// contiguous, having cached nothing (the caller then reads pg alone).
func (fs *volume) readAhead(x *extInode, pg int64) *cpage {
	last := (x.size - 1) / pageSize
	if x.size <= 0 || pg > last {
		return nil
	}
	first, ok := fs.pageRun(x, pg)
	if !ok {
		return nil // hole or error: the plain path handles it
	}
	per := uint32(pageSize / fs.bs)
	n := int64(1)
	for n < raPages && pg+n <= last && x.pages[pg+n] == nil {
		if blk, ok := fs.pageRun(x, pg+n); !ok || blk != first+uint32(n)*per {
			break
		}
		n++
	}
	if n == 1 && per == 1 {
		return nil
	}
	buf := make([]byte, n*pageSize)
	want := min(n*pageSize, (x.size-pg*pageSize+fs.bs-1)/fs.bs*fs.bs) // whole blocks below EOF
	if err := fs.dev.ReadAt(buf[:want], int64(first)*fs.bs); err != nil {
		return nil
	}
	pages := make([]*cpage, 0, n)
	for i := int64(0); i < n; i++ {
		pa, va := fs.k.cacheAlloc()
		if pa == 0 {
			for _, c := range pages {
				fs.k.cacheFree(c)
			}
			return nil
		}
		c := &cpage{pa: pa, va: va}
		dst := pageBytes(c)
		copy(dst, buf[i*pageSize:(i+1)*pageSize])
		if end := x.filled() - (pg+i)*pageSize; end < pageSize {
			clear(dst[end:]) // bytes past EOF read as zero
		}
		pages = append(pages, c)
	}
	for i, c := range pages {
		x.pages[pg+int64(i)] = c
		fs.k.cacheAdd(x, pg+int64(i), c)
	}
	fs.io.dataR += uint64(n)
	fs.io.raReqs++
	return pages[0]
}

// page1 reads page pg alone, block by block.
func (fs *volume) page1(x *extInode, pg int64) (*cpage, error) {
	pa, va := fs.k.cacheAlloc()
	if pa == 0 {
		return nil, errNoSpace
	}
	c := &cpage{pa: pa, va: va}
	buf := unsafe.Slice((*byte)(unsafe.Pointer(va)), pageSize)
	per := pageSize / fs.bs
	for b := int64(0); b < per; b++ {
		fb := pg*per + b
		if fb*fs.bs >= x.size {
			break
		}
		blk, err := fs.bmap(x, fb, false)
		if err != nil {
			fs.k.cacheFree(c)
			return nil, err
		}
		if blk == 0 {
			continue // hole: zero
		}
		if m := fs.meta[blk]; m != nil { // a directory block changed in the running transaction
			copy(buf[b*fs.bs:(b+1)*fs.bs], m)
			continue
		}
		fs.io.dataR++
		if err := fs.dev.ReadAt(buf[b*fs.bs:(b+1)*fs.bs], int64(blk)*fs.bs); err != nil {
			fs.k.cacheFree(c)
			return nil, err
		}
	}
	if end := x.filled() - pg*pageSize; end > 0 && end < pageSize {
		clear(buf[end:]) // bytes past EOF read as zero, whatever the disk holds
	}
	x.pages[pg] = c
	fs.k.cacheAdd(x, pg, c)
	return c, nil
}

func pageBytes(c *cpage) []byte { return unsafe.Slice((*byte)(unsafe.Pointer(c.va)), pageSize) }

// readFile returns [off, off+n) of x (clipped at EOF).
func (fs *volume) readFile(x *extInode, off, n int64) ([]byte, error) {
	if off >= x.size {
		return nil, nil
	}
	n = min(n, x.size-off)
	out := make([]byte, 0, n)
	for n > 0 {
		c, err := fs.page(x, off/pageSize)
		if err != nil {
			return nil, err
		}
		po := off % pageSize
		m := min(n, pageSize-po)
		out = append(out, pageBytes(c)[po:po+m]...)
		off, n = off+m, n-m
	}
	return out, nil
}

// writeFile writes b at off into the page cache (extending the file).
func (fs *volume) writeFile(x *extInode, off int64, b []byte) error {
	if fs.readOnly {
		return errReadOnly
	}
	if fs.noHoles && off > x.size {
		if err := fs.extend(x, off); err != nil {
			return err
		}
	}
	x.dgen++
	tried := false
part:
	for len(b) > 0 {
		c, err := fs.page(x, off/pageSize)
		if err != nil {
			return err
		}
		po := off % pageSize
		m := min(int64(len(b)), pageSize-po)
		// Allocate the blocks now (as ext2 on Linux): ENOSPC is reported
		// by write(), and the page cache never holds data with no room.
		for fb := off / fs.bs; fb <= (off+m-1)/fs.bs; fb++ {
			if _, err := fs.bmap(x, fb, true); err != nil {
				if off > x.size {
					x.size = off
				}
				fs.freeFrom(x, (x.size+fs.bs-1)/fs.bs) // no blocks past the end
				if off < x.size && !fs.noHoles {       // new blocks within it: zeros
					c.dirty, x.dirtyPg = true, true
				}
				if errors.Is(err, errNoSpace) && !tried && fs.makeRoom() {
					tried = true
					continue part
				}
				return err
			}
		}
		copy(pageBytes(c)[po:po+m], b[:m])
		c.dirty, x.dirtyPg = true, true
		off, b = off+m, b[m:]
		if off > x.size {
			x.size = off
		}
	}
	return nil
}

// truncate sets the size of x, freeing blocks past the new end.
func (fs *volume) truncate(x *extInode, size int64) error {
	if fs.readOnly {
		return errReadOnly
	}
	x.dgen++
	if size < x.size { // zero the tail of the last kept page; drop later pages
		for pg, c := range x.pages {
			if pg*pageSize >= size {
				if !x.shared {
					fs.k.cacheFree(c)
				}
				delete(x.pages, pg)
			} else if pg*pageSize+pageSize > size {
				clear(pageBytes(c)[size-pg*pageSize:])
				c.dirty, x.dirtyPg = true, true
			}
		}
		keep := (size + fs.bs - 1) / fs.bs
		fs.freeFrom(x, keep)
		if x.fat != nil {
			x.fat.valid = min(x.fat.valid, size)
		}
	}
	x.size = size
	return nil
}
