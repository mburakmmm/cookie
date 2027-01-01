package linux

import (
	"strings"
	"time"
)

// File-system syscalls over the VFS (fs/namei.c, fs/open.c, fs/stat.c,
// fs/readdir.c semantics).

func (k *Kernel) pathArg(t *Thread, va uint64) (string, int64) {
	s, err := k.readString(t.p, va, pathMax)
	if err != nil {
		if err == errNameTooLong {
			return "", -ENAMETOOLONG
		}
		return "", -EFAULT
	}
	return s, 0
}

func (k *Kernel) sysOpenat(t *Thread, dirfd int, pathVA uint64, flags int, mode uint32) int64 {
	path, e := k.pathArg(t, pathVA)
	if e != 0 {
		return e
	}
	return k.openLocked(t, dirfd, path, flags, mode)
}

func (k *Kernel) openLocked(t *Thread, dirfd int, path string, flags int, mode uint32) int64 {
	return k.openFound(t, dirfd, path, flags, mode, 0, nil)
}

func (k *Kernel) openWith(t *Thread, dirfd int, path string, flags int, mode uint32, resolve int) int64 {
	return k.openFound(t, dirfd, path, flags, mode, resolve, nil)
}

// openInode opens what is known already (open_by_handle_at).
func (k *Kernel) openInode(t *Thread, m *mount, i *inode, flags int) int64 {
	return k.openFound(t, atFDCWD, "", flags, 0, 0, &lookupRes{mnt: m, ino: i})
}

func (k *Kernel) openFound(t *Thread, dirfd int, path string, flags int, mode uint32, resolve int, found *lookupRes) int64 {
	p := t.p
	if flags&oTmpfile == oTmpfile {
		return -EOPNOTSUPP // O_TMPFILE is not provided in M04
	}
	acc := flags & oAccmode
	if acc == 3 {
		return -EINVAL
	}
	if flags&oPath != 0 {
		flags &= oPath | oCloexec | oDirectory | oNofollow
		acc = oRDONLY
	}
	// As on Linux the descriptor comes first: without one nothing may be
	// created, and no device opened (a watchdog would start).
	if p.fds.full() {
		return -EMFILE
	}
	created := false
	var fz *fuseFile
	var e int64
	var ino, from *inode // (from: the directory where it is)
	var im *mount
	var dn *dent
	if flags&oCreat != 0 && flags&oPath == 0 {
		res, e := k.lookupLocked(t, lookupReq{dirfd: dirfd, path: path, wantParent: true, follow: flags&(oExcl|oNofollow) == 0, resolve: resolve})
		if e != 0 {
			return e
		}
		if res.last == "." || res.last == ".." || res.slashed {
			return -EISDIR
		}
		ino, im = res.ino, res.mnt
		at, name := res.at, res.name
		if ino != nil && flags&oExcl != 0 {
			return -EEXIST
		}
		if ino == nil {
			if res.parent.unlinked {
				return -ENOENT
			}
			if res.parent.cg != nil {
				return -EACCES // (there is no operation for it)
			}
			if res.parent.synth {
				return -ENOENT // procfs/sysfs have no create operation (Linux: ENOENT)
			}
			if roAt(res.pmnt, res.parent) {
				return -EROFS // before the permissions, as everywhere here
			}
			if !permitted(t.cred, res.parent, mayWrite|mayExec, false) || t.llCheck(res.pmnt, nil, res.parent, llMakeReg) != 0 {
				return -EACCES
			}
			var vname []uint16
			var vguid [16]byte
			if res.parent.efv != nil {
				if vname, vguid, e = efiCreate(res.last); e != 0 {
					return e
				}
			}
			var q *msgQueue
			if m := res.parent.mqOf(); m != nil {
				if q, e = k.newQueue(t, m, nil); e != 0 {
					return e
				}
			}
			var e int64
			perm := sIFREG | mode&07777&^uint32(t.fsys().umask)
			if res.parent.fz != nil {
				ino, fz, e = k.fuseCreateOpen(t, res.parent, res.last, perm, flags)
			} else {
				ino, e = k.newChildLocked(t, res.pmnt, res.parent, res.last, perm)
			}
			if e != 0 {
				if q != nil {
					k.queueGone(q)
				}
				return e
			}
			created, ino.mq = true, q
			if res.parent.efv != nil {
				k.efiAttach(ino, vname, vguid, efiRemovable(vname, &vguid))
			}
			im, at, name = res.pmnt, res.parent, res.last
			flags &^= oTrunc
			k.dirEvent(at, ino, name, inCreate)
		} else if ino.isLink() {
			return -ELOOP // O_NOFOLLOW (or O_EXCL) on a symlink
		}
		dn, from = dentOf(ino, at, name), at
	} else {
		var res lookupRes
		if found != nil {
			res = *found
		} else if res, e = k.lookupLocked(t, lookupReq{dirfd: dirfd, path: path, follow: flags&oNofollow == 0, resolve: resolve}); e != 0 {
			return e
		}
		ino, im = res.ino, res.mnt
		if ino.isLink() && flags&oPath == 0 {
			return -ELOOP
		}
		if flags&oPath == 0 || res.at != nil {
			dn = dentOf(ino, res.at, res.name)
		}
		if from = res.at; from == nil {
			from = res.was
		}
	}
	if flags&oDirectory != 0 && !ino.isDir() {
		return -ENOTDIR
	}
	if ino.nsKind != 0 && acc != oRDONLY {
		return -EPERM
	}
	made := ino
	if ino.gen != nil && flags&oPath == 0 { // procfs/sysfs file: contents generated now (seq_file style)
		if acc != oRDONLY && ino.set == nil {
			return -EACCES
		}
		if acc != oRDONLY && ino.efv != nil && ino.efv.immutable && !created {
			return -EPERM // FS_IMMUTABLE_FL (efivarfs)
		}
		k.reader = t.nss()
		snap := *ino
		snap.data, snap.gen = []byte(ino.gen(k, p)), nil
		if e := genErr(string(snap.data)); e != 0 {
			snap.data, snap.readErr = nil, e
		}
		if ino.efv == nil {
			from := ino
			snap.again = func() string {
				if from.ver != nil {
					snap.seen = *from.ver
				}
				k.reader = t.nss()
				return from.gen(k, p)
			}
			snap.served = ino.cg != nil // (what a group's file says is made when it is read)
			if ino.open != nil {
				ino.open(&snap)
			}
			if ino.ver != nil {
				snap.seen = *ino.ver
			}
		}
		ino = &snap
	}
	if m := ino.procMem; m != nil && flags&oPath == 0 {
		if m.p != p && !t.mayTrace(m.p, true) {
			return -EACCES
		}
		own := *ino
		own.procMem = &procMem{p: m.p, mm: m.p.mm}
		ino = &own
	}
	f := &openFile{k: k, kind: fileInode, ino: ino, mnt: im, dent: dn, flags: acc | flags&(oAppend|oNonblock|oDsync|oDirect|oNoatime|oLargefile)}
	if dirfd == atFDCWD || strings.HasPrefix(path, "/") {
		f.path, _ = k.realpathLocked(t, path)
	}
	if flags&oPath != 0 {
		f.pathOnly = true
		return p.fds.install(f, flags&oCloexec != 0)
	}
	if ino.isDir() && (acc != oRDONLY || flags&oTrunc != 0) {
		return -EISDIR
	}
	mask := 0
	if acc != oWRONLY {
		mask |= mayRead
	}
	if acc != oRDONLY || flags&oTrunc != 0 {
		mask |= mayWrite
	}
	if ino.barred {
		return -EPERM
	}
	if ino.fz != nil && !ino.lax() && !created {
		if e := k.fuseFresh(t, ino); e != 0 {
			return e
		}
	}
	if !permitted(t.cred, ino, mask, false) && !(created && ino.fz != nil) {
		return -EACCES
	}
	if mask&mayWrite != 0 && ino.isReg() && roAt(im, ino) {
		return -EROFS
	}
	if mask&mayWrite != 0 && ino.isReg() && k.running(ino) {
		return -ETXTBSY
	}
	if ft := ino.mode & sIFMT; (ft == sIFCHR || ft == sIFBLK) && im != nil && (im.flags&msNodev != 0 || im.by != nil) {
		return -EACCES // may_open_dev
	}
	if e := t.llOpen(f, im, made, from, acc, false); e != 0 {
		return e
	}
	if flags&oTrunc != 0 && f.denied&llTruncate != 0 {
		return -EACCES
	}
	switch ino.mode & sIFMT {
	case sIFCHR:
		d, e := k.openDevice(t, f, ino)
		if e != 0 {
			return e
		}
		f.kind, f.dev = fileDevice, d
		if tt, ok := d.(*tty); ok && tt.pty != nil {
			tt.pty.slaveOpened() // released in openFile.release
		}
		if tt, ok := d.(*tty); ok && flags&oNoctty == 0 && ino.rdev != 5<<8|1 {
			// open of a terminal by a session leader without one makes it
			// the controlling terminal (/dev/console never does).
			if p.sid == p.pid && p.ctty == nil && tt.sid == 0 {
				tt.sid, tt.pgrp, p.ctty = p.sid, p.pgid, tt
			}
		}
	case sIFIFO:
		if e := k.openFIFO(t, ino, f); e != 0 {
			return e
		}
	case sIFBLK:
		b := k.blockByRdev(ino.rdev)
		if b == nil {
			return -ENXIO
		}
		if e := k.blkOpenLocked(b, acc != oRDONLY, flags&oExcl != 0); e != 0 {
			return e
		}
		f.blk, f.blkExcl = b, flags&oExcl != 0
	case sIFSOCK, 0:
		return -ENXIO // a bound AF_UNIX name cannot be open()ed, nor can an anon inode by its /proc/<pid>/fd/N
	}
	if ino.fz != nil && (ino.isReg() || ino.isDir()) {
		if f.fz = fz; fz == nil {
			if e := k.fuseOpenFile(t, f, flags&^oCloexec); e != 0 {
				return e
			}
		}
		if flags&oTrunc != 0 && ino.fz.c.flags&fuseAtomicTrunc == 0 {
			if e := k.fuseSetSize(t, ino, 0); e != 0 {
				f.fuseReleased()
				return e
			}
		} else if flags&oTrunc != 0 {
			ino.fz.size, ino.fz.fresh = 0, time.Time{}
			ino.fuseStale()
		}
	} else if flags&oTrunc != 0 && ino.isReg() {
		if e := k.setSize(ino, 0); e != 0 {
			return e
		}
		ino.mtime, ino.ctime = wallNow(), wallNow()
	}
	fd := p.fds.install(f, flags&oCloexec != 0)
	if fd >= 0 {
		ino.openCount++
		f.counted = true
		k.fileEvent(f, inOpen)
		if flags&oTrunc != 0 && ino.isReg() {
			k.fileEvent(f, inModify)
		}
	} else if f.blk != nil {
		f.blk.closed(acc != oRDONLY, f.blkExcl)
	} else if f.fz != nil {
		f.fuseReleased()
	}
	return fd
}

// ---------------------------------------------------------------------------
// stat family
// ---------------------------------------------------------------------------

func (k *Kernel) statTarget(t *Thread, dirfd int, pathVA uint64, flags int) (*inode, int64) {
	_, i, e := k.statPlace(t, dirfd, pathVA, flags)
	return i, e
}

func (k *Kernel) statPlace(t *Thread, dirfd int, pathVA uint64, flags int) (*mount, *inode, int64) {
	if flags&^(atSymlinkNofollow|atEmptyPath|atNoAutomount) != 0 {
		return nil, nil, -EINVAL
	}
	var path string
	var e int64
	if pathVA != 0 || flags&atEmptyPath == 0 { // (no name at all is an empty one)
		path, e = k.pathArg(t, pathVA)
	}
	if e != 0 {
		return nil, nil, e
	}
	if path == "" && flags&atEmptyPath != 0 && dirfd != atFDCWD {
		f := t.p.fds.fd[dirfd]
		if f == nil {
			return nil, nil, -EBADF
		}
		i := k.fileInode(f.f)
		return f.f.mnt, i, k.fuseFresh(t, i)
	}
	res, e := k.lookupLocked(t, lookupReq{dirfd: dirfd, path: path, follow: flags&atSymlinkNofollow == 0, emptyOK: flags&atEmptyPath != 0})
	if e != 0 {
		return nil, nil, e
	}
	return res.mnt, res.ino, k.fuseFresh(t, res.ino)
}

// fileInode returns the inode behind an open file, synthesising one for
// pipes, eventfd and epoll (anonymous inodes).
func (k *Kernel) fileInode(f *openFile) *inode {
	if f.ino != nil {
		return f.ino
	}
	mode := uint32(sIFIFO | 0600)
	switch f.kind {
	case fileEventfd, fileEpoll, fileTimerfd, fileSignalfd, filePidfd, fileNotify, fileInotify, fileLandlock, fileFSContext:
		mode = 0600 // anon_inode: no file type bits
	}
	if f.kind == fileSocket {
		mode = sIFSOCK | 0777
	}
	if f.kind == fileDevice {
		mode = sIFCHR | 0620
	}
	ino := uint64(1)
	switch {
	case f.kind == fileSocket && f.sock != nil && f.sock.id != 0:
		ino = f.sock.id
	case f.kind == filePipe && f.pipe != nil:
		ino = f.pipe.id
	case f.kind == filePidfd:
		ino = f.pidfd.uniq
	}
	return &inode{ino: ino, mode: mode, nlink: 1, atime: bootTime, mtime: bootTime, ctime: bootTime}
}

func ts(b []byte, tm time.Time) {
	put64(b, uint64(tm.Unix()))
	put64(b[8:], uint64(tm.Nanosecond()))
}

func statBytes(ns *userNS, i *inode) []byte {
	b := make([]byte, statSize)
	putStatHead(b, uint64(fsKey(i)), i.ino, uint64(newEncodeDev(i.rdev)), i.mode, i.links(), ns.show(i.uid, false), ns.show(i.gid, true))
	size := inodeSize(i)
	if i.isLink() && i.fz == nil {
		size = int64(len(i.target))
	}
	if i.isDir() && i.x == nil && i.fz == nil {
		size = int64(40 + 20*len(i.ents)) // tmpfs reports a small directory size
	}
	put64(b[48:], uint64(size))
	put32(b[56:], pageSize)
	put64(b[64:], uint64((inodeSize(i)+511)/512))
	if i.x != nil {
		put64(b[64:], uint64(i.x.blocks512))
	}
	if i.fz != nil {
		put64(b[64:], i.fz.blocks)
		if i.fz.blksize != 0 {
			put32(b[56:], i.fz.blksize)
		}
	}
	at, mt, ct := i.atime, i.mtime, i.ctime
	if i.x != nil && i.x.fs.fat != nil {
		put32(b[56:], uint32(i.x.fs.fat.clusterSize()))
		at, mt = i.x.fs.fat.times(at, mt)
		if ct = mt; i.x.fs.fat.ex != nil { // one on-disk field, but only read there the next time
			_, ct = i.x.fs.fat.times(at, i.ctime)
		}
	}
	ts(b[72:], at)
	ts(b[88:], mt)
	ts(b[104:], ct)
	return b
}

// newEncodeDev: Linux new_encode_dev for a major<<8|minor pair.
func newEncodeDev(rdev uint32) uint32 {
	major, minor := rdev>>8, rdev&0xff
	return minor&0xff | major<<8 | (minor&^0xff)<<12
}

func (k *Kernel) sysNewfstatat(t *Thread, dirfd int, pathVA, buf uint64, flags int) int64 {
	ino, e := k.statTarget(t, dirfd, pathVA, flags)
	if e != 0 {
		return e
	}
	if k.copyOutLocked(t.p, buf, statBytes(t.cred.ns, ino)) != nil {
		return -EFAULT
	}
	return 0
}

func (k *Kernel) sysFstat(t *Thread, fd int, buf uint64) int64 {
	e := t.p.fds.fd[fd]
	if e == nil {
		return -EBADF
	}
	if r := k.fuseFresh(t, k.fileInode(e.f)); r != 0 {
		return r
	}
	if k.copyOutLocked(t.p, buf, statBytes(t.cred.ns, k.fileInode(e.f))) != nil {
		return -EFAULT
	}
	return 0
}

func (k *Kernel) sysStatx(t *Thread, dirfd int, pathVA uint64, flags int, mask uint32, buf uint64) int64 {
	if mask&0x80000000 != 0 { // STATX__RESERVED
		return -EINVAL
	}
	m, ino, e := k.statPlace(t, dirfd, pathVA, flags&^0x6000) // AT_STATX_SYNC_* are hints
	if e != 0 {
		return e
	}
	st := statBytes(t.cred.ns, ino)
	b := make([]byte, 256)
	put32(b[0:], 0x7ff)         // STATX_BASIC_STATS (no btime)
	put32(b[4:], le32(st[56:])) // blksize
	put32(b[16:], ino.links())
	put32(b[20:], t.cred.ns.show(ino.uid, false))
	put32(b[24:], t.cred.ns.show(ino.gid, true))
	b[28], b[29] = byte(ino.mode), byte(ino.mode>>8)
	put64(b[32:], ino.ino)
	put64(b[40:], le64(st[48:]))             // size
	put64(b[48:], le64(st[64:]))             // blocks
	for i, off := range []int{72, 104, 88} { // atime, ctime, mtime from stat order
		dst := []int{64, 96, 112}[i]
		put64(b[dst:], le64(st[off:]))
		put32(b[dst+8:], uint32(le64(st[off+8:])))
	}
	put32(b[128:], ino.rdev>>8)
	put32(b[132:], ino.rdev&0xff)
	dev := le64(st[0:]) // new_encode_dev, as in struct stat
	put32(b[136:], uint32(dev>>8)&0xfff)
	put32(b[140:], uint32(dev&0xff|dev>>12&0xfff00))
	put64(b[56:], 0x2000) // stx_attributes_mask: STATX_ATTR_MOUNT_ROOT
	if m != nil {
		if ino == m.root {
			put64(b[8:], 0x2000)
		}
		if mask&0x4000 != 0 { // STATX_MNT_ID_UNIQUE
			put32(b[0:], 0x7ff|0x4000)
			put64(b[144:], k.mountUniq(m))
		} else {
			put32(b[0:], 0x7ff|0x1000)
			put64(b[144:], uint64(k.mountID(m)))
		}
	}
	if k.copyOutLocked(t.p, buf, b) != nil {
		return -EFAULT
	}
	return 0
}

func (k *Kernel) sysFaccessat(t *Thread, dirfd int, pathVA uint64, mode, flags int) int64 {
	if mode&^7 != 0 || flags&^(atEaccess|atSymlinkNofollow|atEmptyPath) != 0 {
		return -EINVAL
	}
	path, e := k.pathArg(t, pathVA)
	if e != 0 {
		return e
	}
	res, e := k.lookupLocked(t, lookupReq{dirfd: dirfd, path: path, follow: flags&atSymlinkNofollow == 0, emptyOK: flags&atEmptyPath != 0})
	if e != 0 {
		return e
	}
	if mode != 0 && res.ino.barred {
		return -EPERM
	}
	if res.ino.fz != nil {
		if e := k.fuseFresh(t, res.ino); e != 0 {
			return e
		}
	}
	if mode != 0 && !res.ino.lax() && !permitted(t.cred, res.ino, mode, flags&atEaccess == 0) {
		return -EACCES
	}
	if res.ino.fz != nil {
		return k.fuseAccessOK(t, res.ino, mode)
	}
	return 0
}

// ---------------------------------------------------------------------------
// Directories
// ---------------------------------------------------------------------------

func (k *Kernel) sysGetdents64(t *Thread, fd int, buf, n uint64) int64 {
	return k.getdents(t, fd, buf, n, false)
}

// getdents: old is struct linux_dirent (amd64's first getdents), which has
// the type in its last byte.
func (k *Kernel) getdents(t *Thread, fd int, buf, n uint64, old bool) int64 {
	e := t.p.fds.fd[fd]
	if e == nil || e.f.pathOnly {
		return -EBADF
	}
	f := e.f
	if f.ino == nil || !f.ino.isDir() {
		return -ENOTDIR
	}
	d := f.ino
	if f.fz != nil {
		return k.fuseList(t, f, buf, n, old)
	}
	// Positions are stable cookies ("." 1, ".." 2, entries their creation
	// sequence), so entries removed or added during a listing do not make
	// it skip others (rm -r of a large directory).
	names := append([]string{".", ".."}, k.dirNames(t.p, d)...)
	pos := func(i int) int {
		if i < 2 {
			return i + 1
		}
		if s := d.seq[names[i]]; s != 0 {
			return s
		}
		return i + 1 // generated directories (procfs): their list order
	}
	var out []byte
	for i := 0; i < len(names); i++ {
		if pos(i) <= f.dpos {
			continue
		}
		name := names[i]
		var child *inode
		switch name {
		case ".":
			child = d
		case "..":
			_, child = k.dotdot(t.fsys(), f.mnt, d)
		default:
			child = k.child(t.p, d, name) // the entry itself, not a mount on it (as Linux readdir)
		}
		if child == nil {
			f.dpos = pos(i)
			continue
		}
		reclen := (19 + len(name) + 1 + 7) &^ 7 // (the same for both)
		if uint64(len(out)+reclen) > n {
			if len(out) == 0 {
				return -EINVAL
			}
			break
		}
		rec := make([]byte, reclen)
		put64(rec[0:], child.ino)
		put64(rec[8:], uint64(pos(i)))
		rec[16], rec[17] = byte(reclen), byte(reclen>>8)
		typ := byte((child.mode & sIFMT) >> 12) // DT_* = S_IFMT >> 12
		if old {
			rec[reclen-1] = typ
			copy(rec[18:], name)
		} else {
			rec[18] = typ
			copy(rec[19:], name)
		}
		out = append(out, rec...)
		f.dpos = pos(i)
	}
	if len(out) > 0 && k.copyOutLocked(t.p, buf, out) != nil {
		return -EFAULT
	}
	accessed(f, d)
	k.fileEvent(f, inAccess)
	return int64(len(out))
}

func (k *Kernel) parentFor(t *Thread, dirfd int, pathVA uint64) (lookupRes, int64) {
	path, e := k.pathArg(t, pathVA)
	if e != 0 {
		return lookupRes{}, e
	}
	return k.parentPath(t, dirfd, path)
}

// parentPath is parentFor for a path already in the kernel.
func (k *Kernel) parentPath(t *Thread, dirfd int, path string) (lookupRes, int64) {
	res, e := k.lookupLocked(t, lookupReq{dirfd: dirfd, path: path, wantParent: true})
	if e != 0 {
		return lookupRes{}, e
	}
	if res.parent.unlinked {
		return lookupRes{}, -ENOENT
	}
	if res.parent.synth && res.parent.cg == nil {
		return lookupRes{}, -EACCES // procfs/sysfs: nothing is created or removed here
	}
	return res, 0
}

// newPlace is where mknod, mkdir and symlink make something: what is there
// already comes before every other reason not to.
func (k *Kernel) newPlace(t *Thread, dirfd int, pathVA uint64) (lookupRes, int64) {
	path, e := k.pathArg(t, pathVA)
	if e != 0 {
		return lookupRes{}, e
	}
	res, e := k.lookupLocked(t, lookupReq{dirfd: dirfd, path: path, wantParent: true})
	if e != 0 {
		return lookupRes{}, e
	}
	if res.ino != nil || res.last == "." || res.last == ".." {
		return lookupRes{}, -EEXIST
	}
	return k.parentPathNew(t, dirfd, path)
}

// parentForNew is parentFor for mknod, mkdir, symlink, link and rename:
// efivarfs and mqueue have none of them (Linux: EPERM, the operation is missing).
func (k *Kernel) parentForNew(t *Thread, dirfd int, pathVA uint64) (lookupRes, int64) {
	path, e := k.pathArg(t, pathVA)
	if e != 0 {
		return lookupRes{}, e
	}
	return k.parentPathNew(t, dirfd, path)
}

func (k *Kernel) parentPathNew(t *Thread, dirfd int, path string) (lookupRes, int64) {
	res, e := k.parentPath(t, dirfd, path)
	if e == 0 && (res.parent.efv != nil || res.parent.mqOf() != nil) {
		return lookupRes{}, -EPERM
	}
	return res, e
}

func (k *Kernel) sysMknodat(t *Thread, dirfd int, pathVA uint64, mode uint32, dev uint64, dir bool) int64 {
	res, e := k.newPlace(t, dirfd, pathVA)
	if e != 0 {
		return e
	}
	if res.slashed && !dir {
		return -ENOENT
	}
	if roAt(res.pmnt, res.parent) {
		return -EROFS
	}
	typ := mode & sIFMT
	if dir {
		typ = sIFDIR
	} else if typ == 0 {
		typ = sIFREG
	}
	switch typ {
	case sIFCHR, sIFBLK:
		if t.llCheck(res.pmnt, nil, res.parent, llMake(typ)) != 0 {
			return -EACCES
		}
		if !t.cred.can(capMknod) {
			return -EPERM
		}
	case sIFREG, sIFIFO, sIFDIR:
	case sIFSOCK:
		return -EOPNOTSUPP // unix sockets come with networking
	default:
		return -EINVAL
	}
	if !permitted(t.cred, res.parent, mayWrite|mayExec, false) || t.llCheck(res.pmnt, nil, res.parent, llMake(typ)) != 0 {
		return -EACCES
	}
	perm := mode & 07777
	if dir {
		perm = mode & 01777
	}
	if res.parent.cg != nil {
		if typ == sIFREG {
			return -EACCES
		}
		if !dir {
			return -EPERM
		}
		r := k.cgMkdir(t, res.parent, res.last, perm&^uint32(t.fsys().umask))
		if i := res.parent.ents[res.last]; r == 0 && i != nil {
			k.dirEvent(res.parent, i, res.last, inCreate)
		}
		return r
	}
	if res.parent.fz != nil && (typ == sIFCHR || typ == sIFBLK) {
		i, e := k.fuseCreateNode(t, res.parent, res.last, typ|(perm&^uint32(t.fsys().umask)), uint32(dev>>8)&0xfff<<8|uint32(dev&0xff))
		if e == 0 {
			k.dirEvent(res.parent, i, res.last, inCreate)
		}
		return e
	}
	i, e := k.newChildLocked(t, res.pmnt, res.parent, res.last, typ|(perm&^uint32(t.fsys().umask)))
	if e != 0 {
		return e
	}
	if typ == sIFCHR || typ == sIFBLK {
		major, minor := uint32(dev>>8)&0xfff, uint32(dev&0xff|dev>>12&0xfff00)
		i.rdev = major<<8 | minor&0xff
	}
	k.dirEvent(res.parent, i, res.last, inCreate)
	return 0
}

func (k *Kernel) sysUnlinkat(t *Thread, dirfd int, pathVA uint64, flags int) int64 {
	if flags&^atRemovedir != 0 {
		return -EINVAL
	}
	path, e := k.pathArg(t, pathVA)
	if e != 0 {
		return e
	}
	return k.unlinkLocked(t, dirfd, path, flags)
}

func (k *Kernel) unlinkLocked(t *Thread, dirfd int, path string, flags int) int64 {
	res, e := k.parentPath(t, dirfd, path)
	if e != 0 {
		return e
	}
	rmdir := flags&atRemovedir != 0
	switch res.last {
	case ".":
		if rmdir {
			return -EINVAL
		}
		return -EISDIR
	case "..":
		if rmdir {
			return -ENOTEMPTY
		}
		return -EISDIR
	}
	if roAt(res.pmnt, res.parent) {
		return -EROFS // before anything is looked at or, on efivarfs, deleted
	}
	v := res.parent.ents[res.last]
	if v == nil {
		return -ENOENT
	}
	if res.slashed && !v.isDir() {
		return -ENOTDIR
	}
	remove := uint32(llRemoveFile)
	if rmdir {
		remove = llRemoveDir
	}
	if e := t.llCheck(res.pmnt, nil, res.parent, remove); e != 0 {
		return e
	}
	if !mayDelete(t.cred, res.parent, v) {
		if !permitted(t.cred, res.parent, mayWrite|mayExec, false) {
			return -EACCES
		}
		return -EPERM // sticky directory
	}
	if res.covered {
		return -EBUSY // a mount point (here, through this mount)
	}
	if v.cg != nil && !rmdir && !v.isDir() || v.x != nil && v.x.swap {
		return -EPERM // (or a swap file)
	}
	if rmdir {
		if !v.isDir() {
			return -ENOTDIR
		}
		if v.cg != nil {
			r := k.cgRmdir(v)
			if r == 0 {
				k.dirEvent(res.parent, v, res.last, inDelete)
			}
			return r
		}
		if e := k.dirLoad(v); e != 0 {
			return e
		}
		if len(v.ents) > 0 && v.fz == nil {
			return -ENOTEMPTY
		}
		if v == t.fsys().root {
			return -EBUSY
		}
	} else if v.isDir() {
		return -EISDIR
	}
	if v.fz != nil {
		return k.fuseUnlink(t, res.parent, res.last, v, rmdir)
	}
	if v.efv != nil && !rmdir { // last: the firmware variable goes now
		if e := k.efiUnlink(v); e != 0 {
			return e
		}
	}
	return k.nameGone(res.parent, res.last, v)
}

// nameGone takes the name of v, which may go, out of dir.
func (k *Kernel) nameGone(dir *inode, name string, v *inode) int64 {
	k.fs.unlink(dir, name)
	dentsMoved(v, dir, name, nil, "")
	if !v.isDir() {
		k.tell(v, inAttrib, "", 0, false)
	}
	k.entryGone(v)
	k.dirEvent(dir, v, name, inDelete)
	return 0
}

func (k *Kernel) sysSymlinkat(t *Thread, targetVA uint64, dirfd int, pathVA uint64) int64 {
	target, e := k.pathArg(t, targetVA)
	if e != 0 {
		return e
	}
	if target == "" {
		return -ENOENT
	}
	res, e := k.newPlace(t, dirfd, pathVA)
	if e != 0 {
		return e
	}
	if roAt(res.pmnt, res.parent) {
		return -EROFS
	}
	if !permitted(t.cred, res.parent, mayWrite|mayExec, false) || t.llCheck(res.pmnt, nil, res.parent, llMakeSym) != 0 {
		return -EACCES
	}
	if res.parent.cg != nil {
		return -EPERM
	}
	if d := res.parent; d.fz != nil {
		i, r := k.fuseMake(t, d, res.last, fuseSymlink, append(fuseName(res.last), fuseName(target)...))
		if r.err == 0 {
			k.dirEvent(d, i, res.last, inCreate)
		}
		return r.err
	}
	i, e := k.newChildLocked(t, res.pmnt, res.parent, res.last, sIFLNK|0777)
	if e != 0 {
		return e
	}
	i.target = target
	if i.x != nil && len(target) >= 60 { // slow symlink: target in a data block
		if err := i.x.fs.writeLinkTarget(i.x, target); err != nil {
			return ext2Errno(err)
		}
	}
	k.dirEvent(res.parent, i, res.last, inCreate)
	return 0
}

func (k *Kernel) sysLinkat(t *Thread, olddir int, oldVA uint64, newdir int, newVA uint64, flags int) int64 {
	if flags&^(atSymlinkFollow|atEmptyPath) != 0 {
		return -EINVAL
	}
	op, e := k.pathArg(t, oldVA)
	if e != 0 {
		return e
	}
	src, e := k.lookupLocked(t, lookupReq{dirfd: olddir, path: op, follow: flags&atSymlinkFollow != 0, emptyOK: flags&atEmptyPath != 0})
	if e != 0 {
		return e
	}
	res, e := k.parentForNew(t, newdir, newVA)
	if e == 0 && (fsKey(res.parent) != fsKey(src.ino) || res.pmnt != src.mnt) {
		return -EXDEV // another file system, or another mount of it
	}
	if e == 0 && roAt(res.pmnt, res.parent) {
		return -EROFS
	}
	if e != 0 {
		return e
	}
	if res.ino != nil || res.last == "." || res.last == ".." {
		return -EEXIST
	}
	if !permitted(t.cred, res.parent, mayWrite|mayExec, false) {
		return -EACCES
	}
	// protected_hardlinks (Linux default 1): the owner, or read+write access.
	if c := t.cred; !src.ino.lax() && !c.owns(src.ino) &&
		(!src.ino.isReg() || src.ino.mode&sISUID != 0 || !permitted(c, src.ino, mayRead|mayWrite, false)) {
		return -EPERM
	}
	if src.ino.isDir() {
		src.at = src.ino.parent
	}
	if src.at != nil {
		if e := t.llMove(src.mnt, src.ino, src.at, nil, res.parent, false, false); e != 0 {
			return e
		}
	}
	if src.ino.isDir() {
		return -EPERM
	}
	if d := res.parent; d.fz != nil {
		b := make([]byte, 8)
		put64(b, src.ino.fz.id)
		i, r := k.fuseMake(t, d, res.last, fuseLink, append(b, fuseName(res.last)...))
		if r.err == 0 {
			k.dirEvent(d, i, res.last, inCreate)
		}
		return r.err
	}
	if e := k.dirLoad(res.parent); e != 0 {
		return e
	}
	if src.ino.x != nil && src.ino.x.fs.fat != nil {
		return -EPERM // vfat has no hard links
	}
	if !src.ino.tm.addInode() {
		return -ENOSPC
	}
	src.ino.nlink++
	src.ino.ctime = wallNow()
	k.fs.link(res.parent, res.last, src.ino)
	k.tell(src.ino, inAttrib, "", 0, false)
	k.dirEvent(res.parent, src.ino, res.last, inCreate)
	return 0
}

const renameNoreplace, renameExchange, renameWhiteout = 1, 2, 4

func (k *Kernel) sysRenameat2(t *Thread, olddir int, oldVA uint64, newdir int, newVA uint64, flags int) int64 {
	if flags&^(renameNoreplace|renameExchange) != 0 || flags == renameNoreplace|renameExchange {
		return -EINVAL
	}
	op, e := k.pathArg(t, oldVA)
	if e != 0 {
		return e
	}
	np, e := k.pathArg(t, newVA)
	if e != 0 {
		return e
	}
	return k.renameLocked(t, olddir, op, newdir, np, flags)
}

func (k *Kernel) renameLocked(t *Thread, olddir int, op string, newdir int, np string, flags int) int64 {
	o, e := k.parentPathNew(t, olddir, op)
	if e != 0 {
		return e
	}
	n, e := k.parentPathNew(t, newdir, np)
	if e != 0 {
		return e
	}
	if o.last == "." || o.last == ".." || n.last == "." || n.last == ".." {
		return -EBUSY
	}
	if fsKey(o.parent) != fsKey(n.parent) || o.pmnt != n.pmnt {
		return -EXDEV // another file system, or another mount of it
	}
	if roAt(o.pmnt, o.parent) {
		return -EROFS
	}
	src := o.parent.ents[o.last]
	if src == nil {
		return -ENOENT
	}
	if o.parent.cg != nil {
		return -EPERM
	}
	if o.covered || n.covered {
		return -EBUSY // renaming a mount point, or over one
	}
	dst := n.parent.ents[n.last]
	for _, d := range []*inode{o.parent, n.parent, src, dst} { // about to be judged or rewritten
		if d != nil {
			if e := k.dirLoad(d); e != 0 {
				return e
			}
		}
	}
	exchange := flags&renameExchange != 0
	if exchange && dst == nil {
		return -ENOENT
	}
	if flags&renameNoreplace != 0 && dst != nil {
		return -EEXIST
	}
	if src != dst { // neither may be moved below itself: that cuts a cycle off the tree
		if src.isDir() && isAncestor(src, n.parent) {
			return -EINVAL
		}
		if dst != nil && dst.isDir() && isAncestor(dst, o.parent) {
			if exchange {
				return -EINVAL
			}
			return -ENOTEMPTY
		}
	}
	if e := t.llMove(o.pmnt, src, o.parent, dst, n.parent, true, exchange); e != 0 {
		return e
	}
	c := t.cred
	if !mayDelete(c, o.parent, src) || !permitted(c, n.parent, mayWrite|mayExec, false) {
		return -EACCES
	}
	if dst != nil && !mayDelete(c, n.parent, dst) {
		return -EACCES
	}
	if src.x != nil && src.x.swap || dst != nil && dst.x != nil && dst.x.swap {
		return -EPERM
	}
	if src == dst {
		return 0
	}
	if o.parent != n.parent && // a directory that changes parent has its ".." rewritten
		(src.isDir() && !permitted(c, src, mayWrite, false) || exchange && dst.isDir() && !permitted(c, dst, mayWrite, false)) {
		return -EACCES
	}
	if src.fz != nil {
		return k.fuseRename(t, o.parent, o.last, n.parent, n.last, src, dst, flags)
	}
	if exchange {
		for _, d := range []*inode{o.parent, n.parent, src, dst} {
			dirChanged(d) // the lists, and ".." of a moved directory
		}
		if src.isDir() != dst.isDir() && o.parent != n.parent {
			from, to := o.parent, n.parent
			if dst.isDir() {
				from, to = to, from
			}
			from.nlink--
			to.nlink++
		}
		o.parent.ents[o.last], n.parent.ents[n.last] = dst, src
		if src.isDir() {
			src.parent = n.parent
		}
		if dst.isDir() {
			dst.parent = o.parent
		}
		dentsMoved(src, o.parent, o.last, n.parent, n.last)
		dentsMoved(dst, n.parent, n.last, o.parent, o.last)
		k.moved(o.parent, o.last, n.parent, n.last, src, nil)
		k.moved(n.parent, n.last, o.parent, o.last, dst, nil)
		return 0
	}
	if n.parent.x != nil && n.parent.x.fs.fat != nil && (dst == nil || dst.isDir() == src.isDir()) {
		if err := n.parent.x.fs.fat.reserve(n.parent, n.last); err != nil {
			return ext2Errno(err)
		}
	}
	if dst != nil {
		switch {
		case src.isDir() && !dst.isDir():
			return -ENOTDIR
		case !src.isDir() && dst.isDir():
			return -EISDIR
		case dst.isDir() && len(dst.ents) > 0:
			return -ENOTEMPTY
		}
		k.fs.unlink(n.parent, n.last)
		dentsMoved(dst, n.parent, n.last, nil, "")
	}
	k.fs.unlink(o.parent, o.last)
	if !src.isDir() {
		src.nlink++ // unlink dropped it; the move keeps the count
		src.unlinked = false
	} else {
		src.nlink, src.unlinked = 2+countDirs(src), false
	}
	k.fs.link(n.parent, n.last, src)
	dentsMoved(src, o.parent, o.last, n.parent, n.last)
	k.moved(o.parent, o.last, n.parent, n.last, src, dst)
	if dst != nil {
		k.entryGone(dst)
	}
	return 0
}

// isAncestor reports whether d is dir or a directory above it.
func isAncestor(d, dir *inode) bool {
	for ; dir != d; dir = dir.parent {
		if dir == nil {
			return false
		}
		if dir == dir.parent {
			return false
		}
	}
	return true
}

func countDirs(d *inode) uint32 {
	n := uint32(0)
	for _, c := range d.ents {
		if c.isDir() {
			n++
		}
	}
	return n
}

func (k *Kernel) sysReadlinkat(t *Thread, dirfd int, pathVA, buf, size uint64) int64 {
	if int64(size) <= 0 {
		return -EINVAL
	}
	path, e := k.pathArg(t, pathVA)
	if e != 0 {
		return e
	}
	res, e := k.lookupLocked(t, lookupReq{dirfd: dirfd, path: path, emptyOK: true})
	if e != 0 {
		return e
	}
	if !res.ino.isLink() {
		return -EINVAL
	}
	if o := res.ino.guard; o != nil && o != t.p && !t.mayTrace(o, true) {
		return -EACCES
	}
	tg := k.linkTarget(t.p, res.ino)
	if res.ino.fz != nil {
		if _, e := k.fuseReadlink(res.ino); e != 0 {
			return e
		}
	}
	if uint64(len(tg)) > size {
		tg = tg[:size]
	}
	if k.copyOutLocked(t.p, buf, []byte(tg)) != nil {
		return -EFAULT
	}
	return int64(len(tg))
}

// ---------------------------------------------------------------------------
// Attributes
// ---------------------------------------------------------------------------

func (k *Kernel) locAt(t *Thread, dirfd int, pathVA uint64, follow bool) (*mount, *inode, int64) {
	path, e := k.pathArg(t, pathVA)
	if e != 0 {
		return nil, nil, e
	}
	res, e := k.lookupLocked(t, lookupReq{dirfd: dirfd, path: path, follow: follow})
	return res.mnt, res.ino, e
}

// chmod, chown and utimes change the inode: EROFS on a read-only mount
// before any permission check (mnt_want_write).
func (k *Kernel) chmodLocked(t *Thread, m *mount, i *inode, mode uint32) int64 {
	if roAt(m, i) {
		return -EROFS
	}
	if i.mode&sIFMT == sIFLNK {
		return -EOPNOTSUPP
	}
	c := t.cred
	if !c.owns(i) && !i.lax() {
		return -EPERM
	}
	mode &= 07777
	if i.fz != nil {
		b := make([]byte, 88)
		put32(b[68:], i.mode&sIFMT|mode)
		return k.fuseSetattr(t, i, fattrMode, b)
	}
	if i.x != nil && i.x.fs.fat != nil {
		var e int64
		if mode, e = i.x.fs.fat.chmod(i, mode); e != 0 {
			return e
		}
	}
	if !i.isDir() && c.FSGID != i.gid && !c.inGroup(i.gid) && !c.canOn(i, capFsetid) {
		mode &^= sISGID
	}
	i.mode = i.mode&sIFMT | mode
	i.ctime = wallNow()
	return 0
}

func (k *Kernel) chownLocked(t *Thread, m *mount, i *inode, uid, gid uint32) int64 {
	if roAt(m, i) {
		return -EROFS
	}
	c := t.cred
	u, g := c.ns.out(uid, false), c.ns.out(gid, true)
	if u == noID && uid != noID || g == noID && gid != noID {
		return -EINVAL // nobody here is called so
	}
	uid, gid = u, g
	if !c.canOn(i, capChown) && !i.lax() {
		if uid != ^uint32(0) && (c.FSUID != i.uid || uid != i.uid) {
			return -EPERM
		}
		if gid != ^uint32(0) && (c.FSUID != i.uid || gid != i.gid && gid != c.FSGID && !c.inGroup(gid)) {
			return -EPERM
		}
	}
	if i.x != nil && i.x.fs.fat != nil && (uid != ^uint32(0) && uid != i.uid || gid != ^uint32(0) && gid != i.gid) {
		return -EPERM // vfat stores no owner
	}
	if i.fz != nil {
		b, v := make([]byte, 88), uint32(0)
		if uid != ^uint32(0) {
			put32(b[76:], i.fz.c.ns.show(uid, false))
			v |= fattrUID
		}
		if gid != ^uint32(0) {
			put32(b[80:], i.fz.c.ns.show(gid, true))
			v |= fattrGID
		}
		return k.fuseSetattr(t, i, v, b)
	}
	oldGID := i.gid
	if uid != ^uint32(0) {
		i.uid = uid
	}
	if gid != ^uint32(0) {
		i.gid = gid
	}
	if !i.isDir() && !i.isLink() {
		i.mode &^= sISUID
		if i.mode&0010 != 0 || c.FSGID != oldGID && !c.inGroup(oldGID) && !c.canOn(i, capFsetid) {
			i.mode &^= sISGID
		}
	}
	i.ctime = wallNow()
	return 0
}

// sysFchmodat serves fchmodat (flags 0) and fchmodat2.
func (k *Kernel) sysFchmodat(t *Thread, dirfd int, pathVA uint64, mode uint32, flags int) int64 {
	if flags&^(atSymlinkNofollow|atEmptyPath) != 0 {
		return -EINVAL
	}
	path, e := k.pathArg(t, pathVA)
	if e != 0 {
		return e
	}
	res, e := k.lookupLocked(t, lookupReq{dirfd: dirfd, path: path, follow: flags&atSymlinkNofollow == 0, emptyOK: flags&atEmptyPath != 0})
	if e != 0 {
		return e
	}
	return k.attrib(res, k.chmodLocked(t, res.mnt, res.ino, mode))
}

func (k *Kernel) sysFchownat(t *Thread, dirfd int, pathVA uint64, uid, gid uint32, flags int) int64 {
	if flags&^(atSymlinkNofollow|atEmptyPath) != 0 {
		return -EINVAL
	}
	path, e := k.pathArg(t, pathVA)
	if e != 0 {
		return e
	}
	res, e := k.lookupLocked(t, lookupReq{dirfd: dirfd, path: path, follow: flags&atSymlinkNofollow == 0, emptyOK: flags&atEmptyPath != 0})
	if e != 0 {
		return e
	}
	return k.attrib(res, k.chownLocked(t, res.mnt, res.ino, uid, gid))
}

// attrib tells that r, a change of what res found, was one.
func (k *Kernel) attrib(res lookupRes, r int64) int64 {
	if r == 0 {
		k.event(res.ino, res.at, res.name, inAttrib)
	}
	return r
}

// fdRes is what a lookup of the open file fd would have found.
func (k *Kernel) fdRes(t *Thread, fd int) lookupRes {
	e := t.p.fds.fd[fd]
	if e == nil {
		return lookupRes{}
	}
	r := lookupRes{ino: k.fileInode(e.f), mnt: e.f.mnt}
	if d := e.f.dent; d != nil {
		if r.ino = d.ino; !d.gone {
			r.at, r.name = d.dir, d.name
		}
	}
	return r
}

func (k *Kernel) fdLoc(t *Thread, fd int) (*mount, *inode, int64) {
	e := t.p.fds.fd[fd]
	if e == nil {
		return nil, nil, -EBADF
	}
	return e.f.mnt, k.fileInode(e.f), 0
}

const utimeNow, utimeOmit = 1<<30 - 1, 1<<30 - 2

func (k *Kernel) sysUtimensat(t *Thread, dirfd int, pathVA, times uint64, flags int) int64 {
	if times == 0 {
		return k.setTimes(t, dirfd, pathVA, nil, flags)
	}
	var b [32]byte
	if k.copyInLocked(t.p, times, b[:]) != nil {
		return -EFAULT
	}
	return k.setTimes(t, dirfd, pathVA, b[:], flags)
}

// setTimes: b holds two struct timespec, or is nil for now.
func (k *Kernel) setTimes(t *Thread, dirfd int, pathVA uint64, b []byte, flags int) int64 {
	if flags&^(atSymlinkNofollow|atEmptyPath) != 0 {
		return -EINVAL
	}
	var i *inode
	var m *mount
	var res lookupRes
	if pathVA == 0 { // futimens
		res = k.fdRes(t, dirfd)
		var e int64
		if m, i, e = k.fdLoc(t, dirfd); e != 0 {
			return e
		}
	} else {
		path, e := k.pathArg(t, pathVA)
		if e != 0 {
			return e
		}
		res, e = k.lookupLocked(t, lookupReq{dirfd: dirfd, path: path, follow: flags&atSymlinkNofollow == 0, emptyOK: flags&atEmptyPath != 0})
		if e != 0 {
			return e
		}
		i, m = res.ino, res.mnt
	}
	if roAt(m, i) {
		return -EROFS
	}
	now := wallNow()
	at, mt := now, now
	explicit := false
	if b != nil {
		pick := func(o int, cur time.Time) (time.Time, int64) {
			sec, ns := int64(le64(b[o:])), int64(le64(b[o+8:]))
			switch ns {
			case utimeNow:
				return now, 0
			case utimeOmit:
				return cur, 0
			}
			if ns < 0 || ns >= 1e9 {
				return cur, -EINVAL
			}
			explicit = true
			return time.Unix(sec, ns), 0
		}
		var e int64
		if at, e = pick(0, i.atime); e != 0 {
			return e
		}
		if mt, e = pick(16, i.mtime); e != 0 {
			return e
		}
	}
	c := t.cred
	if !c.owns(i) && !i.lax() {
		if explicit {
			return -EPERM
		}
		if !permitted(c, i, mayWrite, false) {
			return -EACCES
		}
	}
	omit := func(o int) bool { return b != nil && int64(le64(b[o+8:])) == utimeOmit }
	if i.fz != nil {
		if e := k.fuseSetTimes(t, i, at, mt, b, omit); e != 0 {
			return e
		}
	} else {
		i.atime, i.mtime, i.ctime = at, mt, now
	}
	switch {
	case !omit(0) && !omit(16):
		k.event(i, res.at, res.name, inAttrib)
	case !omit(0):
		k.event(i, res.at, res.name, inAccess)
	case !omit(16):
		k.event(i, res.at, res.name, inModify)
	}
	return 0
}

func (k *Kernel) truncateLocked(t *Thread, i *inode, size int64) int64 {
	if size < 0 {
		return -EINVAL
	}
	if lim := t.p.rlim[rlimFSIZE].cur; lim != rlimInf && uint64(size) > lim && size > k.isize(i) {
		k.sendThreadSignalLocked(t, sigXFSZ, sigInfo{code: siKernel})
		return -EFBIG // inode_newsize_ok
	}
	if i.isDir() {
		return -EISDIR
	}
	if !i.isReg() {
		return -EINVAL
	}
	if i.fz != nil {
		return k.fuseSetSize(t, i, size)
	}
	if size > tmpfsLimit && i.x == nil {
		return -EFBIG
	}
	if old := k.isize(i); i.seals&sealShrink != 0 && size < old || i.seals&sealGrow != 0 && size > old {
		return -EPERM
	}
	if e := k.setSize(i, size); e != 0 {
		return e
	}
	i.mtime, i.ctime = wallNow(), wallNow()
	return 0
}

func (k *Kernel) sysTruncate(t *Thread, pathVA uint64, size int64) int64 {
	path, e := k.pathArg(t, pathVA)
	if e != 0 {
		return e
	}
	res, e := k.lookupLocked(t, lookupReq{dirfd: atFDCWD, path: path, follow: true})
	if e != 0 {
		return e
	}
	m, i := res.mnt, res.ino
	if i.isReg() && roAt(m, i) {
		return -EROFS
	}
	if !i.isDir() && !permitted(t.cred, i, mayWrite, false) {
		return -EACCES
	}
	if i.isReg() && k.running(i) {
		return -ETXTBSY
	}
	if !i.isDir() {
		if e := t.llCheck(m, i, res.at, llTruncate); e != 0 {
			return e
		}
	}
	r := k.truncateLocked(t, i, size)
	if r == 0 {
		k.event(i, res.at, res.name, inModify)
	}
	return r
}

func (k *Kernel) sysFtruncate(t *Thread, fd int, size int64) int64 {
	e := t.p.fds.fd[fd]
	if e == nil || e.f.pathOnly {
		return -EBADF
	}
	if e.f.kind != fileInode || !e.f.writable() {
		return -EINVAL
	}
	if e.f.denied&llTruncate != 0 {
		return -EACCES
	}
	r := k.truncateLocked(t, e.f.ino, size)
	if r == 0 {
		k.fileEvent(e.f, inModify)
	}
	return r
}

// ---------------------------------------------------------------------------
// cwd / root / umask / statfs / sendfile
// ---------------------------------------------------------------------------

func (k *Kernel) chdirTo(t *Thread, m *mount, i *inode) int64 {
	if !i.isDir() {
		return -ENOTDIR
	}
	if !permitted(t.cred, i, mayExec, false) {
		return -EACCES
	}
	if i.fz != nil {
		if e := k.fuseAccessOK(t, i, mayExec); e != 0 {
			return e
		}
	}
	t.fsys().cwdM, t.fsys().cwd = m, i
	return 0
}

func (k *Kernel) sysChdir(t *Thread, pathVA uint64) int64 {
	m, i, e := k.locAt(t, atFDCWD, pathVA, true)
	if e != 0 {
		return e
	}
	return k.chdirTo(t, m, i)
}

func (k *Kernel) sysFchdir(t *Thread, fd int) int64 {
	e := t.p.fds.fd[fd]
	if e == nil {
		return -EBADF
	}
	if e.f.ino == nil {
		return -ENOTDIR
	}
	return k.chdirTo(t, e.f.mnt, e.f.ino)
}

func (k *Kernel) sysChroot(t *Thread, pathVA uint64) int64 {
	m, i, e := k.locAt(t, atFDCWD, pathVA, true)
	if e != 0 {
		return e
	}
	if !i.isDir() {
		return -ENOTDIR
	}
	if !permitted(t.cred, i, mayExec, false) {
		return -EACCES
	}
	if !t.cred.has(capSysChroot) {
		return -EPERM
	}
	t.fsys().rootM, t.fsys().root = m, i
	return 0
}

func (k *Kernel) sysGetcwd(t *Thread, buf, size uint64) int64 {
	path, ok := k.pathOf(t.fsys(), t.fsys().cwdM, t.fsys().cwd)
	if !ok {
		return -ENOENT
	}
	if uint64(len(path)+1) > size {
		return -ERANGE
	}
	if k.copyOutLocked(t.p, buf, append([]byte(path), 0)) != nil {
		return -EFAULT
	}
	return int64(len(path) + 1)
}

func (k *Kernel) statfsBytes() []byte {
	b := make([]byte, 120)
	total := uint64(tmpfsLimit / pageSize)
	free := total - uint64(k.fs.used/pageSize)
	put64(b[0:], tmpfsMagic)
	put64(b[8:], pageSize)
	put64(b[16:], total)
	put64(b[24:], free)
	put64(b[32:], free)
	put64(b[40:], 1<<20) // files
	put64(b[48:], 1<<20-k.fs.nextIno)
	put64(b[64:], nameMax)
	put64(b[72:], pageSize)
	return b
}

func (k *Kernel) sysStatfs(t *Thread, pathVA, buf uint64) int64 {
	m, i, e := k.locAt(t, atFDCWD, pathVA, true)
	if e != 0 {
		return e
	}
	return k.statfsOut(t, m, i, buf)
}

func (k *Kernel) sysFstatfs(t *Thread, fd int, buf uint64) int64 {
	e := t.p.fds.fd[fd]
	if e == nil {
		return -EBADF
	}
	if e.f.ino == nil { // pipes, sockets, anonymous files: their pseudo file systems
		magic := uint64(0x09041934) // anon_inodefs
		switch e.f.kind {
		case filePipe:
			magic = 0x50495045
		case fileSocket:
			magic = 0x534f434b
		case filePidfd:
			magic = 0x50494446
		}
		b := simpleStatfs(magic)
		put64(b[80:], 0x20) // ST_VALID
		if k.copyOutLocked(t.p, buf, b) != nil {
			return -EFAULT
		}
		return 0
	}
	return k.statfsOut(t, e.f.mnt, e.f.ino, buf)
}

// simpleStatfs: one without blocks (simple_statfs).
func simpleStatfs(magic uint64) []byte {
	b := make([]byte, 120)
	put64(b[0:], magic)
	put64(b[8:], pageSize)
	put64(b[64:], nameMax)
	put64(b[72:], pageSize)
	return b
}

// statfsOut: the file system of i, with f_flags from the mount it is
// reached through, as calculate_f_flags: ST_VALID, ST_RELATIME and
// ST_RDONLY / ST_NOSUID / ST_NODEV / ST_NOEXEC.
func (k *Kernel) statfsOut(t *Thread, m *mount, i *inode, buf uint64) int64 {
	b := k.statfsBytes()
	if i.fz != nil {
		var e int64
		if b, e = k.fuseStatfs(t, i); e != 0 {
			return e
		}
	} else if i.x != nil {
		b = i.x.fs.statfs()
	} else if i.tm != nil {
		i.tm.statfs(b)
	}
	if i.mqOf() != nil {
		b = simpleStatfs(mqMagic)
	}
	if i.cg != nil {
		b = simpleStatfs(cgroupMagic)
	} else if i.nsKind != 0 {
		b = simpleStatfs(0x6e736673)
	} else if m != nil {
		switch m.fstype {
		case "proc":
			b = simpleStatfs(0x9fa0)
		case "sysfs":
			b = simpleStatfs(0x62656572)
		case "devpts":
			b = simpleStatfs(0x1cd1)
		}
	}
	if m != nil && m.fstype == "efivarfs" {
		b = make([]byte, 120)
		if max, rem, st := k.efi.Info(7); st == 0 { // the non-volatile store, in bytes
			put64(b[16:], max)
			put64(b[24:], rem)
			put64(b[32:], rem)
		}
		put64(b[0:], efivarfsMagic)
		put64(b[8:], 1)
		put64(b[64:], nameMax)
		put64(b[72:], 1)
	}
	fl := uint64(0x20 | 0x1000) // ST_VALID | ST_RELATIME
	if roAt(m, i) {
		fl |= 1
	}
	if m != nil {
		fl |= m.flags & (msNosuid | msNodev | msNoexec) // ST_* share the MS_* values
	}
	put64(b[80:], fl)
	if k.copyOutLocked(t.p, buf, b) != nil {
		return -EFAULT
	}
	return 0
}

// sendfile: from a regular file to any writable descriptor.
func (k *Kernel) sysSendfile(t *Thread, outfd, infd int, offp, count uint64) int64 {
	in, out := t.p.fds.fd[infd], t.p.fds.fd[outfd]
	if in == nil || out == nil || !in.f.readable() || !out.f.writable() {
		return -EBADF
	}
	if in.f.kind != fileInode || !in.f.ino.isReg() {
		return -EINVAL
	}
	if out.f.flags&oAppend != 0 && out.f.kind == fileInode {
		return -EINVAL
	}
	off := in.f.off
	if offp != 0 {
		v, err := k.readU64(t.p, offp)
		if err != nil {
			return -EFAULT
		}
		off = int64(v)
		if off < 0 {
			return -EINVAL
		}
	}
	if int64(count) < 0 || off+int64(count) < off {
		return -EINVAL
	}
	if in.f.fz != nil {
		if e := k.fuseFill(t, in.f.ino, in.f); e != 0 {
			return e
		}
	}
	chunk, e := k.readAt(in.f.ino, off, int64(min(count, ioMax)))
	if e != 0 {
		return e
	}
	if len(chunk) == 0 {
		return 0
	}
	chunk = append([]byte(nil), chunk...)
	// Stage through a kernel-owned user page? The data is kernel memory:
	// write it with the writer's in-kernel path.
	w := k.writeKernelBytes(t, out.f, chunk)
	if w <= 0 {
		return w
	}
	k.fileEvent(in.f, inAccess)
	k.fileEvent(out.f, inModify)
	if offp != 0 {
		var b [8]byte
		put64(b[:], uint64(off+w))
		if k.copyOutLocked(t.p, offp, b[:]) != nil {
			return -EFAULT
		}
	} else {
		in.f.off = off + w
	}
	return w
}

// writeKernelBytes writes kernel-held bytes to an open file (sendfile).
func (k *Kernel) writeKernelBytes(t *Thread, f *openFile, b []byte) int64 {
	switch f.kind {
	case fileInode:
		if !f.ino.isReg() || f.ino.mq != nil {
			return -EINVAL
		}
		if f.fz != nil {
			n := k.fuseFileWrite(t, f, f.off, uint64(len(b)), func(at uint64, d []byte) bool { copy(d, b[at:]); return true })
			if n > 0 {
				f.off += n
			}
			return n
		}
		if f.ino.efv != nil {
			return -EINVAL // efivarfs has no write_iter: no splice (busybox falls back to write)
		}
		if f.ino.set != nil { // sysctl: the chunk is one write, parsed as a whole value
			if len(b) > pageSize {
				return -EINVAL
			}
			if f.ino.setOnce && f.off != 0 {
				return -EINVAL
			}
			return f.ino.set(k, t, b)
		}
		n := k.writeDataLocked(t, f.ino, f.off, uint64(len(b)), func(at uint64, d []byte) bool { copy(d, b[at:]); return true })
		if n > 0 {
			f.off += n
		}
		return n
	case fileSocket:
		return k.sockSend(t, f, f.sock, b, 0, nil, "")
	case fileDevice:
		if tt, ok := f.dev.(*tty); ok {
			tt.emit(b)
		}
		return int64(len(b))
	case filePipe:
		p := f.pipe
		if p.readers == 0 {
			k.sendThreadSignalLocked(t, sigPIPE, sigInfo{code: siKernel})
			return -EPIPE
		}
		free := pipeSize - len(p.buf)
		if free == 0 || p.filled {
			return -EAGAIN
		}
		n := min(free, len(b))
		p.buf = append(p.buf, b[:n]...)
		k.anyChangedLocked()
		return int64(n)
	}
	return -EINVAL
}

func (c Cred) inGroup(g uint32) bool {
	for _, x := range c.Groups {
		if x == g {
			return true
		}
	}
	return false
}

func baseName(p string) string {
	p = strings.TrimRight(p, "/")
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		return p[i+1:]
	}
	return p
}
