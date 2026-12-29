package linux

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"testing"
)

// Host tests for the M04 VFS, initramfs unpacking and the TTY line
// discipline (no shim calls involved).

func cpioEntry(name string, mode uint32, uid, gid int, data []byte, rmaj, rmin int) []byte {
	var b bytes.Buffer
	fmt.Fprintf(&b, "070701%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x%08x",
		1, mode, uid, gid, 1, 0, len(data), 0, 0, rmaj, rmin, len(name)+1, 0)
	b.WriteString(name)
	b.WriteByte(0)
	for b.Len()%4 != 0 {
		b.WriteByte(0)
	}
	b.Write(data)
	for b.Len()%4 != 0 {
		b.WriteByte(0)
	}
	return b.Bytes()
}

func testKernel(t *testing.T) (*Kernel, *Thread) {
	k := &Kernel{fs: newVFS(), procs: map[int]*Process{}, fdChange: make(chan struct{}), mountAt: map[mkey]*mount{}, net: &netNS{}}
	k.rootMnt = &mount{fstype: "rootfs", root: k.fs.root}
	var a []byte
	for _, e := range []struct {
		n    string
		m    uint32
		u, g int
		d    string
		r    [2]int
	}{
		{"bin", sIFDIR | 0755, 0, 0, "", [2]int{}},
		{"bin/busybox", sIFREG | 0755, 0, 0, "ELF", [2]int{}},
		{"bin/sh", sIFLNK | 0777, 0, 0, "busybox", [2]int{}},
		{"tmp", sIFDIR | 01777, 0, 0, "", [2]int{}},
		{"root", sIFDIR | 0700, 0, 0, "", [2]int{}},
		{"root/secret", sIFREG | 0600, 0, 0, "s", [2]int{}},
		{"dev/null", sIFCHR | 0666, 0, 0, "", [2]int{1, 3}},
		{"a/b/c", sIFREG | 0644, 1000, 1000, "deep", [2]int{}}, // parents implied
		{"loop1", sIFLNK | 0777, 0, 0, "loop2", [2]int{}},
		{"loop2", sIFLNK | 0777, 0, 0, "loop1", [2]int{}},
		{"up", sIFLNK | 0777, 0, 0, "../../..", [2]int{}},
	} {
		a = append(a, cpioEntry(e.n, e.m, e.u, e.g, []byte(e.d), e.r[0], e.r[1])...)
	}
	a = append(a, cpioEntry("TRAILER!!!", 0, 0, 0, nil, 0, 0)...)
	if err := k.LoadInitramfs(a, false); err != nil {
		t.Fatal(err)
	}
	p := &Process{fsState: &fsState{cwd: k.fs.root, root: k.fs.root, cwdM: k.rootMnt, rootM: k.rootMnt}, fds: newFDTable()}
	return k, &Thread{p: p}
}

func TestInitramfsAndLookup(t *testing.T) {
	k, th := testKernel(t)
	look := func(path string, follow bool) (*inode, int64) {
		r, e := k.lookupLocked(th, lookupReq{dirfd: atFDCWD, path: path, follow: follow})
		return r.ino, e
	}
	if i, e := look("/bin/sh", true); e != 0 || string(i.data) != "ELF" || i.mode != sIFREG|0755 {
		t.Fatalf("symlink follow: %v %d", i, e)
	}
	if i, e := look("/bin/sh", false); e != 0 || !i.isLink() {
		t.Fatal("nofollow returns the link")
	}
	if i, e := look("/dev/null", true); e != 0 || i.rdev != 1<<8|3 || i.mode&sIFMT != sIFCHR {
		t.Fatal("device node")
	}
	if i, _ := look("/a/b/c", true); i == nil || i.uid != 1000 {
		t.Fatal("implied parents / owner")
	}
	if _, e := look("/loop1", true); e != -ELOOP {
		t.Errorf("symlink loop: %d", e)
	}
	if i, e := look("/up/bin", true); e != 0 || i == nil || !i.isDir() {
		t.Error(".. above the root stays at the root")
	}
	for path, want := range map[string]int64{
		"/nope": -ENOENT, "/bin/busybox/x": -ENOTDIR, "/bin/busybox/": -ENOTDIR, "": -ENOENT,
		"/" + string(bytes.Repeat([]byte{'x'}, 256)): -ENAMETOOLONG,
	} {
		if _, e := look(path, true); e != want {
			t.Errorf("%q: %d want %d", path, e, want)
		}
	}
	th.cred = Cred{UID: 1000, EUID: 1000, GID: 1000, EGID: 1000, FSUID: 1000, FSGID: 1000}
	if _, e := look("/root/secret", true); e != -EACCES {
		t.Errorf("search permission: %d", e)
	}
	if k.pathOfOK(th, "/a/b") != "/a/b" {
		t.Error("getcwd path")
	}
}

func (k *Kernel) pathOfOK(th *Thread, p string) string {
	r, _ := k.lookupLocked(th, lookupReq{dirfd: atFDCWD, path: p, follow: true})
	s, _ := k.pathOf(th.fsys(), r.mnt, r.ino)
	return s
}

func TestPermissions(t *testing.T) {
	f := &inode{mode: sIFREG | 0640, uid: 1000, gid: 100}
	owner := Cred{UID: 1000, EUID: 1000, GID: 1000, EGID: 1000, FSUID: 1000, FSGID: 1000}
	group := Cred{UID: 2000, EUID: 2000, GID: 100, EGID: 100, FSUID: 2000, FSGID: 100}
	other := Cred{UID: 3000, EUID: 3000, GID: 3000, EGID: 3000, FSUID: 3000, FSGID: 3000}
	supp := Cred{UID: 3000, EUID: 3000, GID: 3000, EGID: 3000, FSUID: 3000, FSGID: 3000, Groups: []uint32{100}}
	if !permitted(owner, f, mayRead|mayWrite, false) || permitted(owner, f, mayExec, false) ||
		!permitted(group, f, mayRead, false) || permitted(group, f, mayWrite, false) ||
		permitted(other, f, mayRead, false) || !permitted(supp, f, mayRead, false) {
		t.Error("owner/group/other/supplementary bits")
	}
	if !permitted(Cred{}, f, mayRead|mayWrite, false) || permitted(Cred{}, f, mayExec, false) {
		t.Error("root: DAC override, but exec needs an x bit")
	}
	if !permitted(Cred{}, &inode{mode: sIFDIR | 0}, mayExec, false) {
		t.Error("root searches any directory")
	}
	setuidRoot := Cred{UID: 1000, EUID: 0, GID: 1000, EGID: 1000, FSUID: 0, FSGID: 1000}
	if !permitted(setuidRoot, f, mayWrite, false) || permitted(setuidRoot, &inode{mode: sIFREG | 0600}, mayRead, true) {
		t.Error("access(2) uses the real ids")
	}
	tmp := &inode{mode: sIFDIR | 01777, uid: 0}
	mine := &inode{mode: sIFREG | 0644, uid: 1000}
	theirs := &inode{mode: sIFREG | 0666, uid: 2000}
	if !mayDelete(owner, tmp, mine) || mayDelete(owner, tmp, theirs) || !mayDelete(Cred{}, tmp, theirs) {
		t.Error("sticky directory rule")
	}
}

func TestTTYLineDiscipline(t *testing.T) {
	var out bytes.Buffer
	k := &Kernel{procs: map[int]*Process{}, fdChange: make(chan struct{})}
	tt := newTTY(k, &out)
	tt.feed([]byte("helo\x7fxo\r"))
	if len(tt.lines) != 1 || string(tt.lines[0]) != "helxo\n" {
		t.Fatalf("canonical erase + ICRNL: %q", tt.lines)
	}
	if out.String() != "helo\b \bxo\r\n" {
		t.Errorf("echo with ECHOE and ONLCR: %q", out.String())
	}
	tt.lines = nil
	tt.feed([]byte("abc\x15d\x04"))
	if len(tt.lines) != 1 || string(tt.lines[0]) != "d" {
		t.Errorf("KILL then EOF without newline: %q", tt.lines)
	}
	tt.lines = nil
	tt.feed([]byte("\x04"))
	if len(tt.lines) != 1 || len(tt.lines[0]) != 0 {
		t.Error("EOF at line start is an empty read")
	}
	tt.lines = nil
	out.Reset()
	tt.feed([]byte("par\x03"))
	if len(tt.edit) != 0 || out.String() != "par^C" {
		t.Errorf("ISIG flushes and echoes ^C: edit=%q out=%q", tt.edit, out.String())
	}
	tt.tio.lflag &^= tICANON | tECHO
	tt.feed([]byte("raw\n"))
	if string(tt.raw) != "raw\n" || tt.ready()&epollIn == 0 {
		t.Error("non-canonical input")
	}
	// back to canonical with unread raw input: readable at once
	tt.raw = []byte("typed")
	tt.tio.lflag |= tICANON
	tt.modeChanged(false)
	if len(tt.lines) != 1 || string(tt.lines[0]) != "typed" || len(tt.raw) != 0 || tt.ready()&epollIn == 0 {
		t.Errorf("raw -> canonical: lines=%q raw=%q", tt.lines, tt.raw)
	}
	// and to raw again: queued lines and the edit buffer become raw input
	tt.lines, tt.edit = [][]byte{[]byte("a\n")}, []byte("bc")
	tt.tio.lflag &^= tICANON
	tt.modeChanged(true)
	if string(tt.raw) != "a\nbc" || len(tt.lines) != 0 || len(tt.edit) != 0 {
		t.Errorf("canonical -> raw: raw=%q", tt.raw)
	}
}

// Unix98 pty pair: allocation, devpts node, lock, input/echo through the
// slave's line discipline, hangup on master close.
func TestPtyPair(t *testing.T) {
	k := &Kernel{fs: newVFS(), procs: map[int]*Process{}, fdChange: make(chan struct{}), mountAt: map[mkey]*mount{}, net: &netNS{}}
	k.rootMnt = &mount{fstype: "rootfs", root: k.fs.root}
	th := &Thread{p: &Process{pid: 5, fsState: &fsState{}}, cred: Cred{EUID: 1000}}
	if _, e := k.mountDevpts(""); e != 0 {
		t.Fatal(e)
	}
	d, e := k.openPtmx(th)
	if e != 0 {
		t.Fatal(e)
	}
	m := d.(*ptyMaster)
	n := k.devpts[0].root.ents["0"]
	if n == nil || n.rdev != ptyMajor<<8 || n.uid != 1000 {
		t.Fatalf("/dev/pts/0: %+v", n)
	}
	if _, e := k.openPtySlave(0); e != -EIO {
		t.Fatalf("locked slave opened: %d", e)
	}
	m.p.locked = false
	sd, e := k.openPtySlave(0)
	if e != 0 {
		t.Fatal(e)
	}
	sd.(*tty).pty.slaveOpened()
	s := sd.(*tty)
	m.p.slave.feed([]byte("ls\r"))
	if len(s.lines) != 1 || string(s.lines[0]) != "ls\n" || string(m.p.out) != "ls\r\n" {
		t.Fatalf("input %q, echo %q", s.lines, m.p.out)
	}
	if m.ready()&epollIn == 0 || s.ready()&epollIn == 0 {
		t.Fatal("readiness")
	}
	m.p.out = nil
	s.emit([]byte("ok\n"))
	if string(m.p.out) != "ok\r\n" {
		t.Fatalf("output %q", m.p.out)
	}
	m.closeDev(k)
	if s.ready()&epollHup == 0 || k.devpts[0].root.ents["0"] != nil {
		t.Fatal("master close did not hang up the slave")
	}
	if _, e := k.openPtySlave(0); e != -EIO {
		t.Fatal("reopened a hung-up slave")
	}
	m.p.slaveClosed(k)
	if k.ptys[0] != nil {
		t.Fatal("pty not freed")
	}
}

func TestGunzip(t *testing.T) {
	plain := bytes.Repeat([]byte("070701 an archive"), 5000)
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	z.Write(plain)
	z.Close()
	if got, err := Gunzip(b.Bytes()); err != nil || !bytes.Equal(got, plain) {
		t.Fatalf("%d bytes, %v", len(got), err)
	}
	if got, err := Gunzip(plain); err != nil || &got[0] != &plain[0] {
		t.Fatalf("not compressed: %v", err)
	}
	for _, c := range []struct {
		name string
		do   func(b []byte) []byte
	}{{"checksum", func(b []byte) []byte { b[len(b)-6]++; return b }}, {"size", func(b []byte) []byte { b[len(b)-4]--; return b }},
		{"huge", func(b []byte) []byte { b[len(b)-1] = 0xff; return b }}, {"cut", func(b []byte) []byte { return b[:len(b)/2] }}} {
		if _, err := Gunzip(c.do(bytes.Clone(b.Bytes()))); err == nil {
			t.Errorf("%s: accepted", c.name)
		}
	}
}
