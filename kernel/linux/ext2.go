package linux

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"sort"
	"time"
)

// ext2 (revision 1) on a block device (M06, ADR-0007). Inodes become VFS
// inodes with an extInode attached; file data lives in page-cache frames
// (DMA frames from the shim, so MAP_SHARED can map them); directories are
// read when first used and written back whole (linear format) at sync.
// Writeback happens at sync/fsync/syncfs/umount and every few seconds.
// The same driver mounts ext3/ext4 (M07R, ext4.go: extents, 64-bit and
// checksummed metadata, flex_bg, uninit groups, orphans): with a journal
// (jbd2.go) every writeback is one ordered-mode transaction and an unclean
// volume is replayed at mount; without one (ext2) it is not crash-safe and
// only a clean unmount leaves a volume e2fsck accepts.

// BlockDevice is what ext2 needs from a disk.
type BlockDevice interface {
	ReadAt(p []byte, off int64) error
	WriteAt(p []byte, off int64) error
	Flush() error
	Size() int64
}

const (
	ext2Magic           = 0xEF53
	ext2RootIno         = 2
	ext2NDir            = 12
	ext2IndexFl         = 0x1000
	ext2StateValid      = 1
	incompatFiletype    = 0x2
	roCompatSparseSuper = 0x1
	roCompatLargeFile   = 0x2
	roCompatKnown       = roCompatSparseSuper | roCompatLargeFile
	incompatKnown       = incompatFiletype
)

var errExt2 = errors.New("ext2: corrupt or unsupported file system")

type ext2Group struct {
	blockBitmap, inodeBitmap, inodeTable uint32
	freeBlocks, freeInodes, usedDirs     uint32
	flags                                uint16 // bg_flags (ext4: *_UNINIT)
	itableUnused                         uint32
	bb, ib                               []byte // bitmaps
	dirty                                bool
}

type ext2FS struct {
	volume
	sb         []byte // the 1024-byte superblock
	groups     []*ext2Group
	inodeSize  int64
	ipg, bpg   uint32
	firstData  uint32
	nblocks    uint32
	ninodes    uint32
	freeBlocks uint32
	freeInodes uint32
	// Metadata caches (M07.5). Both mirror the disk exactly: every write
	// of a cached block goes to the device too, and a freed block leaves
	// the cache. ind holds indirect blocks read through readBlock; itab
	// holds inode-table blocks, so an inode write needs no read and is
	// skipped when its bytes are unchanged.
	ind  map[uint32][]byte
	itab map[int64][]byte

	// ext4 (ext4.go, jbd2.go)
	fstype    string
	feat      ext4Features
	descSize  int64
	csumSeed  uint32
	gdt       []byte // the group descriptor table, as on disk after the last sync
	gdtBlocks int64
	blk0      []byte          // the block holding the superblock (bs > 1024)
	j         *journal        // nil: no journal (ext2), metadata written in place
	freed     map[uint32]bool // journal: blocks freed since the last commit
	syncing   bool
	genNext   uint32
}

// extInode is the ext2 side of a VFS inode.
type extInode struct {
	fs        *volume
	no        uint32
	block     [15]uint32
	flags     uint32
	size      int64
	blocks512 uint32
	dirLoaded bool
	dirDirty  bool
	dirErr    int64    // the directory could not be read (dirLoad)
	fat       *fatNode // vfat (vfat.go)
	pages     map[int64]*cpage
	shared    bool // MAP_SHARED at least once: its frames may be in page tables
	swap      bool // a swap area is in it: nobody else writes to it
	wshared   bool // a writable MAP_SHARED mapping since the last writeback (settleShared)
	dirtyPg   bool // some page may be dirty (sync scans pages only then)
	freed     bool
	werr      error  // the last writeback of its data failed (dataError)
	dgen      uint64 // bumped by every data change (write, truncate, release): pageio.go

	// ext4 (ext4.go)
	isExt, extLoaded, extDirty bool
	ext                        []extent
	tree                       []uint32 // extent-tree blocks
	root                       [60]byte // i_block of an extent-mapped inode
	gen, xattr, dtime          uint32
	fresh                      bool // never written: the on-disk inode starts zeroed
	onOrphan                   bool
	orphanNext                 uint32

	wrote   inodeRecord // the on-disk inode as last written (settled)
	wroteOK bool
}

func le16(b []byte) uint16 { return binary.LittleEndian.Uint16(b) }

// readBlock returns a private copy of metadata block n (indirect blocks;
// the bitmaps are read once at mount), from the cache when present.
func (fs *ext2FS) readBlock(n uint32) ([]byte, error) {
	if n == 0 || n >= fs.nblocks {
		return nil, fmt.Errorf("%w: block %d out of range", errExt2, n)
	}
	b := make([]byte, fs.bs)
	if c := fs.meta[n]; c != nil { // changed in the running transaction
		copy(b, c)
		return b, nil
	}
	if c := fs.ind[n]; c != nil {
		copy(b, c)
		return b, nil
	}
	fs.io.indR++
	if err := fs.dev.ReadAt(b, int64(n)*fs.bs); err != nil {
		return nil, err
	}
	fs.ind[n] = append([]byte(nil), b...)
	return b, nil
}

// writeBlock writes block n; a cached copy is updated only once the device
// accepted the write, so the cache never holds bytes the disk does not.
func (fs *ext2FS) writeBlock(n uint32, b []byte) error {
	if n == 0 || n >= fs.nblocks {
		return fmt.Errorf("%w: write to block %d", errExt2, n)
	}
	err := fs.dev.WriteAt(b, int64(n)*fs.bs)
	if c := fs.ind[n]; c != nil {
		if err != nil {
			delete(fs.ind, n)
		} else {
			copy(c, b)
		}
	}
	return err
}

// metaWrite writes metadata block n: in place without a journal, else into
// the running transaction (jbd2.go).
func (fs *ext2FS) metaWrite(n uint32, b []byte) error {
	if fs.j == nil {
		return fs.writeBlock(n, b)
	}
	if n >= fs.nblocks {
		return fmt.Errorf("%w: write to block %d", errExt2, n)
	}
	fs.meta[n] = append([]byte(nil), b...)
	if c := fs.ind[n]; c != nil {
		copy(c, b)
	}
	return nil
}

// itabBlock returns the cached inode-table block holding byte loc, and loc's
// offset in it.
func (fs *ext2FS) itabBlock(loc int64) ([]byte, int64, error) {
	blk := loc / fs.bs
	b := fs.itab[blk]
	if b == nil {
		b = make([]byte, fs.bs)
		fs.io.inoR++
		if err := fs.dev.ReadAt(b, blk*fs.bs); err != nil {
			return nil, 0, err
		}
		fs.itab[blk] = b
	}
	return b, loc - blk*fs.bs, nil
}

// mountExt2 reads the superblock and group descriptors of dev (fstype
// ext2, ext3 or ext4: the latter two accept the features of ext4.go), and
// replays the journal first when it holds committed transactions.
func (k *Kernel) mountExt2(dev BlockDevice, devID uint32, ro bool, fstype string) (*ext2FS, *inode, error) {
	return k.mountExt(dev, devID, ro, fstype, true)
}

func (k *Kernel) mountExt(dev BlockDevice, devID uint32, ro bool, fstype string, replay bool) (*ext2FS, *inode, error) {
	sb := make([]byte, 1024)
	if err := dev.ReadAt(sb, 1024); err != nil {
		return nil, nil, err
	}
	if le16(sb[56:]) != ext2Magic {
		return nil, nil, fmt.Errorf("%w: bad magic", errExt2)
	}
	fs := &ext2FS{volume: newVolume(k, dev, devID, ro), sb: sb,
		ind: map[uint32][]byte{}, itab: map[int64][]byte{}, fstype: fstype, freed: map[uint32]bool{},
		genNext: uint32(wallNow().UnixNano())}
	fs.volumeOps, fs.name = fs, "EXT4"
	logbs := le32(sb[24:])
	if logbs > 2 {
		return nil, nil, fmt.Errorf("%w: block size %d", errExt2, 1024<<logbs)
	}
	fs.bs = 1024 << logbs
	fs.ninodes, fs.nblocks = le32(sb[0:]), le32(sb[4:])
	fs.freeBlocks, fs.freeInodes = le32(sb[12:]), le32(sb[16:])
	fs.firstData, fs.bpg, fs.ipg = le32(sb[20:]), le32(sb[32:]), le32(sb[40:])
	fs.inodeSize = 128
	if le32(sb[76:]) >= 1 {
		fs.inodeSize = int64(le16(sb[88:]))
	}
	if fs.inodeSize < 128 || fs.inodeSize > fs.bs || fs.inodeSize&(fs.inodeSize-1) != 0 || fs.bpg == 0 || fs.ipg == 0 ||
		int64(fs.nblocks)*fs.bs > dev.Size() {
		return nil, nil, fmt.Errorf("%w: geometry", errExt2)
	}
	if err := fs.features(fstype); err != nil {
		return nil, nil, err
	}
	if fs.bpg%8 != 0 || fs.ipg%8 != 0 || int64(fs.bpg) > fs.bs*8 || int64(fs.ipg) > fs.bs*8 {
		return nil, nil, fmt.Errorf("%w: group geometry", errExt2)
	}
	if fs.bs > 1024 {
		fs.blk0 = make([]byte, fs.bs)
		if err := dev.ReadAt(fs.blk0, 0); err != nil {
			return nil, nil, err
		}
	}
	ng := (fs.nblocks - fs.firstData + fs.bpg - 1) / fs.bpg
	fs.gdtBlocks = (int64(ng)*fs.descSize + fs.bs - 1) / fs.bs
	fs.gdt = make([]byte, fs.gdtBlocks*fs.bs)
	if err := dev.ReadAt(fs.gdt, int64(fs.firstData+1)*fs.bs); err != nil {
		return nil, nil, err
	}
	for g := 0; g < int(ng); g++ {
		if err := fs.checkGroup(g); err != nil {
			return nil, nil, err
		}
		fs.groups = append(fs.groups, fs.parseGroup(g))
	}
	// The superblock totals are a hint (Linux updates them lazily and
	// leaves them stale after a crash); the group descriptors are the
	// truth, as ext4's mount recomputes them.
	fs.freeBlocks, fs.freeInodes = 0, 0
	for _, gr := range fs.groups {
		fs.freeBlocks += uint32(gr.freeBlocks)
		fs.freeInodes += uint32(gr.freeInodes)
	}
	if fs.feat.journal && replay {
		// Replay before anything is cached: the log may hold newer copies
		// of the descriptors, bitmaps and inodes. Then mount afresh.
		j, err := fs.openJournal()
		if err != nil {
			return nil, nil, err
		}
		if be32(j.sb[0x1C:]) != 0 {
			n, err := j.recover()
			if err != nil {
				return nil, nil, err
			}
			fmt.Fprintf(k.log, "[ext4] journal: replayed %d blocks (transactions to %d)\n", n, j.seq)
		}
		return k.mountExt(dev, devID, ro, fstype, false)
	}
	for g, gr := range fs.groups {
		if err := fs.loadBitmaps(g, gr); err != nil {
			return nil, nil, err
		}
	}
	if fs.feat.journal {
		j, err := fs.openJournal()
		if err != nil {
			return nil, nil, err
		}
		if j.unsupported != "" && !fs.readOnly {
			fmt.Fprintf(k.log, "[ext4] journal: %s: mounted read-only\n", j.unsupported)
			fs.readOnly = true
		}
		if !fs.readOnly {
			fs.j = j
		}
	}
	root, err := fs.iget(ext2RootIno)
	if err != nil {
		return nil, nil, err
	}
	if !root.isDir() {
		return nil, nil, fmt.Errorf("%w: root is not a directory", errExt2)
	}
	switch {
	case fs.readOnly && fs.feat.journal && le32(sb[96:])&incompatRecover != 0:
		// A read-only mount after the replay above: the log is empty now
		// (ext4_mark_recovery_complete), if the device takes the write.
		put32(sb[96:], le32(sb[96:])&^incompatRecover)
		fs.writeSuperDirect()
	case !fs.readOnly:
		// Mounted read-write: an ext2 volume is not clean until unmounted;
		// a journalled one stays valid and is marked as needing recovery
		// (its log may hold transactions) instead, as Linux does.
		if fs.j == nil {
			binary.LittleEndian.PutUint16(sb[58:], le16(sb[58:])&^ext2StateValid)
		} else {
			put32(sb[96:], le32(sb[96:])|incompatRecover)
			if err := fs.j.setFeatures(); err != nil {
				return nil, nil, err
			}
		}
		binary.LittleEndian.PutUint16(sb[52:], le16(sb[52:])+1)
		binary.LittleEndian.PutUint32(sb[44:], uint32(wallNow().Unix()))
		if err := fs.writeSuperDirect(); err != nil {
			return nil, nil, err
		}
		if le32(sb[0xE8:]) != 0 || le32(sb[100:])&roCompatOrphanPresent != 0 {
			if fs.j != nil {
				if err := fs.orphanCleanup(); err != nil {
					return nil, nil, err
				}
			}
			if err := fs.orphanFileCleanup(); err != nil {
				return nil, nil, err
			}
			if err := fs.sync(); err != nil {
				return nil, nil, err
			}
		}
	}
	return fs, root, nil
}

// superCounts stores the free counts and write time in the superblock.
func (fs *ext2FS) superCounts() {
	binary.LittleEndian.PutUint32(fs.sb[12:], fs.freeBlocks)
	binary.LittleEndian.PutUint32(fs.sb[16:], fs.freeInodes)
	if fs.feat.is64 {
		put32(fs.sb[0x158:], 0) // s_free_blocks_hi (volumes under 2^32 blocks)
	}
	binary.LittleEndian.PutUint32(fs.sb[48:], uint32(wallNow().Unix()))
	fs.sbChecksum()
}

// writeSuper writes the superblock with the metadata (journal: in the
// running transaction, as the block that holds it).
func (fs *ext2FS) writeSuper() error {
	if fs.j == nil {
		return fs.writeSuperDirect()
	}
	fs.superCounts()
	if fs.bs == 1024 {
		return fs.metaWrite(1, fs.sb)
	}
	copy(fs.blk0[1024:], fs.sb)
	return fs.metaWrite(0, fs.blk0)
}

// writeSuperDirect writes the superblock in place (mount, unmount, no
// journal).
func (fs *ext2FS) writeSuperDirect() error {
	fs.superCounts()
	if fs.blk0 != nil {
		copy(fs.blk0[1024:], fs.sb)
	}
	return fs.dev.WriteAt(fs.sb, 1024)
}

// inodeLoc returns the disk byte offset of inode no.
func (fs *ext2FS) inodeLoc(no uint32) (int64, error) {
	if no == 0 || no > fs.ninodes {
		return 0, fmt.Errorf("%w: inode %d out of range", errExt2, no)
	}
	g := (no - 1) / fs.ipg
	if int(g) >= len(fs.groups) {
		return 0, fmt.Errorf("%w: inode %d group", errExt2, no)
	}
	idx := int64((no - 1) % fs.ipg)
	return int64(fs.groups[g].inodeTable)*fs.bs + idx*fs.inodeSize, nil
}

// iget returns the VFS inode for ext2 inode no, reading it once.
func (fs *ext2FS) iget(no uint32) (*inode, error) {
	if i := fs.inodes[no]; i != nil {
		return i, nil
	}
	loc, err := fs.inodeLoc(no)
	if err != nil {
		return nil, err
	}
	blk, off, err := fs.itabBlock(loc)
	if err != nil {
		return nil, err
	}
	r := blk[off : off+fs.inodeSize]
	i := &inode{ino: uint64(no), mode: uint32(le16(r)), nlink: uint32(le16(r[26:]))}
	i.uid = uint32(le16(r[2:])) | uint32(le16(r[120:]))<<16
	i.gid = uint32(le16(r[24:])) | uint32(le16(r[122:]))<<16
	i.atime, i.ctime, i.mtime = time.Unix(int64(le32(r[8:])), 0), time.Unix(int64(le32(r[12:])), 0), time.Unix(int64(le32(r[16:])), 0)
	if fs.extraFits(r, 0x90) { // nanoseconds and epoch bits
		i.ctime = ext4Time(le32(r[12:]), le32(r[0x84:]))
		i.mtime = ext4Time(le32(r[16:]), le32(r[0x88:]))
		i.atime = ext4Time(le32(r[8:]), le32(r[0x8C:]))
	}
	x := &extInode{fs: &fs.volume, no: no, flags: le32(r[32:]), size: int64(le32(r[4:])), blocks512: le32(r[28:]), pages: map[int64]*cpage{},
		gen: le32(r[100:]), xattr: le32(r[104:]), dtime: le32(r[20:])}
	if err := fs.checkInode(x, r); err != nil {
		return nil, err
	}
	if i.isReg() {
		x.size |= int64(le32(r[108:])) << 32
	}
	if fs.feat.hugeFile && le16(r[116:]) != 0 || le16(r[118:]) != 0 {
		return nil, fmt.Errorf("%w: inode %d: more than 2^32 blocks or a high xattr block", errExt2, no)
	}
	if x.flags&ext4HugeFileFl != 0 { // i_blocks in file-system blocks: kept in 512-byte units from now on
		x.blocks512 *= uint32(fs.bs / 512)
		x.flags &^= ext4HugeFileFl
	}
	for b := 0; b < 15; b++ {
		x.block[b] = le32(r[40+4*b:])
	}
	if x.flags&ext4ExtentsFl != 0 {
		if !fs.feat.extents {
			return nil, fmt.Errorf("%w: inode %d uses extents", errExt2, no)
		}
		x.isExt = true
		copy(x.root[:], r[40:100])
	}
	switch i.mode & sIFMT {
	case sIFDIR:
		i.ents = map[string]*inode{}
	case sIFLNK:
		if x.size < 60 && x.fastLink(i) { // fast symlink: target in i_block
			i.target = string(r[40 : 40+x.size])
		} else {
			b, err := fs.readFile(x, 0, x.size)
			if err != nil {
				return nil, err
			}
			i.target = string(b)
		}
	case sIFCHR, sIFBLK:
		dv := x.block[0]
		if dv == 0 {
			dv = x.block[1] // new encoding
		}
		i.rdev = (dv>>8&0xfff)<<8 | dv&0xff
	case sIFREG, sIFIFO, sIFSOCK:
	default:
		return nil, fmt.Errorf("%w: inode %d mode %#o", errExt2, no, i.mode)
	}
	i.x = x
	fs.inodes[no] = i
	return i, nil
}

// bmap maps file block fb of x to a disk block (0: hole). With alloc set,
// missing data and indirect blocks are allocated.
func (fs *ext2FS) bmap(x *extInode, fb int64, alloc bool) (uint32, error) {
	if x.isExt {
		return fs.extMap(x, fb, alloc)
	}
	ptrs := fs.bs / 4
	get := func(slot *uint32, zero bool) (uint32, error) {
		if *slot == 0 && alloc {
			n, err := fs.allocBlock(x.no, zero)
			if err != nil {
				return 0, err
			}
			*slot = n
			x.blocks512 += uint32(fs.bs / 512)
		}
		return *slot, nil
	}
	indirect := func(blk uint32, idx int64, zero bool) (uint32, error) {
		b, err := fs.readBlock(blk)
		if err != nil {
			return 0, err
		}
		v := le32(b[idx*4:])
		if v == 0 && alloc {
			if err := func() error {
				n, err := fs.allocBlock(x.no, zero)
				if err != nil {
					return err
				}
				x.blocks512 += uint32(fs.bs / 512)
				put32(b[idx*4:], n)
				v = n
				return fs.metaWrite(blk, b)
			}(); err != nil {
				return 0, err
			}
		}
		if v >= fs.nblocks {
			return 0, fmt.Errorf("%w: indirect pointer %d", errExt2, v)
		}
		return v, nil
	}
	switch {
	case fb < ext2NDir:
		return get(&x.block[fb], false)
	case fb < ext2NDir+ptrs:
		ib, err := get(&x.block[12], true)
		if err != nil || ib == 0 {
			return 0, err
		}
		return indirect(ib, fb-ext2NDir, false)
	case fb < ext2NDir+ptrs+ptrs*ptrs:
		r := fb - ext2NDir - ptrs
		db, err := get(&x.block[13], true)
		if err != nil || db == 0 {
			return 0, err
		}
		ib, err := indirect(db, r/ptrs, true)
		if err != nil || ib == 0 {
			return 0, err
		}
		return indirect(ib, r%ptrs, false)
	}
	return 0, fmt.Errorf("%w: file too large (triple indirect blocks are not supported)", errExt2)
}

// allocBlock takes a free block, preferring the group of inode no.
// Data blocks are not zeroed on disk (their page is written whole at
// sync); indirect blocks are (zero=true).
func (fs *ext2FS) allocBlock(no uint32, zero bool) (uint32, error) {
	return fs.allocBlockGoal(no, 0, zero)
}

// allocBlockGoal takes goal when it is free (extents: the block after the
// file's previous one, so files stay contiguous), else the first free
// block from goal on in its group, then in the others from the inode's.
func (fs *ext2FS) allocBlockGoal(no, goal uint32, zero bool) (uint32, error) {
	if fs.readOnly {
		return 0, errReadOnly
	}
	blk, ok := fs.findBlock(no, goal)
	if !ok && len(fs.freed) > 0 && fs.syncing {
		// Space freed in the transaction that is being written is all that
		// is left. What asks for it now is metadata nearly always, which
		// goes to its place after the commit, when nothing needs the old
		// contents any more; a write of data waited for the commit instead
		// (makeRoom).
		fs.applyFreed()
		blk, ok = fs.findBlock(no, goal)
	}
	if !ok {
		return 0, errNoSpace
	}
	if zero {
		if err := fs.metaWrite(blk, make([]byte, fs.bs)); err != nil {
			return 0, err
		}
	}
	return blk, nil
}

// makeRoom commits, if that frees blocks: until then a crash can bring back
// the files that they were freed from, and their contents must be there.
func (fs *ext2FS) makeRoom() bool {
	return len(fs.freed) > 0 && !fs.syncing && fs.commit() == nil
}

func (fs *ext2FS) findBlock(no, goal uint32) (uint32, bool) {
	if fs.freeBlocks <= le32(fs.sb[8:]) { // keep the root reserve
		return 0, false
	}
	take := func(g int, bit int64) uint32 {
		gr := fs.groups[g]
		gr.bb[bit/8] |= 1 << (bit % 8)
		gr.freeBlocks--
		gr.flags &^= bgBlockUninit
		gr.dirty = true
		fs.freeBlocks--
		return fs.firstData + uint32(g)*fs.bpg + uint32(bit)
	}
	start, from := int((no-1)/fs.ipg), int64(0)
	if goal >= fs.firstData && goal < fs.nblocks {
		start, from = int((goal-fs.firstData)/fs.bpg), int64((goal-fs.firstData)%fs.bpg)
	}
	for k := 0; k <= len(fs.groups); k++ {
		g := (start + k) % len(fs.groups)
		gr := fs.groups[g]
		if gr.freeBlocks == 0 {
			continue
		}
		n := fs.groupBlocks(g)
		bit := int64(0)
		if k == 0 {
			bit = from
		}
		for ; bit < n; bit++ {
			if gr.bb[bit/8] == 0xff && bit%8 == 0 && bit+8 <= n {
				bit += 7
				continue
			}
			if gr.bb[bit/8]&(1<<(bit%8)) == 0 {
				return take(g, bit), true
			}
		}
	}
	return 0, false
}

func (fs *ext2FS) freeBlock(blk uint32) {
	if blk < fs.firstData || blk >= fs.nblocks {
		fs.errs++
		return
	}
	g, bit := (blk-fs.firstData)/fs.bpg, (blk-fs.firstData)%fs.bpg
	gr := fs.groups[g]
	if gr.bb[bit/8]&(1<<(bit%8)) == 0 || fs.freed[blk] {
		fs.errs++ // double free: the volume is inconsistent
		return
	}
	delete(fs.ind, blk)  // the block may come back as file data
	delete(fs.meta, blk) // a metadata change to it is void
	if fs.j != nil {
		fs.freed[blk] = true // free once the transaction that frees it commits
		return
	}
	gr.bb[bit/8] &^= 1 << (bit % 8)
	gr.freeBlocks++
	gr.dirty = true
	fs.freeBlocks++
}

// applyFreed returns the blocks freed in the running transaction to the
// bitmaps (journal: just before it commits).
func (fs *ext2FS) applyFreed() {
	for blk := range fs.freed {
		g, bit := (blk-fs.firstData)/fs.bpg, (blk-fs.firstData)%fs.bpg
		gr := fs.groups[g]
		gr.bb[bit/8] &^= 1 << (bit % 8)
		gr.freeBlocks++
		gr.dirty = true
		fs.freeBlocks++
		delete(fs.freed, blk)
	}
}

func (fs *ext2FS) allocInode(dir bool, parent uint32) (uint32, error) {
	if fs.readOnly {
		return 0, errReadOnly
	}
	start := int((parent - 1) / fs.ipg)
	first := uint32(11)
	if le32(fs.sb[76:]) >= 1 {
		first = le32(fs.sb[84:])
	}
	for k := 0; k < len(fs.groups); k++ {
		g := (start + k) % len(fs.groups)
		gr := fs.groups[g]
		if gr.freeInodes == 0 {
			continue
		}
		for bit := uint32(0); bit < fs.ipg; bit++ {
			no := uint32(g)*fs.ipg + bit + 1
			if no < first || gr.ib[bit/8]&(1<<(bit%8)) != 0 {
				continue
			}
			gr.ib[bit/8] |= 1 << (bit % 8)
			gr.freeInodes--
			if dir {
				gr.usedDirs++
			}
			gr.flags &^= bgInodeUninit
			if fs.feat.csum && bit >= fs.ipg-gr.itableUnused { // uninit_bg: the used part of the table grows
				gr.itableUnused = fs.ipg - bit - 1
			}
			gr.dirty = true
			fs.freeInodes--
			return no, nil
		}
	}
	return 0, errNoSpace
}

func (fs *ext2FS) freeInode(no uint32, dir bool) {
	g, bit := (no-1)/fs.ipg, (no-1)%fs.ipg
	gr := fs.groups[g]
	if gr.ib[bit/8]&(1<<(bit%8)) == 0 {
		fs.errs++
		return
	}
	gr.ib[bit/8] &^= 1 << (bit % 8)
	gr.freeInodes++
	if dir && gr.usedDirs > 0 {
		gr.usedDirs--
	}
	gr.dirty = true
	fs.freeInodes++
}

var (
	errReadOnly = errors.New("EROFS")
	errNoSpace  = errors.New("ENOSPC")
	errAborted  = errors.New("EIO: the volume stopped after an error")
	errBadCRC   = errors.New("ext4: metadata checksum mismatch") // EFSBADCRC (EBADMSG)
)

func ext2Errno(err error) int64 {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, errReadOnly):
		return -EROFS
	case errors.Is(err, errNoSpace):
		return -ENOSPC
	case errors.Is(err, errBadCRC):
		return -EBADMSG
	case errors.Is(err, errExt2):
		return -EUCLEAN
	case errors.As(err, new(errnoError)):
		var e errnoError
		errors.As(err, &e)
		return int64(e)
	}
	return -EIO
}

// freeFrom frees the data blocks of x from file block keep on, and the
// indirect blocks that become empty.
func (fs *ext2FS) freeFrom(x *extInode, keep int64) {
	if x.isExt {
		fs.extFreeFrom(x, keep)
		return
	}
	ptrs := fs.bs / 4
	drop := func(blk uint32) {
		fs.freeBlock(blk)
		x.blocks512 -= uint32(fs.bs / 512)
	}
	for b := keep; b < ext2NDir; b++ {
		if x.block[b] != 0 {
			drop(x.block[b])
			x.block[b] = 0
		}
	}
	// freeInd frees entries [from, ptrs) of indirect block blk at depth d
	// (1: data pointers); returns whether blk is now empty.
	var freeInd func(blk uint32, from int64, d int) bool
	freeInd = func(blk uint32, from int64, d int) bool {
		b, err := fs.readBlock(blk)
		if err != nil {
			fs.errs++
			return false
		}
		span := int64(1)
		if d == 2 {
			span = ptrs
		}
		empty := true
		for i := int64(0); i < ptrs; i++ {
			v := le32(b[i*4:])
			if v == 0 {
				continue
			}
			start := i * span
			if start+span <= from { // entirely kept
				empty = false
				continue
			}
			if d == 1 {
				drop(v)
				put32(b[i*4:], 0)
				continue
			}
			if freeInd(v, max(0, from-start), 1) {
				drop(v)
				put32(b[i*4:], 0)
			} else {
				empty = false
			}
		}
		if !empty {
			fs.metaWrite(blk, b)
		}
		return empty
	}
	if x.block[12] != 0 && freeInd(x.block[12], max(0, keep-ext2NDir), 1) {
		drop(x.block[12])
		x.block[12] = 0
	}
	if x.block[13] != 0 && freeInd(x.block[13], max(0, keep-ext2NDir-ptrs), 2) {
		drop(x.block[13])
		x.block[13] = 0
	}
}

// extend: the new range is a hole.
func (fs *ext2FS) extend(x *extInode, size int64) error {
	x.size = size
	x.dgen++
	return nil
}

// loadDir reads the entries of directory i.
func (fs *ext2FS) loadDir(i *inode) error {
	x := i.x
	if x.dirLoaded {
		return nil
	}
	b, err := fs.readFile(x, 0, x.size)
	if err != nil {
		return err
	}
	if fs.feat.csum {
		for s := int64(0); s+fs.bs <= int64(len(b)); s += fs.bs {
			if !dirBlockCsumOK(fs.inodeSeed(x), b[s:s+fs.bs], x.flags&ext2IndexFl != 0, s == 0) {
				return fmt.Errorf("%w: directory %d block %d checksum", errBadCRC, x.no, s/fs.bs)
			}
		}
	}
	for off := int64(0); off+8 <= int64(len(b)); {
		no, rec, nl := le32(b[off:]), int64(le16(b[off+4:])), int64(b[off+6])
		if rec < 8 || off+rec > int64(len(b)) || 8+nl > rec || rec&3 != 0 {
			return fmt.Errorf("%w: directory %d entry at %d", errExt2, x.no, off)
		}
		name := string(b[off+8 : off+8+nl])
		off += rec
		if no == 0 || name == "." || name == ".." {
			continue
		}
		c, err := fs.iget(no)
		if err != nil {
			return err
		}
		i.ents[name] = c
		dirAppend(i, name)
		if c.isDir() {
			c.parent = i
		}
	}
	x.dirLoaded = true
	return nil
}

func dtype(mode uint32) byte {
	switch mode & sIFMT {
	case sIFREG:
		return 1
	case sIFDIR:
		return 2
	case sIFCHR:
		return 3
	case sIFBLK:
		return 4
	case sIFIFO:
		return 5
	case sIFSOCK:
		return 6
	case sIFLNK:
		return 7
	}
	return 0
}

// writeDir serialises directory i (".", "..", then its entries) into its
// data blocks (rec_len never crosses a block; the last entry fills it).
func (fs *ext2FS) writeDir(i *inode) error {
	x := i.x
	parent := i.parent
	if parent == nil || parent.x == nil || parent.x.fs != &fs.volume || i.mntRootOf(fs) {
		parent = i // the root of the file system
	}
	type ent struct {
		no   uint32
		name string
		t    byte
	}
	ents := []ent{{x.no, ".", 2}, {parent.x.no, "..", 2}}
	for _, n := range i.order {
		c := i.ents[n]
		if c == nil || c.x == nil {
			continue
		}
		ents = append(ents, ent{c.x.no, n, dtype(c.mode)})
	}
	var out []byte
	room := fs.bs // bytes for entries; metadata_csum keeps 12 for the tail
	if fs.feat.csum {
		room -= 12
	}
	blk := make([]byte, 0, fs.bs)
	lastOff := -1
	flush := func() {
		if lastOff >= 0 { // the last entry of a block takes the rest of it
			binary.LittleEndian.PutUint16(blk[lastOff+4:], uint16(int(room)-lastOff))
		}
		for int64(len(blk)) < room {
			blk = append(blk, 0)
		}
		if fs.feat.csum { // struct ext4_dir_entry_tail
			var t [12]byte
			binary.LittleEndian.PutUint16(t[4:], 12)
			t[7] = 0xDE
			put32(t[8:], crc32cRaw(fs.inodeSeed(x), blk))
			blk = append(blk, t[:]...)
		}
		out = append(out, blk...)
		blk, lastOff = blk[:0:0], -1
		blk = make([]byte, 0, fs.bs)
	}
	for _, e := range ents {
		rec := (8 + len(e.name) + 3) &^ 3
		if int64(len(blk)+rec) > room {
			flush()
		}
		lastOff = len(blk)
		var h [8]byte
		put32(h[:], e.no)
		binary.LittleEndian.PutUint16(h[4:], uint16(rec))
		h[6], h[7] = byte(len(e.name)), e.t
		blk = append(blk, h[:]...)
		blk = append(blk, e.name...)
		for len(blk)-lastOff < rec {
			blk = append(blk, 0)
		}
	}
	flush()
	// Rewritten in place: the blocks stay, the tail past the new size goes.
	if int64(len(out)) < x.size {
		if err := fs.truncate(x, int64(len(out))); err != nil {
			return err
		}
	}
	if err := fs.writeFile(x, 0, out); err != nil {
		return err
	}
	x.flags &^= ext2IndexFl // the htree index (if any) no longer matches
	x.dirDirty = false
	return nil
}

// mntRootOf reports whether i is the root of fs.
func (i *inode) mntRootOf(fs *ext2FS) bool {
	return i.x != nil && i.x.no == ext2RootIno && i.x.fs == &fs.volume
}

// writeInode writes the on-disk inode of i.
func (fs *ext2FS) writeInode(i *inode) error {
	x := i.x
	loc, err := fs.inodeLoc(x.no)
	if err != nil {
		return err
	}
	blk, off, err := fs.itabBlock(loc)
	if err != nil {
		return err
	}
	cur := blk[off : off+fs.inodeSize]
	r := append([]byte(nil), cur...)
	if x.fresh { // a new inode starts zeroed (no leftovers of a freed one)
		clear(r)
		if fs.inodeSize > 128 && (fs.feat.extents || fs.feat.csum) {
			want := le16(fs.sb[0x15E:])
			if want == 0 || int64(want) > fs.inodeSize-128 {
				want = 32
			}
			binary.LittleEndian.PutUint16(r[128:], want)
		}
		if fs.extraFits(r, 0x98) {
			now := wallNow()
			put32(r[0x90:], uint32(now.Unix())) // i_crtime
			put32(r[0x94:], ext4Extra(now))
		}
	}
	if x.isExt && x.extDirty {
		if err := fs.storeExtents(x); err != nil {
			return err
		}
	}
	if x.fastLink(i) {
		x.size = int64(len(i.target)) // fast symlink: i_size is the target length
	}
	binary.LittleEndian.PutUint16(r[0:], uint16(i.mode))
	binary.LittleEndian.PutUint16(r[2:], uint16(i.uid))
	put32(r[4:], uint32(x.size))
	put32(r[8:], uint32(i.atime.Unix()))
	put32(r[12:], uint32(i.ctime.Unix()))
	put32(r[16:], uint32(i.mtime.Unix()))
	put32(r[20:], 0)
	switch {
	case x.freed:
		put32(r[20:], uint32(wallNow().Unix())) // dtime
	case x.onOrphan:
		put32(r[20:], x.orphanNext) // the orphan list runs through i_dtime
	}
	binary.LittleEndian.PutUint16(r[24:], uint16(i.gid))
	nl := i.nlink
	if fs.feat.dirNlink && i.isDir() && nl >= 65000 {
		nl = 1 // dir_nlink: too many subdirectories to count
	}
	binary.LittleEndian.PutUint16(r[26:], uint16(nl))
	put32(r[28:], x.blocks512)
	put32(r[32:], x.flags)
	switch {
	case x.fastLink(i):
		clear(r[40:100])
		copy(r[40:100], i.target)
	case i.mode&sIFMT == sIFCHR || i.mode&sIFMT == sIFBLK:
		clear(r[40:100])
		put32(r[44:], i.rdev&0xff|(i.rdev>>8)<<8) // new encoding in i_block[1]
	case x.isExt:
		copy(r[40:100], x.root[:])
	default:
		for b := 0; b < 15; b++ {
			put32(r[40+4*b:], x.block[b])
		}
	}
	put32(r[100:], x.gen)
	put32(r[104:], x.xattr)
	if i.isReg() {
		put32(r[108:], uint32(x.size>>32))
	}
	if fs.feat.hugeFile {
		binary.LittleEndian.PutUint16(r[116:], 0) // i_blocks_hi
	}
	binary.LittleEndian.PutUint16(r[120:], uint16(i.uid>>16))
	binary.LittleEndian.PutUint16(r[122:], uint16(i.gid>>16))
	if fs.extraFits(r, 0x90) {
		put32(r[0x84:], ext4Extra(i.ctime))
		put32(r[0x88:], ext4Extra(i.mtime))
		put32(r[0x8C:], ext4Extra(i.atime))
	}
	fs.setInodeCsum(x, r)
	if bytes.Equal(r, cur) {
		fs.io.inoSkip++
		x.wrote, x.wroteOK = i.recorded(), true
		return nil // the disk already holds exactly these bytes
	}
	x.fresh = false
	if fs.j != nil { // journal: the whole inode-table block joins the transaction
		copy(cur, r)
		fs.io.inoW++
		if err := fs.metaWrite(uint32(loc/fs.bs), blk); err != nil {
			return err
		}
		x.wrote, x.wroteOK = i.recorded(), true
		return nil
	}
	// Write the 512-byte sectors that hold the inode, from a copy of the
	// cached block with the new bytes; the cache changes only on success.
	nb := append([]byte(nil), blk...)
	copy(nb[off:], r)
	s, e := off&^511, (off+fs.inodeSize+511)&^511
	fs.io.inoW++
	if err := fs.dev.WriteAt(nb[s:e], loc-off+s); err != nil {
		return err
	}
	copy(cur, r)
	x.wrote, x.wroteOK = i.recorded(), true
	return nil
}

// inodeRecord is everything writeInode makes the on-disk inode from.
// extInode.wrote keeps what it last wrote, so that a sync finds the inodes
// that changed without encoding all of them, and without a mark at every
// place that changes one, which could be forgotten (M13).
type inodeRecord struct {
	mode, uid, gid, nlink, rdev  uint32
	atime, mtime, ctime          time.Time
	target                       string
	size                         int64
	flags, blocks512, gen, xattr uint32
	block                        [15]uint32
	root                         [60]byte
	orphanNext                   uint32
	freed, onOrphan, isExt       bool
}

func (i *inode) recorded() inodeRecord {
	x := i.x
	return inodeRecord{i.mode, i.uid, i.gid, i.nlink, i.rdev, i.atime, i.mtime, i.ctime, i.target, x.size,
		x.flags, x.blocks512, x.gen, x.xattr, x.block, x.root, x.orphanNext, x.freed, x.onOrphan, x.isExt}
}

// settled reports whether syncInode has nothing to write for i.
func (i *inode) settled() bool {
	x := i.x
	if !x.wroteOK || x.fresh || x.extDirty || x.dirDirty || x.dirtyPg || x.wshared {
		return false
	}
	w := &x.wrote
	return x.size == w.size && i.mtime == w.mtime && i.atime == w.atime && *w == i.recorded()
}

// adopt gives a new VFS inode created in an ext2 directory its on-disk
// inode.
func (fs *ext2FS) adopt(dir, i *inode) error {
	no, err := fs.allocInode(i.isDir(), dir.x.no)
	if err != nil {
		return err
	}
	i.ino = uint64(no)
	fs.genNext++
	i.x = &extInode{fs: &fs.volume, no: no, pages: map[int64]*cpage{}, dirLoaded: true, dirDirty: i.isDir(), fresh: true, gen: fs.genNext}
	if i.isReg() || i.isDir() {
		fs.useExtents(i.x) // new files are extent-mapped, as ext4 makes them
	}
	fs.inodes[no] = i
	if i.isLink() && len(i.target) >= 60 {
		if err := fs.writeFile(i.x, 0, []byte(i.target)); err != nil {
			return err
		}
	}
	return nil
}

// useExtents makes a new, empty inode extent-mapped on an ext4 volume.
func (fs *ext2FS) useExtents(x *extInode) {
	if fs.feat.extents && !x.isExt {
		x.isExt, x.extLoaded, x.extDirty = true, true, true
		x.flags |= ext4ExtentsFl
	}
}

// writeLinkTarget stores the target of a slow symlink in a data block.
func (fs *ext2FS) writeLinkTarget(x *extInode, target string) error {
	fs.useExtents(x)
	return fs.writeFile(x, 0, []byte(target))
}

// release frees the blocks and the inode of an unlinked, closed inode.
func (fs *ext2FS) release(i *inode) {
	x := i.x
	if x.freed || fs.readOnly {
		return
	}
	for pg, c := range x.pages {
		if !x.shared {
			fs.k.cacheFree(c)
		}
		delete(x.pages, pg)
	}
	fs.orphanDel(i)
	fast := x.fastLink(i)
	fs.releaseXattr(x)
	if !fast && i.mode&sIFMT != sIFCHR && i.mode&sIFMT != sIFBLK {
		fs.freeFrom(x, 0)
	}
	x.size = 0
	x.freed = true
	fs.writeInode(i)
	fs.freeInode(x.no, i.isDir())
	delete(fs.inodes, x.no)
	delete(fs.orphans, x.no)
}

// syncInode writes back one inode: its directory entries, dirty pages
// (allocating their blocks: indirect blocks are written as they change)
// and the on-disk inode (skipped when unchanged).
func (fs *ext2FS) syncInode(i *inode) error {
	x := i.x
	if i.isDir() && x.dirDirty && x.dirLoaded && x.dirErr == 0 {
		if err := fs.writeDir(i); err != nil {
			return err
		}
	}
	fs.k.settleShared(x)
	if x.dirtyPg || x.wshared {
		pgs := make([]int64, 0, len(x.pages))
		for pg, c := range x.pages {
			if c.dirty || x.wshared {
				pgs = append(pgs, pg)
			}
		}
		sort.Slice(pgs, func(a, b int) bool { return pgs[a] < pgs[b] })
		failed := false
		for len(pgs) > 0 {
			n, err := fs.writeRun(i, pgs)
			if n == 0 || err != nil { // block by block; after an error too, to save what can be
				n = max(n, 1)
				for _, pg := range pgs[:n] {
					if e := fs.writePage(i, pg); err == nil {
						err = e
					}
				}
			}
			if err != nil {
				if i.isDir() {
					return err
				}
				fs.dataError(x, err)
				failed = true
			}
			pgs = pgs[n:]
		}
		x.dirtyPg = failed
		if !failed {
			x.werr = nil
		}
	}
	return fs.writeInode(i)
}

// writePage writes back one page of i; it stays dirty after an error.
func (fs *ext2FS) writePage(i *inode, pg int64) error {
	x := i.x
	c := x.pages[pg]
	buf, per := pageBytes(c), pageSize/fs.bs
	for b := int64(0); b < per; b++ {
		fb := pg*per + b
		if fb*fs.bs >= x.size {
			break
		}
		blk, err := fs.bmap(x, fb, true)
		if err != nil {
			return err
		}
		if i.isDir() { // directory blocks are metadata (journalled)
			err = fs.metaWrite(blk, buf[b*fs.bs:(b+1)*fs.bs])
		} else {
			fs.io.dataW++
			err = fs.writeBlock(blk, buf[b*fs.bs:(b+1)*fs.bs])
		}
		if err != nil {
			return err
		}
	}
	c.dirty = false
	return nil
}

const runMax = 256 // pages

// writeRun writes back the first pages of pgs together, as far as they are
// neighbours on the disk, and returns how many (M13: a request each is what
// made large writes slow). 0: no such run, use writePage. An error is that
// of the request for all of them: they are still dirty, and fsync reports it
// even if writePage then succeeds, as Linux does.
func (fs *ext2FS) writeRun(i *inode, pgs []int64) (int, error) {
	x := i.x
	if i.isDir() || fs.bs != pageSize {
		return 0, nil
	}
	n, first := 0, uint32(0)
	for ; n < min(len(pgs), runMax) && pgs[n]*pageSize < x.size; n++ {
		blk, err := fs.bmap(x, pgs[n], true)
		if err != nil || blk == 0 || blk >= fs.nblocks || n > 0 && blk != first+uint32(n) || fs.ind[blk] != nil {
			break
		}
		if n == 0 {
			first = blk
		}
	}
	if n < 2 {
		return 0, nil
	}
	buf := make([]byte, n*pageSize)
	for k, pg := range pgs[:n] {
		copy(buf[k*pageSize:], pageBytes(x.pages[pg]))
	}
	if err := fs.dev.WriteAt(buf, int64(first)*fs.bs); err != nil {
		return n, err
	}
	fs.io.dataW += uint64(n)
	for _, pg := range pgs[:n] {
		x.pages[pg].dirty = false
	}
	return n, nil
}

// fsync writes back one file as Linux's ext2 does (generic_file_fsync):
// its data, indirect blocks and inode, then a device flush. Bitmaps and
// group descriptors follow at the next sync, as on Linux (ext2 has no
// journal; after a crash e2fsck reconciles them). With a journal, fsync
// commits the running transaction, so all ordered data goes first, as
// ext3's data=ordered fsync.
func (fs *ext2FS) fsync(i *inode) error {
	if fs.failed != nil {
		return errAborted
	}
	if fs.readOnly {
		return nil
	}
	if fs.j != nil {
		if err := fs.commit(); err != nil {
			return err
		}
		return i.x.werr
	}
	if err := fs.syncInode(i); err != nil {
		return fs.syncFailed(err)
	}
	if err := fs.dev.Flush(); err != nil {
		return fs.abort(err)
	}
	return i.x.werr
}

// syncFailed handles an error of the metadata part of a sync. Running out
// of space leaves everything dirty for the next try; after anything else
// the volume stops.
func (fs *ext2FS) syncFailed(err error) error {
	if errors.Is(err, errNoSpace) {
		return err
	}
	return fs.abort(err)
}

// sync writes back dirty pages, directories, inodes, bitmaps, group
// descriptors and the superblock, then flushes the device (journal: then
// commits them as one transaction).
func (fs *ext2FS) sync() error {
	if err := fs.commit(); err != nil {
		return err
	}
	return fs.unwritten()
}

// commit is sync without the data errors of single files (extInode.werr):
// like Linux, one unwritable block does not keep the rest from the disk.
func (fs *ext2FS) commit() error {
	if fs.failed != nil {
		return errAborted
	}
	if fs.readOnly || fs.syncing {
		return nil // (a reclaim during a sync does not start another)
	}
	fs.syncing = true
	defer func() { fs.syncing = false }()
	nos := make([]uint32, 0, 64)
	for no, i := range fs.inodes {
		if !i.settled() {
			nos = append(nos, no)
		}
	}
	sort.Slice(nos, func(a, b int) bool { return nos[a] < nos[b] })
	for _, no := range nos {
		if err := fs.syncInode(fs.inodes[no]); err != nil {
			return fs.syncFailed(err)
		}
	}
	fs.applyFreed() // frees of this transaction go into the bitmaps it commits
	dirtyGDT := map[int64]bool{}
	for g, gr := range fs.groups {
		if !gr.dirty {
			continue
		}
		if gr.flags&bgBlockUninit == 0 {
			if err := fs.metaWrite(gr.blockBitmap, gr.bb); err != nil {
				return fs.abort(err)
			}
		}
		if gr.flags&bgInodeUninit == 0 {
			if err := fs.metaWrite(gr.inodeBitmap, gr.ib); err != nil {
				return fs.abort(err)
			}
		}
		fs.storeGroup(g, gr)
		dirtyGDT[int64(g)*fs.descSize/fs.bs] = true
		gr.dirty = false
	}
	for b := range dirtyGDT {
		if err := fs.metaWrite(fs.firstData+1+uint32(b), fs.gdt[b*fs.bs:(b+1)*fs.bs]); err != nil {
			return fs.abort(err)
		}
	}
	if err := fs.writeSuper(); err != nil {
		return fs.abort(err)
	}
	if fs.j != nil {
		if err := fs.j.commit(fs.meta); err != nil {
			return fs.abort(err) // fs.meta stays: reads must still see it
		}
		clear(fs.meta)
		return nil
	}
	if err := fs.dev.Flush(); err != nil {
		return fs.abort(err)
	}
	return nil
}

// unmount writes everything back and marks the volume clean.
func (fs *ext2FS) unmount() error {
	for _, i := range fs.orphans {
		fs.release(i)
	}
	lost := fs.sync()
	if lost != nil && fs.failed == nil && fs.unwritten() == nil {
		return lost // not written, and nothing was given up yet
	}
	if !fs.readOnly {
		if fs.errs == 0 {
			binary.LittleEndian.PutUint16(fs.sb[58:], le16(fs.sb[58:])|ext2StateValid)
		}
		if fs.j != nil { // the log emptied: no recovery needed
			if err := fs.j.retire(); err != nil {
				return err
			}
			put32(fs.sb[96:], le32(fs.sb[96:])&^incompatRecover)
		}
		if err := fs.writeSuperDirect(); err != nil {
			return err
		}
	}
	fs.dropPages()
	fs.unmounted = true // an unlocked prefetch still running drops its pages (pageio.go)
	if lost != nil {
		return lost
	}
	return fs.dev.Flush()
}

// statfs fills struct statfs for the volume.
func (fs *ext2FS) statfs() []byte {
	b := make([]byte, 120)
	put64(b[0:], ext2Magic)
	put64(b[8:], uint64(fs.bs))
	put64(b[16:], uint64(fs.nblocks-fs.firstData))
	put64(b[24:], uint64(fs.freeBlocks))
	r := uint64(le32(fs.sb[8:]))
	avail := uint64(0)
	if uint64(fs.freeBlocks) > r {
		avail = uint64(fs.freeBlocks) - r
	}
	put64(b[32:], avail)
	put64(b[40:], uint64(fs.ninodes))
	put64(b[48:], uint64(fs.freeInodes))
	put64(b[64:], nameMax)
	put64(b[72:], uint64(fs.bs))
	if fs.readOnly {
		put64(b[80:], 1) // ST_RDONLY
	}
	return b
}

// setClean writes everything back and marks the volume clean (ro) or in use.
func (fs *ext2FS) setClean(ro bool) error {
	if fs.failed != nil {
		return errReadOnly // until it is unmounted and checked
	}
	if ro {
		if err := fs.sync(); err != nil {
			return err
		}
		if fs.errs == 0 {
			binary.LittleEndian.PutUint16(fs.sb[58:], le16(fs.sb[58:])|ext2StateValid)
		}
		if fs.j != nil {
			if err := fs.j.retire(); err != nil {
				return err
			}
		}
		put32(fs.sb[96:], le32(fs.sb[96:])&^incompatRecover)
	} else if fs.feat.journal {
		if fs.j == nil { // mounted read-only until now
			j, err := fs.openJournal()
			if err != nil {
				return err
			}
			if j.unsupported != "" {
				return fmt.Errorf("%w: %s", errReadOnly, j.unsupported)
			}
			if err := j.setFeatures(); err != nil {
				return err
			}
			fs.j = j
		}
		put32(fs.sb[96:], le32(fs.sb[96:])|incompatRecover)
	} else {
		binary.LittleEndian.PutUint16(fs.sb[58:], le16(fs.sb[58:])&^ext2StateValid)
	}
	if err := fs.writeSuperDirect(); err != nil {
		return err
	}
	return fs.dev.Flush()
}
