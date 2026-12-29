package linux

import "testing"

func TestTmpfsOptions(t *testing.T) {
	const ram = 1000
	for _, c := range []struct {
		in    string
		ok    bool
		pages int64
	}{
		{"", true, -1}, {"mode=755,uid=1,gid=2", true, -1}, {"size=64k", true, 16}, {"size=1", true, 1}, {"size=0", true, 0},
		{"size=1M", true, 256}, {"size=50%", true, 500}, {"size=0x2000", true, 2}, {"nr_blocks=7", true, 7},
		{"size", false, 0}, {"size=", false, 0}, {"size=12z", false, 0}, {"size=-1", false, 0}, {"size=5%k", false, 0}, {"nr_inodes", false, 0}, {"mode=9", false, 0},
		{"mode", false, 0}, {"uid=x", false, 0}, {"uid=4294967295", false, 0}, {"nosuch", false, 0}, {"nosuch=1", false, 0},
		{"huge=always", false, 0}, {"size=99999999999E", false, 0},
	} {
		o, ok := parseTmpfsOptions(c.in, ram)
		if ok != c.ok {
			t.Errorf("%q: ok %v", c.in, ok)
		} else if ok && (o.pages == nil) != (c.pages < 0) || ok && o.pages != nil && *o.pages != c.pages {
			t.Errorf("%q: pages %v", c.in, o.pages)
		}
	}
}

// What an instance is charged follows its inodes: kept while a file is
// open or has another link, given back once, and gone with the instance.
func TestTmpfsAccounting(t *testing.T) {
	k := &Kernel{fs: newVFS(), procs: map[int]*Process{}, mountAt: map[mkey]*mount{}}
	p := &Process{fsState: &fsState{}}
	o, _ := parseTmpfsOptions("size=16k,nr_inodes=4", 1000)
	tm := k.mountTmpfs(o)
	mk := func(n string) *inode {
		i, e := k.newChildLocked(&Thread{p: p, cred: p.cred}, nil, tm.root, n, sIFREG|0644)
		if e != 0 {
			t.Fatalf("create %s: %d", n, e)
		}
		return i
	}
	want := func(what string, used, pages, inodes int64) {
		t.Helper()
		if k.fs.used != used || tm.pages != pages || tm.inodes != inodes {
			t.Fatalf("%s: used %d pages %d inodes %d, want %d %d %d", what, k.fs.used, tm.pages, tm.inodes, used, pages, inodes)
		}
	}
	a := mk("a")
	if e := k.resizeLocked(a, 5000); e != 0 {
		t.Fatal(e)
	}
	want("a", 5000, 2, 2)
	b := mk("b")
	if r := k.tmpfsRoom(b); r != 8192 {
		t.Fatalf("room: %d", r)
	}
	if r := k.tmpfsRoom(a); r != 16384 {
		t.Fatalf("room of a: %d", r)
	}
	if e := k.resizeLocked(b, 12288); e != -ENOSPC {
		t.Fatalf("beyond size=: %d", e)
	}
	if e := k.resizeLocked(b, 8192); e != 0 {
		t.Fatal(e)
	}
	if e := k.resizeLocked(a, 8192); e != 0 { // the same page
		t.Fatal(e)
	}
	want("full", 16384, 4, 3)
	mk("c")
	if _, e := k.newChildLocked(&Thread{p: p, cred: p.cred}, nil, tm.root, "d", sIFREG); e != -ENOSPC {
		t.Fatalf("beyond nr_inodes=: %d", e)
	}
	b.openCount = 1
	k.entryGone(k.fs.unlink(tm.root, "b"))
	want("unlinked but open", 16384, 4, 4)
	if e := k.resizeLocked(b, 0); e != 0 {
		t.Fatal(e)
	}
	want("truncated after unlink", 8192, 2, 4)
	k.resizeLocked(b, 100)
	b.openCount = 0
	k.fileClosed(b)
	k.fileClosed(b)
	want("closed", 8192, 2, 3)
	tm.addInode()
	a.nlink++
	k.fs.link(tm.root, "a2", a)
	k.entryGone(k.fs.unlink(tm.root, "a"))
	want("one link of two", 8192, 2, 3)
	m := &mount{fstype: "tmpfs", root: tm.root, tm: tm}
	k.goneTmpfs = append(k.goneTmpfs, tm)
	u := &Process{fsState: &fsState{cwdM: m}, fds: &fdTable{}}
	k.procs[1] = u
	if k.reapTmpfs(); len(k.goneTmpfs) != 1 {
		t.Fatal("reaped while it is a working directory")
	}
	u.cwdM = nil
	if k.reapTmpfs(); len(k.goneTmpfs) != 0 {
		t.Fatal("not reaped")
	}
	want("unmounted", 0, 0, 0)
	if len(tm.root.ents) != 0 {
		t.Fatal("entries left")
	}
	if e := tm.remount(tmpfsOpts{}); e != 0 {
		t.Fatal(e)
	}
}
