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
	"unsafe"
)

// The volumes are made by newfs_msdos and checked by fsck_msdos (macOS), so
// the driver is not checked against itself. Linux's own vfat is compared in
// scripts/test-m08.sh (tests/m08/vfat).

func fatTool(t *testing.T, name string) string {
	p := "/sbin/" + name
	if !fileExists(p) {
		t.Skipf("%s not installed: vfat host test skipped", name)
	}
	return p
}

func mkfsFat(t *testing.T, bits, mb, spc int) string {
	img := filepath.Join(t.TempDir(), "fat.img")
	if err := os.WriteFile(img, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(img, int64(mb)<<20); err != nil {
		t.Fatal(err)
	}
	fatTool(t, "newfs_msdos")
	out, err := exec.Command("../../scripts/mkfat.sh", img, "-F", fmt.Sprint(bits), "-c", fmt.Sprint(spc), "-S", "512",
		"-s", fmt.Sprint(mb*2048), "-h", "16", "-u", "63", "-o", "0", "-v", "COOKIE").CombinedOutput()
	if err != nil {
		t.Fatalf("newfs_msdos: %v\n%s", err, out)
	}
	return img
}

func fsckFat(t *testing.T, img string) {
	t.Helper()
	if out, err := exec.Command(fatTool(t, "fsck_msdos"), "-n", img).CombinedOutput(); err != nil {
		t.Fatalf("fsck_msdos: %v\n%s", err, out)
	}
}

type fatHarness struct {
	*ext4Harness
	fat *fatFS
	th  *Thread
}

func mountFatTest(t *testing.T, dev BlockDevice, opts string, log io.Writer) *fatHarness {
	t.Helper()
	return mountFatAs(t, "vfat", dev, opts, log)
}

func mountFatAs(t *testing.T, fstype string, dev BlockDevice, opts string, log io.Writer) *fatHarness {
	t.Helper()
	h := &fatHarness{ext4Harness: &ext4Harness{t: t}}
	h.k = &Kernel{fs: newVFS(), procs: map[int]*Process{}, fdChange: make(chan struct{}), mountAt: map[mkey]*mount{}, log: log}
	h.k.pc.allocFn = func() (uintptr, uintptr) {
		b := make([]byte, pageSize)
		h.keep = append(h.keep, b)
		p := uintptr(unsafe.Pointer(&b[0]))
		return p, p
	}
	h.k.pc.freeFn = func(uintptr) {}
	h.p = &Process{fds: newFDTable(), fsState: &fsState{umask: 022}}
	parse, mountIt := parseFatOptions, h.k.mountFat
	if fstype == "exfat" {
		parse, mountIt = parseExfatOptions, h.k.mountExfat
	}
	o, err := parse(opts, h.p)
	if err != nil {
		t.Fatal(err)
	}
	fs, root, err := mountIt(dev, 1, false, o)
	if err != nil {
		t.Fatalf("mount: %v", err)
	}
	root.parent = root
	h.fat, h.root = fs, root
	h.m = &mount{fstype: fstype, root: root, ext: &fs.volume}
	h.k.mounts = []*mount{h.m}
	h.th = h.thread()
	h.k.dirLoad(root)
	return h
}

func openFat(t *testing.T, img string) *fatHarness {
	f, err := os.OpenFile(img, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	return mountFatTest(t, fileDev{f}, "", io.Discard)
}

func (h *fatHarness) umount() {
	h.t.Helper()
	if err := h.fat.unmount(); err != nil {
		h.t.Fatalf("unmount: %v", err)
	}
}

// at resolves path; make creates a file (or, with a trailing '/', a
// directory) through the same lookup a syscall uses.
func (h *fatHarness) at(path string) *inode {
	r, e := h.k.lookupLocked(h.th, lookupReq{dirfd: atFDCWD, path: path})
	if e != 0 {
		return nil
	}
	return r.ino
}

func (h *fatHarness) make(path string, data []byte) (*inode, int64) {
	r, e := h.k.parentPathNew(h.th, atFDCWD, strings.TrimSuffix(path, "/"))
	if e != 0 {
		return nil, e
	}
	if r.ino != nil {
		return nil, -EEXIST
	}
	mode := uint32(sIFREG | 0644)
	if strings.HasSuffix(path, "/") {
		mode = sIFDIR | 0755
	}
	i, e := h.k.newChildLocked(&Thread{p: h.p, cred: h.p.cred}, r.pmnt, r.parent, r.last, mode)
	if e == 0 && len(data) > 0 {
		e = h.k.writeAt(i, 0, data)
	}
	return i, e
}

func (h *fatHarness) must(path string, data []byte) *inode {
	h.t.Helper()
	i, e := h.make(path, data)
	if e != 0 {
		h.t.Fatalf("create %s: %d", path, e)
	}
	return i
}

func (h *fatHarness) mv(a, b string) int64 {
	return h.k.renameLocked(h.th, atFDCWD, a, atFDCWD, b, 0)
}
func (h *fatHarness) rm(p string, flags int) int64 {
	return h.k.unlinkLocked(h.th, atFDCWD, p, flags)
}

func TestVfatRoundTrip(t *testing.T) {
	for _, c := range []struct{ bits, mb, spc int }{{12, 4, 4}, {16, 32, 4}, {32, 64, 1}, {32, 300, 8}} {
		t.Run(fmt.Sprintf("fat%d-%dK", c.bits, c.spc/2), func(t *testing.T) {
			img := mkfsFat(t, c.bits, c.mb, c.spc)
			if h := openFat(t, img); h.fat.bits != c.bits {
				t.Fatalf("FAT%d seen", h.fat.bits)
			} else {
				h.umount()
			}
			fatRoundTrip(t, img, openFat, fsckFat)
		})
	}
}

func fatRoundTrip(t *testing.T, img string, open func(*testing.T, string) *fatHarness, fsck func(*testing.T, string)) {
	h := open(t, img)
	used := func() uint32 { return h.fat.free + uint32(len(h.root.x.fat.chain)) } // (the root keeps what it has grown by)
	free := used()
	want := map[string][]byte{}
	h.must("/EFI/", nil)
	h.must("/EFI/a long directory name/", nil)
	for n := range 150 { // the directory grows by several clusters
		p := fmt.Sprintf("/EFI/a long directory name/entry number %03d.data", n)
		want[p] = pattern(n*61%7000, n)
		h.must(p, want[p])
	}
	want["/EFI/UPPER.TXT"] = []byte("short name only")
	want["/EFI/çok uzun bir ad 😀.txt"] = []byte("unicode")
	want["/big"] = pattern(1500000, 3)
	for _, p := range []string{"/EFI/UPPER.TXT", "/EFI/çok uzun bir ad 😀.txt", "/big"} {
		h.must(p, want[p])
	}
	a, b := h.must("/frag-a", nil), h.must("/frag-b", nil)
	var fa, fb []byte
	for n := range 40 { // interleaved: fragmented chains
		x := pattern(3000, n)
		h.k.writeAt(a, int64(len(fa)), x)
		h.k.writeAt(b, int64(len(fb)), x[:1500])
		fa, fb = append(fa, x...), append(fb, x[:1500]...)
	}
	want["/frag-b"] = fb
	h.k.setSize(a, 50001)
	h.k.setSize(a, 90000) // shrink, then grow: zeros, not old bytes
	want["/frag-a"] = append(append([]byte(nil), fa[:50001]...), make([]byte, 90000-50001)...)
	sp := h.must("/sparse", nil)
	h.k.writeAt(sp, 20000, []byte("end")) // a gap reads as zero
	want["/sparse"] = append(make([]byte, 20000), "end"...)
	for n := 0; n < 150; n += 3 {
		p := fmt.Sprintf("/EFI/a long directory name/entry number %03d.data", n)
		if e := h.rm(p, 0); e != 0 {
			t.Fatalf("unlink: %d", e)
		}
		delete(want, p)
	}
	if e := h.mv("/big", "/EFI/moved big file"); e != 0 {
		t.Fatalf("rename: %d", e)
	}
	want["/EFI/moved big file"] = want["/big"]
	delete(want, "/big")
	h.must("/other/", nil)
	if e := h.mv("/EFI/a long directory name", "/other/dir"); e != 0 {
		t.Fatalf("rename dir: %d", e)
	}
	for p, v := range want {
		if q := strings.Replace(p, "/EFI/a long directory name", "/other/dir", 1); q != p {
			delete(want, p)
			want[q] = v
		}
	}
	h.umount()
	fsck(t, img)

	h = open(t, img)
	for p, v := range want {
		i := h.at(p)
		if i == nil {
			t.Fatalf("%s: gone", p)
		}
		if got := h.read(i); !bytes.Equal(got, v) {
			t.Fatalf("%s: %d bytes differ from the %d written", p, len(got), len(v))
		}
	}
	if d := h.at("/other/dir"); len(d.ents) != 100 {
		t.Fatalf("%d entries", len(d.ents))
	}
	for p := range want {
		h.rm(p, 0)
	}
	for _, p := range []string{"/other/dir", "/other", "/EFI"} {
		if e := h.rm(p, atRemovedir); e != 0 {
			t.Fatalf("rmdir %s: %d", p, e)
		}
	}
	h.fat.sync()
	if used() != free {
		t.Fatalf("free clusters %d, %d before", used(), free)
	}
	h.umount()
	fsck(t, img)
}

func TestVfatNames(t *testing.T) {
	img := mkfsFat(t, 16, 32, 4)
	h := openFat(t, img)
	h.must("/Kernel.efi", []byte("k"))
	for _, p := range []string{"/KERNEL.EFI", "/kernel.efi", "/Kernel.efi...", "/kErNeL.eFi"} {
		if h.at(p) != h.root.ents["Kernel.efi"] {
			t.Errorf("%s does not find Kernel.efi", p)
		}
	}
	h.must("/A long name.text", nil)
	if h.at("/ALONGN~1.TEX") == nil {
		t.Error("the 8.3 alias does not resolve")
	}
	if _, e := h.make("/KERNEL.efi", nil); e != -EEXIST {
		t.Errorf("create of an existing name in another case: %d", e)
	}
	h.must("/dots...", nil)
	if h.root.ents["dots"] == nil {
		t.Error("trailing dots were stored")
	}
	for p, want := range map[string]int64{"/a:b": -EINVAL, "/a*": -EINVAL, "/a\\b": -EINVAL, "/end ": -EINVAL, "/\xff": -EINVAL,
		"/...": -ENOENT, "/" + strings.Repeat("x", 255): 0} {
		if _, e := h.make(p, nil); e != want {
			t.Errorf("create %q: %d, want %d", p, e, want)
		}
	}
	if _, e := h.k.newChildLocked(&Thread{p: h.p, cred: h.p.cred}, h.m, h.root, "l", sIFLNK|0777); e != -EPERM {
		t.Errorf("symlink: %d", e)
	}
	for n := range 15 { // aliases past ~9
		h.must(fmt.Sprintf("/same prefix %d", n), nil)
	}
	h.must("/victim", []byte("old"))
	h.must("/new", []byte("new"))
	if e := h.mv("/new", "/VICTIM"); e != 0 { // over an existing file, any case
		t.Errorf("rename over: %d", e)
	}
	if i := h.at("/victim"); i == nil || string(h.read(i)) != "new" || h.at("/new") != nil {
		t.Error("rename over an existing file")
	}
	f := h.at("/victim")
	if h.k.chmodLocked(h.th, h.m, f, 0444); f.mode&0777 != 0755 {
		t.Errorf("chmod 444: %o (cannot be stored: ignored)", f.mode&0777)
	}
	if h.k.chmodLocked(h.th, h.m, f, 0555); f.mode&0777 != 0555 {
		t.Errorf("chmod 555: %o", f.mode&0777)
	}
	if e := h.k.chownLocked(h.th, h.m, f, 5, ^uint32(0)); e != -EPERM {
		t.Errorf("chown: %d", e)
	}
	tm := time.Date(2026, 12, 24, 11, 22, 33, 0, time.UTC)
	f.mtime = tm
	h.umount()
	fsckFat(t, img)
	h = openFat(t, img)
	f = h.at("/victim")
	if f.mode&0777 != 0555 || !f.mtime.Equal(tm.Add(-time.Second)) {
		t.Errorf("after remount: mode %o mtime %v", f.mode&0777, f.mtime)
	}
	h.umount()
}

func TestVfatFull(t *testing.T) {
	img := mkfsFat(t, 12, 4, 4)
	h := openFat(t, img)
	big := h.must("/big", nil)
	n, e := 0, int64(0)
	for chunk := pattern(65536, 1); e == 0; n++ {
		e = h.k.writeAt(big, big.x.size, chunk)
	}
	if e != -ENOSPC || h.fat.free != 0 {
		t.Fatalf("filling the volume: %d, %d free", e, h.fat.free)
	}
	if _, e := h.make("/dir/", nil); e != -ENOSPC {
		t.Errorf("mkdir on a full volume: %d", e)
	}
	if e := h.rm("/big", 0); e != 0 {
		t.Fatal(e)
	}
	h.must("/again", pattern(3<<20, 2)) // the clusters just freed
	e = 0
	for n = 0; e == 0; n++ { // the fixed root directory fills up
		_, e = h.make(fmt.Sprintf("/F%d", n), nil)
	}
	if e != -ENOSPC || n < 100 {
		t.Errorf("full root directory: %d after %d files", e, n)
	}
	h.rm("/F0", 0)
	h.must("/F0NEW", nil) // its entry is reusable
	h.umount()
	fsckFat(t, img)
}

// crashDev records writes and flushes.
type crashDev struct {
	*ramDisk
	log []crashOp
	on  bool
}

type crashOp struct {
	off int64 // -1: a flush
	b   []byte
}

func (d *crashDev) WriteAt(p []byte, off int64) error {
	if d.on {
		d.log = append(d.log, crashOp{off, append([]byte(nil), p...)})
	}
	return d.ramDisk.WriteAt(p, off)
}
func (d *crashDev) Flush() error {
	if d.on {
		d.log = append(d.log, crashOp{off: -1})
	}
	return nil
}

// A crash after any write, also with the writes since the last flush lost
// or reordered, must leave files that were not being changed intact, and a
// file replaced by rename (the way an update installs a kernel) whole: the
// old or the new one.
func TestVfatCrash(t *testing.T) { fatCrash(t, mkfsFat(t, 16, 9, 1), mountFatTest) }

func fatCrash(t *testing.T, name string, mountFatTest func(*testing.T, BlockDevice, string, io.Writer) *fatHarness) {
	img, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	d := &crashDev{ramDisk: &ramDisk{img}}
	h := mountFatTest(t, d, "", io.Discard)
	keep, old, new := pattern(70000, 1), pattern(50000, 2), pattern(60000, 3)
	h.must("/EFI/", nil)
	h.must("/EFI/keep.efi", keep)
	h.must("/EFI/slot.efi", old)
	for n := range 14 { // so that the update grows the directory
		h.must(fmt.Sprintf("/EFI/filler with a long name %d", n), []byte{byte(n)})
	}
	h.fat.sync()
	base := append([]byte(nil), d.b...)
	d.on = true
	h.must("/EFI/slot.new", new)
	h.must("/EFI/sub/", nil)
	h.must("/EFI/sub/x", []byte("x"))
	h.fat.sync()
	if e := h.mv("/EFI/slot.new", "/EFI/slot.efi"); e != 0 {
		t.Fatal(e)
	}
	h.must("/EFI/after", pattern(80000, 4)) // must not take the old slot's clusters yet
	h.fat.sync()
	h.rm("/EFI/filler with a long name 3", 0)
	h.fat.sync()

	check := func(at int, how string, b []byte) {
		h := mountFatTest(t, &ramDisk{append([]byte(nil), b...)}, "", io.Discard)
		if i := h.at("/EFI/keep.efi"); i == nil || !bytes.Equal(h.read(i), keep) {
			t.Fatalf("crash at write %d (%s): an untouched file is damaged", at, how)
		}
		i := h.at("/EFI/slot.efi")
		if i == nil {
			t.Fatalf("crash at write %d (%s): neither the old nor the new slot", at, how)
		}
		if got := h.read(i); !bytes.Equal(got, old) && !bytes.Equal(got, new) {
			t.Fatalf("crash at write %d (%s): the slot is a mix", at, how)
		}
		// The interrupted update can be run again, by a system that has read
		// nothing yet.
		h = mountFatTest(t, &ramDisk{append([]byte(nil), b...)}, "", io.Discard)
		again := pattern(90000, 5)
		if i = h.at("/EFI/slot.new"); i == nil {
			h.must("/EFI/slot.new", again)
		} else if e := h.k.truncateLocked(h.th, i, 0); e != 0 {
			t.Fatalf("crash at write %d (%s): truncate: %d", at, how, e)
		} else if e := h.k.writeAt(i, 0, again); e != 0 {
			t.Fatalf("crash at write %d (%s): write: %d", at, how, e)
		}
		if err := h.fat.sync(); err != nil {
			t.Fatalf("crash at write %d (%s): sync: %v", at, how, err)
		}
		if e := h.mv("/EFI/slot.new", "/EFI/slot.efi"); e != 0 {
			t.Fatalf("crash at write %d (%s): rename: %d", at, how, e)
		}
		h.umount()
		h = mountFatTest(t, &ramDisk{h.fat.dev.(*ramDisk).b}, "", io.Discard)
		if !bytes.Equal(h.read(h.at("/EFI/slot.efi")), again) || !bytes.Equal(h.read(h.at("/EFI/keep.efi")), keep) || h.at("/EFI/slot.new") != nil || h.fat.errs != 0 {
			t.Fatalf("crash at write %d (%s): the second update went wrong", at, how)
		}
	}
	durable := append([]byte(nil), base...)
	var since []crashOp
	points := 0
	for n, op := range d.log {
		if op.off < 0 {
			for _, o := range since {
				copy(durable[o.off:], o.b)
			}
			since = nil
			check(n, "at the flush", durable)
			continue
		}
		since = append(since, op)
		points++
		b := append([]byte(nil), durable...)
		for _, o := range since {
			copy(b[o.off:], o.b)
		}
		check(n, "all writes so far", b)
		b = append([]byte(nil), durable...)
		copy(b[op.off:], op.b)
		check(n, "only this write since the flush", b)
	}
	if points < 12 {
		t.Fatalf("only %d writes", points)
	}
	t.Logf("%d crash points", points)
}

func TestVfatBadImages(t *testing.T) {
	good, err := os.ReadFile(mkfsFat(t, 16, 9, 1))
	if err != nil {
		t.Fatal(err)
	}
	h := mountFatTest(t, &ramDisk{good}, "", io.Discard)
	f := h.must("/f", pattern(5000, 1))
	h.must("/ok", pattern(700, 2))
	h.umount()
	first := f.x.fat.chain[0]

	// A cyclic chain: an error and a read-only volume, not a loop.
	bad := append([]byte(nil), good...)
	fat := int(le16(bad[14:])) * 512
	bad[fat+int(first)*2], bad[fat+int(first)*2+1] = byte(first), byte(first>>8)
	var log bytes.Buffer
	h = mountFatTest(t, &ramDisk{bad}, "", &log)
	if _, e := h.k.readAt(h.at("/f"), 0, 5000); e != -EIO {
		t.Errorf("cyclic chain: %d", e)
	}
	if !h.fat.readOnly || !strings.Contains(log.String(), "FAT-fs error") {
		t.Errorf("no error reported: %q", log.String())
	}
	if i := h.at("/ok"); !bytes.Equal(h.read(i), pattern(700, 2)) {
		t.Error("another file is not readable")
	}
	// Boot sectors that must be refused, and random damage that must not
	// crash the kernel.
	for off, v := range map[int]byte{11: 1, 13: 3, 14: 0, 16: 0, 21: 0x12} {
		b := append([]byte(nil), good...)
		b[off] = v
		if off == 14 {
			b[15] = 0
		}
		k := &Kernel{fs: newVFS(), log: io.Discard}
		if _, _, err := k.mountFat(&ramDisk{b}, 1, false, fatOptions{}); !errors.Is(err, errFat) {
			t.Errorf("boot sector byte %d = %#x: %v", off, v, err)
		}
	}
	seed := uint32(1)
	for range 400 {
		b := append([]byte(nil), good...)
		for range 6 {
			seed = seed*1664525 + 1013904223
			b[seed>>8%uint32(h.fat.data+40)*512%uint32(len(b))+seed%512] = byte(seed >> 16)
		}
		k := &Kernel{fs: newVFS(), log: io.Discard}
		if _, _, err := k.mountFat(&ramDisk{append([]byte(nil), b...)}, 1, true, fatOptions{}); err != nil {
			continue
		}
		h := mountFatTest(t, &ramDisk{b}, "", io.Discard)
		for _, i := range h.root.ents {
			if i.isDir() {
				h.k.dirLoad(i)
			} else {
				h.k.readAt(i, 0, 1<<20)
			}
		}
		h.make("/created", pattern(3000, 1))
		h.rm("/f", 0)
		h.fat.sync()
	}
}

// RENAME_EXCHANGE of a directory and a file between directories survives a
// remount, on ext4 and on vfat.
func TestRenameExchangeOnDisk(t *testing.T) {
	run := func(t *testing.T, h *ext4Harness, img string, remount func() *ext4Harness, check func()) {
		a := h.create(h.root, "a", sIFDIR|0755, nil)
		h.create(h.root, "b", sIFDIR|0755, nil)
		d := h.create(a, "x", sIFDIR|0755, nil)
		h.create(d, "in", sIFREG|0644, []byte("inside"))
		h.create(h.root.ents["b"], "y", sIFREG|0644, []byte("file"))
		h.k.syncAll()
		if e := h.k.renameLocked(h.thread(), atFDCWD, "/a/x", atFDCWD, "/b/y", renameExchange); e != 0 {
			t.Fatalf("exchange: %d", e)
		}
		if err := h.m.ext.unmount(); err != nil {
			t.Fatal(err)
		}
		check()
		h = remount()
		if f := h.dir("a").ents["x"]; f == nil || string(h.read(f)) != "file" || h.dir("a").nlink != 2 {
			t.Error("a/x is not the file")
		}
		if f := h.dir("b", "y").ents["in"]; f == nil || string(h.read(f)) != "inside" || h.dir("b").nlink != 3 {
			t.Error("b/y is not the directory")
		}
	}
	t.Run("ext4", func(t *testing.T) {
		img := mkfsExt4(t, 4096, "32M")
		h := mountTest(t, img)
		h.k.mounts = []*mount{h.m}
		run(t, h, img, func() *ext4Harness { return mountTest(t, img) }, func() { fsck(t, img) })
	})
	t.Run("vfat", func(t *testing.T) {
		img := mkfsFat(t, 32, 64, 1)
		run(t, openFat(t, img).ext4Harness, img, func() *ext4Harness { return openFat(t, img).ext4Harness }, func() { fsckFat(t, img) })
	})
}
