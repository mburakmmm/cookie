package linux

import (
	"encoding/binary"
	"hash/crc32"
)

// ext4 metadata checksums (metadata_csum) and jbd2 checksums (csum v3)
// are CRC32C (Castagnoli) without the final inversion, chained from a
// seed: crc32cRaw(c, p) is the kernel's crc32c(c, p).

var castagnoli = crc32.MakeTable(crc32.Castagnoli)

func crc32cRaw(c uint32, p []byte) uint32 { return ^crc32.Update(^c, castagnoli, p) }

func crc32cU32(c, v uint32) uint32 {
	var b [4]byte
	binary.LittleEndian.PutUint32(b[:], v)
	return crc32cRaw(c, b[:])
}

// dirBlockCsumOK checks one block of a directory. Leaves (and all blocks of
// a linear directory) end in a struct ext4_dir_entry_tail. The root (block
// 0) and the inner nodes of an indexed directory hide the index from linear
// readers in one directory entry and have a dx_tail after the last index
// slot instead; what an earlier life as a leaf left at the end of such a
// block looks like a leaf's tail and means nothing.
func dirBlockCsumOK(seed uint32, b []byte, indexed, first bool) bool {
	bs := len(b)
	if indexed {
		at := 0 // of struct dx_countlimit
		switch rec := int(le16(b[4:])); {
		case first && rec == 12 && int(le16(b[16:])) == bs-12 && le32(b[24:]) == 0 && b[29] == 8:
			at = 32 // ".", "..", dx_root_info
		case !first && rec == bs && le32(b) == 0:
			at = 8 // the entry of an inner node covers the block
		case first:
			return false // (Linux: "directory missing htree root")
		}
		if at != 0 {
			limit, count := int(le16(b[at:])), int(le16(b[at+2:]))
			tail := at + limit*8
			if count > limit || tail+8 > bs {
				return false
			}
			c := crc32cRaw(seed, b[:at+count*8])
			c = crc32cRaw(c, b[tail:tail+4])
			return crc32cU32(c, 0) == le32(b[tail+4:])
		}
	}
	t := b[bs-12:]
	isTail := le32(t) == 0 && le16(t[4:]) == 12 && t[6] == 0 && t[7] == 0xDE
	return !isTail || le32(t[8:]) == crc32cRaw(seed, b[:bs-12])
}
