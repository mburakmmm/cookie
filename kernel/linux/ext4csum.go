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
