package linux

import "time"

// memfd_create with seals, copy_file_range, fallocate, positioned vectored
// I/O and the multi-message socket calls.

const (
	fAddSeals, fGetSeals                                          = 1033, 1034
	sealSeal, sealShrink, sealGrow, sealWrite, sealFuture, sealEx = 1, 2, 4, 8, 16, 32
)

func (k *Kernel) sysMemfdCreate(t *Thread, nameVA uint64, flags int) int64 {
	const cloexec, allowSealing, noexecSeal, exec = 1, 2, 8, 16
	if flags&^(cloexec|allowSealing|noexecSeal|exec) != 0 || flags&(noexecSeal|exec) == noexecSeal|exec {
		return -EINVAL // (MFD_HUGETLB: there are no huge pages)
	}
	name, err := k.readString(t.p, nameVA, 250)
	if err == errFault {
		return -EFAULT
	} else if err != nil {
		return -EINVAL
	}
	i := k.fs.newInode(sIFREG|0777, t.cred.FSUID, t.cred.FSGID)
	i.nlink, i.unlinked = 0, true
	i.sealable, i.seals = true, sealSeal
	if flags&allowSealing != 0 {
		i.seals = 0
	}
	if flags&noexecSeal != 0 {
		i.mode &^= 0111
		i.seals = sealEx
	}
	f := &openFile{k: k, kind: fileInode, ino: i, flags: oRDWR | oLargefile, path: "/memfd:" + name}
	fd := t.p.fds.install(f, flags&cloexec != 0)
	if fd >= 0 {
		i.openCount++
		f.counted = true
	}
	return fd
}

func (k *Kernel) sysSeals(t *Thread, f *openFile, cmd int, arg uint64) int64 {
	if f.kind != fileInode || !f.ino.sealable {
		return -EINVAL
	}
	i := f.ino
	if cmd == fGetSeals {
		return int64(i.seals)
	}
	s := uint32(arg)
	switch {
	case s&^63 != 0:
		return -EINVAL
	case !f.writable() || i.seals&sealSeal != 0:
		return -EPERM
	}
	if s&sealWrite != 0 && i.seals&sealWrite == 0 {
		for _, p := range k.procs {
			if p.zombie || p.mm == nil {
				continue
			}
			for _, v := range p.mm.vmas {
				if v.file == i && v.shm != nil && v.mayWrite {
					return -EBUSY
				}
			}
		}
	}
	i.seals |= s
	return 0
}

// sealed: may a write of [off, end) change the file (size it to end)?
func (i *inode) sealedWrite(end int64) bool {
	return i.seals != 0 && (i.seals&(sealWrite|sealFuture) != 0 || i.seals&sealGrow != 0 && end > inodeSize(i))
}

func (k *Kernel) sysCopyFileRange(t *Thread, infd int, inOff uint64, outfd int, outOff uint64, n uint64, flags uint32) int64 {
	in, out := t.p.fds.fd[infd], t.p.fds.fd[outfd]
	if in == nil || out == nil {
		return -EBADF
	}
	if flags != 0 {
		return -EINVAL
	}
	a, b := in.f, out.f
	if a.kind != fileInode || b.kind != fileInode {
		return -EINVAL
	}
	if a.ino.isDir() || b.ino.isDir() {
		return -EISDIR
	}
	if !a.ino.isReg() || !b.ino.isReg() || a.ino.gen != nil || a.ino.synth || b.ino.synth {
		return -EINVAL
	}
	if !a.readable() || !b.writable() || b.flags&oAppend != 0 {
		return -EBADF
	}
	if fsKey(a.ino) != fsKey(b.ino) || a.fz != nil { // (a program's: not taken over; cp then reads and writes)
		return -EXDEV
	}
	pos := func(f *openFile, va uint64) (int64, int64) {
		if va == 0 {
			return f.off, 0
		}
		v, err := k.readU64(t.p, va)
		if err != nil {
			return 0, -EFAULT
		}
		return int64(v), 0
	}
	from, e := pos(a, inOff)
	if e != 0 {
		return e
	}
	to, e := pos(b, outOff)
	if e != 0 {
		return e
	}
	n = min(n, ioMax)
	if from < 0 || to < 0 || from+int64(n) < from || to+int64(n) < to {
		return -EINVAL
	}
	if size := k.isize(a.ino); from >= size {
		return 0
	} else {
		n = min(n, uint64(size-from))
	}
	if a.ino == b.ino && from+int64(n) > to && to+int64(n) > from {
		return -EINVAL
	}
	done := int64(0)
	for done < int64(n) {
		c, e := k.readAt(a.ino, from+done, min(int64(n)-done, 1<<20))
		if e == 0 && len(c) > 0 {
			c = append([]byte(nil), c...)
			e = k.writeDataLocked(t, b.ino, to+done, uint64(len(c)), func(at uint64, d []byte) bool { copy(d, c[at:]); return true })
		}
		if e < 0 && done == 0 {
			return e
		}
		if e <= 0 {
			break
		}
		done += e
		if e < int64(len(c)) {
			break
		}
	}
	for _, x := range []struct {
		f  *openFile
		va uint64
		at int64
	}{{a, inOff, from + done}, {b, outOff, to + done}} {
		if x.va == 0 {
			x.f.off = x.at
			continue
		}
		var w [8]byte
		put64(w[:], uint64(x.at))
		if k.copyOutLocked(t.p, x.va, w[:]) != nil {
			return -EFAULT
		}
	}
	accessed(a, a.ino)
	k.fileEvent(a, inAccess)
	k.fileEvent(b, inModify)
	return done
}

// fallocate: mode 0 (space for the range, the file grows), and ZERO_RANGE.
// On a disk the space is made by writing: zeros where the file ends before
// the range does, the same bytes again inside it, which fills its holes.
// KEEP_SIZE past the end, holes and collapsing are EOPNOTSUPP.
func (k *Kernel) sysFallocate(t *Thread, fd, mode int, off, n int64) int64 {
	const keepSize, zeroRange = 1, 0x10
	e := t.p.fds.fd[fd]
	if e == nil || !e.f.writable() {
		return -EBADF
	}
	if off < 0 || n <= 0 {
		return -EINVAL
	}
	f := e.f
	if f.fz != nil && f.ino.isReg() {
		return k.fuseFallocate(t, f, mode, off, n)
	}
	if mode&^(keepSize|zeroRange) != 0 {
		return -EOPNOTSUPP
	}
	switch {
	case f.kind == filePipe:
		return -ESPIPE
	case f.kind != fileInode:
		return -ENODEV
	case f.ino.isDir():
		return -EISDIR
	case !f.ino.isReg():
		return -ENODEV
	case f.ino.synth:
		return -EOPNOTSUPP
	}
	i, end := f.ino, off+n
	if end < 0 || end > maxFileSize(i) {
		return -EFBIG
	}
	size := k.isize(i)
	if end > size && mode&keepSize != 0 {
		return -EOPNOTSUPP
	}
	if i.sealedWrite(end) {
		return -EPERM
	}
	if i.x == nil { // tmpfs: a file's bytes are all there
		if end > size {
			if r := k.truncateLocked(t, i, end); r != 0 {
				return r
			}
		}
		if mode&zeroRange == 0 {
			k.fileEvent(f, inModify)
			return 0
		}
	}
	for off < end {
		c := min(end-off, 1<<20)
		b := make([]byte, c)
		if mode&zeroRange == 0 && off < size {
			old, r := k.readAt(i, off, c)
			if r != 0 {
				return r
			}
			copy(b, old)
		}
		r := k.writeDataLocked(t, i, off, uint64(c), func(at uint64, d []byte) bool { copy(d, b[at:]); return true })
		if r <= 0 {
			return min(r, -1)
		}
		off += r
	}
	k.fileEvent(f, inModify)
	return 0
}

// preadv, pwritev and their v2 forms (flags; offset -1 is the file's own).
func (k *Kernel) sysPrwv(t *Thread, fd int, iov uint64, cnt int, off int64, flags int, v2, write bool) int64 {
	const hipri, dsync, sync, nowait, app = 1, 2, 4, 8, 16
	if flags&^(hipri|dsync|sync|app) != 0 {
		return -EOPNOTSUPP
	}
	if v2 && off == -1 && flags&app == 0 {
		r := k.sysReadv(t, fd, iov, cnt, write)
		if r > 0 && write && flags&(dsync|sync) != 0 {
			if e := k.sysFsync(t, fd); e != 0 {
				return e
			}
		}
		return r
	}
	e := t.p.fds.fd[fd]
	if e == nil {
		return -EBADF
	}
	v, er := k.readIovec(t, iov, cnt)
	if er != 0 {
		return er
	}
	if flags&app != 0 && write && e.f.kind == fileInode {
		off = k.isize(e.f.ino)
	}
	if off < 0 {
		return -EINVAL
	}
	var done int64
	if len(v) == 0 {
		return k.sysPrw(t, fd, 0, 0, off, write)
	}
	for _, x := range v {
		r := k.sysPrw(t, fd, x.base, x.len, off+done, write)
		if r < 0 {
			if done > 0 {
				break
			}
			return r
		}
		done += r
		if uint64(r) < x.len {
			break
		}
	}
	if done > 0 && write && flags&(dsync|sync) != 0 {
		if e := k.sysFsync(t, fd); e != 0 {
			return e
		}
	}
	return done
}

// sendmmsg, recvmmsg: struct mmsghdr is a msghdr and the count.
func (k *Kernel) sysMmsg(t *Thread, fd int, va uint64, n uint32, flags int, tsVA uint64, recv bool) int64 {
	const waitForOne, dontwait = 0x10000, 0x40
	deadline := time.Time{}
	if tsVA != 0 {
		d, e := readTimespec(k, t.p, tsVA)
		if e != 0 {
			return e
		}
		deadline = time.Now().Add(d)
	}
	fl, done := flags&^waitForOne, int64(0)
	for ; done < int64(min(n, 1024)); done++ {
		at := va + uint64(done)*64
		var r int64
		if recv {
			r = k.sysRecvmsg(t, fd, at, fl)
		} else {
			r = k.sysSendmsg(t, fd, at, fl)
		}
		if r < 0 {
			if done > 0 {
				break
			}
			return r
		}
		var b [4]byte
		put32(b[:], uint32(r))
		if k.copyOutLocked(t.p, at+56, b[:]) != nil {
			return -EFAULT
		}
		if flags&waitForOne != 0 {
			fl |= dontwait
		}
		if !deadline.IsZero() && time.Now().After(deadline) {
			done++
			break
		}
	}
	if tsVA != 0 {
		k.writeRemaining(t, tsVA, deadline)
	}
	return done
}
