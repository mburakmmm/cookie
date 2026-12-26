// Command mkgpt writes a GUID partition table disk image (UEFI 2.10
// §5.3: protective MBR, primary header and entry array at LBA 1-33,
// backup array and header at the end, CRC32 over both) and copies file
// system images into its partitions. It is the release disk builder of
// M08 (scripts/mkreleasedisk.sh); output is a pure function of the
// arguments (the GUIDs are given), so the disk is reproducible.
//
//	mkgpt -out disk.img -size 1088M -disk-guid G \
//	      -part name=esp,type=esp,guid=G,size=64M[,file=fat.img] \
//	      -part name=root,type=linux,guid=G,file=root.ext4 ...
//
// type is esp, linux (Linux file system data), root-arm64 and root-amd64 (found by a
// kernel without root=) or a GUID. A partition
// without size= is as large as its file. Partitions are 1 MiB aligned.
package main

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"strconv"
	"strings"
	"unicode/utf16"
)

const (
	sector   = 512
	entries  = 128
	entSize  = 128
	arrayLBA = entries * entSize / sector // 32
	align    = 1 << 20 / sector           // 2048 sectors
)

var knownTypes = map[string]string{
	"esp":        "c12a7328-f81f-11d2-ba4b-00a0c93ec93b",
	"root-arm64": "b921b045-1df0-41c3-af44-4c6f280d3fae", // Discoverable Partitions Specification
	"root-amd64": "4f68bce3-e8cd-4db1-96e7-fbcaf984b709",
	"linux":      "0fc63daf-8483-4772-8e79-3d69d8477de4",
}

type part struct {
	name, typ, guid, file string
	size                  int64 // bytes
	first, last           int64 // LBAs
}

type parts []*part

func (p *parts) String() string { return fmt.Sprint(len(*p)) }
func (p *parts) Set(s string) error {
	x := &part{}
	for _, kv := range strings.Split(s, ",") {
		k, v, ok := strings.Cut(kv, "=")
		if !ok {
			return fmt.Errorf("%q: want key=value", kv)
		}
		switch k {
		case "name":
			x.name = v
		case "type":
			x.typ = v
		case "guid":
			x.guid = v
		case "file":
			x.file = v
		case "size":
			n, err := parseSize(v)
			if err != nil {
				return err
			}
			x.size = n
		default:
			return fmt.Errorf("unknown key %q", k)
		}
	}
	if t, ok := knownTypes[x.typ]; ok {
		x.typ = t
	}
	if _, err := encGUID(x.typ); err != nil {
		return fmt.Errorf("type %q: %v", x.typ, err)
	}
	if _, err := encGUID(x.guid); err != nil {
		return fmt.Errorf("guid %q: %v", x.guid, err)
	}
	if len(utf16.Encode([]rune(x.name))) > 36 {
		return fmt.Errorf("name %q longer than 36 UTF-16 units", x.name)
	}
	*p = append(*p, x)
	return nil
}

func parseSize(s string) (int64, error) {
	mul := int64(1)
	switch {
	case strings.HasSuffix(s, "G"):
		mul, s = 1<<30, s[:len(s)-1]
	case strings.HasSuffix(s, "M"):
		mul, s = 1<<20, s[:len(s)-1]
	case strings.HasSuffix(s, "K"):
		mul, s = 1<<10, s[:len(s)-1]
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil || n <= 0 {
		return 0, fmt.Errorf("size %q", s)
	}
	return n * mul, nil
}

// encGUID encodes text as the mixed-endian on-disk GUID.
func encGUID(s string) ([]byte, error) {
	h, err := hex.DecodeString(strings.ReplaceAll(s, "-", ""))
	if err != nil || len(h) != 16 || len(s) != 36 {
		return nil, errors.New("not a GUID")
	}
	b := make([]byte, 16)
	binary.LittleEndian.PutUint32(b, binary.BigEndian.Uint32(h))
	binary.LittleEndian.PutUint16(b[4:], binary.BigEndian.Uint16(h[4:]))
	binary.LittleEndian.PutUint16(b[6:], binary.BigEndian.Uint16(h[6:]))
	copy(b[8:], h[8:])
	return b, nil
}

func main() {
	var ps parts
	out := flag.String("out", "", "disk image to write")
	size := flag.String("size", "", "disk size (K, M, G suffix)")
	diskGUID := flag.String("disk-guid", "", "disk GUID")
	flag.Var(&ps, "part", "partition: name=,type=,guid=,[size=],[file=] (repeatable)")
	flag.Parse()
	if err := run(*out, *size, *diskGUID, ps); err != nil {
		fmt.Fprintln(os.Stderr, "mkgpt:", err)
		os.Exit(1)
	}
}

func run(out, sizeArg, diskGUID string, ps parts) error {
	if out == "" || sizeArg == "" || len(ps) == 0 || len(ps) > entries {
		return errors.New("-out, -size, -disk-guid and 1-128 -part required")
	}
	dg, err := encGUID(diskGUID)
	if err != nil {
		return fmt.Errorf("disk-guid: %v", err)
	}
	total, err := parseSize(sizeArg)
	if err != nil || total%sector != 0 {
		return fmt.Errorf("disk size %q", sizeArg)
	}
	sectors := total / sector
	lastUsable := sectors - 1 - arrayLBA - 1
	next := int64(align)
	for _, p := range ps {
		if p.file != "" {
			st, err := os.Stat(p.file)
			if err != nil {
				return err
			}
			if p.size == 0 {
				p.size = st.Size()
			} else if st.Size() > p.size {
				return fmt.Errorf("%s: %d bytes larger than partition %s (%d)", p.file, st.Size(), p.name, p.size)
			}
		}
		if p.size == 0 {
			return fmt.Errorf("partition %s: no size and no file", p.name)
		}
		p.first = next
		p.last = next + (p.size+sector-1)/sector - 1
		if p.last > lastUsable {
			return fmt.Errorf("partitions do not fit in %s", sizeArg)
		}
		next = (p.last + align) / align * align
	}
	f, err := os.OpenFile(out, os.O_RDWR|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := f.Truncate(total); err != nil {
		return err
	}
	// Protective MBR: one 0xEE partition over the disk (capped at 2^32-1).
	mbr := make([]byte, sector)
	e := mbr[446:]
	e[1], e[2], e[3] = 0, 2, 0
	e[4] = 0xee
	e[5], e[6], e[7] = 0xff, 0xff, 0xff
	binary.LittleEndian.PutUint32(e[8:], 1)
	binary.LittleEndian.PutUint32(e[12:], uint32(min(sectors-1, 0xffffffff)))
	mbr[510], mbr[511] = 0x55, 0xaa
	arr := make([]byte, arrayLBA*sector)
	for i, p := range ps {
		x := arr[i*entSize:]
		t, _ := encGUID(p.typ)
		u, _ := encGUID(p.guid)
		copy(x, t)
		copy(x[16:], u)
		binary.LittleEndian.PutUint64(x[32:], uint64(p.first))
		binary.LittleEndian.PutUint64(x[40:], uint64(p.last))
		for j, c := range utf16.Encode([]rune(p.name)) {
			binary.LittleEndian.PutUint16(x[56+2*j:], c)
		}
	}
	arrCRC := crc32.ChecksumIEEE(arr)
	header := func(my, alt, arrayAt int64) []byte {
		h := make([]byte, sector)
		copy(h, "EFI PART")
		binary.LittleEndian.PutUint32(h[8:], 0x00010000)
		binary.LittleEndian.PutUint32(h[12:], 92)
		binary.LittleEndian.PutUint64(h[24:], uint64(my))
		binary.LittleEndian.PutUint64(h[32:], uint64(alt))
		binary.LittleEndian.PutUint64(h[40:], uint64(2+arrayLBA))
		binary.LittleEndian.PutUint64(h[48:], uint64(lastUsable))
		copy(h[56:], dg)
		binary.LittleEndian.PutUint64(h[72:], uint64(arrayAt))
		binary.LittleEndian.PutUint32(h[80:], entries)
		binary.LittleEndian.PutUint32(h[84:], entSize)
		binary.LittleEndian.PutUint32(h[88:], arrCRC)
		binary.LittleEndian.PutUint32(h[16:], crc32.ChecksumIEEE(h[:92]))
		return h
	}
	writes := []struct {
		lba int64
		b   []byte
	}{
		{0, mbr}, {1, header(1, sectors-1, 2)}, {2, arr},
		{sectors - 1 - arrayLBA, arr}, {sectors - 1, header(sectors-1, 1, sectors-1-arrayLBA)},
	}
	for _, w := range writes {
		if _, err := f.WriteAt(w.b, w.lba*sector); err != nil {
			return err
		}
	}
	for _, p := range ps {
		if p.file == "" {
			continue
		}
		src, err := os.Open(p.file)
		if err != nil {
			return err
		}
		_, err = copySparse(f, p.first*sector, src)
		src.Close()
		if err != nil {
			return err
		}
	}
	for _, p := range ps {
		fmt.Printf("%-8s LBA %8d-%8d  %s\n", p.name, p.first, p.last, p.guid)
	}
	return f.Sync()
}

// copySparse copies src to offset off of the new file f and leaves holes
// for blocks of zeros.
func copySparse(f *os.File, off int64, src io.Reader) (int64, error) {
	b, zero, n := make([]byte, 64<<10), make([]byte, 64<<10), int64(0)
	for {
		m, err := io.ReadFull(src, b)
		if m > 0 && !bytes.Equal(b[:m], zero[:m]) {
			if _, err := f.WriteAt(b[:m], off+n); err != nil {
				return n, err
			}
		}
		n += int64(m)
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return n, nil
		}
		if err != nil {
			return n, err
		}
	}
}
