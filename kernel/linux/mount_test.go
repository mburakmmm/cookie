package linux

import "testing"

func look(t *testing.T, k *Kernel, th *Thread, p string) lookupRes {
	t.Helper()
	r, e := k.lookupLocked(th, lookupReq{dirfd: atFDCWD, path: p, follow: true})
	if e != 0 {
		t.Fatalf("lookup %s: %d", p, e)
	}
	return r
}

func mkdirs(k *Kernel, th *Thread, names ...string) {
	for _, n := range names {
		r, _ := k.lookupLocked(th, lookupReq{dirfd: atFDCWD, path: n, wantParent: true})
		if r.ino == nil {
			k.newChildLocked(th.p, r.pmnt, r.parent, r.last, sIFDIR|0755)
		}
	}
}

func TestBindMount(t *testing.T) {
	k, th := testKernel(t)
	k.procs[1] = th.p
	mkdirs(k, th, "/mnt", "/mnt/x", "/mnt/y", "/a/sub")
	src := look(t, k, th, "/a")
	x := look(t, k, th, "/mnt/x")
	if e := k.bindLocked(src, x.mnt, x.ino, false); e != 0 {
		t.Fatalf("bind: %d", e)
	}
	in := look(t, k, th, "/mnt/x/b/c")
	if in.ino != look(t, k, th, "/a/b/c").ino || in.mnt == k.rootMnt {
		t.Fatal("the bound tree is not the source tree through a new mount")
	}
	// "..", getcwd and /proc/mounts follow the path used, not the inode.
	b := look(t, k, th, "/mnt/x/b")
	th.p.cwdM, th.p.cwd = b.mnt, b.ino
	if s, _ := k.pathOf(th.p, th.p.cwdM, th.p.cwd); s != "/mnt/x/b" {
		t.Fatalf("getcwd in the bind: %q", s)
	}
	if up := look(t, k, th, "../.."); up.ino != look(t, k, th, "/mnt").ino {
		t.Fatal(`".." left the bind for the source's parent`)
	}
	if e := k.umountLocked(look(t, k, th, "/mnt/x"), 0); e != -EBUSY {
		t.Fatalf("umount with a cwd inside: %d", e)
	}
	th.p.cwdM, th.p.cwd = k.rootMnt, k.fs.root
	if got := k.mountsText(th.p); got != "rootfs / rootfs rw 0 0\nnone /mnt/x rootfs rw,relatime 0 0\n" {
		t.Fatalf("mounts:\n%s", got)
	}
	// A mount below the source after the bind is private to the source.
	sub := look(t, k, th, "/a/sub")
	tm := &mount{fstype: "tmpfs", root: k.fs.newInode(sIFDIR|01777, 0, 0)}
	tm.root.parent = tm.root
	k.attach(tm, sub.mnt, sub.ino)
	if look(t, k, th, "/a/sub").mnt != tm || look(t, k, th, "/mnt/x/sub").mnt == tm {
		t.Fatal("mount propagated into the non-recursive bind")
	}
	// MS_REC carries it; the copy is a mount of its own.
	y := look(t, k, th, "/mnt/y")
	if e := k.bindLocked(look(t, k, th, "/a"), y.mnt, y.ino, true); e != 0 {
		t.Fatalf("rbind: %d", e)
	}
	ys := look(t, k, th, "/mnt/y/sub")
	if ys.ino != tm.root || ys.mnt == tm {
		t.Fatal("rbind did not copy the submount")
	}
	// Rename and link between two mounts of one file system: EXDEV.
	o, _ := k.lookupLocked(th, lookupReq{dirfd: atFDCWD, path: "/mnt/x/b/c", wantParent: true})
	n, _ := k.lookupLocked(th, lookupReq{dirfd: atFDCWD, path: "/a/b/d", wantParent: true})
	if o.pmnt == n.pmnt {
		t.Fatal("two mounts share a parent mount")
	}
	// Read-only bind: creation refused through it, allowed through the source.
	xr := look(t, k, th, "/mnt/x")
	xr.mnt.flags |= msRdonly
	p1, _ := k.lookupLocked(th, lookupReq{dirfd: atFDCWD, path: "/mnt/x/new", wantParent: true})
	if _, e := k.newChildLocked(th.p, p1.pmnt, p1.parent, p1.last, sIFREG|0644); e != -EROFS {
		t.Fatalf("create through a read-only bind: %d", e)
	}
	p2, _ := k.lookupLocked(th, lookupReq{dirfd: atFDCWD, path: "/a/new", wantParent: true})
	if _, e := k.newChildLocked(th.p, p2.pmnt, p2.parent, p2.last, sIFREG|0644); e != 0 {
		t.Fatalf("create through the source: %d", e)
	}
	// Recursive bind with submounts: EBUSY unless detached, which takes the tree.
	if e := k.umountLocked(look(t, k, th, "/mnt/y"), 0); e != -EBUSY {
		t.Fatalf("umount with a submount: %d", e)
	}
	if e := k.umountLocked(look(t, k, th, "/mnt/y"), mntDetach); e != 0 {
		t.Fatalf("lazy umount: %d", e)
	}
	if look(t, k, th, "/mnt/y").mnt != k.rootMnt || len(k.mounts) != 2 {
		t.Fatalf("detached tree still attached: %d mounts", len(k.mounts))
	}
	// A file binds onto a file only.
	if e := k.bindLocked(look(t, k, th, "/a/b/c"), y.mnt, y.ino, false); e != -ENOTDIR {
		t.Fatalf("file onto a directory: %d", e)
	}
	f := look(t, k, th, "/bin/busybox")
	if e := k.bindLocked(look(t, k, th, "/a/b/c"), f.mnt, f.ino, false); e != 0 {
		t.Fatalf("file onto a file: %d", e)
	}
	if look(t, k, th, "/bin/busybox").ino != look(t, k, th, "/a/b/c").ino {
		t.Fatal("file bind not crossed")
	}
}
