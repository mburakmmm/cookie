package linux

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The volumes are made and checked by macOS (newfs_exfat, fsck_exfat);
// Linux's own exfat is compared in scripts/fsdiff.sh.

func mkfsExfat(t *testing.T, mb, sector, spc int) string {
	fatTool(t, "newfs_exfat")
	img := filepath.Join(t.TempDir(), "exfat.img")
	if err := os.WriteFile(img, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(img, int64(mb)<<20); err != nil {
		t.Fatal(err)
	}
	c := exec.Command("../../scripts/mkfat.sh", img, "-S", fmt.Sprint(sector), "-c", fmt.Sprint(spc), "-v", "COOKIE")
	c.Env = append(os.Environ(), "TOOL=newfs_exfat")
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("newfs_exfat: %v\n%s", err, out)
	}
	return img
}

func fsckExfat(t *testing.T, img string) {
	t.Helper()
	fatTool(t, "fsck_exfat")
	c := exec.Command("../../scripts/mkfat.sh", img, "-n")
	c.Env = append(os.Environ(), "TOOL=fsck_exfat", "MKFAT_ATTACH=1") // (it takes only disks)
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("fsck_exfat: %v\n%s", err, out)
	}
}

func mountExfatTest(t *testing.T, dev BlockDevice, opts string, log io.Writer) *fatHarness {
	return mountFatAs(t, "exfat", dev, opts, log)
}

func openExfat(t *testing.T, img string) *fatHarness {
	f, err := os.OpenFile(img, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return mountExfatTest(t, fileDev{f}, "", io.Discard)
}

func TestExfatRoundTrip(t *testing.T) {
	for _, c := range []struct{ mb, sector, spc int }{{16, 512, 1}, {64, 512, 8}, {300, 512, 64}} {
		t.Run(fmt.Sprintf("%dM-%d", c.mb, c.sector*c.spc), func(t *testing.T) {
			t.Parallel()
			img := mkfsExfat(t, c.mb, c.sector, c.spc)
			fatRoundTrip(t, img, openExfat, fsckExfat)
		})
	}
}

func TestExfatCrash(t *testing.T) { fatCrash(t, mkfsExfat(t, 9, 512, 1), mountExfatTest) }

func TestExfatNames(t *testing.T) {
	img := mkfsExfat(t, 32, 512, 8)
	h := openExfat(t, img)
	h.must("/Çok Uzun İsim ß.efi", []byte("k"))
	for _, p := range []string{"/çok uzun İsim ß.EFI", "/ÇOK UZUN İSIM ß.efi..."} {
		if h.at(p) != h.root.ents["Çok Uzun İsim ß.efi"] {
			t.Errorf("%s does not find the file", p)
		}
	}
	if h.at("/ÇOKUZU~1.EFI") != nil {
		t.Error("there are no 8.3 names here")
	}
	if _, e := h.make("/çok uzun İsim ß.efi", nil); e != -EEXIST {
		t.Errorf("create of an existing name in another case: %d", e)
	}
	for p, want := range map[string]int64{"/a:b": -EINVAL, "/a*": -EINVAL, "/a\\b": -EINVAL, "/a\x01": -EINVAL, "/\xff": -EOVERFLOW,
		"/...": -ENOENT, "/" + strings.Repeat("ş", 255): 0, "/" + strings.Repeat("y", 256): -ENAMETOOLONG, "/😀": 0} {
		if len(p) > 700 { // (longer than the kernel takes)
			continue
		}
		if _, e := h.make(p, nil); e != want && !(e == -ENAMETOOLONG && len(p) > 256) {
			t.Errorf("create %q: %d, want %d", p, e, want)
		}
	}
	if _, e := h.k.newChildLocked(&Thread{p: h.p, cred: h.p.cred}, h.m, h.root, "l", sIFLNK|0777); e != -EPERM {
		t.Errorf("symlink: %d", e)
	}
	f := h.at("/Çok Uzun İsim ß.efi")
	if e := h.mv("/Çok Uzun İsim ß.efi", "/ÇOK uzun İsim ß.efi"); e != 0 || h.root.ents["Çok Uzun İsim ß.efi"] != f { // (as on Linux)
		t.Errorf("only the case changes: %d", e)
	}
	h.k.chmodLocked(h.th, h.m, f, 0555)
	tm := time.Date(2026, 12, 24, 11, 22, 33, 456e6, time.UTC)
	f.mtime, f.atime = tm, tm
	h.umount()
	fsckExfat(t, img)
	h = openExfat(t, img)
	f = h.at("/çok uzun İsim ß.efi")
	if f == nil {
		t.Fatal("gone")
	}
	if at, mt := h.fat.times(f.atime, f.mtime); f.mode&0777 != 0555 || !mt.Equal(tm.Add(-6e6)) || !at.Equal(tm.Truncate(2*time.Second)) {
		t.Errorf("after remount: mode %o, times %v and %v", f.mode&0777, at, mt)
	}
	h.umount()
}

// TestExfatGaps: what was never written reads as zeros although the disk
// holds something else there, whatever is written around it.
func TestExfatGaps(t *testing.T) {
	name := mkfsExfat(t, 16, 512, 8)
	img, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	h := mountExfatTest(t, &ramDisk{img}, "", io.Discard)
	h.must("/old", bytes.Repeat([]byte{0xAA}, 12<<20))
	h.fat.sync()
	h.rm("/old", 0)
	h.umount()
	h = mountExfatTest(t, &ramDisk{img}, "", io.Discard)
	want := map[string][]byte{}
	put := func(p string, off int64, b []byte) {
		i := h.at(p)
		if i == nil {
			i = h.must(p, nil)
		}
		if e := h.k.writeAt(i, off, b); e != 0 {
			t.Fatal(e)
		}
		w := want[p]
		if n := int(off) + len(b); n > len(w) {
			w = append(w, make([]byte, n-len(w))...)
		}
		copy(w[off:], b)
		want[p] = w
	}
	size := func(p string, n int) {
		if e := h.k.setSize(h.at(p), int64(n)); e != 0 {
			t.Fatal(e)
		}
		if w := want[p]; n < len(w) {
			want[p] = w[:n:n]
		} else {
			want[p] = append(w, make([]byte, n-len(w))...)
		}
	}
	check := func(when string) {
		t.Helper()
		for p, w := range want {
			if got := h.read(h.at(p)); !bytes.Equal(got, w) {
				t.Fatalf("%s: %s is not what was written", when, p)
			}
		}
	}
	for round := range 3 {
		put("/a", int64(700000+round*100000), []byte("far away"))
		put("/b", 0, []byte("start"))
		size("/b", 300000+round*5000)
		put("/c", int64(round)*9000, pattern(5000, round))
		check("before the sync")
		h.fat.sync()
		put("/b", 123456, []byte("middle"))
		size("/a", 650001)
		size("/a", 700000)
		check("after the sync")
		if free := h.fat.free; round == 1 {
			size("/huge", 0+func() int { h.must("/huge", nil); return 4 << 20 }())
			if h.fat.sync(); h.fat.free != free-1024 {
				t.Errorf("4 MB of nothing take %d clusters", free-h.fat.free)
			}
		}
		h.umount()
		os.WriteFile(name, img, 0o600)
		fsckExfat(t, name)
		h = mountExfatTest(t, &ramDisk{img}, "", io.Discard)
		check("after a remount")
	}
}

func TestExfatFull(t *testing.T) {
	img := mkfsExfat(t, 8, 512, 8)
	h := openExfat(t, img)
	big, e := h.must("/big", nil), int64(0)
	for chunk := pattern(65536, 1); e == 0; {
		e = h.k.writeAt(big, big.x.size, chunk)
	}
	if e != -ENOSPC || h.fat.free != 0 {
		t.Fatalf("filling the volume: %d, %d free", e, h.fat.free)
	}
	if _, e := h.make("/dir/", nil); e != -ENOSPC {
		t.Errorf("mkdir on a full volume: %d", e)
	}
	if e := h.k.setSize(big, h.fat.maxSize); e != -ENOSPC {
		t.Errorf("growing on a full volume: %d", e)
	}
	h.umount()
	fsckExfat(t, img)
	h = openExfat(t, img)
	h.rm("/big", 0)
	h.must("/again", pattern(3<<20, 2)) // the clusters just freed
	h.umount()
	fsckExfat(t, img)
}

func TestExfatBadImages(t *testing.T) {
	good, err := os.ReadFile(mkfsExfat(t, 9, 512, 1))
	if err != nil {
		t.Fatal(err)
	}
	h := mountExfatTest(t, &ramDisk{good}, "", io.Discard)
	h.must("/f", pattern(5000, 1))
	h.must("/dir/", nil)
	h.must("/dir/ok", pattern(700, 2))
	h.umount()
	mount := func(b []byte, ro bool) error {
		_, _, err := (&Kernel{fs: newVFS(), log: io.Discard}).mountExfat(&ramDisk{b}, 1, ro, fatOptions{})
		return err
	}
	for _, off := range []int{3, 20, 80, 88, 92, 96, 105, 108, 109, 110, 510, 700, 11 * 512} {
		b := append([]byte(nil), good...)
		b[off] ^= 0x15
		if err := mount(b, false); !errors.Is(err, errFat) {
			t.Errorf("byte %d of the boot region: %v", off, err)
		}
	}
	seed, mounted := uint32(1), 0
	next := func(n uint32) uint32 { seed = seed*1664525 + 1013904223; return seed >> 7 % n }
	meta := (h.fat.data + 200) * 512
	for range 600 {
		b := append([]byte(nil), good...)
		for range 1 + next(8) {
			b[6144+next(meta-6144)] = byte(next(256)) // (not the boot region: its checksum catches it)
		}
		if mount(append([]byte(nil), b...), true) != nil {
			continue
		}
		mounted++
		h := mountExfatTest(t, &ramDisk{b}, "", io.Discard)
		for _, i := range h.root.ents {
			if i.isDir() {
				h.k.dirLoad(i)
			} else {
				h.k.readAt(i, 0, 1<<20)
			}
		}
		h.make("/created", pattern(3000, 1))
		h.make("/dir/created", pattern(3000, 1))
		h.rm("/f", 0)
		h.mv("/dir/ok", "/ok")
		h.fat.sync()
	}
	if mounted < 100 {
		t.Errorf("only %d damaged volumes were mounted", mounted)
	}
}
