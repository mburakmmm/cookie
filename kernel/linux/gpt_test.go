package linux

import (
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"unsafe"
)

// ramDisk is a BlockDevice in memory.
type ramDisk struct{ b []byte }

func (d *ramDisk) ReadAt(p []byte, off int64) error  { copy(p, d.b[off:]); return nil }
func (d *ramDisk) WriteAt(p []byte, off int64) error { copy(d.b[off:], p); return nil }
func (d *ramDisk) Flush() error                      { return nil }
func (d *ramDisk) Size() int64                       { return int64(len(d.b)) }

// foreignGPT is a 16 MiB disk whose GPT macOS's hdiutil wrote
// (hdiutil create -layout GPTSPUD; hdiutil imageinfo lists one partition,
// UUID D7AD373B-EA94-4B6F-B0B2-23D3B436C9CC, hint 48465300-0000-11AA-
// AA11-00306543ECAC (HFS+), "disk image", start 40): an independent
// writer, so the reader is not checked against itself.
func foreignGPT(t *testing.T) []byte {
	f, err := os.Open("testdata/hdiutil-gpt.img.gz")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	z, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	b, err := io.ReadAll(z)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

const (
	foreignUUID  = "d7ad373b-ea94-4b6f-b0b2-23d3b436c9cc"
	foreignStart = 40
	foreignEnd   = 32727 // last LBA, inclusive (header bytes 48..55 of the entry)
)

func TestGPT(t *testing.T) {
	check := func(t *testing.T, img []byte) {
		t.Helper()
		parts, err := readGPT(&ramDisk{img})
		if err != nil {
			t.Fatalf("readGPT: %v", err)
		}
		if len(parts) != 1 {
			t.Fatalf("%d partitions", len(parts))
		}
		p := parts[0]
		if p.index != 1 || p.uuid != foreignUUID || p.typ != "48465300-0000-11aa-aa11-00306543ecac" || p.name != "disk image" ||
			p.off != foreignStart*512 || p.size != (foreignEnd-foreignStart+1)*512 {
			t.Fatalf("partition %+v", *p)
		}
	}
	t.Run("hdiutil's table", func(t *testing.T) { check(t, foreignGPT(t)) })
	t.Run("a damaged primary header falls back to the backup", func(t *testing.T) {
		img := foreignGPT(t)
		img[512+40] ^= 1 // first usable LBA: the header CRC no longer matches
		check(t, img)
	})
	t.Run("a damaged primary entry array falls back to the backup", func(t *testing.T) {
		img := foreignGPT(t)
		img[1024+60] ^= 1 // in the partition name
		check(t, img)
	})
	t.Run("both copies damaged: no partitions", func(t *testing.T) {
		img := foreignGPT(t)
		img[512+40] ^= 1
		img[len(img)-512+40] ^= 1
		if _, err := readGPT(&ramDisk{img}); err == nil {
			t.Fatal("damaged GPT accepted")
		}
	})
	t.Run("a disk without a GPT has no partitions", func(t *testing.T) {
		if _, err := readGPT(&ramDisk{make([]byte, 1<<20)}); err == nil {
			t.Fatal("blank disk has a GPT")
		}
	})
	t.Run("partition I/O stays inside the partition", func(t *testing.T) {
		img := foreignGPT(t)
		parts, _ := readGPT(&ramDisk{img})
		p := parts[0]
		if err := p.WriteAt([]byte("cookie"), 0); err != nil || !bytes.Equal(img[foreignStart*512:][:6], []byte("cookie")) {
			t.Fatalf("write at 0: %v", err)
		}
		if p.ReadAt(make([]byte, 512), p.size) == nil || p.WriteAt(make([]byte, 1024), p.size-512) == nil || p.ReadAt(make([]byte, 1), -1) == nil {
			t.Fatal("access beyond the partition allowed")
		}
	})
}

// rootTestKernel is a kernel without the shim (page cache in Go memory).
func rootTestKernel(t *testing.T) *Kernel {
	k := &Kernel{fs: newVFS(), procs: map[int]*Process{}, fdChange: make(chan struct{}), mountAt: map[mkey]*mount{}, log: io.Discard}
	k.rootMnt = &mount{fstype: "rootfs", source: "rootfs", root: k.fs.root}
	var keep [][]byte
	k.pc.allocFn = func() (uintptr, uintptr) {
		b := make([]byte, pageSize)
		keep = append(keep, b)
		p := uintptr(unsafe.Pointer(&b[0]))
		return p, p
	}
	k.pc.freeFn = func(uintptr) {}
	t.Cleanup(func() { _ = keep })
	return k
}

// TestMountRoot boots root=PARTUUID=... from an ext4 file system written
// by mke2fs into the partition of hdiutil's GPT disk.
func TestMountRoot(t *testing.T) {
	src := t.TempDir()
	os.MkdirAll(filepath.Join(src, "dev"), 0o755)
	os.MkdirAll(filepath.Join(src, "etc"), 0o755)
	os.WriteFile(filepath.Join(src, "etc/hostname"), []byte("cookie\n"), 0o644)
	fsimg := mkfsExt4(t, 4096, "16344k", "-d", src)
	fsb, err := os.ReadFile(fsimg)
	if err != nil {
		t.Fatal(err)
	}
	disk := foreignGPT(t)
	if int64(len(fsb)) > (foreignEnd-foreignStart+1)*512 {
		t.Fatalf("file system %d bytes does not fit", len(fsb))
	}
	copy(disk[foreignStart*512:], fsb)
	k := rootTestKernel(t)
	k.AddDisk(&ramDisk{disk}, DiskInfo{})
	if err := k.MountRoot("PARTUUID="+strings.ToUpper(foreignUUID), "ext4", false); err != nil {
		t.Fatalf("MountRoot: %v", err)
	}
	m := k.initRoot
	if m == nil || m.source != "/dev/vda1" || m.flags&msRdonly == 0 {
		t.Fatalf("root mount %+v", m)
	}
	etc := k.dirChild(m.root, "etc")
	host := k.dirChild(etc, "hostname")
	if b, e := k.readAt(host, 0, 100); e < 0 || string(b) != "cookie\n" {
		t.Fatalf("/etc/hostname: %q %d", b, e)
	}
	devm := k.mountAt[mkey{m, k.dirChild(m.root, "dev")}]
	if devm == nil || devm.fstype != "devtmpfs" || devm.root.ents["vda"] == nil || devm.root.ents["vda1"] == nil {
		t.Fatalf("devtmpfs on /dev: %+v", devm)
	}
	if r := devm.root.ents["vda1"].rdev; r != 254<<8|1 {
		t.Fatalf("vda1 rdev %#x", r)
	}
	whole, _, _ := k.BlockByName("vda")
	if !k.blockBusy(whole) {
		t.Fatal("the whole disk is not busy while its partition is mounted")
	}
	if !strings.Contains(procPartitions(k, nil), " 254        1      16344 vda1") {
		t.Fatalf("/proc/partitions:\n%s", procPartitions(k, nil))
	}
	if err := k.MountRoot("vda1", "ext4", false); err == nil {
		t.Fatal("second root mount accepted")
	}
	if _, _, ok := k.BlockByName("PARTUUID=00000000-0000-0000-0000-000000000000"); ok {
		t.Fatal("unknown PARTUUID found")
	}
	if err := m.ext.unmount(); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(fsimg, disk[foreignStart*512:][:len(fsb)], 0o644)
	if out, err := exec.Command(e2tool(t, "e2fsck"), "-fn", fsimg).CombinedOutput(); err != nil {
		t.Fatalf("e2fsck after a read-only root mount: %v\n%s", err, out)
	}
}

// A boot without root=: one arm64 root partition is found, two are not
// chosen between.
func TestFindRoot(t *testing.T) {
	k := &Kernel{} // not New: its goroutines need the shim
	add := func(name, typ, uuid string) {
		k.blocks = append(k.blocks, &blockDev{name: name, part: &partition{typ: typ, uuid: uuid}})
	}
	k.blocks = append(k.blocks, &blockDev{name: "vda"})
	add("vda1", "c12a7328-f81f-11d2-ba4b-00a0c93ec93b", "1")
	if r, err := k.FindRoot(); err == nil {
		t.Fatal("found", r)
	}
	add("vda2", rootType, "2")
	if r, err := k.FindRoot(); err != nil || r != "PARTUUID=2" {
		t.Fatal(r, err)
	}
	add("vdb2", rootType, "3")
	if _, err := k.FindRoot(); err == nil || !strings.Contains(err.Error(), "vda2, vdb2") {
		t.Fatal(err)
	}
}

// Reads of a block device touch whole sectors inside the device only, and
// give exactly the bytes asked for.
func TestBlkRange(t *testing.T) {
	const size = 5 * sectorSize
	disk := make([]byte, size)
	for i := range disk {
		disk[i] = byte(i * 7 / 3)
	}
	for off := int64(-1); off < size+3; off++ {
		for _, n := range []int64{-1, 0, 1, 2, 511, 512, 513, 1500, size, 1 << 40, 1<<63 - 1} {
			first, length, skip, count := blkRange(size, off, n)
			want := int64(0)
			if off >= 0 && off < size && n > 0 {
				want = min(n, size-off)
			}
			if count != want {
				t.Fatalf("off=%d n=%d: %d bytes, want %d", off, n, count, want)
			}
			if count == 0 {
				continue
			}
			if first%sectorSize != 0 || length%sectorSize != 0 || first < 0 || first+int64(length) > size ||
				!bytes.Equal(disk[first:][:length][skip:skip+count], disk[off:off+count]) {
				t.Fatalf("off=%d n=%d: sectors at %d+%d, skip %d", off, n, first, length, skip)
			}
		}
	}
	if _, length, _, count := blkRange(1<<40, 1, 1<<30); length != blkReadChunk+sectorSize || count != blkReadChunk {
		t.Fatal("one chunk:", length, count)
	}
}
