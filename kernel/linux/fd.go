package linux

import (
	"io"
)

// File descriptors. M03 has one kind of open file: the serial console
// (stdin/stdout/stderr of every process). Pipes, files and the TTY layer
// come with the filesystem in M04; opening anything fails with ENOENT.

const (
	maxFDs    = 1024
	fdCloexec = 1
	oNonblock = 0x800
	oRDWR     = 2
)

type openFile struct {
	refs  int
	flags int // status flags (O_NONBLOCK...)
	k     *Kernel
	kind  int
	gen   uint64 // readiness generation (epoll edge detection)
	ev    *eventfd
	ep    *epollSet
}

// install puts f at the lowest free descriptor.
func (t *fdTable) install(f *openFile, cloexec bool) int64 {
	n := t.lowest(0)
	if n < 0 {
		return -EMFILE
	}
	f.refs++
	t.fd[n] = &fdEntry{f: f, cloexec: cloexec}
	return int64(n)
}

type fdEntry struct {
	f       *openFile
	cloexec bool
}

type fdTable struct {
	fd map[int]*fdEntry
}

func newConsoleFDs(k *Kernel) *fdTable {
	f := &openFile{refs: 3, flags: oRDWR, k: k}
	return &fdTable{fd: map[int]*fdEntry{0: {f: f}, 1: {f: f}, 2: {f: f}}}
}

func (t *fdTable) clone() *fdTable {
	n := &fdTable{fd: map[int]*fdEntry{}}
	for i, e := range t.fd {
		e.f.refs++
		n.fd[i] = &fdEntry{f: e.f, cloexec: e.cloexec}
	}
	return n
}

func (t *fdTable) valid(fd int) bool { return t.fd[fd] != nil }

func (t *fdTable) lowest(from int) int {
	for i := from; i < maxFDs; i++ {
		if t.fd[i] == nil {
			return i
		}
	}
	return -1
}

func (t *fdTable) close(fd int) int64 {
	e := t.fd[fd]
	if e == nil {
		return -EBADF
	}
	e.f.refs--
	delete(t.fd, fd)
	if e.f.refs == 0 && e.f.kind != fileConsole {
		e.f.k.fileChangedLocked(e.f) // epoll sets drop it; waiters re-evaluate
	}
	return 0
}

func (t *fdTable) closeAll() {
	for fd := range t.fd {
		t.close(fd)
	}
}

func (t *fdTable) dup(fd, from int, cloexec bool) int64 {
	e := t.fd[fd]
	if e == nil {
		return -EBADF
	}
	if from < 0 || from >= maxFDs {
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
	if old == nfd || flags&^0x80000 != 0 || nfd < 0 || nfd >= maxFDs {
		return -EINVAL
	}
	if t.fd[nfd] != nil {
		t.close(nfd)
	}
	e.f.refs++
	t.fd[nfd] = &fdEntry{f: e.f, cloexec: flags&0x80000 != 0}
	return int64(nfd)
}

const (
	fDupfd, fGetfd, fSetfd, fGetfl, fSetfl, fDupfdCloexec = 0, 1, 2, 3, 4, 1030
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
		return int64(e.f.flags)
	case fSetfl:
		e.f.flags = e.f.flags&^oNonblock | int(arg)&oNonblock
		return 0
	}
	return -EINVAL
}

// sysWrite: the console takes every byte; one console write per call keeps
// lines of concurrent processes intact.
func (k *Kernel) sysWrite(t *Thread, fd int, buf, n uint64) int64 {
	e := t.p.fds.fd[fd]
	if e == nil {
		return -EBADF
	}
	switch e.f.kind {
	case fileEventfd:
		return k.eventfdWrite(t, e.f, buf, n)
	case fileEpoll:
		return -EINVAL
	}
	if n > 1<<20 {
		n = 1 << 20 // short write, as Linux may do
	}
	b := make([]byte, n)
	if k.copyInLocked(t.p, buf, b) != nil {
		return -EFAULT
	}
	k.console.Write(b)
	return int64(n)
}

func (k *Kernel) sysWritev(t *Thread, fd int, iov uint64, cnt int) int64 {
	if e := t.p.fds.fd[fd]; e == nil {
		return -EBADF
	} else if e.f.kind != fileConsole {
		return -EINVAL // vectored I/O on eventfd/epoll is not provided in M03
	}
	if cnt < 0 || cnt > 1024 {
		return -EINVAL
	}
	var out []byte
	for i := 0; i < cnt; i++ {
		var e [16]byte
		if k.copyInLocked(t.p, iov+uint64(i)*16, e[:]) != nil {
			return -EFAULT
		}
		base, l := le64(e[:]), le64(e[8:])
		if l > 1<<20 || uint64(len(out))+l > 1<<20 {
			return -EINVAL
		}
		b := make([]byte, l)
		if k.copyInLocked(t.p, base, b) != nil {
			return -EFAULT
		}
		out = append(out, b...)
	}
	k.console.Write(out)
	return int64(len(out))
}

// sysRead reads from the console; it blocks (as a goroutine) until input
// arrives or a signal interrupts it.
func (k *Kernel) sysRead(t *Thread, fd int, buf, n uint64) int64 {
	e := t.p.fds.fd[fd]
	if e == nil {
		return -EBADF
	}
	switch e.f.kind {
	case fileEventfd:
		return k.eventfdRead(t, e.f, buf, n)
	case fileEpoll:
		return -EINVAL
	}
	if n == 0 {
		return 0
	}
	if n > 4096 {
		n = 4096
	}
	if e.f.flags&oNonblock != 0 {
		return -EAGAIN // no buffered console input is kept in M03
	}
	type res struct {
		b   []byte
		err error
	}
	ch := make(chan res, 1)
	go func() {
		b := make([]byte, n)
		m, err := k.stdin.Read(b)
		ch <- res{b[:m], err}
	}()
	done := make(chan struct{})
	var got res
	go func() { got = <-ch; close(done) }()
	orig := t.regs.X[0]
	if woken, _ := k.blockLocked(t, done, -1); !woken {
		return k.restartOrEINTR(t, true, orig)
	}
	if got.err != nil && got.err != io.EOF {
		return -EIO
	}
	if k.copyOutLocked(t.p, buf, got.b) != nil {
		return -EFAULT
	}
	return int64(len(got.b))
}
