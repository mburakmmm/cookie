package linux

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
	"unsafe"
)

// ext4 host tests: volumes made by the real mke2fs (e2fsprogs; skipped
// when it is not installed), changed through Cookie's VFS and ext4 code,
// then checked by the real e2fsck -fn, which verifies every checksum,
// extent tree, bitmap and count. Crash cases stop Cookie between the
// journal commit and the checkpoint, and with an open-unlinked file.

type fileDev struct{ f *os.File }

func (d fileDev) ReadAt(p []byte, off int64) error  { _, err := d.f.ReadAt(p, off); return err }
func (d fileDev) WriteAt(p []byte, off int64) error { _, err := d.f.WriteAt(p, off); return err }
func (d fileDev) Flush() error                      { return nil }
func (d fileDev) Size() int64                       { st, _ := d.f.Stat(); return st.Size() }

func e2tool(t *testing.T, name string) string {
	for _, dir := range []string{os.Getenv("E2FSPROGS"), "/opt/homebrew/opt/e2fsprogs/sbin", "/usr/local/opt/e2fsprogs/sbin", "/sbin", "/usr/sbin"} {
		if dir == "" {
			continue
		}
		if p := filepath.Join(dir, name); fileExists(p) {
			return p
		}
	}
	if p, err := exec.LookPath(name); err == nil {
		return p
	}
	t.Skipf("%s not installed (e2fsprogs): ext4 host test skipped", name)
	return ""
}

func fileExists(p string) bool { _, err := os.Stat(p); return err == nil }

func mkfsExt4(t *testing.T, bs int, size string, extra ...string) string {
	img := filepath.Join(t.TempDir(), "ext4.img")
	args := append([]string{"-q", "-F", "-t", "ext4", "-b", fmt.Sprint(bs)}, extra...)
	args = append(args, img, size)
	if out, err := exec.Command(e2tool(t, "mke2fs"), args...).CombinedOutput(); err != nil {
		t.Fatalf("mke2fs: %v\n%s", err, out)
	}
	return img
}

func fsck(t *testing.T, img string) string {
	out, err := exec.Command(e2tool(t, "e2fsck"), "-fn", img).CombinedOutput()
	if err != nil {
		t.Fatalf("e2fsck -fn: %v\n%s", err, out)
	}
	return string(out)
}

type ext4Harness struct {
	t    *testing.T
	k    *Kernel
	p    *Process
	fs   *ext2FS
	root *inode
	m    *mount
	f    *os.File
	keep [][]byte
}

func mountTest(t *testing.T, img string) *ext4Harness { return mountTestLog(t, img, io.Discard) }

func mountTestLog(t *testing.T, img string, log io.Writer) *ext4Harness {
	f, err := os.OpenFile(img, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	h := mountDevLog(t, fileDev{f}, log)
	h.f = f
	return h
}

func mountDev(t *testing.T, dev BlockDevice) *ext4Harness { return mountDevLog(t, dev, io.Discard) }

func mountDevLog(t *testing.T, dev BlockDevice, log io.Writer) *ext4Harness {
	h := &ext4Harness{t: t}
	h.k = &Kernel{fs: newVFS(), procs: map[int]*Process{}, fdChange: make(chan struct{}), mountAt: map[mkey]*mount{}, log: log}
	h.k.pc.allocFn = func() (uintptr, uintptr) {
		b := make([]byte, pageSize)
		h.keep = append(h.keep, b)
		p := uintptr(unsafe.Pointer(&b[0]))
		return p, p
	}
	h.k.pc.freeFn = func(uintptr) {}
	fs, root, err := h.k.mountExt2(dev, 1, false, "ext4")
	if err != nil {
		t.Fatalf("mount: %v", err)
	}
	root.parent = root
	h.fs, h.root = fs, root
	h.m = &mount{fstype: "ext4", root: root, ext: &fs.volume}
	h.p = &Process{fds: newFDTable(), fsState: &fsState{}}
	h.k.dirLoad(root) // as a lookup would, before the directory changes
	return h
}

func (h *ext4Harness) dir(path ...string) *inode {
	d := h.root
	for _, n := range path {
		h.k.dirLoad(d)
		d = d.ents[n]
		if d == nil {
			h.t.Fatalf("no %v", path)
		}
	}
	h.k.dirLoad(d)
	return d
}

func (h *ext4Harness) create(dir *inode, name string, mode uint32, data []byte) *inode {
	i, e := h.k.newChildLocked(&Thread{p: h.p, cred: h.p.cred}, h.m, dir, name, mode)
	if e != 0 {
		h.t.Fatalf("create %s: %d", name, e)
	}
	if mode&sIFMT == sIFDIR {
		i.parent = dir
	}
	if len(data) > 0 {
		if e := h.k.writeAt(i, 0, data); e < 0 {
			h.t.Fatalf("write %s: %d", name, e)
		}
	}
	return i
}

func (h *ext4Harness) remove(dir *inode, name string) {
	v := dir.ents[name]
	h.k.fs.unlink(dir, name)
	if v.unlinked {
		h.k.linkGone(v)
	}
}

func (h *ext4Harness) read(i *inode) []byte {
	b, e := h.k.readAt(i, 0, 1<<30)
	if e < 0 {
		h.t.Fatalf("read: %d", e)
	}
	return b
}

func (h *ext4Harness) unmount() {
	if err := h.fs.unmount(); err != nil {
		h.t.Fatalf("unmount: %v", err)
	}
	h.f.Close()
}

func pattern(n, seed int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*7 + seed*13 + i/4096)
	}
	return b
}

func TestExt4RoundTrip(t *testing.T) {
	for _, bs := range []int{4096, 1024} {
		t.Run(fmt.Sprint(bs), func(t *testing.T) {
			size := "64M"
			if bs == 1024 {
				size = "32M"
			}
			img := mkfsExt4(t, bs, size)
			h := mountTest(t, img)
			if !h.fs.feat.extents || !h.fs.feat.csum || h.fs.j == nil {
				t.Fatalf("mke2fs -t ext4 defaults not seen: %+v journal %v", h.fs.feat, h.fs.j != nil)
			}
			d := h.create(h.root, "d", sIFDIR|0755, nil)
			sums := map[string][32]byte{}
			for n := 0; n < 300; n++ { // a directory of many blocks
				name := fmt.Sprintf("file-with-a-long-name-%04d", n)
				data := pattern(n*37%9000, n)
				h.create(d, name, sIFREG|0644, data)
				sums[name] = sha256.Sum256(data)
			}
			// Two files written block by block in turn: fragmented, so their
			// extents need a tree (more than 4 fit in the inode).
			a := h.create(h.root, "frag-a", sIFREG|0644, nil)
			b := h.create(h.root, "frag-b", sIFREG|0644, nil)
			for blk := 0; blk < 400; blk++ {
				h.k.writeAt(a, int64(blk*bs), pattern(bs, blk))
				h.k.writeAt(b, int64(blk*bs), pattern(bs, blk+1000))
				h.fs.sync() // allocate in this order
			}
			if len(a.x.ext) <= 4 {
				t.Fatalf("frag-a has %d extents: not fragmented", len(a.x.ext))
			}
			big := pattern(3<<20, 9)
			h.create(h.root, "big", sIFREG|0644, big)
			h.create(h.root, "short-link", sIFLNK|0777, nil).target = "d/file-with-a-long-name-0001"
			long := h.create(h.root, "long-link", sIFLNK|0777, nil)
			long.target = string(bytes.Repeat([]byte("x/"), 60))
			h.fs.writeLinkTarget(long.x, long.target)
			nd := h.create(h.root, "null", sIFCHR|0666, nil)
			nd.rdev = 1<<8 | 3
			for n := 0; n < 300; n += 3 {
				h.remove(d, fmt.Sprintf("file-with-a-long-name-%04d", n))
				delete(sums, fmt.Sprintf("file-with-a-long-name-%04d", n))
			}
			h.k.setSize(b, int64(150*bs+17)) // partial truncate of a tree-mapped file
			h.remove(h.root, "frag-a")
			h.unmount()
			out := fsck(t, img)
			t.Logf("e2fsck: %s", lastLine(out))

			// Mount again: everything reads back; then fsck once more.
			h = mountTest(t, img)
			d = h.dir("d")
			if len(d.ents) != len(sums) {
				t.Fatalf("directory has %d entries, want %d", len(d.ents), len(sums))
			}
			for name, s := range sums {
				if got := sha256.Sum256(h.read(d.ents[name])); got != s {
					t.Fatalf("%s: content differs", name)
				}
			}
			if !bytes.Equal(h.read(h.dir().ents["big"]), big) {
				t.Fatal("big: content differs")
			}
			fb := h.read(h.dir().ents["frag-b"])
			if len(fb) != 150*bs+17 || !bytes.Equal(fb[:bs], pattern(bs, 1000)) {
				t.Fatalf("frag-b after truncate: %d bytes", len(fb))
			}
			if tg := h.k.linkTarget(h.p, h.dir().ents["long-link"]); tg != long.target {
				t.Fatalf("long symlink %q", tg)
			}
			h.unmount()
			fsck(t, img)
		})
	}
}

func lastLine(s string) string {
	l := bytes.Split(bytes.TrimSpace([]byte(s)), []byte("\n"))
	return string(l[len(l)-1])
}

// A crash after the commit block, before the checkpoint: the home blocks
// are stale, the log holds the transaction; the next mount replays it.
// An open file unlinked before the crash is on the orphan list and freed.
func TestExt4JournalReplay(t *testing.T) {
	img := mkfsExt4(t, 4096, "64M")
	h := mountTest(t, img)
	data := pattern(200000, 3)
	h.create(h.root, "kept", sIFREG|0644, data)
	open := h.create(h.root, "open-unlinked", sIFREG|0644, pattern(50000, 4))
	open.openCount = 1
	h.remove(h.root, "open-unlinked")
	if !open.x.onOrphan || le32(h.fs.sb[0xE8:]) != open.x.no {
		t.Fatal("open unlinked file is not on the orphan list")
	}
	h.fs.j.crashAfterCommit = true
	if err := h.fs.sync(); err != errCrashTest {
		t.Fatalf("sync: %v", err)
	}
	h.f.Close() // the crash: nothing more is written

	h = mountTest(t, img) // replays the log, then frees the orphan
	k := h.dir().ents["kept"]
	if k == nil || !bytes.Equal(h.read(k), data) {
		t.Fatal("committed file lost or wrong after replay")
	}
	if h.dir().ents["open-unlinked"] != nil {
		t.Fatal("unlinked file came back")
	}
	if le32(h.fs.sb[0xE8:]) != 0 {
		t.Fatal("orphan list not emptied")
	}
	h.unmount()
	fsck(t, img)
}

// Interoperation with the jbd2 recovery code Linux and e2fsprogs share:
// e2fsck replays a log Cookie wrote (crash after commit), and Cookie
// replays a transaction debugfs wrote.
func TestExt4JournalInterop(t *testing.T) {
	img := mkfsExt4(t, 4096, "64M")
	h := mountTest(t, img)
	data := pattern(120000, 5)
	h.create(h.root, "f", sIFREG|0644, data)
	h.fs.j.crashAfterCommit = true
	if err := h.fs.sync(); err != errCrashTest {
		t.Fatalf("sync: %v", err)
	}
	h.f.Close()
	if out, err := exec.Command(e2tool(t, "e2fsck"), "-fy", img).CombinedOutput(); err != nil {
		if ee, ok := err.(*exec.ExitError); !ok || ee.ExitCode() > 1 { // 1: errors corrected (the replay)
			t.Fatalf("e2fsck -fy (journal replay): %v\n%s", err, out)
		}
	}
	fsck(t, img) // clean after e2fsck's replay
	h = mountTest(t, img)
	if f := h.dir().ents["f"]; f == nil || !bytes.Equal(h.read(f), data) {
		t.Fatal("file written before the crash is not there after e2fsck's replay")
	}
	blkOf := h.fs.extMapNoAlloc(h.dir().ents["f"].x, 0)
	h.unmount()

	// debugfs writes a transaction (not replayed) putting new bytes in
	// f's first block; Cookie's mount must replay it.
	nb := pattern(4096, 77)
	src := filepath.Join(t.TempDir(), "blk")
	os.WriteFile(src, nb, 0o644)
	cmd := fmt.Sprintf("jo\njw -b %d %s\njc\n", blkOf, src)
	dbg := exec.Command(e2tool(t, "debugfs"), "-w", "-f", "-", img)
	dbg.Stdin = bytes.NewBufferString(cmd)
	if out, err := dbg.CombinedOutput(); err != nil {
		t.Fatalf("debugfs: %v\n%s", err, out)
	}
	var log bytes.Buffer
	h = mountTestLog(t, img, &log)
	if !bytes.Contains(log.Bytes(), []byte("replayed 1 blocks")) {
		t.Fatalf("no replay: %q", log.String())
	}
	if got := h.read(h.dir().ents["f"]); !bytes.Equal(got[:4096], nb) || !bytes.Equal(got[4096:], data[4096:]) {
		t.Fatal("debugfs transaction not replayed into f")
	}
	h.unmount()
	fsck(t, img)
}

func (fs *ext2FS) extMapNoAlloc(x *extInode, fb int64) uint32 {
	b, _ := fs.bmap(x, fb, false)
	return b
}

// Lazy checkpointing: a crash at any point after a sync, with or without
// a later transaction in flight, leaves a log whose replay is consistent.
// Blocks freed by one transaction (a big file's data and extent blocks)
// are reused by the next one's file data before the crash; replaying the
// last transaction must not put old metadata over that data.
func TestExt4LazyLogCrash(t *testing.T) {
	for _, bs := range []int{4096, 1024} {
		t.Run(fmt.Sprint(bs), func(t *testing.T) {
			img := mkfsExt4(t, bs, "64M")
			h := mountTest(t, img)
			for i := 0; i < 40; i++ { // fragmented: many extents, an extent tree
				h.create(h.root, fmt.Sprintf("frag%d", i), sIFREG|0644, pattern(3*bs, i))
				h.create(h.root, fmt.Sprintf("pad%d", i), sIFREG|0644, pattern(bs, 100+i))
			}
			for i := 0; i < 40; i++ {
				h.remove(h.root, fmt.Sprintf("pad%d", i))
			}
			big := h.create(h.root, "big", sIFREG|0644, nil)
			for i := 0; i < 40; i++ { // fills the holes: one extent per hole
				for _, off := range []int64{int64(i), int64(i + 1000)} {
					if e := h.k.writeAt(big, off*int64(bs), pattern(bs, int(off))); e < 0 {
						t.Fatalf("write big: %d", e)
					}
				}
			}
			if err := h.fs.sync(); err != nil {
				t.Fatal(err)
			}
			h.remove(h.root, "big") // its blocks freed in the next transaction
			if err := h.fs.sync(); err != nil {
				t.Fatal(err)
			}
			fresh := pattern(80*bs, 7) // reuses big's blocks
			h.create(h.root, "fresh", sIFREG|0644, fresh)
			if err := h.fs.sync(); err != nil {
				t.Fatal(err)
			}
			h.f.Close() // crash: the last transaction is still in the log
			ck := exec.Command(e2tool(t, "e2fsck"), "-fn", img)
			ck.Env = append(os.Environ(), "LC_ALL=C")
			if out, _ := ck.CombinedOutput(); !bytes.Contains(out, []byte("journal recovery")) {
				t.Fatalf("no transaction left in the log:\n%s", out)
			}
			var log bytes.Buffer
			h = mountTestLog(t, img, &log)
			if !bytes.Contains(log.Bytes(), []byte("replayed")) {
				t.Fatalf("mount did not replay: %q", log.String())
			}
			if f := h.dir().ents["fresh"]; f == nil || !bytes.Equal(h.read(f), fresh) {
				t.Fatal("file data written after the free was overwritten by the replay")
			}
			if h.dir().ents["big"] != nil {
				t.Fatal("removed file came back")
			}
			for i := 0; i < 40; i++ {
				if f := h.dir().ents[fmt.Sprintf("frag%d", i)]; f == nil || !bytes.Equal(h.read(f), pattern(3*bs, i)) {
					t.Fatalf("frag%d wrong after replay", i)
				}
			}
			h.unmount()
			fsck(t, img)
		})
	}
}

// The orphan file (Linux 5.15+, orphan_file + orphan_present): an
// unlinked inode still open at a crash is recorded there instead of on
// the s_last_orphan list; the next read-write mount frees it, zeroes the
// entry (block checksum rewritten) and clears orphan_present. e2fsck
// checks the result, including the rewritten orphan block's checksum.
func TestExt4OrphanFile(t *testing.T) {
	img := mkfsExt4(t, 4096, "64M")
	h := mountTest(t, img)
	if le32(h.fs.sb[92:])&compatOrphanFile == 0 {
		t.Skip("mke2fs made no orphan file")
	}
	open := h.create(h.root, "open-unlinked", sIFREG|0644, pattern(90000, 9))
	open.openCount = 1
	h.remove(h.root, "open-unlinked")
	if err := h.fs.sync(); err != nil {
		t.Fatal(err)
	}
	if err := h.fs.j.retire(); err != nil {
		t.Fatal(err)
	}
	no := open.x.no
	of, err := h.fs.iget(le32(h.fs.sb[0x280:]))
	if err != nil {
		t.Fatal(err)
	}
	pb, err := h.fs.bmap(of.x, 0, false)
	if err != nil || pb == 0 {
		t.Fatalf("orphan file block: %d %v", pb, err)
	}
	gen, seed := of.x.gen, h.fs
	h.f.Close() // crash

	// Move the orphan from the list to the orphan file, as Linux keeps it.
	f, err := os.OpenFile(img, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	sb := make([]byte, 1024)
	f.ReadAt(sb, 1024)
	put32(sb[0xE8:], 0)
	put32(sb[100:], le32(sb[100:])|roCompatOrphanPresent)
	put32(sb[0x3FC:], crc32cRaw(^uint32(0), sb[:0x3FC]))
	f.WriteAt(sb, 1024)
	blk := make([]byte, 4096)
	f.ReadAt(blk, int64(pb)*4096)
	put32(blk[0:], no)
	put32(blk[4096-4:], seed.orphanBlockCsum(le32(sb[0x280:]), gen, pb, blk))
	f.WriteAt(blk, int64(pb)*4096)
	f.Close()

	h = mountTest(t, img)
	if le32(h.fs.sb[100:])&roCompatOrphanPresent != 0 || h.fs.readOnly {
		t.Fatal("orphan_present not cleared, or the volume mounted read-only")
	}
	h.unmount()
	fsck(t, img) // the inode and its blocks are free; the block checksum is right
}

// A volume as Linux leaves it after a crash: stale superblock free counts
// and orphan_present set over an empty orphan file. Cookie's mount
// recomputes the totals from the group descriptors and clears the flag;
// both reach the disk.
func TestExt4StaleSuperblock(t *testing.T) {
	img := mkfsExt4(t, 4096, "64M")
	dbg := exec.Command(e2tool(t, "debugfs"), "-w", "-R", "ssv free_blocks_count 12345", img)
	if out, err := dbg.CombinedOutput(); err != nil {
		t.Fatalf("debugfs: %v %s", err, out)
	}
	dbg = exec.Command(e2tool(t, "debugfs"), "-w", "-R", "ssv free_inodes_count 77", img)
	if out, err := dbg.CombinedOutput(); err != nil {
		t.Fatalf("debugfs: %v %s", err, out)
	}
	dbg = exec.Command(e2tool(t, "debugfs"), "-w", "-R", "feature orphan_present", img)
	if out, err := dbg.CombinedOutput(); err != nil {
		t.Fatalf("debugfs: %v %s", err, out)
	}
	h := mountTest(t, img)
	if h.fs.readOnly {
		t.Fatal("mounted read-only")
	}
	h.create(h.root, "f", sIFREG|0644, pattern(50000, 1))
	h.unmount()
	ck := exec.Command(e2tool(t, "e2fsck"), "-fn", img)
	ck.Env = append(os.Environ(), "LC_ALL=C")
	out, err := ck.CombinedOutput()
	if err != nil || bytes.Contains(out, []byte("count wrong")) || bytes.Contains(out, []byte("orphan_present")) {
		t.Fatalf("e2fsck after mount: %v\n%s", err, out)
	}
}

// thread is a root thread whose / is the mounted volume, for the path
// based operations.
func (h *ext4Harness) thread() *Thread {
	h.p.root, h.p.cwd, h.p.rootM, h.p.cwdM = h.root, h.root, h.m, h.m
	return &Thread{p: h.p, cred: h.p.cred}
}

// A directory whose entries were never read must not be taken for an empty
// one: rmdir has to refuse it, and a rename must keep its contents.
func TestExt4UnloadedDirectory(t *testing.T) {
	img := mkfsExt4(t, 4096, "32M")
	h := mountTest(t, img)
	for _, n := range []string{"full", "moved", "into"} {
		d := h.create(h.root, n, sIFDIR|0755, nil)
		h.create(d, "sub", sIFDIR|0755, nil)
		h.create(d, "file", sIFREG|0644, []byte("data "+n))
	}
	h.unmount()

	h = mountTest(t, img)
	th := h.thread()
	if e := h.k.unlinkLocked(th, atFDCWD, "/full", atRemovedir); e != -ENOTEMPTY {
		t.Errorf("rmdir of an unread full directory: %d, want -ENOTEMPTY", e)
	}
	h.create(h.root, "src", sIFDIR|0755, nil)
	if e := h.k.renameLocked(th, atFDCWD, "/src", atFDCWD, "/into", 0); e != -ENOTEMPTY {
		t.Errorf("rename over an unread full directory: %d, want -ENOTEMPTY", e)
	}
	if e := h.k.renameLocked(th, atFDCWD, "/moved", atFDCWD, "/src/moved", 0); e != 0 {
		t.Errorf("rename: %d", e)
	}
	h.unmount()
	fsck(t, img)

	h = mountTest(t, img)
	for _, p := range [][]string{{"full"}, {"into"}, {"src", "moved"}} {
		d := h.dir(p...)
		if f := d.ents["file"]; f == nil || d.ents["sub"] == nil || d.nlink != 3 {
			t.Errorf("%v: contents lost (%d entries, nlink %d)", p, len(d.ents), d.nlink)
		} else if got := string(h.read(f)); got != "data "+p[len(p)-1] {
			t.Errorf("%v/file = %q", p, got)
		}
	}
	h.unmount()
}

// A file mapped MAP_SHARED: stores through a writable mapping reach the
// disk while it lasts and once more after it is gone; then, and for a
// mapping that can only read, writeback has nothing to write.
func TestSharedMappingWriteback(t *testing.T) {
	img := mkfsExt4(t, 4096, "16M")
	h := mountTest(t, img)
	const n = 20
	f := h.create(h.root, "f", sIFREG|0644, pattern(n*4096, 1))
	h.fs.sync()
	writes := func() uint64 { w := uint64(h.fs.io.dataW); h.fs.sync(); return uint64(h.fs.io.dataW) - w }
	if w := writes(); w != 0 {
		t.Fatalf("clean file: %d blocks written", w)
	}
	mm := &addrSpace{users: 1}
	h.p.mm = mm
	h.k.procs = map[int]*Process{1: h.p}
	mm.vmas = []vma{{start: 0x10000, end: 0x10000 + n*4096, file: f, shared: true}}
	f.x.shared = true
	if w := writes(); w != 0 {
		t.Fatalf("read-only mapping: %d blocks written", w)
	}
	mm.vmas[0].mayWrite, f.x.wshared = true, true
	pageBytes(f.x.pages[3])[7] = 0xa5 // a store the kernel does not see
	for i := 0; i < 2; i++ {
		if w := writes(); w != n {
			t.Fatalf("writable mapping: %d blocks written, want %d", w, n)
		}
	}
	pageBytes(f.x.pages[4])[9] = 0x5a // the last store before munmap
	mm.vmas = nil
	if w := writes(); w != n {
		t.Fatalf("after munmap: %d blocks written, want %d", w, n)
	}
	if w := writes(); w != 0 {
		t.Fatalf("settled: %d blocks written", w)
	}
	h.p.mm = nil
	h.unmount()
	fsck(t, img)
	h = mountTest(t, img)
	if b := h.read(h.dir().ents["f"]); b[3*4096+7] != 0xa5 || b[4*4096+9] != 0x5a {
		t.Fatal("a store through the mapping was lost")
	}
}

// A commit writes only the inodes that changed (inode.settled). Whatever is
// done to a volume, a commit that looks at every inode again must find
// nothing the one before it left out.
func TestCommitMissesNoInode(t *testing.T) {
	for _, bs := range []int{1024, 4096} {
		img := mkfsExt4(t, bs, "32M")
		h := mountTest(t, img)
		rng := rand.New(rand.NewSource(int64(bs)))
		var files []*inode
		names := map[*inode]string{}
		for step := 0; step < 1500; step++ {
			var f *inode
			if len(files) > 0 {
				f = files[rng.Intn(len(files))]
			}
			switch op := rng.Intn(11); {
			case f == nil || op == 0 && len(files) < 200:
				n := fmt.Sprintf("f%d", step)
				f = h.create(h.root, n, sIFREG|0644, pattern(rng.Intn(20000), step))
				files, names[f] = append(files, f), n
			case op == 1:
				f.mode = f.mode&^0777 | uint32(rng.Intn(0777))
			case op == 2:
				f.uid = rng.Uint32()
			case op == 3:
				f.gid = rng.Uint32()
			case op == 4:
				f.atime = time.Unix(rng.Int63n(1<<33), rng.Int63n(1e9))
			case op == 5:
				f.mtime = f.mtime.Add(1)
			case op == 6:
				f.ctime = f.ctime.Add(time.Second)
			case op == 7:
				if err := h.fs.writeFile(f.x, rng.Int63n(200000), pattern(rng.Intn(9000)+1, step)); err != nil {
					t.Fatal(err)
				}
			case op == 8:
				f.x.flags ^= 0x80 // FS_NOATIME_FL
			case op == 9 && len(files) > 20:
				h.remove(h.root, names[f])
				for k := range files {
					if files[k] == f {
						files = append(files[:k], files[k+1:]...)
						break
					}
				}
			}
			if rng.Intn(12) != 0 {
				continue
			}
			if err := h.fs.commit(); err != nil {
				t.Fatal(err)
			}
			for _, i := range h.fs.inodes {
				if !i.settled() {
					t.Fatalf("step %d: inode %d is unsettled after a commit", step, i.x.no)
				}
				i.x.wroteOK = false
			}
			w := h.fs.io.inoW
			if err := h.fs.commit(); err != nil {
				t.Fatal(err)
			}
			if h.fs.io.inoW != w {
				t.Fatalf("step %d: the commit had left out %d inodes", step, h.fs.io.inoW-w)
			}
		}
		h.unmount()
		fsck(t, img)
	}
}
