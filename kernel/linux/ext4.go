package linux

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"sort"
	"time"
)

// ext4 (M07R): the on-disk features mke2fs -t ext4 (e2fsprogs 1.47) makes
// by default, on top of the ext2 code in ext2.go: extent-mapped files,
// 64-bit group descriptors, flex_bg, uninitialised groups (BLOCK_UNINIT /
// INODE_UNINIT / itable_unused), metadata checksums (CRC32C over the
// superblock, group descriptors, bitmaps, inodes, extent blocks,
// directory blocks and xattr blocks), 256-byte inodes with nanosecond
// times, external xattr blocks (kept, and released with their refcount,
// though Cookie has no xattr interface: xattr.go), the orphan list and the
// jbd2 journal (jbd2.go). Not provided, refused at mount as Linux refuses
// unknown features: meta_bg, inline_data, encryption, casefold, bigalloc,
// volumes over 2^32 blocks; quota, project and verity make the volume
// read-only. Directories are written linear (an htree index is dropped
// when a directory changes, as e2fsck -D would rebuild it); fallocate's
// unwritten extents read as zeros and are converted when written.

const (
	compatHasJournal   = 0x4
	compatSparseSuper2 = 0x200
	compatOrphanFile   = 0x1000

	incompatRecover  = 0x4
	incompatExtents  = 0x40
	incompat64bit    = 0x80
	incompatFlexBG   = 0x200
	incompatCsumSeed = 0x2000

	roCompatHugeFile   = 0x8
	roCompatDirNlink   = 0x20
	roCompatExtraIsize = 0x40
	roCompatMetaCsum   = 0x400
	// roCompatOrphanPresent: the orphan file (compat orphan_file, kept by
	// Linux 5.15+) may hold entries. Cookie processes them at a read-write
	// mount (orphanFileCleanup) and keeps its own orphans on the classic
	// s_last_orphan list, which every ext4 implementation reads.
	roCompatOrphanPresent = 0x10000

	orphanBlockMagic = 0x0b10ca04

	ext4Incompat = incompatFiletype | incompatRecover | incompatExtents | incompat64bit | incompatFlexBG | incompatCsumSeed
	ext4RoCompat = roCompatSparseSuper | roCompatLargeFile | roCompatHugeFile | roCompatDirNlink | roCompatExtraIsize | roCompatMetaCsum | roCompatOrphanPresent

	bgInodeUninit = 0x1
	bgBlockUninit = 0x2

	ext4ExtentsFl  = 0x80000
	ext4HugeFileFl = 0x40000
	extMagic       = 0xF30A
	extMaxLen      = 32768 // an initialised extent; unwritten ones hold up to 32767
	journalIno     = 8
)

type ext4Features struct {
	extents, is64, csum, hugeFile, dirNlink, journal, sparse2 bool
}

type extent struct {
	lblk, len, pblk uint32
	unwritten       bool
}

// features reads the feature words; it refuses what Cookie cannot keep
// consistent (fstype "ext2"/"ext3" also refuse ext4-only features, as the
// Linux ext4 driver does for those types).
func (fs *ext2FS) features(fstype string) error {
	sb := fs.sb
	compat, inc, roc := le32(sb[92:]), le32(sb[96:]), le32(sb[100:])
	if inc&^ext4Incompat != 0 {
		return fmt.Errorf("%w: incompatible features %#x", errExt2, inc&^ext4Incompat)
	}
	switch fstype {
	case "ext2":
		if inc&^incompatFiletype != 0 || compat&compatHasJournal != 0 {
			return fmt.Errorf("%w: not an ext2 file system (features %#x, journal %v)", errExt2, inc, compat&compatHasJournal != 0)
		}
	case "ext3":
		if inc&^(incompatFiletype|incompatRecover) != 0 {
			return fmt.Errorf("%w: ext4 features %#x on an ext3 mount", errExt2, inc)
		}
	}
	if roc&^ext4RoCompat != 0 {
		fs.readOnly = true // unknown ro_compat features: read-only, as Linux
	}
	f := &fs.feat
	f.extents, f.is64, f.csum = inc&incompatExtents != 0, inc&incompat64bit != 0, roc&roCompatMetaCsum != 0
	f.hugeFile, f.dirNlink = roc&roCompatHugeFile != 0, roc&roCompatDirNlink != 0
	f.journal, f.sparse2 = compat&compatHasJournal != 0, compat&compatSparseSuper2 != 0
	if f.is64 && le32(sb[0x150:]) != 0 {
		return fmt.Errorf("%w: more than 2^32 blocks", errExt2)
	}
	fs.descSize = 32
	if f.is64 {
		fs.descSize = int64(le16(sb[0xFE:]))
		if fs.descSize < 64 || fs.descSize > 1024 || fs.descSize&(fs.descSize-1) != 0 {
			return fmt.Errorf("%w: descriptor size %d", errExt2, fs.descSize)
		}
	}
	if f.csum {
		if c := le32(sb[0x3FC:]); c != crc32cRaw(^uint32(0), sb[:0x3FC]) {
			if f.is64 && le32(sb[0x150:]) != 0 || !fs.superTorn() {
				return fmt.Errorf("%w: superblock checksum", errExt2)
			}
			fmt.Fprintf(fs.k.log, "[ext4] the superblock was written only in part (the power went?); its copy confirms the layout\n")
		}
		if sb[0x175] != 1 { // s_checksum_type: crc32c
			return fmt.Errorf("%w: checksum type %d", errExt2, sb[0x175])
		}
		fs.csumSeed = crc32cRaw(^uint32(0), sb[0x68:0x78])
		if inc&incompatCsumSeed != 0 {
			fs.csumSeed = le32(sb[0x270:])
		}
	}
	return nil
}

// sbChecksum refreshes s_checksum.
func (fs *ext2FS) sbChecksum() {
	if fs.feat.csum {
		put32(fs.sb[0x3FC:], crc32cRaw(^uint32(0), fs.sb[:0x3FC]))
	}
}

// hasSuper reports whether group g holds a superblock backup.
func (fs *ext2FS) hasSuper(g uint32) bool {
	if g == 0 {
		return true
	}
	if fs.feat.sparse2 {
		return g == le32(fs.sb[0x24C:]) || g == le32(fs.sb[0x250:])
	}
	if le32(fs.sb[100:])&roCompatSparseSuper == 0 {
		return true
	}
	for _, b := range []uint32{3, 5, 7} {
		n := uint32(1)
		for n < g {
			n *= b
		}
		if n == g {
			return true
		}
	}
	return g == 1
}

// groupBlocks is the number of blocks in group g (the last may be short).
func (fs *ext2FS) groupBlocks(g int) int64 {
	return min(int64(fs.bpg), int64(fs.nblocks-fs.firstData)-int64(g)*int64(fs.bpg))
}

// parseGroup reads descriptor g from the cached table.
func (fs *ext2FS) parseGroup(g int) *ext2Group {
	d := fs.gdt[int64(g)*fs.descSize:]
	gr := &ext2Group{blockBitmap: le32(d), inodeBitmap: le32(d[4:]), inodeTable: le32(d[8:]),
		freeBlocks: uint32(le16(d[12:])), freeInodes: uint32(le16(d[14:])), usedDirs: uint32(le16(d[16:]))}
	if fs.feat.is64 || fs.feat.csum || fs.feat.extents {
		gr.flags = le16(d[0x12:])
		gr.itableUnused = uint32(le16(d[0x1C:]))
	}
	if fs.descSize >= 64 {
		gr.freeBlocks |= uint32(le16(d[0x2C:])) << 16
		gr.freeInodes |= uint32(le16(d[0x2E:])) << 16
		gr.usedDirs |= uint32(le16(d[0x30:])) << 16
		gr.itableUnused |= uint32(le16(d[0x32:])) << 16
	}
	return gr
}

// checkGroup verifies descriptor g's checksum (metadata_csum).
func (fs *ext2FS) checkGroup(g int) error {
	if !fs.feat.csum {
		return nil
	}
	d := fs.gdt[int64(g)*fs.descSize : int64(g+1)*fs.descSize]
	if le16(d[0x1E:]) != fs.descCsum(g, d) {
		return fmt.Errorf("%w: group %d descriptor checksum", errExt2, g)
	}
	return nil
}

func (fs *ext2FS) descCsum(g int, d []byte) uint16 {
	c := crc32cU32(fs.csumSeed, uint32(g))
	c = crc32cRaw(c, d[:0x1E])
	c = crc32cRaw(c, []byte{0, 0})
	c = crc32cRaw(c, d[0x20:])
	return uint16(c)
}

// storeGroup writes group g's fields (and checksums) into the cached table.
func (fs *ext2FS) storeGroup(g int, gr *ext2Group) {
	d := fs.gdt[int64(g)*fs.descSize : int64(g+1)*fs.descSize]
	binary.LittleEndian.PutUint16(d[12:], uint16(gr.freeBlocks))
	binary.LittleEndian.PutUint16(d[14:], uint16(gr.freeInodes))
	binary.LittleEndian.PutUint16(d[16:], uint16(gr.usedDirs))
	if fs.feat.is64 || fs.feat.csum || fs.feat.extents {
		binary.LittleEndian.PutUint16(d[0x12:], gr.flags)
		binary.LittleEndian.PutUint16(d[0x1C:], uint16(gr.itableUnused))
	}
	if fs.descSize >= 64 {
		binary.LittleEndian.PutUint16(d[0x2C:], uint16(gr.freeBlocks>>16))
		binary.LittleEndian.PutUint16(d[0x2E:], uint16(gr.freeInodes>>16))
		binary.LittleEndian.PutUint16(d[0x30:], uint16(gr.usedDirs>>16))
		binary.LittleEndian.PutUint16(d[0x32:], uint16(gr.itableUnused>>16))
	}
	if fs.feat.csum {
		bc := crc32cRaw(fs.csumSeed, gr.bb[:fs.bpg/8])
		ic := crc32cRaw(fs.csumSeed, gr.ib[:fs.ipg/8])
		binary.LittleEndian.PutUint16(d[0x18:], uint16(bc))
		binary.LittleEndian.PutUint16(d[0x1A:], uint16(ic))
		if fs.descSize >= 0x3C {
			binary.LittleEndian.PutUint16(d[0x38:], uint16(bc>>16))
			binary.LittleEndian.PutUint16(d[0x3A:], uint16(ic>>16))
		}
		binary.LittleEndian.PutUint16(d[0x1E:], fs.descCsum(g, d))
	}
}

// loadBitmaps reads (or, for uninitialised groups, computes) the bitmaps
// of group g, verifying their checksums.
func (fs *ext2FS) loadBitmaps(g int, gr *ext2Group) error {
	var err error
	if gr.flags&bgBlockUninit != 0 {
		gr.bb = fs.uninitBlockBitmap(g)
	} else if gr.bb, err = fs.readBlock(gr.blockBitmap); err != nil {
		return err
	}
	if gr.flags&bgInodeUninit != 0 {
		gr.ib = make([]byte, fs.bs)
		for bit := int64(fs.ipg); bit < fs.bs*8; bit++ { // padding past the group is set
			gr.ib[bit/8] |= 1 << (bit % 8)
		}
	} else if gr.ib, err = fs.readBlock(gr.inodeBitmap); err != nil {
		return err
	}
	if fs.feat.csum {
		d := fs.gdt[int64(g)*fs.descSize:]
		bc, ic := uint32(le16(d[0x18:])), uint32(le16(d[0x1A:]))
		mask := uint32(0xffff)
		if fs.descSize >= 0x3C {
			bc |= uint32(le16(d[0x38:])) << 16
			ic |= uint32(le16(d[0x3A:])) << 16
			mask = 0xffffffff
		}
		if gr.flags&bgBlockUninit == 0 && crc32cRaw(fs.csumSeed, gr.bb[:fs.bpg/8])&mask != bc {
			return fmt.Errorf("%w: group %d block bitmap checksum", errExt2, g)
		}
		if gr.flags&bgInodeUninit == 0 && crc32cRaw(fs.csumSeed, gr.ib[:fs.ipg/8])&mask != ic {
			return fmt.Errorf("%w: group %d inode bitmap checksum", errExt2, g)
		}
	}
	return nil
}

// uninitBlockBitmap is the bitmap of a BLOCK_UNINIT group: its superblock
// backup and descriptor tables, and every group's bitmaps and inode table
// that lie in it (flex_bg puts them in the group of the flex leader).
func (fs *ext2FS) uninitBlockBitmap(g int) []byte {
	b := make([]byte, fs.bs)
	start := int64(fs.firstData) + int64(g)*int64(fs.bpg)
	n := fs.groupBlocks(g)
	set := func(blk int64) {
		if blk >= start && blk < start+n {
			bit := blk - start
			b[bit/8] |= 1 << (bit % 8)
		}
	}
	if fs.hasSuper(uint32(g)) {
		meta := 1 + fs.gdtBlocks + int64(le16(fs.sb[0xCE:]))
		for i := int64(0); i < meta; i++ {
			set(start + i)
		}
	}
	itb := (int64(fs.ipg)*fs.inodeSize + fs.bs - 1) / fs.bs
	for h := range len(fs.gdt) / int(fs.descSize) {
		d := fs.gdt[int64(h)*fs.descSize:]
		set(int64(le32(d)))
		set(int64(le32(d[4:])))
		for i := int64(0); i < itb; i++ {
			set(int64(le32(d[8:])) + i)
		}
	}
	for bit := n; bit < fs.bs*8; bit++ {
		b[bit/8] |= 1 << (bit % 8)
	}
	return b
}

// ---------------------------------------------------------------------------
// Inodes
// ---------------------------------------------------------------------------

func (fs *ext2FS) inodeSeed(x *extInode) uint32 {
	return crc32cU32(crc32cU32(fs.csumSeed, x.no), x.gen)
}

// inodeCsum is the checksum of raw inode r of x (checksum fields read as
// zero).
func (fs *ext2FS) inodeCsum(x *extInode, r []byte) uint32 {
	t := append([]byte(nil), r...)
	t[0x7C], t[0x7D] = 0, 0
	if fs.inodeSize > 128 && le16(t[128:]) >= 4 {
		t[0x82], t[0x83] = 0, 0
	}
	return crc32cRaw(fs.inodeSeed(x), t)
}

func (fs *ext2FS) checkInode(x *extInode, r []byte) error {
	if !fs.feat.csum {
		return nil
	}
	c := fs.inodeCsum(x, r)
	want, mask := uint32(le16(r[0x7C:])), uint32(0xffff)
	if fs.inodeSize > 128 && le16(r[128:]) >= 4 {
		want |= uint32(le16(r[0x82:])) << 16
		mask = 0xffffffff
	}
	if c&mask != want {
		return fmt.Errorf("%w: inode %d checksum", errBadCRC, x.no)
	}
	return nil
}

func (fs *ext2FS) setInodeCsum(x *extInode, r []byte) {
	if !fs.feat.csum {
		return
	}
	c := fs.inodeCsum(x, r)
	binary.LittleEndian.PutUint16(r[0x7C:], uint16(c))
	if fs.inodeSize > 128 && le16(r[128:]) >= 4 {
		binary.LittleEndian.PutUint16(r[0x82:], uint16(c>>16))
	}
}

// ext4 times: 32 low bits of the seconds in the base field; in the extra
// field, two epoch bits (seconds bits 32-33) and the nanoseconds.
func ext4Time(base, extra uint32) time.Time {
	sec := int64(int32(base)) + int64(extra&3)<<32
	return time.Unix(sec, int64(extra>>2))
}

func ext4Extra(t time.Time) uint32 {
	sec := t.Unix()
	epoch := uint32((sec-int64(int32(uint32(sec))))>>32) & 3
	return uint32(t.Nanosecond())<<2 | epoch
}

// extraFits reports whether the extra inode area of r holds a field
// ending at byte end (offsets from the inode start).
func (fs *ext2FS) extraFits(r []byte, end int) bool {
	return fs.inodeSize > 128 && 128+int(le16(r[128:])) >= end
}

// fastLink reports a symlink whose target is in i_block (no data block;
// an external xattr block is not data).
func (x *extInode) fastLink(i *inode) bool {
	if !i.isLink() {
		return false
	}
	ea := uint32(0)
	if x.xattr != 0 {
		ea = uint32(x.fs.bs / 512)
	}
	return x.blocks512 == ea
}

// releaseXattr drops the inode's reference to its external xattr block.
func (fs *ext2FS) releaseXattr(x *extInode) {
	if x.xattr == 0 {
		return
	}
	blk := x.xattr
	x.xattr = 0
	x.blocks512 -= uint32(fs.bs / 512)
	b, err := fs.readBlock(blk)
	if err != nil || binary.LittleEndian.Uint32(b) != 0xEA020000 {
		fs.errs++
		return
	}
	refs := le32(b[4:])
	if refs <= 1 {
		fs.freeBlock(blk)
		return
	}
	put32(b[4:], refs-1)
	if fs.feat.csum {
		put32(b[0x10:], 0)
		var n [8]byte
		binary.LittleEndian.PutUint64(n[:], uint64(blk))
		put32(b[0x10:], crc32cRaw(crc32cRaw(fs.csumSeed, n[:]), b))
	}
	fs.metaWrite(blk, b)
}

// ---------------------------------------------------------------------------
// Extents
// ---------------------------------------------------------------------------

// loadExtents reads x's extent tree into x.ext (once).
func (fs *ext2FS) loadExtents(x *extInode) error {
	if x.extLoaded {
		return nil
	}
	var ext []extent
	var tree []uint32
	var walk func(node []byte, depth int, own uint32) error
	walk = func(node []byte, depth int, own uint32) error {
		if le16(node) != extMagic {
			return fmt.Errorf("%w: inode %d extent header", errExt2, x.no)
		}
		n, mx, d := int(le16(node[2:])), int(le16(node[4:])), int(le16(node[6:]))
		if n > mx || 12+12*mx > len(node) || d != depth && depth >= 0 || d > 5 {
			return fmt.Errorf("%w: inode %d extent node", errExt2, x.no)
		}
		if own != 0 && fs.feat.csum && le32(node[12+12*mx:]) != crc32cRaw(fs.inodeSeed(x), node[:12+12*mx]) {
			return fmt.Errorf("%w: inode %d extent block %d checksum", errBadCRC, x.no, own)
		}
		for e := 0; e < n; e++ {
			r := node[12+12*e:]
			if d == 0 {
				l := uint32(le16(r[4:]))
				un := l > extMaxLen
				if un {
					l -= extMaxLen
				}
				if le16(r[6:]) != 0 || l == 0 || uint64(le32(r[8:]))+uint64(l) > uint64(fs.nblocks) {
					return fmt.Errorf("%w: inode %d extent", errExt2, x.no)
				}
				ext = append(ext, extent{lblk: le32(r), len: l, pblk: le32(r[8:]), unwritten: un})
				continue
			}
			child := le32(r[4:])
			if le16(r[8:]) != 0 {
				return fmt.Errorf("%w: inode %d extent index", errExt2, x.no)
			}
			b, err := fs.readBlock(child)
			if err != nil {
				return err
			}
			tree = append(tree, child)
			if err := walk(b, d-1, child); err != nil {
				return err
			}
		}
		return nil
	}
	if err := walk(x.root[:], -1, 0); err != nil {
		return err
	}
	sort.Slice(ext, func(a, b int) bool { return ext[a].lblk < ext[b].lblk })
	for i := 1; i < len(ext); i++ {
		if ext[i-1].lblk+ext[i-1].len > ext[i].lblk {
			return fmt.Errorf("%w: inode %d overlapping extents", errExt2, x.no)
		}
	}
	x.ext, x.tree, x.extLoaded = ext, tree, true
	return nil
}

// extMap is bmap for an extent-mapped inode.
func (fs *ext2FS) extMap(x *extInode, fb int64, alloc bool) (uint32, error) {
	if err := fs.loadExtents(x); err != nil {
		return 0, err
	}
	if fb >= 1<<32-1 {
		return 0, fmt.Errorf("%w: file too large", errExt2)
	}
	b := uint32(fb)
	i := sort.Search(len(x.ext), func(i int) bool { return x.ext[i].lblk+x.ext[i].len > b })
	if i < len(x.ext) && x.ext[i].lblk <= b {
		e := x.ext[i]
		p := e.pblk + b - e.lblk
		if !e.unwritten {
			return p, nil
		}
		if !alloc {
			return 0, nil // unwritten: reads as zeros
		}
		// Written into: split off this block as initialised.
		var parts []extent
		if b > e.lblk {
			parts = append(parts, extent{e.lblk, b - e.lblk, e.pblk, true})
		}
		parts = append(parts, extent{b, 1, p, false})
		if end := e.lblk + e.len; b+1 < end {
			parts = append(parts, extent{b + 1, end - b - 1, p + 1, true})
		}
		x.ext = append(x.ext[:i], append(parts, x.ext[i+1:]...)...)
		x.extDirty = true
		return p, nil
	}
	if !alloc {
		return 0, nil
	}
	goal := uint32(0)
	if i > 0 {
		pv := x.ext[i-1]
		goal = pv.pblk + (b - pv.lblk)
	} else if i < len(x.ext) && x.ext[i].pblk > x.ext[i].lblk-b {
		goal = x.ext[i].pblk - (x.ext[i].lblk - b)
	}
	p, err := fs.allocBlockGoal(x.no, goal, false)
	if err != nil {
		return 0, err
	}
	x.blocks512 += uint32(fs.bs / 512)
	x.extDirty = true
	joinPrev := i > 0 && !x.ext[i-1].unwritten && x.ext[i-1].lblk+x.ext[i-1].len == b &&
		x.ext[i-1].pblk+x.ext[i-1].len == p && x.ext[i-1].len < extMaxLen
	joinNext := i < len(x.ext) && !x.ext[i].unwritten && x.ext[i].lblk == b+1 && x.ext[i].pblk == p+1 && x.ext[i].len < extMaxLen
	switch {
	case joinPrev:
		x.ext[i-1].len++
		if joinNext && x.ext[i-1].len+x.ext[i].len <= extMaxLen {
			x.ext[i-1].len += x.ext[i].len
			x.ext = append(x.ext[:i], x.ext[i+1:]...)
		}
	case joinNext:
		x.ext[i].lblk, x.ext[i].pblk = b, p
		x.ext[i].len++
	default:
		x.ext = append(x.ext, extent{})
		copy(x.ext[i+1:], x.ext[i:])
		x.ext[i] = extent{b, 1, p, false}
	}
	return p, nil
}

// extFreeFrom frees x's blocks from file block keep on.
func (fs *ext2FS) extFreeFrom(x *extInode, keep int64) {
	if err := fs.loadExtents(x); err != nil {
		fs.errs++
		return
	}
	out := x.ext[:0]
	for _, e := range x.ext {
		end := int64(e.lblk) + int64(e.len)
		if end <= keep {
			out = append(out, e)
			continue
		}
		from := max(int64(e.lblk), keep)
		for b := from; b < end; b++ {
			fs.freeBlock(e.pblk + uint32(b-int64(e.lblk)))
			x.blocks512 -= uint32(fs.bs / 512)
		}
		if int64(e.lblk) < keep {
			e.len = uint32(keep - int64(e.lblk))
			out = append(out, e)
		}
		x.extDirty = true
	}
	clear(x.ext[len(out):])
	x.ext = out
	if keep == 0 { // the whole file goes: so does its tree
		for _, t := range x.tree {
			fs.freeBlock(t)
			x.blocks512 -= uint32(fs.bs / 512)
		}
		x.tree = nil
		x.extDirty = true
	}
}

// storeExtents writes x's extent list as a tree of minimal depth with
// full nodes (so e2fsck finds nothing to narrow or shorten): in the inode
// when it fits (4 entries), else in blocks under an index root. Blocks of
// the previous tree are reused, extra ones freed.
func (fs *ext2FS) storeExtents(x *extInode) error {
	perBlk := int((fs.bs - 12) / 12)
	type entry struct {
		lblk uint32
		raw  [12]byte
	}
	level := make([]entry, len(x.ext))
	for i, e := range x.ext {
		var r [12]byte
		put32(r[:], e.lblk)
		l := e.len
		if e.unwritten {
			l += extMaxLen
		}
		binary.LittleEndian.PutUint16(r[4:], uint16(l))
		put32(r[8:], e.pblk)
		level[i] = entry{e.lblk, r}
	}
	old := x.tree
	var used []uint32
	depth := 0
	node := func(ents []entry, mx, d int) []byte {
		b := make([]byte, 12+12*mx)
		binary.LittleEndian.PutUint16(b, extMagic)
		binary.LittleEndian.PutUint16(b[2:], uint16(len(ents)))
		binary.LittleEndian.PutUint16(b[4:], uint16(mx))
		binary.LittleEndian.PutUint16(b[6:], uint16(d))
		for i, e := range ents {
			copy(b[12+12*i:], e.raw[:])
		}
		return b
	}
	for len(level) > 4 {
		var up []entry
		for s := 0; s < len(level); s += perBlk {
			ents := level[s:min(s+perBlk, len(level))]
			var blk uint32
			if len(old) > 0 {
				blk, old = old[0], old[1:]
			} else {
				n, err := fs.allocBlockGoal(x.no, 0, false)
				if err != nil {
					return err
				}
				blk = n
				x.blocks512 += uint32(fs.bs / 512)
			}
			used = append(used, blk)
			b := make([]byte, fs.bs)
			copy(b, node(ents, perBlk, depth))
			if fs.feat.csum {
				t := 12 + 12*perBlk
				put32(b[t:], crc32cRaw(fs.inodeSeed(x), b[:t]))
			}
			fs.metaWrite(blk, b)
			var r [12]byte
			put32(r[:], ents[0].lblk)
			put32(r[4:], blk)
			up = append(up, entry{ents[0].lblk, r})
		}
		level = up
		depth++
	}
	for _, b := range old {
		fs.freeBlock(b)
		x.blocks512 -= uint32(fs.bs / 512)
	}
	x.tree = used
	clear(x.root[:])
	copy(x.root[:], node(level, 4, depth))
	x.extDirty = false
	return nil
}

// ---------------------------------------------------------------------------
// Orphan list (s_last_orphan, linked through i_dtime): inodes unlinked
// while open, freed by the next mount (or e2fsck) after a crash.
// ---------------------------------------------------------------------------

func (fs *ext2FS) orphanAdd(i *inode) {
	if !fs.feat.journal || fs.readOnly || i.x.onOrphan {
		return
	}
	i.x.onOrphan, i.x.orphanNext = true, le32(fs.sb[0xE8:])
	put32(fs.sb[0xE8:], i.x.no)
	fs.writeInode(i)
}

func (fs *ext2FS) orphanDel(i *inode) {
	x := i.x
	if !x.onOrphan {
		return
	}
	x.onOrphan = false
	if le32(fs.sb[0xE8:]) == x.no {
		put32(fs.sb[0xE8:], x.orphanNext)
		return
	}
	for _, o := range fs.orphans {
		if o.x.onOrphan && o.x.orphanNext == x.no {
			o.x.orphanNext = x.orphanNext
			fs.writeInode(o)
			return
		}
	}
	fs.errs++ // not found on the list
}

// orphanCleanup frees the inodes left on the orphan list by a crash (as
// ext4_orphan_cleanup); an inode still linked was being truncated, and
// keeps its size (blocks past it are found by e2fsck: not reclaimed here).
func (fs *ext2FS) orphanCleanup() error {
	seen := map[uint32]bool{}
	for no := le32(fs.sb[0xE8:]); no != 0; {
		if seen[no] || no > fs.ninodes {
			return fmt.Errorf("%w: orphan list loops at inode %d", errExt2, no)
		}
		seen[no] = true
		i, err := fs.iget(no)
		if err != nil {
			return err
		}
		next := i.x.dtime
		i.x.onOrphan = false
		put32(fs.sb[0xE8:], next)
		if i.nlink == 0 {
			fs.release(i)
		} else {
			fs.writeInode(i)
		}
		no = next
	}
	return nil
}

// orphanFileCleanup frees or truncates the inodes recorded in the orphan
// file (s_orphan_file_inum) and clears ORPHAN_PRESENT; mount, read-write.
// Each orphan block is a run of 32-bit inode numbers ending in a tail of
// magic and checksum: crc32c over the fs seed, the orphan file's inode
// number and generation, the block's physical number (64-bit) and the
// entries (verified against mke2fs's and e2fsck's blocks).
func (fs *ext2FS) orphanFileCleanup() error {
	if le32(fs.sb[100:])&roCompatOrphanPresent == 0 {
		return nil
	}
	no := le32(fs.sb[0x280:])
	if no == 0 || no > fs.ninodes || le32(fs.sb[92:])&compatOrphanFile == 0 {
		return fmt.Errorf("%w: orphan_present without an orphan file", errExt2)
	}
	of, err := fs.iget(no)
	if err != nil {
		return err
	}
	bs := int(fs.bs)
	tail := bs - 8
	for lb := int64(0); lb < inodeSize(of)/fs.bs; lb++ {
		pb, err := fs.bmap(of.x, lb, false)
		if err != nil {
			return err
		}
		if pb == 0 {
			return fmt.Errorf("%w: hole in the orphan file", errExt2)
		}
		b, err := fs.readBlock(pb)
		if err != nil {
			return err
		}
		if le32(b[tail:]) != orphanBlockMagic {
			return fmt.Errorf("%w: orphan block %d: bad magic", errExt2, lb)
		}
		if fs.feat.csum && le32(b[tail+4:]) != fs.orphanBlockCsum(no, of.x.gen, pb, b) {
			return fmt.Errorf("%w: orphan block %d", errBadCRC, lb)
		}
		changed := false
		for e := 0; e < tail; e += 4 {
			ino := le32(b[e:])
			if ino == 0 {
				continue
			}
			if ino > fs.ninodes {
				return fmt.Errorf("%w: orphan file entry %d out of range", errExt2, ino)
			}
			i, err := fs.iget(ino)
			if err != nil {
				return err
			}
			if i.nlink == 0 {
				fs.release(i)
			} else {
				fs.writeInode(i)
			}
			put32(b[e:], 0)
			changed = true
		}
		if changed {
			if fs.feat.csum {
				put32(b[tail+4:], fs.orphanBlockCsum(no, of.x.gen, pb, b))
			}
			if err := fs.metaWrite(pb, b); err != nil {
				return err
			}
		}
	}
	put32(fs.sb[100:], le32(fs.sb[100:])&^roCompatOrphanPresent)
	return nil
}

func (fs *ext2FS) orphanBlockCsum(ino, gen, pb uint32, b []byte) uint32 {
	var w [8]byte
	binary.LittleEndian.PutUint32(w[:], ino)
	c := crc32cRaw(fs.csumSeed, w[:4])
	binary.LittleEndian.PutUint32(w[:], gen)
	c = crc32cRaw(c, w[:4])
	binary.LittleEndian.PutUint64(w[:], uint64(pb))
	c = crc32cRaw(c, w[:])
	return crc32cRaw(c, b[:len(b)-8])
}

// superTorn: the superblock fails its checksum only because the power went
// while it was written. It takes two sectors, and a disk need not write both.
// Then every sector is still that of some valid superblock of this volume,
// and those differ in what is counted, dated or marked, not in the layout:
// the first copy (which is written by mke2fs and tune2fs only) must have the
// same. The counts are taken from the group descriptors at each mount, and
// the replay of the journal, or the mount, writes the superblock anew.
func (fs *ext2FS) superTorn() bool {
	b := make([]byte, 1024)
	at := int64(fs.firstData+fs.bpg) * fs.bs
	if at+1024 > int64(fs.nblocks)*fs.bs || fs.dev.ReadAt(b, at) != nil ||
		le16(b[56:]) != ext2Magic || le32(b[0x3FC:]) != crc32cRaw(^uint32(0), b[:0x3FC]) {
		return false
	}
	for _, f := range [][2]int{
		{0, 8}, {20, 44}, {76, 80}, {84, 90}, {92, 96}, // sizes, revision, inodes, compatible features
		{0x68, 0x78}, {0xD0, 0xE8}, {0xFE, 0x100}, {0x150, 0x154}, // identity, journal, descriptors, 64 bits
		{0x174, 0x176}, {0x270, 0x274}, {0x280, 0x284}, // flex_bg, checksums, orphan file
	} {
		if !bytes.Equal(fs.sb[f[0]:f[1]], b[f[0]:f[1]]) {
			return false
		}
	}
	return (le32(fs.sb[96:])^le32(b[96:]))&^incompatRecover == 0 && (le32(fs.sb[100:])^le32(b[100:]))&^roCompatOrphanPresent == 0
}
