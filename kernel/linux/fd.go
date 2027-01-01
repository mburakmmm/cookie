package linux

import (
	"cookie/shim"
	"crypto/rand"
)

// Open file descriptions and descriptor tables. An openFile is shared by
// dup and fork (offset and status flags included) and released when its
// last reference closes.

const (
	maxFDs    = 1024
	fdCloexec = 1

	oAccmode, oRDONLY, oWRONLY, oRDWR = 3, 0, 1, 2
	oCreat, oExcl, oNoctty, oTrunc    = 0100, 0200, 0400, 01000
	oAppend, oNonblock, oDsync        = 02000, 04000, 010000
	oNoatime, oCloexec                = 01000000, 02000000 // O_DIRECTORY and others: sysno_<arch>.go
	oPath, oTmpfile                   = 010000000, 020000000
)

// File kinds beyond eventfd/epoll (epoll.go).
const (
	fileInode = iota + 10 // regular file, directory, symlink (O_PATH)
	fileDevice
	filePipe
)

type openFile struct {
	refs       int
	flags      int // access mode | status flags
	k          *Kernel
	kind       int
	gen        uint64 // readiness generation (epoll edge detection)
	ev         *eventfd
	ep         *epollSet
	ino        *inode
	mnt        *mount // the mount ino was opened through (path, mount flags, umount busy)
	off        int64
	dpos       int // getdents cursor
	dev        chardev
	asyncOwner *asyncState // F_SETOWN / O_ASYNC (async.go)
	pipe       *pipe
	blk        *blockDev // a block device (kind fileInode, blkfile.go)
	blkExcl    bool      // opened with O_EXCL
	pathOnly   bool
	counted    bool   // counted in ino.openCount (open): uncounted at the last close
	path       string // resolved name at open (for /proc/<pid>/fd)
	sock       *socket
	tfd        *timerfd  // ktimer.go
	sfd        *signalfd // sigfd.go
	notif      *scNotif  // seccomp's listener
	rules      *llRules  // landlock.go
	loose      *mntNS    // open_tree, fsmount: goes with the file unless it was attached
	fsc        *fsContext
	denied     uint32 // and what the domain it was opened in does not let it do
	pidfd      *Process
	in         *inotify
	dent       *dent // where it was opened
	fz         *fuseFile
}

func (f *openFile) readable() bool { return !f.pathOnly && f.flags&oAccmode != oWRONLY }
func (f *openFile) writable() bool { return !f.pathOnly && f.flags&oAccmode != oRDONLY }

type fdEntry struct {
	f       *openFile
	cloexec bool
}

type fdTable struct {
	fd     map[int]*fdEntry
	others int // processes that share it (CLONE_FILES)
	limit  int // RLIMIT_NOFILE soft limit (<= maxFDs)
}

func newFDTable() *fdTable { return &fdTable{fd: map[int]*fdEntry{}, limit: maxFDs} }

// newConsoleFDs gives a kernel-spawned process stdin/stdout/stderr on the
// console TTY (one open file description, like /dev/console for init).
func newConsoleFDs(k *Kernel) *fdTable {
	f := &openFile{refs: 3, flags: oRDWR, k: k, kind: fileDevice, dev: k.console}
	return &fdTable{fd: map[int]*fdEntry{0: {f: f}, 1: {f: f}, 2: {f: f}}, limit: maxFDs}
}

func (t *fdTable) clone() *fdTable {
	n := newFDTable()
	n.limit = t.limit
	for i, e := range t.fd {
		e.f.refs++
		n.fd[i] = &fdEntry{f: e.f, cloexec: e.cloexec}
	}
	return n
}

func (t *fdTable) valid(fd int) bool { return t.fd[fd] != nil }

func (t *fdTable) lowest(from int) int {
	for i := from; i < t.limit; i++ {
		if t.fd[i] == nil {
			return i
		}
	}
	return -1
}

// full reports that no descriptor is free. (With fewer open files than the
// limit one below it is free.)
func (t *fdTable) full() bool { return len(t.fd) >= t.limit && t.lowest(0) < 0 }

func (t *fdTable) install(f *openFile, cloexec bool) int64 {
	n := t.lowest(0)
	if n < 0 {
		return -EMFILE
	}
	f.refs++
	t.fd[n] = &fdEntry{f: f, cloexec: cloexec}
	return int64(n)
}

func (t *fdTable) close(fd int) int64 {
	e := t.fd[fd]
	if e == nil {
		return -EBADF
	}
	delete(t.fd, fd)
	if e.f.ino != nil && e.f.k != nil && e.f.k.locks != nil {
		e.f.k.posixRelease(t, e.f.ino) // POSIX: any close drops the owner's locks
	}
	if e.f.ino != nil && e.f.ino.mq != nil {
		e.f.ino.mq.forget(t)
	}
	e.f.release()
	return 0
}

func (f *openFile) closeInode() {
	if f.counted && f.dent != nil && f.k.watching > 0 {
		if f.flags&oAccmode != oRDONLY {
			f.k.fileEvent(f, inCloseWrite)
		} else {
			f.k.fileEvent(f, inCloseNowrite)
		}
	}
	if f.counted && f.ino.openCount > 0 { // any kind: device and FIFO nodes count too
		f.counted = false
		f.ino.openCount--
		if f.ino.openCount == 0 && f.ino.nsKind != 0 {
			f.k.nsGC()
		}
		if f.ino.openCount == 0 {
			f.k.fileClosed(f.ino)
		}
	}
}

// release drops one reference to the open file description.
func (f *openFile) release() {
	f.refs--
	if f.refs > 0 {
		return
	}
	if f.k != nil && f.k.locks != nil {
		f.k.ofdRelease(f) // flock and OFD locks belong to the description
	}
	f.closeInode()
	if f.fz != nil {
		f.fuseReleased()
	}
	if f.loose != nil {
		f.k.dropLoose(f.loose)
	}
	if f.fsc != nil && f.fsc.made != nil {
		f.k.dropLoose(f.fsc.made.ns)
	}
	if f.blk != nil {
		f.blk.closed(f.flags&oAccmode != oRDONLY, f.blkExcl)
	}
	if f.k != nil && f.flags&oAsync != 0 {
		delete(f.k.async, f)
	}
	if f.kind == fileDevice {
		switch d := f.dev.(type) {
		case *ptyMaster:
			d.closeDev(f.k)
		case *tty:
			if d.pty != nil {
				d.pty.slaveClosed(f.k)
			}
		case *watchdogDev:
			d.close(f.k)
		case interface{ closeFile(*Kernel) }: // state of this open (card0, eventN)
			d.closeFile(f.k)
		}
	}
	if f.kind == fileSocket {
		f.sock.close()
		f.k.anyChangedLocked()
	}
	switch f.kind {
	case filePipe:
		m := f.flags & oAccmode
		if m != oWRONLY {
			f.pipe.readers--
		}
		if m != oRDONLY {
			f.pipe.writers--
		}
		f.k.anyChangedLocked()
	case fileEpoll:
		delete(f.k.epolls, f)
	case fileEventfd, fileTimerfd, fileSignalfd, filePidfd, fileNotify, fileInotify, fileLandlock, fileFSContext:
		if f.in != nil {
			f.in.closed(f.k)
		}
		if f.notif != nil {
			f.notif.closed(f.k)
		}
		if f.tfd != nil {
			f.tfd.stop()
			delete(f.k.cancelOnSet, f)
		}
		delete(f.k.sigfds, f)
		f.k.fileChangedLocked(f) // epoll sets drop it; waiters re-evaluate
	}
}

// unshare leaves a shared table for a copy of it.
func (t *fdTable) unshare() *fdTable {
	if t.others == 0 {
		return t
	}
	t.others--
	return t.clone()
}

func (t *fdTable) closeAll() {
	if t.others > 0 {
		t.others--
		return
	}
	for fd := range t.fd {
		t.close(fd)
	}
}

const closeRangeUnshare, closeRangeCloexec = 2, 4

// closeRange is close_range(2): closes, or with CLOSE_RANGE_CLOEXEC marks
// close-on-exec, every open descriptor in [first, last]. CLOSE_RANGE_UNSHARE
// asks for a private table first; a process's threads always share one
// table here (CLONE_FILES alone is refused), so it is honoured only when
// the caller is the process's only thread (EINVAL otherwise, rather than
// closing descriptors the other threads still use).
func (t *fdTable) closeRange(first, last uint32, flags uint32, threads int) int64 {
	if flags&^(closeRangeUnshare|closeRangeCloexec) != 0 || first > last {
		return -EINVAL
	}
	if flags&closeRangeUnshare != 0 && threads > 1 {
		return -EINVAL
	}
	for fd, e := range t.fd {
		if uint32(fd) < first || uint32(fd) > last {
			continue
		}
		if flags&closeRangeCloexec != 0 {
			e.cloexec = true
		} else {
			t.close(fd)
		}
	}
	return 0
}

func (t *fdTable) closeOnExec() {
	for fd, e := range t.fd {
		if e.cloexec {
			t.close(fd)
		}
	}
}

func (t *fdTable) dup(fd, from int, cloexec bool) int64 {
	e := t.fd[fd]
	if e == nil {
		return -EBADF
	}
	if from < 0 || from >= t.limit {
		return -EINVAL
	}
	n := t.lowest(from)
	if n < 0 {
		return -EMFILE
	}
	e.f.refs++
	t.fd[n] = &fdEntry{f: e.f, cloexec: cloexec}
	return int64(n)
}

func (t *fdTable) dup3(old, nfd, flags int) int64 {
	e := t.fd[old]
	if e == nil {
		return -EBADF
	}
	if old == nfd || flags&^oCloexec != 0 {
		return -EINVAL
	}
	if nfd < 0 || nfd >= t.limit {
		return -EBADF // as Linux: newfd beyond RLIMIT_NOFILE
	}
	if t.fd[nfd] != nil {
		t.close(nfd)
	}
	e.f.refs++
	t.fd[nfd] = &fdEntry{f: e.f, cloexec: flags&oCloexec != 0}
	return int64(nfd)
}

const (
	fDupfd, fGetfd, fSetfd, fGetfl, fSetfl, fDupfdCloexec = 0, 1, 2, 3, 4, 1030
	fGetpipeSz                                            = 1032
)

func (t *fdTable) fcntl(fd, cmd int, arg uint64) int64 {
	e := t.fd[fd]
	if e == nil {
		return -EBADF
	}
	switch cmd {
	case fDupfd, fDupfdCloexec:
		return t.dup(fd, int(int32(arg)), cmd == fDupfdCloexec)
	case fGetfd:
		if e.cloexec {
			return fdCloexec
		}
		return 0
	case fSetfd:
		e.cloexec = arg&fdCloexec != 0
		return 0
	case fGetfl:
		fl := e.f.flags
		if e.f.pathOnly {
			fl |= oPath
		}
		return int64(fl)
	case fSetfl:
		if e.f.pathOnly {
			return -EBADF
		}
		m := oAppend | oNonblock | oNoatime | oDirect
		e.f.flags = e.f.flags&^m | int(arg)&m
		if e.f.k != nil && (e.f.flags&oAsync != 0) != (int(arg)&oAsync != 0) {
			e.f.k.setAsyncLocked(e.f, int(arg)&oAsync != 0)
		}
		return 0
	case fGetpipeSz:
		if e.f.kind != filePipe {
			return -EBADF
		}
		return pipeSize
	}
	return -EINVAL
}

// ---------------------------------------------------------------------------
// read / write and their vectored and positioned variants
// ---------------------------------------------------------------------------

const ioMax = 0x7ffff000 // MAX_RW_COUNT

// ioPart: a larger read or write of a file goes in parts of this size, or
// the kernel would hold a second copy of all of it.
const ioPart = 4 << 20

func (k *Kernel) sysRead(t *Thread, fd int, buf, n uint64) int64 {
	e := t.p.fds.fd[fd]
	if e == nil || !e.f.readable() && e.f.kind != fileEventfd {
		return -EBADF
	}
	if n > ioMax {
		n = ioMax
	}
	f := e.f
	switch f.kind {
	case fileEventfd:
		return k.eventfdRead(t, f, buf, n)
	case fileTimerfd:
		return k.timerfdRead(t, f, buf, n)
	case fileSignalfd:
		return k.signalfdRead(t, f, buf, n)
	case fileInotify:
		return k.inotifyRead(t, f, buf, n)
	case fileEpoll:
		return -EINVAL
	case fileFSContext:
		return f.fsc.read(k, t, buf, n)
	case fileSocket:
		data, _, _, e := k.sockRecv(t, f, f.sock, int(min(n, 1<<20)), 0)
		releaseFiles(t.scmIn) // read(2) drops passed descriptions
		t.scmIn = nil
		if e != 0 {
			return e
		}
		if len(data) > 0 && k.copyOutLocked(t.p, buf, data) != nil {
			return -EFAULT
		}
		return int64(len(data))
	case fileDevice:
		r := f.dev.read(k, t, f, buf, n)
		if r > 0 {
			k.fileEvent(f, inAccess)
		}
		return r
	case filePipe:
		r := k.pipeRead(t, f.pipe, f, buf, n)
		if r > 0 {
			k.fileEvent(f, inAccess)
		}
		return r
	case fileInode:
		f.refs++ // a close by another thread meanwhile must not end the description (pageio.go)
		defer f.release()
		var r int64
		if f.fz != nil {
			r = k.fuseFileRead(t, f, f.off, buf, n)
		} else if f.blk != nil {
			r = k.blkReadLocked(t, f.blk, f.off, buf, n)
		} else {
			k.prefetchLocked(f.ino, f.off, int64(n)) // the disk read without k.mu (pageio.go)
			if r = k.readInodeLocked(t, f.ino, f.off, buf, n); r > 0 {
				accessed(f, f.ino)
			}
		}
		if r > 0 {
			k.fileEvent(f, inAccess)
			f.off += r
		}
		return r
	}
	return -EINVAL
}

func (k *Kernel) sysWrite(t *Thread, fd int, buf, n uint64) int64 {
	e := t.p.fds.fd[fd]
	if e == nil || !e.f.writable() && e.f.kind != fileEventfd {
		return -EBADF
	}
	if n > ioMax {
		n = ioMax
	}
	f := e.f
	switch f.kind {
	case fileEventfd:
		return k.eventfdWrite(t, f, buf, n)
	case fileEpoll:
		return -EINVAL
	case fileSocket:
		b := make([]byte, min(n, 1<<20))
		if k.copyInLocked(t.p, buf, b) != nil {
			return -EFAULT
		}
		return k.sockSend(t, f, f.sock, b, 0, nil, "")
	case fileDevice:
		r := f.dev.write(k, t, f, buf, n)
		if r > 0 {
			k.fileEvent(f, inModify)
		}
		return r
	case filePipe:
		r := k.pipeWrite(t, f.pipe, f, buf, n)
		if r > 0 {
			k.fileEvent(f, inModify)
		}
		return r
	case fileInode:
		if f.fz != nil {
			r := k.fuseWriteUser(t, f, f.off, buf, n, true)
			if r > 0 {
				k.fileEvent(f, inModify)
			}
			return r
		}
		if f.blk != nil {
			f.refs++
			r := k.blkWriteLocked(t, f.blk, f.off, buf, n)
			f.release()
			if r > 0 {
				k.fileEvent(f, inModify)
				f.off += r
			}
			return r
		}
		if f.flags&oAppend != 0 {
			f.off = k.isize(f.ino)
		}
		r := k.writeInodeLocked(t, f.ino, f.off, buf, n)
		if r > 0 {
			k.fileEvent(f, inModify)
			f.off += r
		}
		return r
	}
	return -EINVAL
}

// readInodeLocked reads a regular file at off (EISDIR for directories).
func (k *Kernel) readInodeLocked(t *Thread, ino *inode, off int64, buf, n uint64) int64 {
	if ino.isDir() {
		return -EISDIR
	}
	if !ino.isReg() {
		return -EINVAL
	}
	if ino.procMem != nil {
		return k.procMemIO(t, ino.procMem, off, buf, n, false)
	}
	if ino.mq != nil {
		ino.data = []byte(ino.mq.text(t))
	}
	done := int64(0)
	for done < int64(n) {
		part := min(int64(n)-done, ioPart)
		b, e := k.readAt(ino, off+done, part)
		if e == 0 && len(b) > 0 && k.copyOutLocked(t.p, buf+uint64(done), b) != nil {
			e = -EFAULT
		}
		if e != 0 {
			if done > 0 {
				break
			}
			return e
		}
		done += int64(len(b))
		if int64(len(b)) < part {
			break
		}
	}
	return done
}

func (k *Kernel) writeInodeLocked(t *Thread, ino *inode, off int64, buf, n uint64) int64 {
	if !ino.isReg() {
		return -EINVAL
	}
	if ino.procMem != nil {
		return k.procMemIO(t, ino.procMem, off, buf, n, true)
	}
	if ino.set != nil { // sysctl, efivarfs: each write is parsed as a whole value
		if ino.efv != nil && n > 4+efiVarMaxData {
			return -ENOSPC
		} else if ino.efv == nil && n > pageSize {
			return -EINVAL
		}
		b := make([]byte, n)
		if k.copyInLocked(t.p, buf, b) != nil {
			return -EFAULT
		}
		if ino.setOnce && off != 0 {
			return -EINVAL
		}
		return ino.set(k, t, b)
	}
	return k.writeDataLocked(t, ino, off, n, func(at uint64, b []byte) bool { return k.copyInLocked(t.p, buf+at, b) == nil })
}

// writeDataLocked is the one way file data enters a regular file: write,
// pwrite, writev and sendfile all pass its checks (offset overflow,
// read-only volume, RLIMIT_FSIZE, the largest file of the file system).
// fill supplies the bytes from at on; it may be asked for fewer than n.
func (k *Kernel) writeDataLocked(t *Thread, ino *inode, off int64, n uint64, fill func(at uint64, b []byte) bool) int64 {
	if off < 0 || n > ioMax || off+int64(n) < off || ino.mq != nil || ino.fz != nil {
		return -EINVAL
	}
	if n == 0 {
		return 0
	}
	if roAt(nil, ino) { // the volume went read-only (a read-only mount is checked at open and remount)
		return -EROFS
	}
	if ino.sealedWrite(off + int64(n)) {
		return -EPERM
	}
	n, e := k.fsizeCheck(t, off, n)
	if e != 0 {
		return e
	}
	if m := maxFileSize(ino); off >= m {
		return -EFBIG
	} else if int64(n) > m-off {
		n = uint64(m - off)
	}
	if ino.x == nil && off+int64(n) > tmpfsLimit {
		return -EFBIG
	}
	if ino.x == nil { // what still fits is written, as page by page on Linux
		room := k.tmpfsRoom(ino)
		if off >= room {
			return -ENOSPC
		}
		n = min(n, uint64(room-off))
	}
	done := uint64(0)
	for b := make([]byte, min(n, ioPart)); done < n; done += uint64(len(b)) {
		b = b[:min(n-done, ioPart)]
		e := int64(-EFAULT)
		if fill(done, b) {
			e = k.writeAt(ino, off+int64(done), b)
		}
		if e != 0 {
			if done > 0 {
				break
			}
			return e
		}
	}
	ino.mtime, ino.ctime = wallNow(), wallNow()
	if !t.cred.can(capFsetid) && ino.mode&(sISUID|sISGID) != 0 {
		ino.mode &^= sISUID // a write by a non-root user drops setuid (and setgid-exec)
		if ino.mode&0010 != 0 {
			ino.mode &^= sISGID
		}
	}
	return int64(done)
}

// resizeLocked sets the size of a regular file, accounting tmpfs space.
func (k *Kernel) resizeLocked(ino *inode, size int64) int64 {
	if e := k.tmpfsCharge(ino, size); e != 0 {
		return e
	}
	if ino.mem != nil {
		ino.mem.truncate(uint64(size))
		return 0
	}
	if size <= int64(cap(ino.data)) {
		old := len(ino.data)
		ino.data = ino.data[:size]
		for i := old; i < int(size); i++ {
			ino.data[i] = 0
		}
		return 0
	}
	nd := make([]byte, size, size+size/4)
	copy(nd, ino.data)
	ino.data = nd
	return 0
}

type iovec struct{ base, len uint64 }

func (k *Kernel) readIovec(t *Thread, iov uint64, cnt int) ([]iovec, int64) {
	if cnt < 0 || cnt > 1024 {
		return nil, -EINVAL
	}
	v := make([]iovec, cnt)
	var total uint64
	for i := range v {
		var b [16]byte
		if k.copyInLocked(t.p, iov+uint64(i)*16, b[:]) != nil {
			return nil, -EFAULT
		}
		v[i] = iovec{le64(b[:]), le64(b[8:])}
		if int64(v[i].len) < 0 || total+v[i].len < total {
			return nil, -EINVAL
		}
		total += v[i].len
	}
	return v, 0
}

// gathered is a device that takes or gives one whole packet at a time, also
// when its parts are in several places.
type gathered interface {
	get(k *Kernel, t *Thread, f *openFile, n int) ([]byte, int64)
	put(k *Kernel, b []byte) int64
}

// vector is readv and writev on what must not be cut up: a socket or g.
func (k *Kernel) vector(t *Thread, f *openFile, g gathered, v []iovec, write bool) int64 {
	if write && !f.writable() || !write && !f.readable() {
		return -EBADF
	}
	n := 0
	for _, x := range v {
		n += int(min(x.len, 1<<20))
	}
	if n == 0 {
		return 0
	}
	var b []byte
	if write {
		for _, x := range v {
			p := make([]byte, min(x.len, uint64(1<<20-len(b))))
			if k.copyInLocked(t.p, x.base, p) != nil {
				return -EFAULT
			}
			b = append(b, p...)
		}
		if g != nil {
			return g.put(k, b)
		}
		return k.sockSend(t, f, f.sock, b, 0, nil, "")
	}
	var e int64
	if g != nil {
		b, e = g.get(k, t, f, n)
	} else {
		b, _, _, e = k.sockRecv(t, f, f.sock, min(n, 1<<20), 0)
		releaseFiles(t.scmIn) // read(2) drops passed descriptions
		t.scmIn = nil
	}
	if e != 0 {
		return e
	}
	done := 0
	for _, x := range v {
		c := int(min(x.len, uint64(len(b)-done)))
		if k.copyOutLocked(t.p, x.base, b[done:done+c]) != nil {
			return -EFAULT
		}
		done += c
	}
	return int64(done)
}

func (k *Kernel) sysReadv(t *Thread, fd int, iov uint64, cnt int, write bool) int64 {
	if !t.p.fds.valid(fd) {
		return -EBADF
	}
	v, e := k.readIovec(t, iov, cnt)
	if e != 0 {
		return e
	}
	f := t.p.fds.fd[fd].f
	if g, ok := f.dev.(gathered); ok || f.kind == fileSocket {
		return k.vector(t, f, g, v, write)
	}
	var done int64
	for _, x := range v {
		if x.len == 0 {
			continue
		}
		var r int64
		if write {
			r = k.sysWrite(t, fd, x.base, x.len)
		} else {
			r = k.sysRead(t, fd, x.base, x.len)
		}
		if r < 0 {
			if done > 0 {
				return done
			}
			return r
		}
		done += r
		if uint64(r) < x.len {
			break
		}
	}
	return done
}

// pread64 / pwrite64: regular files only (ESPIPE elsewhere).
func (k *Kernel) sysPrw(t *Thread, fd int, buf, n uint64, off int64, write bool) int64 {
	e := t.p.fds.fd[fd]
	if e == nil {
		return -EBADF
	}
	f := e.f
	r := k.prw(t, e, buf, n, off, write)
	if r > 0 && write {
		k.fileEvent(f, inModify)
	} else if r > 0 {
		k.fileEvent(f, inAccess)
	}
	return r
}

func (k *Kernel) prw(t *Thread, e *fdEntry, buf, n uint64, off int64, write bool) int64 {
	if write && !e.f.writable() || !write && !e.f.readable() {
		return -EBADF
	}
	if e.f.kind != fileInode {
		return -ESPIPE
	}
	if off < 0 {
		return -EINVAL
	}
	f := e.f
	if f.fz != nil {
		if write {
			return k.fuseWriteUser(t, f, off, buf, n, false)
		}
		return k.fuseFileRead(t, f, off, buf, min(n, ioMax))
	}
	if write && f.blk == nil {
		return k.writeInodeLocked(t, f.ino, off, buf, n)
	}
	f.refs++
	defer f.release()
	if write {
		return k.blkWriteLocked(t, f.blk, off, buf, min(n, ioMax))
	}
	if n = min(n, ioMax); f.blk != nil {
		return k.blkReadLocked(t, f.blk, off, buf, n)
	}
	k.prefetchLocked(f.ino, off, int64(n)) // the disk read without k.mu (pageio.go)
	r := k.readInodeLocked(t, f.ino, off, buf, n)
	if r > 0 {
		accessed(f, f.ino)
	}
	return r
}

func (k *Kernel) sysLseek(t *Thread, fd int, off int64, whence int) int64 {
	if e := t.p.fds.fd[fd]; e != nil && e.f.kind == fileInotify {
		return 0 // noop_llseek
	}
	e := t.p.fds.fd[fd]
	if e == nil {
		return -EBADF
	}
	f := e.f
	if f.kind != fileInode {
		if f.kind == fileDevice && f.dev.seekable() {
			return 0
		}
		return -ESPIPE
	}
	if whence >= 2 {
		if e := k.fuseFresh(t, f.ino); e != 0 {
			return e
		}
	}
	size := k.isize(f.ino)
	if f.blk != nil {
		size = f.blk.dev.Size()
	}
	var base int64
	switch whence {
	case 0:
	case 1:
		base = f.off
	case 2:
		base = size
	case 3, 4: // SEEK_DATA / SEEK_HOLE: holes are not reported (all data)
		if off < 0 || off >= size {
			return -ENXIO
		}
		if whence == 4 {
			off = size
		}
	default:
		return -EINVAL
	}
	n := base + off
	if n < 0 || off > 0 && n < base || f.blk != nil && n > size || f.ino.isReg() && n > maxFileSize(f.ino) {
		return -EINVAL
	}
	f.off = n
	if f.ino.isDir() {
		f.dpos = int(n)
	}
	return n
}

// ---------------------------------------------------------------------------
// Character devices
// ---------------------------------------------------------------------------

type chardev interface {
	read(k *Kernel, t *Thread, f *openFile, buf, n uint64) int64
	write(k *Kernel, t *Thread, f *openFile, buf, n uint64) int64
	ready() uint32
	ioctl(k *Kernel, t *Thread, f *openFile, cmd uint32, arg uint64) int64
	seekable() bool
}

type memDev struct{ minor int } // 3 null, 5 zero, 7 full, 8 random, 9 urandom

func (d memDev) read(k *Kernel, t *Thread, f *openFile, buf, n uint64) int64 {
	if d.minor == 3 {
		return 0
	}
	n = min(n, 1<<20)
	b := make([]byte, n)
	if d.minor == 8 || d.minor == 9 {
		rand.Read(b)
	}
	if k.copyOutLocked(t.p, buf, b) != nil {
		return -EFAULT
	}
	return int64(n)
}

func (d memDev) write(k *Kernel, t *Thread, f *openFile, buf, n uint64) int64 {
	if d.minor == 7 {
		return -ENOSPC
	}
	return int64(n)
}

func (d memDev) ready() uint32 { return epollIn | epollOut }

func (d memDev) ioctl(k *Kernel, t *Thread, f *openFile, cmd uint32, arg uint64) int64 {
	return -ENOTTY
}

func (d memDev) seekable() bool { return true }

// openDevice binds a character-device inode to its driver.
func (k *Kernel) openDevice(t *Thread, f *openFile, ino *inode) (chardev, int64) {
	major, minor := ino.rdev>>8, ino.rdev&0xff
	switch {
	case major == miscMajor && minor == fuseMinor:
		return &fuseDev{k: k, f: f}, 0
	case major == 1 && (minor == 3 || minor == 5 || minor == 7 || minor == 8 || minor == 9):
		return memDev{int(minor)}, 0
	case major == 5 && minor == 1, ino.rdev == serialRdev && shim.SerialPort(): // /dev/console, and the line behind it
		return k.console, 0
	case major == 5 && minor == 2:
		return k.openPtmx(t)
	case major == ptyMajor:
		return k.openPtySlave(int(minor))
	case major == rtcMajor && minor == 0:
		return openRTC()
	case major == miscMajor && minor == vhciMinor:
		return &vhci{k: k, f: f}, 0
	case major == miscMajor && minor == tunMinor:
		return k.openTun(t, f)
	case major == miscMajor && minor == uhidMinor:
		return &uhid{k: k, f: f}, 0
	case major == 10 && minor == 130, major == watchdogMajor && minor == 0:
		return k.openWatchdog()
	case major == drmMajor && minor == 0 && k.drm != nil:
		return k.drm.open(f)
	case major == soundMajor && k.sound != nil:
		return k.sound.open(f, uint32(minor))
	case major == videoMajor:
		return k.openVideo(f, int(minor))
	case major == inputMajor && minor >= 64 && int(minor-64) < len(k.inputs) && k.inputs[minor-64] != nil:
		return k.inputs[minor-64].open(f)
	case major == 5 && minor == 0: // /dev/tty: the controlling terminal
		if t.p.ctty == nil {
			return nil, -ENXIO
		}
		return t.p.ctty, 0
	}
	return nil, -ENXIO
}
