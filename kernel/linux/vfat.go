package linux

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"sort"
	"time"
)

// vfat (and, with exfat.go, exFAT): FAT12/16/32 with long names, read and write, on the shared page
// cache (volume.go). The EFI system partition is FAT, so this is how an
// installed system puts a new kernel image there (M08, A/B updates).
// Written from the FAT specification (Microsoft FAT32 File System
// Specification 1.03) with the observable behaviour of Linux 6.12's vfat;
// names, modes and options are in vfatname.go.
//
// Crash safety. FAT has no journal, so the order of writes is the only
// protection. A sync writes, with a device flush between the steps:
//
//  1. file data, and whole new directory clusters: nothing refers to them;
//  2. the FAT with newly allocated clusters: at worst they are lost;
//  3. directory entries, added and changed;
//  4. directory entries, removed (after 3: a rename may leave both names,
//     never none);
//  5. the FAT with freed clusters, and FSINFO.
//
// A freed cluster is therefore not reused before the sync that forgets its
// old owner: a crash at any point leaves every file that was not being
// changed intact, and at most lost clusters or a file with both names.
// Both names then lead to the same clusters. A volume that was not cleanly
// unmounted is searched for such pairs (findTwins); the clusters are freed
// with the last of the names. (Linux frees them with the first, and stops
// the volume when the second meets the free clusters.)
//
// Limits: 512..4096-byte sectors, a FAT of at most fatMaxTable bytes (it is
// kept in memory), files below 4 GiB (the format's limit).

const (
	fatMaxTable  = 16 << 20 // 4 Mi clusters of FAT32
	fatMaxDir    = 65536 * 32
	fatAttrRO    = 0x01
	fatAttrVol   = 0x08
	fatAttrDir   = 0x10
	fatAttrArch  = 0x20
	fatAttrLong  = 0x0F
	fatRootIno   = 1
	fatWriteUnit = 256 << 10 // largest data write request
	fatMagic     = 0x4d44
)

var (
	errFat       = errors.New("vfat: not a FAT file system, or corrupt")
	errFatOption = errors.New("vfat: unsupported mount option")
)

// errnoError carries an errno through the error-valued volume interface.
type errnoError int64

func (e errnoError) Error() string { return fmt.Sprintf("errno %d", -int64(e)) }

type fatFS struct {
	volume
	opts     fatOptions
	bits     int    // 12, 16 or 32
	table    []byte // the FAT, as the next write of it leaves the disk
	dirtyFAT map[uint32]bool
	fatStart uint32 // sectors
	fatLen   uint32
	copies   []uint32 // the FAT copies written (mirroring, or the active one)
	rootSec  uint32   // FAT12/16: the fixed root directory
	rootLen  uint32
	data     uint32 // first sector of cluster 2
	spc      uint32 // sectors per cluster
	clusters uint32 // cluster numbers run from 2 to clusters+1
	free     uint32 // free clusters, including those in late
	hint     uint32
	late     map[uint32]uint32 // FAT entries that change only after step 4
	lateFree uint32            // how many of them are frees
	twins    map[uint32]int    // first cluster -> names that lead to it, where more than one
	infoSec  uint32            // FSINFO sector (FAT32; 0: none)
	wasDirty bool              // the volume was not cleanly unmounted before
	nextNo   uint32
	syncing  bool
	wrote    bool   // something was written since the last flush
	ex       *exfat // set on exFAT (exfat.go)
}

// fatNode is the vfat side of an inode.
type fatNode struct {
	start   uint32 // first cluster (0: none), valid until chain is loaded
	chain   []uint32
	loaded  bool
	raw     [32]byte // the short entry as last read or written
	created time.Time
	attr    byte
	valid   int64  // exFAT: what follows was never written (filled)
	count   uint32 // exFAT: how many clusters, until chain is loaded
	whole   bool   // exFAT: they are in one piece, and not in the FAT

	// Directories: their bytes in memory and as on disk, and the place of
	// each name.
	fixed   bool // the FAT12/16 root
	fresh   bool // never written: the parent's entry does not exist yet
	img     []byte
	disk    []byte
	busy    []bool // per 32-byte entry
	slots   map[string]*fatSlot
	aliases map[string]string // folded long and short name -> name
}

// fatSlot is the run of directory entries of one name: the long-name
// entries (if any), then the short one.
type fatSlot struct {
	first  int // entry index
	lfn    []byte
	short  [11]byte
	lcase  byte
	pinned bool   // reserved for a name about to be linked
	set    []byte // exFAT: all of them, and nothing of the above
}

func (s *fatSlot) n() int {
	if s.set != nil {
		return len(s.set) / 32
	}
	return len(s.lfn)/32 + 1
}

func (fs *fatFS) clusterSize() int64 { return int64(fs.spc) * fs.bs }

// mountFat reads the boot sector and the FAT of dev.
func (k *Kernel) mountFat(dev BlockDevice, devID uint32, ro bool, o fatOptions) (*fatFS, *inode, error) {
	b := make([]byte, 512)
	if dev.Size() < 512 {
		return nil, nil, errFat
	}
	if err := dev.ReadAt(b, 0); err != nil {
		return nil, nil, err
	}
	bad := func(what string) (*fatFS, *inode, error) { return nil, nil, fmt.Errorf("%w: %s", errFat, what) }
	sec, spc := uint32(le16(b[11:])), uint32(b[13])
	reserved, nfats, rootEnts := uint32(le16(b[14:])), uint32(b[16]), uint32(le16(b[17:]))
	total, fatLen := uint32(le16(b[19:])), uint32(le16(b[22:]))
	switch {
	case reserved == 0:
		return bad("no reserved sectors")
	case nfats == 0:
		return bad("no FAT")
	case b[21] < 0xF8 && b[21] != 0xF0:
		return bad("media byte")
	case sec < 512 || sec > 4096 || sec&(sec-1) != 0:
		return bad("sector size")
	case spc == 0 || spc&(spc-1) != 0:
		return bad("cluster size")
	}
	if total == 0 {
		total = le32(b[32:])
	}
	is32 := fatLen == 0
	if is32 {
		fatLen = le32(b[36:])
		if le16(b[42:]) != 0 {
			return bad("FAT32 version")
		}
	}
	if fatLen == 0 || int64(fatLen)*int64(sec) > fatMaxTable {
		return bad(fmt.Sprintf("FAT of %d sectors (at most %d bytes are supported)", fatLen, fatMaxTable))
	}
	rootLen := (rootEnts*32 + sec - 1) / sec
	data := uint64(reserved) + uint64(nfats)*uint64(fatLen) + uint64(rootLen)
	if data >= uint64(total) || int64(total)*int64(sec) > dev.Size() {
		return bad("geometry")
	}
	fs := &fatFS{volume: newVolume(k, dev, devID, ro), opts: o, fatStart: reserved, fatLen: fatLen, spc: spc,
		rootSec: reserved + nfats*fatLen, rootLen: rootLen, data: uint32(data), dirtyFAT: map[uint32]bool{},
		late: map[uint32]uint32{}, nextNo: fatRootIno, hint: 2}
	fs.volumeOps, fs.name, fs.fat = fs, "FAT", fs
	fs.bs, fs.noHoles, fs.maxSize = int64(sec), true, 1<<32-1
	fs.clusters = (total - fs.data) / spc
	switch {
	case is32:
		fs.bits = 32
	case fs.clusters > 0xFF4:
		fs.bits = 16
	default:
		fs.bits = 12
	}
	if fits := uint64(fatLen) * uint64(sec) * 8 / uint64(fs.bits); fits < 3 {
		return bad("FAT size")
	} else {
		fs.clusters = uint32(min(uint64(fs.clusters), fits-2))
	}
	if fs.clusters == 0 || is32 && fs.clusters > 0x0FFFFFF4 || fs.bits == 16 && fs.clusters > 0xFFF4 {
		return bad("cluster count")
	}
	active := uint32(0)
	if flags := le16(b[40:]); is32 && flags&0x80 != 0 { // one active FAT, no mirroring
		if active = uint32(flags & 15); active >= nfats {
			return bad("active FAT")
		}
		fs.copies = []uint32{fs.fatStart + active*fatLen}
	} else {
		for n := range nfats {
			fs.copies = append(fs.copies, fs.fatStart+n*fatLen)
		}
	}
	fs.table = make([]byte, int64(fatLen)*fs.bs)
	if err := dev.ReadAt(fs.table, int64(fs.copies[0])*fs.bs); err != nil {
		return nil, nil, err
	}
	for c := uint32(2); c < fs.clusters+2; c++ {
		if fs.get(c) == 0 {
			fs.free++
		}
	}
	if is32 {
		if s := uint32(le16(b[48:])); s != 0 && s < reserved {
			info := make([]byte, 512)
			if err := dev.ReadAt(info, int64(s)*fs.bs); err != nil {
				return nil, nil, err
			}
			if le32(info) == 0x41615252 && le32(info[484:]) == 0x61417272 {
				fs.infoSec = s
				if h := le32(info[492:]); h >= 2 && h < fs.clusters+2 {
					fs.hint = h
				}
			}
		}
	}
	root := k.fs.newInode(sIFDIR|0777&^o.dmask, o.uid, o.gid)
	n := &fatNode{attr: fatAttrDir, fixed: !is32}
	if is32 {
		n.start = le32(b[44:])
	}
	fs.attach(root, n)
	root.atime, root.mtime, root.ctime = time.Unix(0, 0), time.Unix(0, 0), time.Unix(0, 0)
	if err := fs.dirImage(root); err != nil {
		return nil, nil, err
	}
	fs.wasDirty = b[fs.stateOff()]&1 != 0
	if fs.wasDirty {
		fmt.Fprintf(k.log, "[linux] FAT-fs: volume was not properly unmounted; some data may be corrupt, run fsck\n")
		fs.findTwins(root.x.fat.img)
	}
	if !ro {
		if err := fs.setDirty(true); err != nil {
			return nil, nil, err
		}
	}
	return fs, root, nil
}

// attach makes i the inode of n.
func (fs *fatFS) attach(i *inode, n *fatNode) {
	no := fs.nextNo // no inode numbers on disk: unique while mounted (Linux: iunique)
	fs.nextNo++
	i.ino = uint64(no)
	i.x = &extInode{fs: &fs.volume, no: no, pages: map[int64]*cpage{}, fat: n}
	fs.inodes[no] = i
}

// fail records corruption; as Linux's default errors=remount-ro, nothing
// more is written to the volume.
func (fs *fatFS) fail(format string, a ...any) error {
	fs.errs++
	msg := fmt.Sprintf(format, a...)
	fmt.Fprintf(fs.k.log, "[linux] %s-fs error: %s\n", fs.name, msg)
	err := fmt.Errorf("%w: %s", errFat, msg)
	if !fs.opts.errContinue && !fs.readOnly {
		fs.readOnly = true
		fs.failed = err // changes in memory will not reach the disk: sync reports it
		fmt.Fprintf(fs.k.log, "[linux] %s-fs: filesystem has been set read-only\n", fs.name)
	}
	return err
}

// ---------------------------------------------------------------------------
// The FAT
// ---------------------------------------------------------------------------

func (fs *fatFS) eoc() uint32 { return map[int]uint32{12: 0xFFF, 16: 0xFFFF, 32: 0x0FFFFFFF}[fs.bits] }

func (fs *fatFS) valid(c uint32) bool { return c >= 2 && c < fs.clusters+2 }

func (fs *fatFS) get(c uint32) uint32 {
	switch fs.bits {
	case 32:
		return le32(fs.table[c*4:]) & 0x0FFFFFFF
	case 16:
		return uint32(le16(fs.table[c*2:]))
	}
	v := uint32(le16(fs.table[c+c/2:]))
	if c&1 != 0 {
		return v >> 4
	}
	return v & 0xFFF
}

// put changes FAT entry c in memory; the next write of the FAT stores it.
func (fs *fatFS) put(c, v uint32) {
	off, n := c*4, uint32(4)
	switch fs.bits {
	case 32:
		put32(fs.table[off:], le32(fs.table[off:])&0xF0000000|v) // the top bits are reserved
	case 16:
		off, n = c*2, 2
		binary.LittleEndian.PutUint16(fs.table[off:], uint16(v))
	default:
		off, n = c+c/2, 2
		w := uint32(le16(fs.table[off:]))
		if c&1 != 0 {
			w = w&0x000F | v<<4
		} else {
			w = w&0xF000 | v
		}
		binary.LittleEndian.PutUint16(fs.table[off:], uint16(w))
	}
	fs.dirtyFAT[off/uint32(fs.bs)] = true
	fs.dirtyFAT[(off+n-1)/uint32(fs.bs)] = true
}

// link sets entry c now, replacing a pending late change.
func (fs *fatFS) link(c, v uint32) {
	delete(fs.late, c) // (never a pending free: those clusters have no owner)
	fs.put(c, v)
}

// alloc takes a free cluster and appends it to the chain ending in prev
// (0: a new chain).
func (fs *fatFS) alloc(prev uint32) (uint32, error) {
	if fs.free == fs.lateFree && fs.lateFree > 0 && !fs.syncing {
		if err := fs.commit(); err != nil { // the freed clusters become usable
			return 0, err
		}
	}
	if fs.free == fs.lateFree {
		return 0, errNoSpace
	}
	c := fs.hint
	if prev != 0 {
		c = prev + 1
	}
	if fs.ex != nil {
		if c = fs.exFree(c); c == 0 {
			return 0, fs.fail("free cluster count %d is wrong", fs.free)
		}
		fs.exMark(c, true)
		fs.free--
		fs.hint = c + 1
		return c, nil // (grow links it)
	}
	for range fs.clusters {
		if !fs.valid(c) {
			c = 2
		}
		if fs.get(c) == 0 {
			fs.put(c, fs.eoc())
			if prev != 0 {
				fs.link(prev, c)
			}
			fs.free--
			fs.hint = c + 1
			return c, nil
		}
		c++
	}
	return 0, fs.fail("free cluster count %d is wrong", fs.free)
}

// loadChain reads the cluster chain of x.
func (fs *fatFS) loadChain(x *extInode) error {
	n := x.fat
	if n.loaded || n.fixed {
		return nil
	}
	if fs.ex != nil {
		if root := x.no == fatRootIno; root || n.count > 0 {
			ch, err := fs.exChain(n.start, n.count, n.whole)
			if errors.Is(err, errFat) {
				return fs.fail("inode %d: %v", x.no, err)
			} else if err != nil {
				return err
			}
			n.chain = ch
		}
		n.loaded = true
		return nil
	}
	var ch []uint32
	for c := n.start; c != 0; {
		if !fs.valid(c) || uint32(len(ch)) > fs.clusters {
			return fs.fail("inode %d: bad cluster chain (cluster %#x, position %d)", x.no, c, len(ch))
		}
		ch = append(ch, c)
		if c = fs.get(c); c >= fs.eoc()&^7 {
			break
		} else if c == 0 {
			return fs.fail("inode %d: cluster chain runs into a free cluster", x.no)
		}
	}
	n.chain, n.loaded = ch, true
	return nil
}

func (fs *fatFS) sector(c uint32) uint32 { return fs.data + (c-2)*fs.spc }

// grow appends a cluster to x.
func (fs *fatFS) grow(x *extInode) error {
	n := x.fat
	prev := uint32(0)
	if len(n.chain) > 0 {
		prev = n.chain[len(n.chain)-1]
	}
	c, err := fs.alloc(prev)
	if err == nil && fs.ex != nil {
		if err = fs.exGrow(n, c); err != nil {
			fs.exMark(c, false)
			fs.free++
		}
	}
	if err != nil {
		return err
	}
	n.chain = append(n.chain, c)
	x.blocks512 = uint32(int64(len(n.chain)) * fs.clusterSize() / 512)
	return nil
}

func (fs *fatFS) bmap(x *extInode, fb int64, alloc bool) (uint32, error) {
	if err := fs.loadChain(x); err != nil {
		return 0, err
	}
	n, idx := x.fat, fb/int64(fs.spc)
	if !alloc && fb*fs.bs >= x.filled() && fb*fs.bs < x.size {
		return 0, nil // never written: as a hole
	}
	for idx >= int64(len(n.chain)) {
		if !alloc {
			if fb*fs.bs < x.size {
				return 0, fs.fail("inode %d: size %d but only %d clusters", x.no, x.size, len(n.chain))
			}
			return 0, nil
		}
		if err := fs.grow(x); err != nil {
			return 0, err
		}
	}
	return fs.sector(n.chain[idx]) + uint32(fb%int64(fs.spc)), nil
}

func (fs *fatFS) freeFrom(x *extInode, keep int64) {
	if fs.loadChain(x) != nil {
		return
	}
	n := x.fat
	if len(n.chain) > 0 && fs.twins[n.chain[0]] > 1 {
		if keep == 0 { // the other name keeps them
			fs.twins[n.chain[0]]--
			n.chain, x.blocks512 = nil, 0
		}
		return
	}
	k := (keep + int64(fs.spc) - 1) / int64(fs.spc)
	if k >= int64(len(n.chain)) {
		return
	}
	for _, c := range n.chain[k:] {
		if v, ok := fs.late[c]; ok && v == 0 {
			fs.fail("cluster %#x is in two files", c)
			continue
		}
		fs.late[c] = 0
		fs.lateFree++
		fs.free++
	}
	n.chain = n.chain[:k:k]
	if k > 0 && fs.ex == nil {
		fs.late[n.chain[k-1]] = fs.eoc()
	} else if k > 0 && !n.whole {
		fs.late[n.chain[k-1]] = 0xFFFFFFFF
	}
	x.blocks512 = uint32(int64(len(n.chain)) * fs.clusterSize() / 512)
}

// findTwins fills fs.twins from every directory, starting with the image of
// the root. What it cannot read it leaves to the first use of it.
func (fs *fatFS) findTwins(img []byte) {
	fs.twins = map[uint32]int{}
	seen := make([]uint64, (fs.clusters+2+63)/64)
	cs := fs.clusterSize()
	for dirs := []uint32(nil); ; {
		for ; len(img) >= 32 && img[0] != 0; img = img[32:] {
			if a := img[11]; img[0] == 0xE5 || img[0] == '.' || a&fatAttrVol != 0 { // (long names have that bit too)
				continue
			}
			c := uint32(le16(img[26:]))
			if fs.bits == 32 {
				c |= uint32(le16(img[20:])) << 16
			}
			if !fs.valid(c) {
				continue
			}
			if seen[c/64]&(1<<(c%64)) != 0 {
				fs.twins[c] = max(fs.twins[c], 1) + 1
				continue
			}
			seen[c/64] |= 1 << (c % 64)
			if img[11]&fatAttrDir != 0 {
				dirs = append(dirs, c)
			}
		}
		if len(dirs) == 0 {
			break
		}
		c := dirs[len(dirs)-1]
		dirs = dirs[:len(dirs)-1]
		img = nil
		for fs.valid(c) && int64(len(img)) < fatMaxDir {
			b := make([]byte, cs)
			if fs.dev.ReadAt(b, int64(fs.sector(c))*fs.bs) != nil {
				break
			}
			img, c = append(img, b...), fs.get(c)
		}
	}
	if len(fs.twins) > 0 {
		fmt.Fprintf(fs.k.log, "[linux] FAT-fs: %d files with two names, from an interrupted rename\n", len(fs.twins))
	}
}

// extend grows x with zeros: FAT has no holes, so they take clusters.
func (fs *fatFS) extend(x *extInode, size int64) error {
	if fs.readOnly {
		return errReadOnly
	}
	if err := fs.loadChain(x); err != nil {
		return err
	}
	cs := fs.clusterSize()
	if need := (size+cs-1)/cs - int64(len(x.fat.chain)); need > int64(fs.free) {
		return errNoSpace
	}
	if fs.ex != nil {
		return fs.exExtend(x, size)
	}
	old, zero := x.size, make([]byte, 64<<10)
	for x.size < size {
		if err := fs.writeFile(x, x.size, zero[:min(int64(len(zero)), size-x.size)]); err != nil {
			fs.truncate(x, old)
			return err
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Directories
// ---------------------------------------------------------------------------

// dirRuns calls f for each run of consecutive sectors that holds bytes
// [from, to) of directory x (whole sectors).
func (fs *fatFS) dirRuns(x *extInode, from, to int, f func(sec uint32, from, to int) error) error {
	bs := int(fs.bs)
	at := func(s int) uint32 {
		if x.fat.fixed {
			return fs.rootSec + uint32(s)
		}
		return fs.sector(x.fat.chain[s/int(fs.spc)]) + uint32(s)%fs.spc
	}
	for s := from / bs; s < to/bs; {
		e := s + 1
		for e < to/bs && at(e) == at(e-1)+1 {
			e++
		}
		if err := f(at(s), s*bs, e*bs); err != nil {
			return err
		}
		s = e
	}
	return nil
}

// dirImage reads the bytes of directory i, once.
func (fs *fatFS) dirImage(i *inode) error {
	x := i.x
	n := x.fat
	if n.img != nil {
		return nil
	}
	size := int(fs.rootLen) * int(fs.bs)
	if !n.fixed {
		if err := fs.loadChain(x); err != nil {
			return err
		}
		if len(n.chain) == 0 && fs.ex == nil {
			return fs.fail("directory %d has no clusters", x.no)
		}
		if int64(len(n.chain))*fs.clusterSize() > max(int64(fs.maxDir()), fs.clusterSize()) {
			return fs.fail("directory %d is larger than %d bytes", x.no, fs.maxDir())
		}
		size = len(n.chain) * int(fs.clusterSize())
	}
	img := make([]byte, size)
	if err := fs.dirRuns(x, 0, size, func(sec uint32, from, to int) error {
		fs.io.dataR++
		return fs.dev.ReadAt(img[from:to], int64(sec)*fs.bs)
	}); err != nil {
		return err
	}
	n.img, n.disk = img, append([]byte(nil), img...)
	x.size = int64(size)
	x.blocks512 = uint32((x.size + fs.clusterSize() - 1) / fs.clusterSize() * fs.clusterSize() / 512)
	i.nlink = 2
	fs.scan(n, func(s *fatSlot, _ string, raw []byte) {
		if fs.ex != nil && exDir(raw) || fs.ex == nil && raw[11]&fatAttrDir != 0 {
			i.nlink++
		}
	})
	return nil
}

// scan calls f for every named entry of a directory image except "." and
// "..", with its short entry raw; it (re)builds n.busy.
func (fs *fatFS) scan(n *fatNode, f func(s *fatSlot, name string, raw []byte)) {
	if fs.ex != nil {
		fs.exScan(n, f)
		return
	}
	n.busy = make([]bool, len(n.img)/32)
	var long []byte // collected long-name entries, in disk order
	for e := range n.busy {
		raw := n.img[e*32 : e*32+32]
		if raw[0] == 0 {
			clear(n.img[e*32:]) // the end: what follows is not entries and must not become any
			return
		}
		if raw[0] == 0xE5 {
			long = nil
			continue
		}
		n.busy[e] = true
		if raw[11]&0x3F == fatAttrLong {
			if raw[0]&0x40 != 0 {
				long = nil
			}
			long = append(long, raw...)
			continue
		}
		if raw[11]&fatAttrVol != 0 { // the volume label: kept as it is
			long = nil
			continue
		}
		s := &fatSlot{first: e, lcase: raw[12]}
		copy(s.short[:], raw)
		name, ok := longName(long, fatChecksum(s.short[:]))
		if ok {
			s.lfn = append([]byte(nil), long...)
			s.first -= len(long) / 32
		} else {
			name = shortDisplay(s.short, s.lcase)
		}
		long = nil
		if name == "." || name == ".." || name == "" {
			continue
		}
		f(s, name, raw)
	}
}

func (fs *fatFS) loadDir(i *inode) error {
	x := i.x
	n := x.fat
	if x.dirLoaded {
		return nil
	}
	if err := fs.dirImage(i); err != nil {
		return err
	}
	n.slots, n.aliases = map[string]*fatSlot{}, map[string]string{}
	var err error
	fs.scan(n, func(s *fatSlot, name string, raw []byte) {
		if err != nil {
			return
		}
		if n.slots[name] != nil || !usableName(name) {
			return // a duplicate or a name with '/': unreachable, left on disk
		}
		c, cerr := fs.child(raw)
		if cerr != nil {
			err = cerr
			return
		}
		n.slots[name] = s
		fs.alias(n, name, s)
		i.ents[name] = c
		dirAppend(i, name)
		if c.isDir() {
			c.parent = i
		}
	})
	if err != nil {
		clear(i.ents)
		i.order, i.seq = nil, nil
		return err
	}
	x.dirLoaded = true
	return nil
}

func (fs *fatFS) maxDir() int {
	if fs.ex != nil {
		return exMaxDir
	}
	return fatMaxDir
}

// answersTo are the names that lead to slot s, folded.
func (fs *fatFS) answersTo(name string, s *fatSlot) []string {
	if s.set != nil {
		return []string{fs.fold(name)}
	}
	return []string{fs.fold(shortDisplay(s.short, 0)), fs.fold(name)}
}

func (fs *fatFS) alias(n *fatNode, name string, s *fatSlot) {
	for _, a := range fs.answersTo(name, s) {
		n.aliases[a] = name
	}
}

// child makes the inode of a directory entry.
func (fs *fatFS) child(raw []byte) (*inode, error) {
	if fs.ex != nil {
		return fs.exChild(raw)
	}
	n := &fatNode{attr: raw[11], start: uint32(le16(raw[26:]))}
	copy(n.raw[:], raw)
	if fs.bits == 32 {
		n.start |= uint32(le16(raw[20:])) << 16
	}
	mode := uint32(sIFREG | 0777&^fs.opts.fmask)
	if raw[11]&fatAttrDir != 0 {
		mode = sIFDIR | 0777&^fs.opts.dmask
	} else if raw[11]&fatAttrRO != 0 {
		mode &^= 0222
	}
	i := fs.k.fs.newInode(mode, fs.opts.uid, fs.opts.gid)
	i.mtime = fatTime(le16(raw[24:]), le16(raw[22:]))
	i.ctime = i.mtime
	i.atime = fatTime(le16(raw[18:]), 0)
	fs.attach(i, n)
	if i.isDir() {
		return i, fs.dirImage(i) // its size and link count
	}
	i.x.size = int64(le32(raw[28:]))
	i.x.blocks512 = uint32((i.x.size + fs.clusterSize() - 1) / fs.clusterSize() * fs.clusterSize() / 512)
	return i, nil
}

// entryName returns the name under which directory d stores name: vfat
// ignores ASCII case and trailing dots, and a file also answers to its
// 8.3 alias. A name not in d is returned as a create would store it.
func (fs *fatFS) entryName(d *inode, name string) string {
	if d.ents[name] != nil || d.x.fat.aliases == nil {
		return name
	}
	s := stripDots(name)
	if s == "" {
		return name
	}
	if a, ok := d.x.fat.aliases[fs.fold(s)]; ok && d.ents[a] != nil {
		return a
	}
	return s
}

// reserve finds room for name in directory d, growing it if needed, so
// that the link that follows cannot fail at writeback.
func (fs *fatFS) reserve(d *inode, name string) error {
	if fs.readOnly {
		return errReadOnly
	}
	n := d.x.fat
	if n.slots[name] != nil {
		return nil
	}
	s, err := fs.newSlot(d, name)
	if err != nil {
		return err
	}
	find := func() bool {
		run := 0
		for e, b := range n.busy {
			if run++; b {
				run = 0
			}
			if run == s.n() {
				s.first = e + 1 - run
				return true
			}
		}
		return false
	}
	for !find() {
		if n.fixed || len(n.img)+int(fs.clusterSize()) > fs.maxDir() {
			gone := false // names removed since the last sync still hold their entries
			for nm, o := range n.slots {
				gone = gone || !o.pinned && d.ents[nm] == nil
			}
			if !gone || fs.syncing {
				return errNoSpace
			}
			if err := fs.commit(); err != nil {
				return err
			}
			if !find() {
				return errNoSpace
			}
			break
		}
		if err := fs.grow(d.x); err != nil {
			return err
		}
		n.img = append(n.img, make([]byte, fs.clusterSize())...)
		n.busy = append(n.busy, make([]bool, fs.clusterSize()/32)...)
		d.x.size = int64(len(n.img))
	}
	for e := range s.n() {
		n.busy[s.first+e] = true
	}
	s.pinned = true
	n.slots[name] = s
	fs.alias(n, name, s)
	return nil
}

// unreserve ends a reservation: name was linked, or its create failed (the
// next sync then drops the slot).
func (fs *fatFS) unreserve(d *inode, name string) {
	if s := d.x.fat.slots[name]; s != nil {
		s.pinned = false
	}
}

// adopt makes a file or directory just created in dir (whose name was
// reserved).
func (fs *fatFS) adopt(dir, i *inode) error {
	n := &fatNode{attr: fatAttrArch, loaded: true, created: wallNow()}
	i.uid, i.gid = fs.opts.uid, fs.opts.gid
	i.mode = sIFREG | 0777&^fs.opts.fmask
	if i.ents != nil {
		n.attr = fatAttrDir
		i.mode = sIFDIR | 0777&^fs.opts.dmask
	}
	fs.attach(i, n)
	i.x.dirLoaded = true
	if n.attr != fatAttrDir {
		return nil
	}
	if err := fs.grow(i.x); err != nil {
		delete(fs.inodes, i.x.no)
		return err
	}
	n.img, n.fresh = make([]byte, fs.clusterSize()), true
	n.busy = make([]bool, len(n.img)/32)
	if fs.ex == nil {
		n.busy[0], n.busy[1] = true, true // "." and ".."
	}
	n.slots, n.aliases = map[string]*fatSlot{}, map[string]string{}
	i.x.size = int64(len(n.img))
	return nil
}

// dirent is the short entry of i.
func (fs *fatFS) dirent(i *inode, s *fatSlot) [32]byte {
	x := i.x
	n := x.fat
	r := n.raw
	copy(r[:], s.short[:])
	r[12] = s.lcase
	if !n.created.IsZero() {
		d, t, cs := fatStamp(n.created)
		r[13] = cs
		binary.LittleEndian.PutUint16(r[14:], t)
		binary.LittleEndian.PutUint16(r[16:], d)
	}
	start := n.start
	if n.loaded {
		start = 0
		if len(n.chain) > 0 {
			start = n.chain[0]
		}
	}
	size := uint32(0)
	if !i.isDir() {
		if size = uint32(x.size); size == 0 {
			start = 0
		}
		n.attr &^= fatAttrRO
		if i.mode&0222 == 0 && fs.opts.fmask&0222 != 0222 {
			n.attr |= fatAttrRO
		}
	}
	ad, _, _ := fatStamp(i.atime)
	md, mt, _ := fatStamp(i.mtime)
	binary.LittleEndian.PutUint16(r[18:], ad)
	if fs.bits == 32 {
		binary.LittleEndian.PutUint16(r[20:], uint16(start>>16))
	}
	binary.LittleEndian.PutUint16(r[22:], mt)
	binary.LittleEndian.PutUint16(r[24:], md)
	binary.LittleEndian.PutUint16(r[26:], uint16(start))
	put32(r[28:], size)
	if !i.isDir() && ([10]byte)(r[22:]) != ([10]byte)(n.raw[22:]) {
		n.attr |= fatAttrArch // changed since the last backup
	}
	r[11] = n.attr
	return r
}

// layDir puts the current entries of directory i into its image.
func (fs *fatFS) layDir(i *inode) error {
	n := i.x.fat
	if i.x.no != fatRootIno && fs.ex == nil {
		self, up := uint32(0), uint32(0)
		if len(n.chain) > 0 {
			self = n.chain[0]
		}
		if p := i.parent; p != nil && p.x != nil && p.x.no != fatRootIno && len(p.x.fat.chain) > 0 {
			up = p.x.fat.chain[0]
		}
		for e, c := range []uint32{self, up} {
			dot := fs.dirent(i, &fatSlot{short: dotName(e + 1)})
			binary.LittleEndian.PutUint16(dot[26:], uint16(c))
			if fs.bits == 32 {
				binary.LittleEndian.PutUint16(dot[20:], uint16(c>>16))
			}
			if !n.fresh { // only where they point may change
				copy(dot[:20], n.img[e*32:])
				copy(dot[22:26], n.img[e*32+22:])
			}
			copy(n.img[e*32:], dot[:])
		}
	}
	for name, s := range n.slots { // never written and already removed (or not yet linked): no end mark in the middle
		if i.ents[name] == nil {
			for e := s.first; e < s.first+s.n(); e++ {
				if n.img[e*32] == 0 && fs.ex != nil {
					n.img[e*32] = 0x05 // a file's, not in use
				} else if n.img[e*32] == 0 {
					n.img[e*32] = 0xE5
				}
			}
		}
	}
	for name, c := range i.ents {
		s := n.slots[name]
		if s == nil || c.x == nil || c.x.fat == nil {
			return fs.fail("directory %d: no entry for a linked name", i.x.no)
		}
		if fs.ex != nil {
			copy(n.img[s.first*32:], fs.exDirent(c, s))
			continue
		}
		r := fs.dirent(c, s)
		copy(n.img[s.first*32:], s.lfn)
		copy(n.img[(s.first+s.n()-1)*32:], r[:])
		c.x.fat.raw = r
	}
	return nil
}

// dropNames marks the entries of names no longer in i deleted.
func (fs *fatFS) dropNames(i *inode) bool {
	n, any := i.x.fat, false
	for name, s := range n.slots {
		if s.pinned || i.ents[name] != nil {
			continue
		}
		for e := s.first; e < s.first+s.n(); e++ {
			if n.img[e*32] &^= 0x80; fs.ex == nil {
				n.img[e*32] = 0xE5
			}
			n.busy[e] = false
		}
		delete(n.slots, name)
		for _, a := range fs.answersTo(name, s) {
			if n.aliases[a] == name {
				delete(n.aliases, a)
			}
		}
		any = true
	}
	return any
}

// flushDir writes the sectors of a directory that differ from the disk.
func (fs *fatFS) flushDir(x *extInode) error {
	n, bs := x.fat, int(fs.bs)
	for from := 0; from < len(n.img); from += bs {
		if from+bs <= len(n.disk) && string(n.disk[from:from+bs]) == string(n.img[from:from+bs]) {
			continue
		}
		if err := fs.dirRuns(x, from, from+bs, func(sec uint32, a, b int) error { return fs.write(sec, n.img[a:b]) }); err != nil {
			return err
		}
	}
	n.disk = append(n.disk[:0], n.img...)
	return nil
}

// ---------------------------------------------------------------------------
// Writeback
// ---------------------------------------------------------------------------

func (fs *fatFS) write(sec uint32, b []byte) error {
	fs.wrote = true
	fs.io.dataW++
	return fs.dev.WriteAt(b, int64(sec)*fs.bs)
}

// barrier flushes the device if anything was written since the last flush.
func (fs *fatFS) barrier() error {
	if !fs.wrote {
		return nil
	}
	return fs.flush()
}

// flush makes everything written durable. When the device cannot, nobody
// knows what of it is on the medium: the volume stops (errors=continue:
// goes on, and the next barrier flushes again).
func (fs *fatFS) flush() error {
	if err := fs.dev.Flush(); err != nil {
		fs.fail("device flush: %v", err)
		return err
	}
	fs.wrote = false
	return nil
}

var noData [pageSize]byte

// flushData writes the dirty pages of a file, neighbouring sectors in one
// request.
func (fs *fatFS) flushData(x *extInode) error {
	fs.k.settleShared(x)
	if !x.dirtyPg && !x.wshared {
		return nil
	}
	var pgs []int64
	for pg, c := range x.pages {
		if (c.dirty || x.wshared) && pg*pageSize < x.size {
			pgs = append(pgs, pg)
		}
	}
	slices.Sort(pgs)
	var buf []byte
	first := uint32(0)
	flush := func() error {
		if len(buf) == 0 {
			return nil
		}
		err := fs.write(first, buf) // (after an error every page stays dirty)
		buf = buf[:0]
		return err
	}
	put := func(pg int64, b []byte) error {
		for o := int64(0); o < pageSize && pg*pageSize+o < x.size; o += fs.bs {
			sec, err := fs.bmap(x, (pg*pageSize+o)/fs.bs, true)
			if err != nil {
				return err
			}
			if len(buf) > 0 && (sec != first+uint32(int64(len(buf))/fs.bs) || len(buf) >= fatWriteUnit) {
				if err := flush(); err != nil {
					return err
				}
			}
			if len(buf) == 0 {
				first = sec
			}
			buf = append(buf, b[o:o+fs.bs]...)
		}
		return nil
	}
	gap := x.filled() / pageSize // exFAT: up to the last page that is written, all of them are
	for _, pg := range pgs {
		for ; gap < pg; gap++ {
			b := noData[:]
			if x.pages[gap] != nil || gap*pageSize < x.filled() {
				c, err := fs.page(x, gap)
				if err != nil {
					return err
				}
				b = pageBytes(c)
			}
			if err := put(gap, b); err != nil {
				return err
			}
		}
		if err := put(pg, pageBytes(x.pages[pg])); err != nil {
			return err
		}
		gap = max(gap, pg+1)
	}
	if err := flush(); err != nil {
		return err
	}
	if len(pgs) > 0 {
		x.fat.valid = max(x.fat.valid, min(x.size, (pgs[len(pgs)-1]+1)*pageSize))
	}
	for _, pg := range pgs {
		x.pages[pg].dirty = false
	}
	x.dirtyPg, x.werr = false, nil
	return nil
}

// flushFAT writes the changed FAT sectors to every copy.
func (fs *fatFS) flushFAT() error {
	secs := make([]uint32, 0, len(fs.dirtyFAT))
	for s := range fs.dirtyFAT {
		secs = append(secs, s)
	}
	slices.Sort(secs)
	bs := uint32(fs.bs)
	for _, base := range fs.copies {
		for a := 0; a < len(secs); {
			e := a + 1
			for e < len(secs) && secs[e] == secs[e-1]+1 {
				e++
			}
			var b []byte
			if fs.ex == nil {
				b = fs.table[secs[a]*bs : (secs[e-1]+1)*bs]
			} else {
				for _, s := range secs[a:e] {
					b = append(b, fs.ex.fat[s]...)
				}
			}
			if err := fs.write(base+secs[a], b); err != nil {
				return err
			}
			a = e
		}
	}
	clear(fs.dirtyFAT)
	if fs.ex != nil {
		return fs.flushBitmap()
	}
	return nil
}

// sync writes everything back in the order given at the top of this file.
func (fs *fatFS) sync() error {
	if err := fs.commit(); err != nil {
		return err
	}
	return fs.unwritten()
}

// commit is sync without the data errors of single files (extInode.werr).
func (fs *fatFS) commit() error {
	if fs.failed != nil {
		return errAborted
	}
	if fs.readOnly || fs.syncing || fs.unmounted {
		return nil
	}
	fs.syncing = true
	defer func() { fs.syncing = false }()
	var dirs []*inode
	nos := make([]uint32, 0, len(fs.inodes))
	for no := range fs.inodes {
		nos = append(nos, no)
	}
	sort.Slice(nos, func(a, b int) bool { return nos[a] < nos[b] })
	for _, no := range nos { // 1. data
		switch i := fs.inodes[no]; {
		case !i.isDir():
			if err := fs.flushData(i.x); err != nil {
				fs.dataError(i.x, err)
			}
		case i.x.dirLoaded && i.x.dirErr == 0 && !i.unlinked:
			dirs = append(dirs, i)
		}
	}
	for _, d := range dirs {
		if n := d.x.fat; !n.fresh && len(n.disk) < len(n.img) { // a new cluster, before the FAT links it: no entries
			from := len(n.disk)
			n.disk = append(n.disk, make([]byte, len(n.img)-from)...)
			if err := fs.dirRuns(d.x, from, len(n.disk), func(sec uint32, a, b int) error { return fs.write(sec, n.disk[a:b]) }); err != nil {
				return err
			}
		}
		if err := fs.layDir(d); err != nil {
			return err
		}
		if d.x.fat.fresh {
			if err := fs.flushDir(d.x); err != nil {
				return err
			}
			d.x.fat.fresh = false
		}
	}
	if err := fs.barrier(); err != nil {
		return err
	}
	if err := fs.flushFAT(); err != nil { // 2. allocations
		return err
	}
	if err := fs.barrier(); err != nil {
		return err
	}
	for _, d := range dirs { // 3. entries added and changed
		if err := fs.flushDir(d.x); err != nil {
			return err
		}
	}
	if err := fs.barrier(); err != nil {
		return err
	}
	for _, d := range dirs { // 4. entries removed
		if fs.dropNames(d) {
			if err := fs.flushDir(d.x); err != nil {
				return err
			}
		}
	}
	if err := fs.barrier(); err != nil {
		return err
	}
	for c, v := range fs.late { // 5. frees
		if fs.ex == nil {
			fs.put(c, v)
		} else if v == 0 {
			fs.exMark(c, false)
		} else if err := fs.exLink(c, v); err != nil {
			return err
		}
	}
	clear(fs.late)
	fs.lateFree = 0
	if err := fs.flushFAT(); err != nil {
		return err
	}
	if err := fs.writeInfo(); err != nil {
		return err
	}
	return fs.flush()
}

func (fs *fatFS) writeInfo() error {
	if fs.infoSec == 0 {
		return nil
	}
	b := make([]byte, fs.bs)
	if err := fs.dev.ReadAt(b, int64(fs.infoSec)*fs.bs); err != nil {
		return err
	}
	if le32(b[488:]) == fs.free && le32(b[492:]) == fs.hint {
		return nil
	}
	put32(b[488:], fs.free)
	put32(b[492:], fs.hint)
	return fs.write(fs.infoSec, b)
}

func (fs *fatFS) fsync(i *inode) error {
	if err := fs.commit(); err != nil {
		return err
	}
	return i.x.werr
}

// stateOff is the boot sector byte whose bit 0 marks a mounted volume.
func (fs *fatFS) stateOff() int {
	if fs.ex != nil {
		return 106
	}
	if fs.bits == 32 {
		return 0x41
	}
	return 0x25
}

// setDirty marks the volume in use or cleanly unmounted; one that was
// found dirty, or on which an error was seen, stays dirty until fsck.
func (fs *fatFS) setDirty(on bool) error {
	if fs.wasDirty || !on && fs.errs > 0 {
		return nil
	}
	b := make([]byte, fs.bs)
	if err := fs.dev.ReadAt(b, 0); err != nil {
		return err
	}
	bit := byte(1)
	if fs.ex != nil {
		bit = 2
		b[112] = byte(uint64(fs.clusters-fs.free) * 100 / uint64(fs.clusters)) // percent in use
	}
	if on {
		b[fs.stateOff()] |= bit
	} else {
		b[fs.stateOff()] &^= bit
	}
	if err := fs.dev.WriteAt(b, 0); err != nil {
		return err
	}
	return fs.dev.Flush()
}

func (fs *fatFS) setClean(ro bool) error {
	if ro {
		if err := fs.sync(); err != nil {
			return err
		}
	} else if fs.errs > 0 {
		return fmt.Errorf("%w: errors were found, run fsck", errReadOnly)
	}
	return fs.setDirty(!ro)
}

func (fs *fatFS) orphanAdd(*inode) {} // nothing on disk: a crash loses the clusters, as on Linux

func (fs *fatFS) writeLinkTarget(*extInode, string) error { return errnoError(-EPERM) }

func (fs *fatFS) release(i *inode) {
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
	x.dgen++
	fs.freeFrom(x, 0)
	x.size, x.freed = 0, true
	delete(fs.inodes, x.no)
	delete(fs.orphans, x.no)
}

func (fs *fatFS) unmount() error {
	for _, i := range fs.orphans {
		fs.release(i)
	}
	lost := fs.sync()
	if lost != nil && fs.failed == nil && fs.unwritten() == nil {
		return lost
	}
	if !fs.readOnly {
		if err := fs.setDirty(false); err != nil {
			return err
		}
	}
	fs.dropPages()
	fs.unmounted = true
	if lost != nil {
		return lost
	}
	return fs.dev.Flush()
}

func (fs *fatFS) statfs() []byte {
	b := make([]byte, 120)
	put64(b[0:], fatMagic)
	put64(b[8:], uint64(fs.clusterSize()))
	put64(b[16:], uint64(fs.clusters))
	put64(b[24:], uint64(fs.free))
	put64(b[32:], uint64(fs.free))
	put64(b[64:], 255*6) // FAT_LFN_LEN * NLS_MAX_CHARSET_SIZE
	if fs.ex != nil {
		put64(b[0:], exMagic)
	}
	put64(b[72:], uint64(fs.clusterSize()))
	return b
}

func (fs *fatFS) makeRoom() bool { return false } // what is freed is free at once
