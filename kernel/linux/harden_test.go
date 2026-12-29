package linux

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// M08H regressions (docs/m08h/REPORT.md).

// Unlinking on a read-only efivarfs must not reach the firmware.
func TestEfivarfsReadOnlyUnlink(t *testing.T) {
	k, m, root := efiTestKernel(t)
	root.parent = root
	mm := k.mounts[len(k.mounts)-1]
	th := &Thread{p: &Process{fds: newFDTable(), root: root, cwd: root, rootM: mm, cwdM: mm}}
	const f = "/Boot0000-8be4df61-93ca-11d2-aa0d-00e098032b8c"
	n := len(m.vars)
	mm.flags |= msRdonly
	if e := k.unlinkLocked(th, atFDCWD, f, 0); e != -EROFS || len(m.vars) != n {
		t.Fatalf("read-only: %d, %d of %d variables left", e, len(m.vars), n)
	}
	if e := k.unlinkLocked(th, atFDCWD, "/none", 0); e != -EROFS {
		t.Fatalf("read-only, no such file: %d", e)
	}
	mm.flags &^= msRdonly
	if e := k.unlinkLocked(th, atFDCWD, f, 0); e != 0 || len(m.vars) != n-1 {
		t.Fatalf("read-write: %d, %d of %d variables left", e, len(m.vars), n)
	}
}

// onFS runs f on a fresh tmpfs, ext4 and vfat; check unmounts and runs fsck.
func onFS(t *testing.T, f func(t *testing.T, h *ext4Harness)) {
	t.Run("tmpfs", func(t *testing.T) {
		h := mountTest(t, mkfsExt4(t, 4096, "32M"))
		h.root = h.k.fs.newInode(sIFDIR|0755, 0, 0)
		h.root.parent = h.root
		h.m = &mount{fstype: "tmpfs", root: h.root}
		h.k.mounts = []*mount{h.m}
		f(t, h)
	})
	t.Run("ext4", func(t *testing.T) {
		img := mkfsExt4(t, 4096, "32M")
		h := mountTest(t, img)
		h.k.mounts = []*mount{h.m}
		f(t, h)
		if err := h.m.ext.unmount(); err != nil {
			t.Fatal(err)
		}
		fsck(t, img)
	})
	t.Run("vfat", func(t *testing.T) {
		img := mkfsFat(t, 32, 64, 1)
		h := openFat(t, img)
		f(t, h.ext4Harness)
		h.umount()
		fsckFat(t, img)
	})
}

func TestRenameAncestor(t *testing.T) {
	onFS(t, func(t *testing.T, h *ext4Harness) {
		a := h.create(h.root, "a", sIFDIR|0755, nil)
		b := h.create(a, "b", sIFDIR|0755, nil)
		c := h.create(b, "c", sIFDIR|0755, nil)
		h.create(b, "file", sIFREG|0644, []byte("x"))
		h.create(h.root, "side", sIFDIR|0755, nil)
		th := h.thread()
		for _, x := range []struct {
			from, to string
			flags    int
			want     int64
		}{
			{"/a/b/c", "/a", renameExchange, -EINVAL},
			{"/a", "/a/b/c", renameExchange, -EINVAL},
			{"/a/b/file", "/a", renameExchange, -EINVAL},
			{"/a", "/a/b/file", renameExchange, -EINVAL},
			{"/a/b", "/a", renameExchange, -EINVAL},
			{"/a", "/a/b/new", 0, -EINVAL},
			{"/a/b/c", "/a", 0, -ENOTEMPTY},
			{"/a/b/file", "/a", 0, -ENOTEMPTY},
			{"/a/b/c", "/a", renameNoreplace, -EEXIST},
			{"/a/b/c", "/a/b/c", renameExchange, 0},
			{"/a/b/c", "/side", renameExchange, 0},
		} {
			if e := h.k.renameLocked(th, atFDCWD, x.from, atFDCWD, x.to, x.flags); e != x.want {
				t.Errorf("rename %s %s flags %d: %d, want %d", x.from, x.to, x.flags, e, x.want)
			}
		}
		if c.parent != h.root || h.dir("a", "b").ents["c"] == nil || h.dir("a", "b").ents["file"] == nil {
			t.Error("the tree changed")
		}
	})
}

// A directory's ".." changes with its parent: moving it needs write
// permission on the directory itself.
func TestRenameDirPermission(t *testing.T) {
	h := mountTest(t, mkfsExt4(t, 4096, "32M"))
	h.k.mounts = []*mount{h.m}
	a, b := h.create(h.root, "a", sIFDIR|0777, nil), h.create(h.root, "b", sIFDIR|0777, nil)
	h.create(a, "d", sIFDIR|0555, nil).uid = 5
	h.create(b, "f", sIFREG|0644, nil)
	th := h.thread()
	th.cred = Cred{UID: 5, EUID: 5, FSUID: 5}
	for _, x := range []struct {
		from, to string
		flags    int
		want     int64
	}{{"/a/d", "/b/d", 0, -EACCES}, {"/a/d", "/b/f", renameExchange, -EACCES}, {"/b/f", "/a/d", renameExchange, -EACCES}, {"/a/d", "/a/e", 0, 0}} {
		if e := h.k.renameLocked(th, atFDCWD, x.from, atFDCWD, x.to, x.flags); e != x.want {
			t.Errorf("rename %s %s: %d, want %d", x.from, x.to, e, x.want)
		}
	}
}

// write, pwrite and sendfile share writeDataLocked: no offset may panic,
// pass a limit or leave a size behind.
func TestWriteLimits(t *testing.T) {
	onFS(t, func(t *testing.T, h *ext4Harness) {
		th := h.thread()
		for i := range h.p.rlim {
			h.p.rlim[i].cur = rlimInf
		}
		data := []byte("0123456789")
		n := 0
		write := func(off int64) (int64, *inode) {
			n++
			i := h.create(h.root, fmt.Sprint("f", n), sIFREG|0644, nil)
			f := &openFile{k: h.k, kind: fileInode, ino: i, off: off, flags: oWRONLY}
			r := h.k.writeKernelBytes(th, f, data)
			if r > 0 && f.off != off+r || r <= 0 && (f.off != off || h.k.isize(i) != 0) {
				t.Errorf("write at %#x: %d, offset %#x, size %#x", off, r, f.off, h.k.isize(i))
			}
			return r, i
		}
		i0 := h.create(h.root, "probe", sIFREG|0644, nil)
		m := maxFileSize(i0)
		for _, off := range []int64{math.MaxInt64, math.MaxInt64 - 4} {
			if r, _ := write(off); r != -EINVAL {
				t.Errorf("write at %#x: %d", off, r)
			}
		}
		if r, _ := write(math.MaxInt64 - 4096); r != -EFBIG {
			t.Errorf("write near the end: %d", r)
		}
		if i0.x != nil {
			for _, off := range []int64{m, m + 1, m + 1<<20} {
				if r, _ := write(off); r != -EFBIG {
					t.Errorf("write at %#x: %d", off, r)
				}
			}
			if e := h.k.setSize(i0, m+1); e != -EFBIG || h.k.isize(i0) != 0 {
				t.Errorf("truncate to %#x: %d", m+1, e)
			}
		}
		if i0.x != nil && i0.x.isExt { // sparse: the last bytes, cut at the limit
			r, i := write(m - 4)
			if r != 4 || h.k.isize(i) != m {
				t.Errorf("write at the limit: %d, size %#x", r, h.k.isize(i))
			}
		}
		h.p.rlim[rlimFSIZE].cur = 5
		if r, i := write(0); r != 5 || h.k.isize(i) != 5 {
			t.Errorf("RLIMIT_FSIZE 5: %d", r)
		}
		if i0.x != nil {
			i0.x.fs.readOnly = true
			f := &openFile{k: h.k, kind: fileInode, ino: i0, flags: oWRONLY}
			if r := h.k.writeKernelBytes(th, f, data); r != -EROFS {
				t.Errorf("read-only volume: %d", r)
			}
			i0.x.fs.readOnly = false
		}
	})
}

// The largest file of a block-mapped (ext2, ext3) inode.
func TestExt2MaxFile(t *testing.T) {
	for bs, want := range map[int64]int64{1024: 17247252480, 4096: 2196873666560} {
		v := newVolume(nil, nil, 0, false)
		v.bs = bs
		if got := v.maxFile(&extInode{}); got != want {
			t.Errorf("block size %d: %d, Linux %d", bs, got, want)
		}
	}
}

// ---------------------------------------------------------------------------
// Fault injection
// ---------------------------------------------------------------------------

var errInjected = errors.New("injected I/O error")

// faultDev fails chosen requests. Requests (writes and flushes) count
// from 0 while on. A volatile write cache is modelled: disk holds what
// was flushed, a failed flush loses the cache.
type faultDev struct {
	*ramDisk
	on      bool
	n       int
	bad     func(n int, flush bool) bool
	durable []byte
	kinds   []bool // the requests seen: a flush?
}

func (d *faultDev) step(flush bool) bool {
	if !d.on {
		return false
	}
	d.kinds = append(d.kinds, flush)
	d.n++
	return d.bad != nil && d.bad(d.n-1, flush)
}

func (d *faultDev) WriteAt(p []byte, off int64) error {
	if d.step(false) {
		return errInjected
	}
	return d.ramDisk.WriteAt(p, off)
}

func (d *faultDev) Flush() error {
	if d.step(true) {
		return errInjected
	}
	copy(d.durable, d.b)
	return nil
}

type faultFS struct {
	name  string
	image []byte
	mount func(t *testing.T, d BlockDevice) *ext4Harness
	fsck  func(t *testing.T, img string)
}

func faultFSs(t *testing.T) []faultFS {
	read := func(p string) []byte {
		b, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	ext := func(t *testing.T, d BlockDevice) *ext4Harness {
		h := mountDev(t, d)
		h.k.mounts = []*mount{h.m}
		return h
	}
	fat := func(t *testing.T, d BlockDevice) *ext4Harness { return mountFatTest(t, d, "", io.Discard).ext4Harness }
	return []faultFS{
		{"ext4", read(mkfsExt4(t, 1024, "4M")), ext, func(t *testing.T, img string) { fsck(t, img) }},
		{"ext4-4k", read(mkfsExt4(t, 4096, "16M")), ext, func(t *testing.T, img string) { fsck(t, img) }}, // writeRun
		{"vfat16", read(mkfsFat(t, 16, 9, 1)), fat, fsckFat},
		{"vfat32", read(mkfsFat(t, 32, 34, 1)), fat, fsckFat},
	}
}

// faultWork is an update as a package manager or a kernel install does
// it: write a new file, fsync, rename over the old one, sync; and other
// changes around it. It stops at the first error it is told about.
func faultWork(h *ext4Harness, d *faultDev) (synced, renamed bool, err int64) {
	th := h.thread()
	wr := func(name string, b []byte) *inode {
		r, e := h.k.parentPathNew(th, atFDCWD, name)
		if e != 0 {
			err = e
			return nil
		}
		i, e := h.k.newChildLocked(&Thread{p: h.p, cred: h.p.cred}, r.pmnt, r.parent, r.last, sIFREG|0644)
		if e == 0 {
			e = h.k.writeAt(i, 0, b)
		}
		if err = e; e != 0 {
			return nil
		}
		return i
	}
	i := wr("/dir/slot.new", faultNew)
	if i == nil {
		return
	}
	if err = ext2Errno(i.x.fs.fsync(i)); err != 0 {
		return
	}
	synced = true
	if err = h.k.renameLocked(th, atFDCWD, "/dir/slot.new", atFDCWD, "/dir/slot", 0); err != 0 {
		return
	}
	if err = h.k.unlinkLocked(th, atFDCWD, "/dir/gone", 0); err != 0 {
		return
	}
	if wr("/dir/more", pattern(9000, 7)) == nil {
		return
	}
	if err = h.k.syncAll(); err != 0 {
		return
	}
	renamed = true
	return
}

var faultKeep, faultOld, faultNew = pattern(30000, 1), pattern(20000, 2), pattern(26000, 3)

// faultCheck mounts what is on the medium as after a power cut: files not
// being changed are intact, the slot is the old or the new one (the new
// one once the caller was told so), a second mount and fsck are clean.
func faultCheck(t *testing.T, fs faultFS, disk []byte, renamed bool, what string) {
	t.Helper()
	d := &ramDisk{append([]byte(nil), disk...)}
	h := fs.mount(t, d)
	get := func(name string) []byte {
		r, e := h.k.lookupLocked(h.thread(), lookupReq{dirfd: atFDCWD, path: name})
		if e != 0 {
			return nil
		}
		return h.read(r.ino)
	}
	if !bytes.Equal(get("/dir/keep"), faultKeep) {
		t.Fatalf("%s: an untouched file is damaged", what)
	}
	switch slot := get("/dir/slot"); {
	case bytes.Equal(slot, faultNew):
	case renamed:
		t.Fatalf("%s: sync succeeded, but the new slot is not on the disk", what)
	case !bytes.Equal(slot, faultOld):
		t.Fatalf("%s: the slot is neither the old nor the new one (%d bytes)", what, len(slot))
	}
}

func faultSetup(t *testing.T, fs faultFS) (*ext4Harness, *faultDev) {
	d := &faultDev{ramDisk: &ramDisk{append([]byte(nil), fs.image...)}}
	d.durable = append([]byte(nil), d.b...)
	h := fs.mount(t, d)
	dir := h.create(h.root, "dir", sIFDIR|0755, nil)
	h.create(dir, "keep", sIFREG|0644, faultKeep)
	h.create(dir, "slot", sIFREG|0644, faultOld)
	h.create(dir, "gone", sIFREG|0644, pattern(5000, 5))
	if e := h.k.syncAll(); e != 0 {
		t.Fatal(e)
	}
	d.on = true
	return h, d
}

// One request fails, at every position. Either the caller hears of it, or
// everything is on the disk; after a power cut then, what was not touched
// is intact. A volume that goes on after the error must reach a clean
// state at the next sync; one that stopped must keep saying so.
func TestFaultOnce(t *testing.T) {
	for _, fs := range faultFSs(t) {
		t.Run(fs.name, func(t *testing.T) {
			h, d := faultSetup(t, fs)
			if _, ok, e := faultWork(h, d); !ok {
				t.Fatalf("without a fault: %d", e)
			}
			total, flushes, stopped := d.n, 0, 0
			for at := range total {
				h, d := faultSetup(t, fs)
				d.bad = func(n int, _ bool) bool { return n == at }
				_, renamed, e := faultWork(h, d)
				if at >= len(d.kinds) {
					// The number of requests differs slightly from run to run.
					if e != 0 {
						t.Fatalf("no request failed, but: %d", e)
					}
					continue
				}
				what := fmt.Sprintf("request %d (flush %v) failed", at, d.kinds[at])
				if d.kinds[at] {
					flushes++
				}
				if renamed || e == 0 {
					t.Fatalf("%s: nobody was told", what)
				}
				faultCheck(t, fs, d.durable, false, what)
				v := h.m.ext
				if v.failed != nil {
					stopped++
					if e := h.k.syncAll(); e == 0 {
						t.Fatalf("%s: sync succeeds on a stopped volume", what)
					}
					i := h.dir("dir").ents["keep"]
					if err := v.fsync(i); err == nil {
						t.Fatalf("%s: fsync succeeds on a stopped volume", what)
					}
					if r := h.k.writeKernelBytes(h.thread(), &openFile{k: h.k, kind: fileInode, ino: i, flags: oWRONLY}, []byte("x")); r != -EROFS {
						t.Fatalf("%s: write to a stopped volume: %d", what, r)
					}
					v.unmount()
				} else {
					if e := h.k.syncAll(); e != 0 {
						t.Fatalf("%s: the retry failed too: %d", what, e)
					}
					if err := v.unmount(); err != nil {
						t.Fatalf("%s: unmount: %v", what, err)
					}
					img := filepath.Join(t.TempDir(), "after")
					os.WriteFile(img, d.durable, 0o644)
					fs.fsck(t, img)
				}
				if d.kinds[at] && v.failed == nil {
					t.Fatalf("%s: the volume goes on", what)
				}
			}
			if flushes < 4 {
				t.Fatalf("only %d flushes", flushes)
			}
			t.Logf("%d requests (%d flushes), %d stopped the volume", total, flushes, stopped)
		})
	}
}

// The device dies at every position: from then on every request fails.
func TestFaultDead(t *testing.T) {
	for _, fs := range faultFSs(t) {
		t.Run(fs.name, func(t *testing.T) {
			h, d := faultSetup(t, fs)
			faultWork(h, d)
			for at := range d.n {
				h, d := faultSetup(t, fs)
				d.bad = func(n int, _ bool) bool { return n >= at }
				synced, renamed, e := faultWork(h, d)
				what := fmt.Sprintf("dead from request %d", at)
				if renamed || e == 0 {
					t.Fatalf("%s: nobody was told", what)
				}
				for range 2 {
					if h.k.syncAll() == 0 {
						t.Fatalf("%s: a later sync succeeds", what)
					}
				}
				if synced { // fsync said the new file is safe
					if i := h.dir("dir").ents["slot.new"]; i == nil && h.dir("dir").ents["slot"] == nil {
						t.Fatalf("%s: lost in memory", what)
					}
				}
				h.m.ext.unmount()
				faultCheck(t, fs, d.durable, false, what)
			}
		})
	}
}

// A bad block under one file: that file's fsync fails every time, other
// files still reach the disk.
func TestFaultBadBlock(t *testing.T) {
	for _, fs := range faultFSs(t) {
		t.Run(fs.name, func(t *testing.T) {
			h, d := faultSetup(t, fs)
			dir := h.dir("dir")
			bad := h.create(dir, "bad", sIFREG|0644, pattern(3000, 8))
			d.bad = func(n int, flush bool) bool { return n == 0 && !flush }
			if err := h.m.ext.fsync(bad); err == nil {
				t.Fatal("fsync of the bad file succeeds")
			}
			d.n = 0 // the block stays bad
			h.create(dir, "good", sIFREG|0644, []byte("good"))
			if err := h.m.ext.sync(); err == nil {
				t.Fatal("sync succeeds with unwritten data")
			}
			d.n = 0
			if err := h.m.ext.fsync(h.dir("dir").ents["keep"]); err != nil {
				t.Fatalf("fsync of another file: %v", err)
			}
			d.bad = nil
			if err := h.m.ext.fsync(bad); err != nil {
				t.Fatalf("fsync after the block recovered: %v", err)
			}
			g := fs.mount(t, &ramDisk{append([]byte(nil), d.durable...)})
			for name, want := range map[string][]byte{"bad": pattern(3000, 8), "good": []byte("good"), "keep": faultKeep} {
				if i := g.dir("dir").ents[name]; i == nil || !bytes.Equal(g.read(i), want) {
					t.Errorf("%s is not on the disk", name)
				}
			}
		})
	}
}

// Power cut at every request of the same work: since the last flush any
// set of 512-byte sectors may have reached the medium (ext4: 1 KiB; its
// superblock is that long, and a torn one fails its checksum before the
// journal can be read, on Linux too). Tried per point:
// all, only the last write, all but one, torn in the middle, and random
// sets. After the reboot the checks of faultCheck hold, and fsck finds
// nothing on ext4 (journal replayed) and no damage on vfat.
func TestCrashMatrix(t *testing.T) {
	const random = 6
	for _, fs := range faultFSs(t) {
		t.Run(fs.name, func(t *testing.T) {
			h, d := faultSetup(t, fs)
			rec := &crashDev{ramDisk: d.ramDisk, on: true}
			base := append([]byte(nil), d.b...)
			h.m.ext.dev = rec
			if _, ok, e := faultWork(h, d); !ok {
				t.Fatal(e)
			}
			type sector struct {
				off int64
				b   []byte
			}
			unit := 512
			if strings.HasPrefix(fs.name, "ext4") {
				unit = 1024
			}
			rng := rand.New(rand.NewPCG(8, 1))
			durable, states := base, 0
			var since [][]sector
			try := func(what string, keep func(op, s int) bool) {
				b := append([]byte(nil), durable...)
				for o, op := range since {
					for s, x := range op {
						if keep(o, s) {
							copy(b[x.off:], x.b)
						}
					}
				}
				states++
				faultCheck(t, fs, b, false, what)
				if strings.HasPrefix(fs.name, "ext4") && states%8 == 0 { // e2fsck is a process: a sample
					disk := &ramDisk{b}
					g := fs.mount(t, disk)
					if err := g.m.ext.unmount(); err != nil {
						t.Fatalf("%s: unmount: %v", what, err)
					}
					img := filepath.Join(t.TempDir(), "crash")
					os.WriteFile(img, b, 0o644)
					fsck(t, img)
				}
			}
			for n, op := range rec.log {
				if op.off < 0 {
					durable = append([]byte(nil), durable...)
					for _, w := range since {
						for _, x := range w {
							copy(durable[x.off:], x.b)
						}
					}
					since = nil
					continue
				}
				var w []sector
				for i := 0; i < len(op.b); i += unit {
					w = append(w, sector{op.off + int64(i), op.b[i:min(i+unit, len(op.b))]})
				}
				since = append(since, w)
				last := len(since) - 1
				at := func(s string) string { return fmt.Sprintf("power cut at request %d (%s)", n, s) }
				try(at("all written"), func(int, int) bool { return true })
				try(at("only the last write"), func(o, _ int) bool { return o == last })
				try(at("the last write torn"), func(o, s int) bool { return o < last || s < len(w)/2 })
				if last > 0 {
					skip := rng.IntN(last)
					try(at("one earlier write lost"), func(o, _ int) bool { return o != skip })
				}
				for range random {
					try(at("random sectors"), func(int, int) bool { return rng.IntN(2) == 0 })
				}
			}
			if states < 100 {
				t.Fatalf("only %d states", states)
			}
			t.Logf("%d disk states", states)
		})
	}
}

// A run of pages written with one request (writeRun): its error reaches
// fsync although the pages can then be written one by one, the next fsync
// succeeds, and a block that stays bad keeps only its own page dirty.
func TestWriteRunError(t *testing.T) {
	img, err := os.ReadFile(mkfsExt4(t, 4096, "16M"))
	if err != nil {
		t.Fatal(err)
	}
	d := &faultDev{ramDisk: &ramDisk{img}, durable: make([]byte, len(img))}
	h := mountDev(t, d)
	h.k.mounts = []*mount{h.m}
	r, e := h.k.parentPathNew(h.thread(), atFDCWD, "/run")
	if e != 0 {
		t.Fatal(e)
	}
	i, e := h.k.newChildLocked(&Thread{p: h.p, cred: h.p.cred}, r.pmnt, r.parent, r.last, sIFREG|0644)
	if e != 0 {
		t.Fatal(e)
	}
	fs, data := i.x.fs, pattern(40*4096, 9)
	dirty := func() (n int) {
		for _, c := range i.x.pages {
			if c.dirty {
				n++
			}
		}
		return
	}
	if e := h.k.writeAt(i, 0, data); e != 0 {
		t.Fatal(e)
	}
	d.on, d.bad = true, func(n int, _ bool) bool { return n == 0 }
	if err := fs.fsync(i); err == nil {
		t.Fatal("fsync does not report the failed request")
	}
	if n := dirty(); n != 0 {
		t.Fatalf("%d pages left after the retry", n)
	}
	if err := fs.fsync(i); err != nil {
		t.Fatalf("the repeated fsync: %v", err)
	}
	if e := h.k.writeAt(i, 0, data); e != 0 {
		t.Fatal(e)
	}
	d.n, d.bad = 0, func(n int, _ bool) bool { return n == 0 || n == 8 } // the run, then its 8th page
	if err := fs.fsync(i); err == nil || dirty() != 1 {
		t.Fatalf("bad block: err %v, %d dirty pages, want 1", err, dirty())
	}
	d.bad = nil
	if err := fs.fsync(i); err != nil || dirty() != 0 || !bytes.Equal(h.read(i), data) {
		t.Fatalf("after the bad block: %v", err)
	}
}
