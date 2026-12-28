package linux

import (
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"strings"
	"sync"
	"unicode/utf16"
)

// GPT partitions (M08: the release disk is GPT with an EFI system
// partition, a boot-state partition and the root file system). Each
// partition of disk vdX becomes vdXN with minor disk*16+N, as Linux's
// virtio-blk (15 partitions per disk); root=PARTUUID=... finds it.
// Only GUID partition tables are read (UEFI 2.10 §5.3): both header and
// entry-array CRC32s are checked and a damaged primary header falls back
// to the backup at the last LBA, as Linux's efi partition code does. A
// disk without a valid GPT may have an MBR: its four primary partitions are
// read, the logical ones in an extended partition are not (documented).

const (
	sectorSize = 512
	gptMaxPart = 15
)

// partition is a byte range of a disk, usable as a BlockDevice.
type partition struct {
	disk      BlockDevice
	index     int // 1-based
	off, size int64
	uuid      string // unique partition GUID, lower case, as blkid prints it
	typ       string // partition type GUID
	name      string
}

func (p *partition) bounds(n int, off int64) error {
	if off < 0 || int64(n) > p.size || off > p.size-int64(n) {
		return fmt.Errorf("partition %d: access [%d, %d) beyond %d bytes", p.index, off, off+int64(n), p.size)
	}
	return nil
}

func (p *partition) ReadAt(b []byte, off int64) error {
	if err := p.bounds(len(b), off); err != nil {
		return err
	}
	return p.disk.ReadAt(b, p.off+off)
}

func (p *partition) WriteAt(b []byte, off int64) error {
	if err := p.bounds(len(b), off); err != nil {
		return err
	}
	return p.disk.WriteAt(b, p.off+off)
}

func (p *partition) Flush() error { return p.disk.Flush() }
func (p *partition) Size() int64  { return p.size }

func (p *partition) IsReadOnly() bool { return readOnlyDev(p.disk) }

// softReadOnly are the devices that BLKROSET made read-only.
var softReadOnly sync.Map

// unlock allows writing to a disk that the kernel keeps read-only by itself
// (kernel/disks).
func unlock(d BlockDevice, why string) {
	if u, ok := d.(interface{ Unlock(string) }); ok {
		u.Unlock(why)
	}
}

// readOnlyDev reports whether the device itself refuses writes; one that
// does not say is writable.
func readOnlyDev(d BlockDevice) bool {
	if _, soft := softReadOnly.Load(d); soft {
		return true
	}
	r, ok := d.(interface{ IsReadOnly() bool })
	return ok && r.IsReadOnly()
}

// guid formats a mixed-endian GUID as text.
func guid(b []byte) string {
	return fmt.Sprintf("%08x-%04x-%04x-%x-%x", binary.LittleEndian.Uint32(b), binary.LittleEndian.Uint16(b[4:]),
		binary.LittleEndian.Uint16(b[6:]), b[8:10], b[10:16])
}

var errNoGPT = errors.New("no valid GPT")

// readGPT returns the partitions of d.
func readGPT(d BlockDevice) ([]*partition, error) {
	sectors := d.Size() / sectorSize
	if sectors < 34 {
		return nil, errNoGPT
	}
	parts, err := gptAt(d, 1, sectors)
	if err != nil {
		parts, err = gptAt(d, sectors-1, sectors) // the backup header
	}
	return parts, err
}

// readPartitions returns the partitions of d by its GPT, or else its MBR.
func readPartitions(d BlockDevice) ([]*partition, error) {
	parts, err := readGPT(d)
	if err == nil {
		return parts, nil
	}
	if m := readMBR(d); m != nil {
		return m, nil
	}
	return nil, err
}

// readMBR returns the primary partitions; nil: none, or a file system's
// boot sector rather than a table.
func readMBR(d BlockDevice) (parts []*partition) {
	h := make([]byte, sectorSize)
	if d.Size() < sectorSize || d.ReadAt(h, 0) != nil || h[510] != 0x55 || h[511] != 0xaa {
		return nil
	}
	for i := 0; i < 4; i++ {
		e := h[446+16*i:][:16]
		s, n := int64(binary.LittleEndian.Uint32(e[8:])), int64(binary.LittleEndian.Uint32(e[12:]))
		if e[0]&0x7f != 0 || e[4] == 0xee { // a FAT boot sector has code or text there; a GPT that is damaged
			return nil
		}
		if e[4] == 0 || n == 0 || e[4] == 5 || e[4] == 0xf || e[4] == 0x85 {
			continue
		}
		if s == 0 || s+n > d.Size()/sectorSize {
			return nil
		}
		parts = append(parts, &partition{disk: d, index: i + 1, off: s * sectorSize, size: n * sectorSize,
			uuid: fmt.Sprintf("%08x-%02x", binary.LittleEndian.Uint32(h[440:]), i+1)})
	}
	return
}

func gptAt(d BlockDevice, lba, sectors int64) ([]*partition, error) {
	h := make([]byte, sectorSize)
	if err := d.ReadAt(h, lba*sectorSize); err != nil {
		return nil, err
	}
	if string(h[:8]) != "EFI PART" {
		return nil, errNoGPT
	}
	hsize := binary.LittleEndian.Uint32(h[12:])
	if hsize < 92 || hsize > sectorSize {
		return nil, errNoGPT
	}
	want := binary.LittleEndian.Uint32(h[16:])
	hc := append([]byte(nil), h[:hsize]...)
	clear(hc[16:20])
	if crc32.ChecksumIEEE(hc) != want || int64(binary.LittleEndian.Uint64(h[24:])) != lba {
		return nil, errNoGPT
	}
	first, last := int64(binary.LittleEndian.Uint64(h[40:])), int64(binary.LittleEndian.Uint64(h[48:]))
	entLBA := int64(binary.LittleEndian.Uint64(h[72:]))
	n, esize := binary.LittleEndian.Uint32(h[80:]), binary.LittleEndian.Uint32(h[84:])
	if esize < 128 || esize%8 != 0 || n == 0 || n > 1024 || first > last || last >= sectors || entLBA <= 0 || entLBA >= sectors {
		return nil, errNoGPT
	}
	arr := make([]byte, (int64(n)*int64(esize)+sectorSize-1)/sectorSize*sectorSize)
	if entLBA+int64(len(arr))/sectorSize > sectors {
		return nil, errNoGPT
	}
	if err := d.ReadAt(arr, entLBA*sectorSize); err != nil {
		return nil, err
	}
	if crc32.ChecksumIEEE(arr[:n*esize]) != binary.LittleEndian.Uint32(h[88:]) {
		return nil, errNoGPT
	}
	var parts []*partition
	for i := uint32(0); i < n; i++ {
		e := arr[i*esize : (i+1)*esize]
		if allZero(e[:16]) {
			continue // unused entry
		}
		s, l := int64(binary.LittleEndian.Uint64(e[32:])), int64(binary.LittleEndian.Uint64(e[40:]))
		if s < first || l > last || s > l {
			return nil, fmt.Errorf("GPT entry %d: LBAs %d-%d outside %d-%d", i+1, s, l, first, last)
		}
		if i+1 > gptMaxPart {
			break // vdX1..vdX15, as virtio-blk's minors allow
		}
		u := make([]uint16, 36)
		for j := range u {
			u[j] = binary.LittleEndian.Uint16(e[56+2*j:])
		}
		name := strings.TrimRight(string(utf16.Decode(u)), "\x00")
		parts = append(parts, &partition{disk: d, index: int(i) + 1, off: s * sectorSize, size: (l - s + 1) * sectorSize,
			typ: guid(e[:16]), uuid: guid(e[16:32]), name: name})
	}
	return parts, nil
}

func allZero(b []byte) bool {
	for _, c := range b {
		if c != 0 {
			return false
		}
	}
	return true
}

// blockDev is a registered block device: a whole disk (part nil) or one
// of its partitions.
type blockDev struct {
	rdev uint32
	name string // vda, vda1...
	dev  BlockDevice
	part *partition
	disk BlockDevice // the whole disk under it
	info DiskInfo    // of a whole disk (sysdev.go)
	seq  uint64      // of a whole disk: how many there were before it (diskseq)
	sys  []string    // its place below /sys/devices

	claimed        bool        // opened with O_EXCL
	opens, writers int         // open files, and those that may write (blkfile.go)
	rmw            *sync.Mutex // one per disk: writes of parts of sectors
}

// span is the byte range of b on its disk.
func (b *blockDev) span() (int64, int64) {
	if b.part != nil {
		return b.part.off, b.part.off + b.part.size
	}
	return 0, b.dev.Size()
}

// overlaps reports whether a and b share bytes of one disk (mounting
// both would corrupt it: EBUSY, as Linux's exclusive bdev claim).
func (a *blockDev) overlaps(b *blockDev) bool {
	if a.disk != b.disk {
		return false
	}
	as, ae := a.span()
	bs, be := b.span()
	return as < be && bs < ae
}

func (k *Kernel) blockByDev(d BlockDevice) *blockDev {
	for _, b := range k.blocks {
		if b.dev == d {
			return b
		}
	}
	return nil
}

func (k *Kernel) blockByRdev(rdev uint32) *blockDev {
	for _, b := range k.blocks {
		if b.rdev == rdev {
			return b
		}
	}
	return nil
}

// BlockByName returns a registered block device by its /dev name
// (vda3) or PARTUUID=<guid> (the kernel's root= argument).
func (k *Kernel) BlockByName(s string) (BlockDevice, string, bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	s = strings.TrimPrefix(s, "/dev/")
	for _, b := range k.blocks {
		if b.name == s || b.part != nil && strings.HasPrefix(s, "PARTUUID=") && strings.EqualFold(strings.TrimPrefix(s, "PARTUUID="), b.part.uuid) {
			return b.dev, b.name, true
		}
	}
	return nil, "", false
}

// FindRoot names the one partition of the machine's root type
// (rootType, of the UAPI Discoverable Partitions Specification), for a boot
// without arguments. With several it does not guess.
func (k *Kernel) FindRoot() (string, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	var found []*blockDev
	for _, b := range k.blocks {
		if b.part != nil && b.part.typ == rootType {
			found = append(found, b)
		}
	}
	switch len(found) {
	case 0:
		return "", errors.New("no partition of the " + rootTypeName + " root type; a root= boot argument is needed")
	case 1:
		return "PARTUUID=" + found[0].part.uuid, nil
	}
	names := make([]string, len(found))
	for i, b := range found {
		names[i] = b.name
	}
	return "", fmt.Errorf("several partitions of the "+rootTypeName+" root type (%s); a root= boot argument has to choose", strings.Join(names, ", "))
}

// procPartitions is /proc/partitions.
func procPartitions(k *Kernel, p *Process) string {
	s := "major minor  #blocks  name\n\n"
	for _, b := range k.blocks {
		s += fmt.Sprintf("%4d  %7d %10d %s\n", b.rdev>>8, b.rdev&0xff, b.dev.Size()/1024, b.name)
	}
	return s
}
