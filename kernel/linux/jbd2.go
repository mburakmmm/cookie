package linux

import (
	"encoding/binary"
	"errors"
	"fmt"
	"sort"
)

// The ext3/ext4 journal (jbd2 on-disk format, internal journal in inode 8),
// written as Linux's data=ordered mode needs it:
//
//   - every metadata block changed since the last commit (bitmaps, group
//     descriptors, the superblock, inode-table, directory, extent-tree,
//     indirect and xattr blocks) is kept in fs.meta, not written in place;
//   - a commit (sync, fsync, the 5 s writeback, unmount) first writes the
//     file data, then the journal: descriptor blocks with the metadata
//     copies, a flush, then the commit block and a flush; only then the
//     metadata goes to its home blocks (checkpoint), a flush, and the log
//     is marked empty again. A crash before the commit block leaves the old
//     metadata on disk; after it, mount (Cookie's or Linux's) or e2fsck
//     replays the transaction. File data is never journalled; data blocks
//     freed in a transaction are not reused until it commits (fs.freed), so
//     replayed metadata never points at someone else's new data.
//
// Recovery (replay) handles what Linux writes too: several transactions,
// revoke records, escaped blocks, 32/64-bit tags, and the v2/v3 block
// checksums (CRC32C), which are checked. Fast commits (jbd2 FAST_COMMIT)
// and the v1 CRC32 commit checksum are not: such a journal makes the volume
// read-only. Checkpointing is synchronous, so the log never holds more than
// the transaction being committed, and that may fill it; only one larger
// than the whole journal is split into several, each atomic on its own.

const (
	jbdMagic                          = 0xC03B3998
	jbdDescriptor, jbdCommit          = 1, 2
	jbdSuperV1, jbdSuperV2, jbdRevoke = 3, 4, 5

	jbdCompatChecksum = 0x1

	jbdIncRevoke, jbdInc64bit, jbdIncAsyncCommit = 0x1, 0x2, 0x4
	jbdIncCsumV2, jbdIncCsumV3, jbdIncFastCommit = 0x8, 0x10, 0x20

	jbdTagEscape, jbdTagSameUUID, jbdTagDeleted, jbdTagLast = 1, 2, 4, 8
)

type journal struct {
	fs          *ext2FS
	phys        []uint32 // journal block -> disk block
	sb          []byte   // the journal superblock (first 1024 bytes of block 0)
	maxlen      uint32
	first       uint32
	seq         uint32
	csumV2, v3  bool
	is64        bool
	seed        uint32
	head, last  uint32 // behind the last transaction written since the mount, and its length; 0: none
	unsupported string // why the journal cannot be written (read-only mount)

	crashAfterCommit bool // host tests: stop after the commit record (a crash before the checkpoint)
}

var errCrashTest = errors.New("journal: test crash after commit")

func be32(b []byte) uint32     { return binary.BigEndian.Uint32(b) }
func be16(b []byte) uint16     { return binary.BigEndian.Uint16(b) }
func pbe32(b []byte, v uint32) { binary.BigEndian.PutUint32(b, v) }

// openJournal maps the journal inode and reads its superblock.
func (fs *ext2FS) openJournal() (*journal, error) {
	jno := le32(fs.sb[0xE0:])
	if jno == 0 || le32(fs.sb[0xE4:]) != 0 { // s_journal_dev: an external journal
		return nil, fmt.Errorf("%w: external journal", errExt2)
	}
	ji, err := fs.iget(jno)
	if err != nil {
		return nil, err
	}
	n := ji.x.size / fs.bs
	j := &journal{fs: fs, phys: make([]uint32, n)}
	for b := range n {
		p, err := fs.bmap(ji.x, b, false)
		if err != nil {
			return nil, err
		}
		if p == 0 {
			return nil, fmt.Errorf("%w: hole in the journal", errExt2)
		}
		j.phys[b] = p
	}
	if n < 1024 {
		return nil, fmt.Errorf("%w: journal of %d blocks", errExt2, n)
	}
	blk := make([]byte, fs.bs)
	if err := fs.dev.ReadAt(blk, int64(j.phys[0])*fs.bs); err != nil {
		return nil, err
	}
	j.sb = blk[:1024]
	if be32(j.sb) != jbdMagic || (be32(j.sb[4:]) != jbdSuperV1 && be32(j.sb[4:]) != jbdSuperV2) {
		return nil, fmt.Errorf("%w: journal superblock", errExt2)
	}
	if int64(be32(j.sb[0x0C:])) != fs.bs {
		return nil, fmt.Errorf("%w: journal block size", errExt2)
	}
	j.maxlen, j.first, j.seq = be32(j.sb[0x10:]), be32(j.sb[0x14:]), be32(j.sb[0x18:])
	if j.maxlen > uint32(n) || j.first == 0 || j.first >= j.maxlen {
		return nil, fmt.Errorf("%w: journal geometry", errExt2)
	}
	j.features()
	if j.v3 || j.csumV2 {
		if be32(j.sb[0xFC:]) != j.sbCsum() {
			return nil, fmt.Errorf("%w: journal superblock checksum", errBadCRC)
		}
	}
	return j, nil
}

func (j *journal) features() {
	inc := uint32(0)
	if be32(j.sb[4:]) == jbdSuperV2 {
		inc = be32(j.sb[0x28:])
	}
	j.v3, j.csumV2, j.is64 = inc&jbdIncCsumV3 != 0, inc&jbdIncCsumV2 != 0, inc&jbdInc64bit != 0
	j.seed = crc32cRaw(^uint32(0), j.sb[0x30:0x40])
	j.unsupported = ""
	switch {
	case inc&^(jbdIncRevoke|jbdInc64bit|jbdIncAsyncCommit|jbdIncCsumV2|jbdIncCsumV3) != 0:
		j.unsupported = fmt.Sprintf("journal features %#x", inc)
	case be32(j.sb[4:]) == jbdSuperV2 && be32(j.sb[0x24:])&jbdCompatChecksum != 0 && !j.v3 && !j.csumV2:
		j.unsupported = "v1 journal checksums"
	}
}

func (j *journal) sbCsum() uint32 {
	t := append([]byte(nil), j.sb...)
	pbe32(t[0xFC:], 0)
	return crc32cRaw(^uint32(0), t)
}

// writeSB writes the journal superblock (block 0's first 1024 bytes).
func (j *journal) writeSB() error {
	if j.v3 || j.csumV2 {
		pbe32(j.sb[0xFC:], j.sbCsum())
	}
	return j.fs.dev.WriteAt(j.sb, int64(j.phys[0])*j.fs.bs)
}

// setFeatures makes the journal's checksum features match the volume's,
// as ext4's set_journal_csum_feature_set does at a read-write mount.
func (j *journal) setFeatures() error {
	if be32(j.sb[4:]) != jbdSuperV2 {
		return nil // a v1 journal has no features
	}
	inc, compat := be32(j.sb[0x28:]), be32(j.sb[0x24:])
	inc &^= jbdIncCsumV2 | jbdIncCsumV3
	compat &^= jbdCompatChecksum
	if j.fs.feat.csum {
		inc |= jbdIncCsumV3
		j.sb[0x50] = 4 // JBD2_CRC32C_CHKSUM
	}
	if j.fs.feat.is64 {
		inc |= jbdInc64bit
	}
	pbe32(j.sb[0x28:], inc)
	pbe32(j.sb[0x24:], compat)
	j.features()
	return j.writeSB()
}

func (j *journal) next(pos uint32) uint32 {
	if pos++; pos >= j.maxlen {
		pos = j.first
	}
	return pos
}

func (j *journal) read(pos uint32) ([]byte, error) {
	b := make([]byte, j.fs.bs)
	return b, j.fs.dev.ReadAt(b, int64(j.phys[pos])*j.fs.bs)
}

func (j *journal) csum() bool { return j.v3 || j.csumV2 }

func (j *journal) tailOK(b []byte) bool {
	if !j.csum() {
		return true
	}
	t := append([]byte(nil), b...)
	n := len(t) - 4
	want := be32(t[n:])
	pbe32(t[n:], 0)
	return crc32cRaw(j.seed, t) == want
}

type jtag struct {
	blk   uint64
	flags uint32
	csum  uint32
}

func (j *journal) tagSize() int {
	switch {
	case j.v3:
		return 16
	case j.is64:
		return 12
	}
	return 8
}

func (j *journal) parseTags(b []byte) []jtag {
	var tags []jtag
	limit := len(b)
	if j.csum() {
		limit -= 4
	}
	for off := 12; off+j.tagSize() <= limit; {
		t := jtag{blk: uint64(be32(b[off:]))}
		if j.v3 {
			t.flags, t.csum = be32(b[off+4:]), be32(b[off+12:])
			t.blk |= uint64(be32(b[off+8:])) << 32
		} else {
			t.csum, t.flags = uint32(be16(b[off+4:])), uint32(be16(b[off+6:]))
			if j.is64 {
				t.blk |= uint64(be32(b[off+8:])) << 32
			}
		}
		off += j.tagSize()
		if t.flags&jbdTagSameUUID == 0 {
			off += 16
		}
		tags = append(tags, t)
		if t.flags&jbdTagLast != 0 {
			break
		}
	}
	return tags
}

func (j *journal) blockCsum(seq uint32, data []byte) uint32 {
	var s [4]byte
	pbe32(s[:], seq)
	return crc32cRaw(crc32cRaw(j.seed, s[:]), data)
}

func (j *journal) commitOK(b []byte) bool {
	if !j.csum() {
		return true
	}
	t := append([]byte(nil), b...)
	want := be32(t[16:])
	pbe32(t[16:], 0)
	return crc32cRaw(j.seed, t) == want
}

// recover replays the committed transactions in the log (do_one_pass:
// scan, revoke and replay passes) and marks the log empty.
func (j *journal) recover() (int, error) {
	start := be32(j.sb[0x1C:])
	if start == 0 {
		return 0, nil
	}
	if j.unsupported != "" {
		return 0, fmt.Errorf("%w: cannot replay: %s", errExt2, j.unsupported)
	}
	if start < j.first || start >= j.maxlen {
		return 0, fmt.Errorf("%w: journal start %d", errExt2, start)
	}
	first := j.seq
	revoked := map[uint64]uint32{}
	// Pass 1: find the end of the log and the revoke records.
	pos, seq := start, first
	for steps := uint32(0); steps < j.maxlen; {
		b, err := j.read(pos)
		if err != nil {
			return 0, err
		}
		if be32(b) != jbdMagic || be32(b[8:]) != seq {
			break
		}
		typ := be32(b[4:])
		if typ == jbdDescriptor {
			if !j.tailOK(b) {
				break
			}
			n := uint32(len(j.parseTags(b)))
			for range n + 1 {
				pos = j.next(pos)
			}
			steps += n + 1
			continue
		}
		if typ == jbdRevoke {
			if !j.tailOK(b) {
				break
			}
			used := int(be32(b[12:]))
			rs := 4
			if j.is64 {
				rs = 8
			}
			for off := 16; off+rs <= used && off+rs <= len(b); off += rs {
				blk := uint64(be32(b[off:]))
				if rs == 8 {
					blk = blk<<32 | uint64(be32(b[off+4:]))
				}
				if s, ok := revoked[blk]; !ok || int32(seq-s) > 0 {
					revoked[blk] = seq
				}
			}
		} else if typ == jbdCommit {
			if !j.commitOK(b) {
				break
			}
			seq++
		} else {
			break
		}
		pos = j.next(pos)
		steps++
	}
	end := seq
	// Pass 2: replay the blocks of transactions [first, end).
	pos, seq = start, first
	replayed := 0
	for seq != end {
		b, err := j.read(pos)
		if err != nil {
			return replayed, err
		}
		switch be32(b[4:]) {
		case jbdDescriptor:
			for _, t := range j.parseTags(b) {
				pos = j.next(pos)
				data, err := j.read(pos)
				if err != nil {
					return replayed, err
				}
				if s, ok := revoked[t.blk]; ok && int32(s-seq) >= 0 {
					continue // revoked by this or a later transaction
				}
				if t.flags&jbdTagEscape != 0 {
					pbe32(data, jbdMagic)
				}
				if j.csum() {
					c := j.blockCsum(seq, data)
					if !j.v3 {
						c &= 0xffff
					}
					if c != t.csum {
						fmt.Fprintf(j.fs.k.log, "[ext4] journal: block %d of transaction %d fails its checksum: not replayed\n", t.blk, seq)
						j.fs.errs++
						continue
					}
				}
				if t.blk >= uint64(j.fs.nblocks) || t.blk == 0 && j.fs.bs == 1024 { // (block 0 holds the superblock when bs > 1024)
					return replayed, fmt.Errorf("%w: journal block %d out of range", errExt2, t.blk)
				}
				if err := j.fs.dev.WriteAt(data, int64(t.blk)*j.fs.bs); err != nil {
					return replayed, err
				}
				replayed++
			}
		case jbdCommit:
			seq++
		}
		pos = j.next(pos)
	}
	if err := j.fs.dev.Flush(); err != nil {
		return replayed, err
	}
	j.seq = end
	pbe32(j.sb[0x18:], end)
	pbe32(j.sb[0x1C:], 0)
	if err := j.writeSB(); err != nil {
		return replayed, err
	}
	return replayed, j.fs.dev.Flush()
}

// commit writes the blocks of one transaction to the log, then home.
func (j *journal) commit(blocks map[uint32][]byte) error {
	if len(blocks) == 0 {
		return nil
	}
	keys := make([]uint32, 0, len(blocks))
	for b := range blocks {
		keys = append(keys, b)
	}
	sort.Slice(keys, func(a, b int) bool { return keys[a] < keys[b] })
	limit := int(j.maxlen - j.first)
	for len(keys) > 0 {
		n := 0
		for n < len(keys) && j.logBlocks(n+1) <= limit {
			n++
		}
		if n == 0 {
			return fmt.Errorf("%w: journal too small", errExt2)
		}
		if err := j.commit1(keys[:n], blocks); err != nil {
			return err
		}
		keys = keys[n:]
	}
	return nil
}

// perDesc is how many tags fit in a descriptor block (the first with the
// UUID).
func (j *journal) perDesc() int {
	space := int(j.fs.bs) - 12 - 16
	if j.csum() {
		space -= 4
	}
	return space / j.tagSize()
}

func (j *journal) logBlocks(n int) int {
	return n + (n+j.perDesc()-1)/j.perDesc() + 1
}

func (j *journal) commit1(keys []uint32, blocks map[uint32][]byte) error {
	fs := j.fs
	bs := int(fs.bs)
	seq := j.seq
	// Lay out the log: descriptor, its blocks, ..., commit.
	var log [][]byte
	for s := 0; s < len(keys); s += j.perDesc() {
		group := keys[s:min(s+j.perDesc(), len(keys))]
		d := make([]byte, bs)
		pbe32(d, jbdMagic)
		pbe32(d[4:], jbdDescriptor)
		pbe32(d[8:], seq)
		off := 12
		var datas [][]byte
		for i, blk := range group {
			data := append([]byte(nil), blocks[blk]...)
			flags := uint32(0)
			if be32(data) == jbdMagic {
				flags |= jbdTagEscape
				pbe32(data, 0)
			}
			if i > 0 {
				flags |= jbdTagSameUUID
			}
			if i == len(group)-1 {
				flags |= jbdTagLast
			}
			c := uint32(0)
			if j.csum() {
				c = j.blockCsum(seq, blocks[blk])
			}
			pbe32(d[off:], blk)
			if j.v3 {
				pbe32(d[off+4:], flags)
				pbe32(d[off+8:], 0)
				pbe32(d[off+12:], c)
			} else {
				binary.BigEndian.PutUint16(d[off+4:], uint16(c))
				binary.BigEndian.PutUint16(d[off+6:], uint16(flags))
				if j.is64 {
					pbe32(d[off+8:], 0)
				}
			}
			off += j.tagSize()
			if i == 0 {
				copy(d[off:], j.sb[0x30:0x40])
				off += 16
			}
			datas = append(datas, data)
		}
		if j.csum() {
			pbe32(d[bs-4:], crc32cRaw(j.seed, d))
		}
		log = append(log, d)
		log = append(log, datas...)
	}
	// This superblock write retires the previous transaction (checkpointed
	// when it committed). It may reach the disk after what follows, and then
	// a recovery still begins at the previous one: so the new one goes behind
	// it, not over it, or waits.
	pos, need := j.head, uint32(len(log)+1)
	over := need > j.maxlen-j.first-j.last
	if pos == 0 || over {
		pos = j.first
	}
	pbe32(j.sb[0x18:], seq)
	pbe32(j.sb[0x1C:], pos)
	if err := j.writeSB(); err != nil {
		return err
	}
	if over {
		if err := fs.dev.Flush(); err != nil {
			return err
		}
	}
	if err := j.writeLog(pos, log); err != nil {
		return err
	}
	for range log {
		pos = j.next(pos)
	}
	if err := fs.dev.Flush(); err != nil { // data, descriptors, copies: durable before the commit record
		return err
	}
	c := make([]byte, bs)
	pbe32(c, jbdMagic)
	pbe32(c[4:], jbdCommit)
	pbe32(c[8:], seq)
	now := wallNow()
	binary.BigEndian.PutUint64(c[0x30:], uint64(now.Unix()))
	pbe32(c[0x38:], uint32(now.Nanosecond()))
	if j.csum() {
		pbe32(c[16:], crc32cRaw(j.seed, c))
	}
	if err := j.writeLog(pos, [][]byte{c}); err != nil {
		return err
	}
	if err := fs.dev.Flush(); err != nil {
		return err
	}
	fs.io.jW += uint64(len(log) + 1)
	j.head, j.last = j.next(pos), need
	if j.crashAfterCommit {
		return errCrashTest
	}
	// Checkpoint: the metadata to its home blocks.
	for _, blk := range keys {
		if err := fs.dev.WriteAt(blocks[blk], int64(blk)*fs.bs); err != nil {
			return err
		}
		fs.io.metaW++
	}
	if err := fs.dev.Flush(); err != nil {
		return err
	}
	// Lazy checkpoint, as jbd2: the transaction stays in the log (s_start
	// still points at it) until the next commit or retire, so a crash at
	// any moment finds a log to replay; replaying a checkpointed
	// transaction again is idempotent. No revoke records are needed: a
	// block freed in a transaction becomes allocatable only after that
	// transaction commits (ext2FS.freed), and that commit has already
	// retired the previous one, so no block a live log still holds is
	// ever rewritten outside the journal.
	j.seq++
	return nil
}

// retire empties the log (its last transaction is checkpointed): before
// the volume is marked clean (unmount, remount read-only).
func (j *journal) retire() error {
	if be32(j.sb[0x1C:]) == 0 {
		return nil
	}
	pbe32(j.sb[0x18:], j.seq)
	pbe32(j.sb[0x1C:], 0)
	if err := j.writeSB(); err != nil {
		return err
	}
	j.head, j.last = 0, 0
	return j.fs.dev.Flush()
}

// writeLog writes blocks at consecutive log positions, merging runs that
// are contiguous on the disk into one request.
func (j *journal) writeLog(pos uint32, blocks [][]byte) error {
	bs := j.fs.bs
	for i := 0; i < len(blocks); {
		start := j.phys[pos]
		n := 1
		p := pos
		for i+n < len(blocks) {
			np := j.next(p)
			if np != p+1 || j.phys[np] != start+uint32(n) {
				break
			}
			p = np
			n++
		}
		buf := make([]byte, 0, int64(n)*bs)
		for _, b := range blocks[i : i+n] {
			buf = append(buf, b...)
		}
		if err := j.fs.dev.WriteAt(buf, int64(start)*bs); err != nil {
			return err
		}
		i += n
		for range n {
			pos = j.next(pos)
		}
	}
	return nil
}
