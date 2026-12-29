package linux

import (
	"encoding/binary"
	"fmt"
	"math/bits"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// exFAT: what memory sticks and cards above 32 GB carry. It is FAT with
// another way to write things down, so it is the vfat driver (vfat.go) with
// the parts of the format here: the boot sector, the bitmap of clusters in
// use, the entry sets of directories, names that are compared through a
// table on the volume. Written from Microsoft's exFAT file system
// specification (revision 1.00) with the observable behaviour of Linux
// 6.12's exfat.
//
// The order of writes is vfat's, with the bitmap in the place of the FAT: a
// cluster is marked in use before a directory entry refers to it and free
// after none does. The FAT itself holds only the chains of files that are
// not in one piece; when a file stops being so, its whole chain is written
// before its entry says that there is one.
//
// A file has a valid length: what lies between it and the size was never
// written and reads as zeros. Growing a file therefore writes nothing, and
// data written beyond the valid length first fills the gap (flushData).
//
// Limits: volumes of at most 2^32 sectors (2 TB of 512 bytes), directories
// of exMaxDir bytes, no TexFAT transactions. Vendor's entries in a set are
// kept until the file is renamed.

const (
	exMagic  = 0x2011BAB0
	exMaxDir = 16 << 20
	exChunks = 256 // FAT sectors kept in memory, besides changed ones
)

type exfat struct {
	fat      map[uint32][]byte // sectors of the FAT, by number
	bitmap   []byte            // a bit per cluster, as the next write leaves the disk
	bitAt    []uint32          // its clusters
	bitDirty map[uint32]bool   // its sectors
	upcase   []uint16
}

func (k *Kernel) mountExfat(dev BlockDevice, devID uint32, ro bool, o fatOptions) (*fatFS, *inode, error) {
	bad := func(what string) (*fatFS, *inode, error) { return nil, nil, fmt.Errorf("%w: exFAT: %s", errFat, what) }
	b := make([]byte, 512)
	if dev.Size() < 512 {
		return nil, nil, errFat
	}
	if err := dev.ReadAt(b, 0); err != nil {
		return nil, nil, err
	}
	if string(b[3:11]) != "EXFAT   " || le16(b[510:]) != 0xAA55 || strings.Trim(string(b[11:64]), "\x00") != "" {
		return bad("not one")
	}
	length, fatOff, fatLen := le64(b[72:]), le32(b[80:]), le32(b[84:])
	heap, clusters, root := le32(b[88:]), le32(b[92:]), le32(b[96:])
	flags, secBits, spcBits, nfats := le16(b[106:]), uint(b[108]), uint(b[109]), uint32(b[110])
	switch {
	case b[105] != 1:
		return bad(fmt.Sprintf("revision %d.%02d", b[105], b[104]))
	case secBits < 9 || secBits > 12:
		return bad("sector size")
	case spcBits > 25-secBits:
		return bad("cluster size")
	case nfats != 1 && nfats != 2:
		return bad("number of FATs")
	case length>>32 != 0:
		return bad("more than 2^32 sectors: not supported")
	case length<<secBits > uint64(dev.Size()):
		return bad("larger than the disk")
	case fatOff < 24 || uint64(fatOff)+uint64(fatLen)*uint64(nfats) > uint64(heap):
		return bad("place of the FAT")
	case clusters == 0 || uint64(heap)+uint64(clusters)<<spcBits > length:
		return bad("number of clusters")
	case uint64(fatLen)<<secBits < (uint64(clusters)+2)*4:
		return bad("size of the FAT")
	}
	bs := int64(1) << secBits
	boot := make([]byte, 12*bs) // the boot region ends with its checksum
	if err := dev.ReadAt(boot, 0); err != nil {
		return nil, nil, err
	}
	sum := uint32(0)
	for i, c := range boot[:11*bs] {
		if i != 106 && i != 107 && i != 112 {
			sum = bits.RotateLeft32(sum, -1) + uint32(c)
		}
	}
	for i := 11 * bs; i < 12*bs; i += 4 {
		if le32(boot[i:]) != sum {
			return bad("checksum of the boot region")
		}
	}
	active := uint32(flags & 1)
	if active >= nfats {
		return bad("active FAT")
	}
	fs := &fatFS{volume: newVolume(k, dev, devID, ro), opts: o, bits: 32, fatStart: fatOff + active*fatLen, fatLen: fatLen, spc: 1 << spcBits,
		data: heap, clusters: clusters, dirtyFAT: map[uint32]bool{}, late: map[uint32]uint32{}, nextNo: fatRootIno, hint: 2,
		ex: &exfat{fat: map[uint32][]byte{}, bitDirty: map[uint32]bool{}}}
	fs.volumeOps, fs.name, fs.fat = fs, "exFAT", fs
	fs.bs, fs.noHoles = bs, true
	fs.maxSize = min(int64(clusters)*fs.clusterSize(), 1<<41-1<<26) // (st_blocks is 32 bits here)
	fs.copies = []uint32{fs.fatStart}
	r := k.fs.newInode(sIFDIR|0777&^o.dmask, o.uid, o.gid)
	fs.attach(r, &fatNode{attr: fatAttrDir, start: root})
	r.atime, r.mtime, r.ctime = wallNow(), wallNow(), wallNow() // (it has no entry that would say)
	if err := fs.dirImage(r); err != nil {
		return nil, nil, err
	}
	if err := fs.exTables(r.x.fat.img, active); err != nil {
		return nil, nil, err
	}
	if fs.wasDirty = flags&2 != 0; fs.wasDirty {
		fmt.Fprintf(k.log, "[linux] exFAT-fs: volume was not properly unmounted; some data may be corrupt, run fsck\n")
		fs.exFindTwins(r.x.fat.img)
	}
	if !ro {
		if err := fs.setDirty(true); err != nil {
			return nil, nil, err
		}
	}
	return fs, r, nil
}

// exRead reads a file of the format itself.
func (fs *fatFS) exRead(start uint32, size uint64) ([]byte, []uint32, error) {
	cs := uint64(fs.clusterSize())
	n := (size + cs - 1) / cs
	if size == 0 || n > uint64(fs.clusters) {
		return nil, nil, fmt.Errorf("%w: exFAT: size of a table", errFat)
	}
	ch, err := fs.exChain(start, uint32(n), false)
	if err != nil {
		return nil, nil, err
	}
	b := make([]byte, n*cs)
	for i := 0; i < len(ch); {
		e := i + 1
		for e < len(ch) && ch[e] == ch[e-1]+1 {
			e++
		}
		if err := fs.dev.ReadAt(b[uint64(i)*cs:uint64(e)*cs], int64(fs.sector(ch[i]))*fs.bs); err != nil {
			return nil, nil, err
		}
		i = e
	}
	return b[:size], ch, nil
}

// exTables loads the bitmap and the up-case table that the root names.
func (fs *fatFS) exTables(img []byte, active uint32) (err error) {
	ex := fs.ex
	for ; len(img) >= 32 && img[0] != 0; img = img[32:] {
		switch start, size := le32(img[20:]), le64(img[24:]); {
		case img[0] == 0x81 && uint32(img[1]&1) == active && ex.bitmap == nil:
			if size < uint64(fs.clusters+7)/8 {
				return fmt.Errorf("%w: exFAT: size of the bitmap", errFat)
			}
			if ex.bitmap, ex.bitAt, err = fs.exRead(start, size); err != nil {
				return err
			}
		case img[0] == 0x82 && ex.upcase == nil && size <= 1<<17 && size&1 == 0:
			b, _, err := fs.exRead(start, size)
			if err != nil {
				return err
			}
			sum := uint32(0)
			for _, c := range b {
				sum = bits.RotateLeft32(sum, -1) + uint32(c)
			}
			if sum == le32(img[4:]) {
				ex.upcase = exUpcase(b)
			}
		}
	}
	if ex.bitmap == nil {
		return fmt.Errorf("%w: exFAT: no bitmap", errFat)
	}
	if ex.upcase == nil {
		fmt.Fprintf(fs.k.log, "[linux] exFAT-fs: no usable up-case table; using Unicode's\n")
		ex.upcase = make([]uint16, 1<<16)
		for i := range ex.upcase {
			ex.upcase[i] = uint16(i)
			if u := unicode.ToUpper(rune(i)); u < 1<<16 {
				ex.upcase[i] = uint16(u)
			}
		}
	}
	for c := range fs.clusters {
		if ex.bitmap[c/8]&(1<<(c%8)) == 0 {
			fs.free++
		}
	}
	return nil
}

// exUpcase unpacks a table: 0xFFFF and a number are so many characters that
// are their own upper case.
func exUpcase(b []byte) []uint16 {
	t := make([]uint16, 1<<16)
	for i := range t {
		t[i] = uint16(i)
	}
	for i, at := 0, 0; i+1 < len(b) && at < len(t); i += 2 {
		if u := le16(b[i:]); u == 0xFFFF && i+3 < len(b) {
			at += int(le16(b[i+2:]))
			i += 2
		} else {
			t[at] = u
			at++
		}
	}
	return t
}

// fold is name as it is compared.
func (fs *fatFS) fold(name string) string {
	if fs.ex == nil {
		return foldASCII(name)
	}
	u := utf16.Encode([]rune(name))
	b := make([]byte, 0, 2*len(u))
	for _, c := range u {
		b = binary.LittleEndian.AppendUint16(b, fs.ex.upcase[c])
	}
	return string(b)
}

// ---------------------------------------------------------------------------
// Clusters
// ---------------------------------------------------------------------------

// exSector is a sector of the FAT.
func (fs *fatFS) exSector(s uint32) ([]byte, error) {
	if b := fs.ex.fat[s]; b != nil {
		return b, nil
	}
	if len(fs.ex.fat) >= exChunks+len(fs.dirtyFAT) {
		for o := range fs.ex.fat {
			if !fs.dirtyFAT[o] {
				delete(fs.ex.fat, o)
			}
		}
	}
	b := make([]byte, fs.bs)
	if err := fs.dev.ReadAt(b, int64(fs.fatStart+s)*fs.bs); err != nil {
		return nil, err
	}
	fs.ex.fat[s] = b
	return b, nil
}

func (fs *fatFS) exNext(c uint32) (uint32, error) {
	per := uint32(fs.bs / 4)
	b, err := fs.exSector(c / per)
	if err != nil {
		return 0, err
	}
	return le32(b[c%per*4:]), nil
}

func (fs *fatFS) exLink(c, v uint32) error {
	per := uint32(fs.bs / 4)
	b, err := fs.exSector(c / per)
	if err != nil {
		return err
	}
	delete(fs.late, c)
	put32(b[c%per*4:], v)
	fs.dirtyFAT[c/per] = true
	return nil
}

// exChain returns the n clusters from start on, or for n 0 all.
func (fs *fatFS) exChain(start, n uint32, whole bool) ([]uint32, error) {
	bad := func(c uint32, at int) ([]uint32, error) {
		return nil, fmt.Errorf("%w: bad cluster chain (cluster %#x, position %d)", errFat, c, at)
	}
	if n > fs.clusters || !fs.valid(start) || whole && start-2+n > fs.clusters {
		return bad(start, 0)
	}
	ch := make([]uint32, 0, n)
	for c := start; ; {
		if !fs.valid(c) || uint32(len(ch)) >= fs.clusters {
			return bad(c, len(ch))
		}
		if ch = append(ch, c); n > 0 && uint32(len(ch)) == n {
			return ch, nil
		}
		if whole {
			c++
			continue
		}
		next, err := fs.exNext(c)
		if err != nil {
			return nil, err
		}
		if c = next; c == 0xFFFFFFFF && n == 0 {
			return ch, nil
		}
	}
}

func (fs *fatFS) exMark(c uint32, used bool) {
	c -= 2
	if used {
		fs.ex.bitmap[c/8] |= 1 << (c % 8)
	} else {
		fs.ex.bitmap[c/8] &^= 1 << (c % 8)
	}
	fs.ex.bitDirty[c/8/uint32(fs.bs)] = true
}

// exFree is the first free cluster from c on, or 0.
func (fs *fatFS) exFree(c uint32) uint32 {
	if !fs.valid(c) {
		c = 2
	}
	for i, n := c-2, uint32(0); n < fs.clusters; {
		if i >= fs.clusters {
			i = 0
		}
		if b := fs.ex.bitmap[i/8]; b == 0xFF && i%8 == 0 {
			i, n = i+8, n+8
		} else if b&(1<<(i%8)) == 0 {
			return i + 2
		} else {
			i, n = i+1, n+1
		}
	}
	for i := range fs.clusters { // (the steps of eight may end before the start)
		if fs.ex.bitmap[i/8]&(1<<(i%8)) == 0 {
			return i + 2
		}
	}
	return 0
}

// exGrow gives x cluster c, which was just taken, as its last.
func (fs *fatFS) exGrow(n *fatNode, c uint32) (err error) {
	if len(n.chain) == 0 {
		n.whole = true
		return nil
	}
	last := n.chain[len(n.chain)-1]
	if n.whole {
		if c == last+1 {
			return nil
		}
		for i := 1; i < len(n.chain) && err == nil; i++ {
			err = fs.exLink(n.chain[i-1], n.chain[i])
		}
		if err != nil {
			return err
		}
		n.whole = false
	}
	if err = fs.exLink(c, 0xFFFFFFFF); err == nil {
		err = fs.exLink(last, c)
	}
	return err
}

// flushBitmap writes the changed sectors of the bitmap.
func (fs *fatFS) flushBitmap() error {
	secs := make([]uint32, 0, len(fs.ex.bitDirty))
	for s := range fs.ex.bitDirty {
		secs = append(secs, s)
	}
	slices.Sort(secs)
	for _, s := range secs {
		b := make([]byte, fs.bs)
		copy(b, fs.ex.bitmap[int64(s)*fs.bs:])
		if err := fs.write(fs.sector(fs.ex.bitAt[s/fs.spc])+s%fs.spc, b); err != nil {
			return err
		}
	}
	clear(fs.ex.bitDirty)
	return nil
}

// ---------------------------------------------------------------------------
// Directories
// ---------------------------------------------------------------------------

// exSet is the entry set at the start of img: a file, its stream, its name.
func exSet(img []byte) (set []byte, name string, ok bool) {
	n := 32 * (1 + int(img[1]))
	if img[0] != 0x85 || n < 96 || n > 19*32 || n > len(img) {
		return nil, "", false
	}
	set = img[:n]
	if set[32] != 0xC0 || exChecksum(set) != le16(set[2:]) {
		return nil, "", false
	}
	left := int(set[35])
	u := make([]uint16, 0, left)
	for e := 64; left > 0; e += 32 {
		if e >= n || set[e] != 0xC1 {
			return nil, "", false
		}
		for o := e + 2; o < e+32 && left > 0; o, left = o+2, left-1 {
			u = append(u, le16(set[o:]))
		}
	}
	return set, string(utf16.Decode(u)), len(u) > 0
}

func exChecksum(set []byte) uint16 {
	s := uint16(0)
	for i, c := range set {
		if i != 2 && i != 3 {
			s = bits.RotateLeft16(s, -1) + uint16(c)
		}
	}
	return s
}

// exScan is scan.
func (fs *fatFS) exScan(n *fatNode, f func(s *fatSlot, name string, raw []byte)) {
	n.busy = make([]bool, len(n.img)/32)
	for e := 0; e < len(n.busy); e++ {
		img := n.img[e*32:]
		if img[0] == 0 {
			clear(img)
			return
		}
		if img[0]&0x80 == 0 {
			continue
		}
		n.busy[e] = true
		if img[0] != 0x85 { // the label, the tables, or half a set: kept as they are
			continue
		}
		set, name, ok := exSet(img)
		if !ok {
			fmt.Fprintf(fs.k.log, "[linux] exFAT-fs: entry %d of a directory is damaged and left out\n", e)
			continue
		}
		for i := range len(set) / 32 {
			n.busy[e+i] = true
		}
		s := &fatSlot{first: e, set: slices.Clone(set)}
		e += len(set)/32 - 1
		if name != "." && name != ".." {
			f(s, name, s.set)
		}
	}
}

func exDir(set []byte) bool { return set[4]&fatAttrDir != 0 }

// exChild is child.
func (fs *fatFS) exChild(set []byte) (*inode, error) {
	n := &fatNode{attr: set[4], start: le32(set[52:]), whole: set[33]&2 != 0, valid: int64(le64(set[40:]))}
	size := le64(set[56:])
	if size > uint64(fs.maxSize) || n.valid < 0 {
		return nil, fs.fail("a file of %d bytes", size)
	}
	n.count = uint32((size + uint64(fs.clusterSize()) - 1) / uint64(fs.clusterSize()))
	if n.count > fs.clusters {
		return nil, fs.fail("a file of %d clusters", n.count)
	}
	mode := uint32(sIFREG | 0777&^fs.opts.fmask)
	if exDir(set) {
		mode = sIFDIR | 0777&^fs.opts.dmask
	} else if n.attr&fatAttrRO != 0 {
		mode &^= 0222
	}
	i := fs.k.fs.newInode(mode, fs.opts.uid, fs.opts.gid)
	n.created = exTime(set[8:], set[20], set[22])
	i.mtime = exTime(set[12:], set[21], set[23])
	i.ctime = i.mtime
	i.atime = exTime(set[16:], 0, set[24])
	fs.attach(i, n)
	if i.isDir() {
		return i, fs.dirImage(i)
	}
	i.x.size, n.valid = int64(size), min(n.valid, int64(size))
	i.x.blocks512 = uint32(int64(n.count) * fs.clusterSize() / 512)
	return i, nil
}

// exNewSlot is newSlot: any name of 255 characters but a few of them.
func (fs *fatFS) exNewSlot(name string) (*fatSlot, error) {
	if stripDots(name) == "" {
		return nil, errnoError(-ENOENT)
	}
	if !utf8.ValidString(name) {
		return nil, errnoError(-EOVERFLOW)
	}
	u := utf16.Encode([]rune(name))
	if len(u) > 255 {
		return nil, errnoError(-ENAMETOOLONG)
	}
	hash := uint16(0)
	for _, c := range u {
		if c < 0x20 || c < 0x80 && strings.IndexByte(`*?<>|":/\`, byte(c)) >= 0 {
			return nil, errnoError(-EINVAL)
		}
		up := fs.ex.upcase[c]
		hash = bits.RotateLeft16(hash, -1) + up&0xFF
		hash = bits.RotateLeft16(hash, -1) + up>>8
	}
	names := (len(u) + 14) / 15
	set := make([]byte, 32*(2+names))
	set[0], set[1] = 0x85, byte(1+names)
	set[32], set[33], set[35] = 0xC0, 1, byte(len(u))
	binary.LittleEndian.PutUint16(set[36:], hash)
	for i := range names {
		set[64+32*i] = 0xC1
	}
	for i, c := range u {
		binary.LittleEndian.PutUint16(set[64+i/15*32+2+i%15*2:], c)
	}
	return &fatSlot{set: set}, nil
}

// exDirent brings the entry set of i up to date.
func (fs *fatFS) exDirent(i *inode, s *fatSlot) []byte {
	x, set, le := i.x, s.set, binary.LittleEndian
	n := x.fat
	start, whole := n.start, n.whole
	if n.loaded {
		if start = 0; len(n.chain) > 0 {
			start = n.chain[0]
		}
	}
	size, valid := x.size, x.size
	if !i.isDir() {
		valid = x.filled()
		n.attr &^= fatAttrRO
		if i.mode&0222 == 0 && fs.opts.fmask&0222 != 0222 {
			n.attr |= fatAttrRO
		}
	}
	flags := byte(1)
	if size == 0 {
		start = 0
	} else if whole {
		flags = 3
	}
	was := [32]byte(set[32:])
	set[33] = flags
	put64(set[40:], uint64(valid))
	put32(set[52:], start)
	put64(set[56:], uint64(size))
	stamp := func(at, cs, zone int, t time.Time) bool {
		var old byte
		if cs != 0 {
			old = set[cs]
		}
		if le32(set[at:]) != 0 && exTime(set[at:], old, set[zone]).Equal(t) {
			return false
		}
		d, tm, c := fatStamp(t)
		le.PutUint16(set[at:], tm)
		le.PutUint16(set[at+2:], d)
		if cs != 0 {
			set[cs] = c
		}
		set[zone] = 0x80 // UTC
		return true
	}
	stamp(8, 20, 22, exMtime(n.created))
	stamp(16, 0, 24, exAtime(i.atime))
	if stamp(12, 21, 23, exMtime(i.mtime)) || was != [32]byte(set[32:]) {
		if !i.isDir() {
			n.attr |= fatAttrArch
		}
	}
	set[4] = n.attr
	le.PutUint16(set[2:], exChecksum(set))
	return set
}

// exFindTwins is findTwins.
func (fs *fatFS) exFindTwins(img []byte) {
	fs.twins = map[uint32]int{}
	seen := make([]uint64, (fs.clusters+2+63)/64)
	type dir struct {
		start, n uint32
		whole    bool
	}
	for dirs := []dir(nil); ; {
		for ; len(img) >= 32 && img[0] != 0; img = img[32:] {
			set, _, ok := exSet(img)
			if !ok {
				continue
			}
			c := le32(set[52:])
			if !fs.valid(c) {
				continue
			}
			if seen[c/64]&(1<<(c%64)) != 0 {
				fs.twins[c] = max(fs.twins[c], 1) + 1
				continue
			}
			seen[c/64] |= 1 << (c % 64)
			if exDir(set) {
				dirs = append(dirs, dir{c, uint32(min(le64(set[56:]), exMaxDir) / uint64(fs.clusterSize())), set[33]&2 != 0})
			}
		}
		if len(dirs) == 0 {
			break
		}
		d := dirs[len(dirs)-1]
		dirs, img = dirs[:len(dirs)-1], nil
		if d.n == 0 {
			continue
		}
		ch, err := fs.exChain(d.start, d.n, d.whole)
		for _, c := range ch {
			b := make([]byte, fs.clusterSize())
			if err == nil {
				err = fs.dev.ReadAt(b, int64(fs.sector(c))*fs.bs)
			}
			if err != nil {
				break
			}
			img = append(img, b...)
		}
	}
	if len(fs.twins) > 0 {
		fmt.Fprintf(fs.k.log, "[linux] exFAT-fs: %d files with two names, from an interrupted rename\n", len(fs.twins))
	}
}

// ---------------------------------------------------------------------------
// Times, sizes and options
// ---------------------------------------------------------------------------

// exTime decodes a time of 2 seconds, up to 199 times 10 ms, and the
// distance to UTC in quarters of an hour, if it is known.
func exTime(b []byte, cs, zone byte) time.Time {
	t := fatTime(le16(b[2:]), le16(b)).Add(time.Duration(min(cs, 199)) * 10 * time.Millisecond)
	if zone&0x80 != 0 {
		t = t.Add(-time.Duration(int8(zone<<1)>>1) * 15 * time.Minute)
	}
	return t
}

func exMtime(t time.Time) time.Time {
	s := fatClamp(t)
	if s != t.Unix() {
		return time.Unix(s, 0)
	}
	return time.Unix(s, int64(t.Nanosecond()/1e7*1e7))
}

func exAtime(t time.Time) time.Time { return time.Unix(fatClamp(t)&^1, 0) }

// times are at and mt as the volume can hold them.
func (fs *fatFS) times(at, mt time.Time) (time.Time, time.Time) {
	if fs.ex != nil {
		return exAtime(at), exMtime(mt)
	}
	return fatAtime(at), fatMtime(mt)
}

// filled is how much of x is on the disk; the rest of its size is zeros.
func (x *extInode) filled() int64 {
	if x.fat != nil && x.fs.fat.ex != nil {
		return min(x.size, x.fat.valid)
	}
	return x.size
}

// exExtend is extend: clusters, but no zeros.
func (fs *fatFS) exExtend(x *extInode, size int64) error {
	for cs := fs.clusterSize(); int64(len(x.fat.chain))*cs < size; {
		if err := fs.grow(x); err != nil {
			fs.freeFrom(x, (x.size+fs.bs-1)/fs.bs)
			return err
		}
	}
	x.dgen++
	x.size = size
	return nil
}
