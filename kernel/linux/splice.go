package linux

import "math"

// splice(2) and tee(2), fs/splice.c: data goes between a pipe and another
// descriptor, or from pipe to pipe, without passing through the caller's
// memory. Go's io.Copy uses splice for sockets and pipes.
//
// The bytes are copied (Linux moves pages; a program sees no difference but
// the time). As on Linux the pipe belongs to one splice at a time: while one
// waits for its other end, readers (or writers) of that pipe wait too. What
// Linux splices with files of its own (/proc, devices but /dev/null, the
// console and zero) is EINVAL here, which programs take as "use read and
// write"; vmsplice is not provided.

const (
	spliceNonblock = 2
	spliceAll      = 1 | spliceNonblock | 4 | 8 // MOVE, MORE, GIFT are hints
)

// splicePair checks what both calls check first.
func (k *Kernel) splicePair(t *Thread, infd, outfd int) (in, out *openFile, e int64) {
	a, b := t.p.fds.fd[infd], t.p.fds.fd[outfd]
	if a == nil || b == nil || !a.f.readable() || !b.f.writable() {
		return nil, nil, -EBADF
	}
	return a.f, b.f, 0
}

func (k *Kernel) sysTee(t *Thread, infd, outfd int, n uint64, flags uint32) int64 {
	if flags&^spliceAll != 0 {
		return -EINVAL
	}
	if n == 0 {
		return 0
	}
	in, out, e := k.splicePair(t, infd, outfd)
	if e != 0 {
		return e
	}
	if in.kind != filePipe || out.kind != filePipe || in.pipe == out.pipe {
		return -EINVAL
	}
	return k.pipeToPipe(t, in, out, n, flags, true)
}

func (k *Kernel) sysSplice(t *Thread, infd int, inOff uint64, outfd int, outOff uint64, n uint64, flags uint32) int64 {
	if n == 0 {
		return 0
	}
	if flags&^spliceAll != 0 {
		return -EINVAL
	}
	in, out, e := k.splicePair(t, infd, outfd)
	if e != 0 {
		return e
	}
	ip, op := in.kind == filePipe, out.kind == filePipe
	if ip && inOff != 0 || op && outOff != 0 {
		return -ESPIPE
	}
	n = min(n, ioMax)
	switch {
	case ip && op:
		if in.pipe == out.pipe {
			return -EINVAL
		}
		return k.pipeToPipe(t, in, out, n, flags, false)
	case ip:
		return k.pipeToFile(t, in, out, outOff, n, flags)
	case op:
		return k.fileToPipe(t, in, inOff, out, n, flags)
	}
	return -EINVAL
}

// pipeWait waits until ready says so: 1, 0 for "nothing will come" (end of
// file) or an error.
func (k *Kernel) pipeWait(t *Thread, nonblock bool, ready func() int64) int64 {
	for {
		if r := ready(); r != -EAGAIN {
			return r
		}
		if nonblock {
			return -EAGAIN
		}
		if woken, _ := k.blockLocked(t, k.fdChange, -1); !woken {
			return k.restartOrEINTR(t, true)
		}
	}
}

// hasData and hasRoom are what a pipe's two ends wait for.
func (p *pipe) hasData() int64 {
	switch {
	case p.taken:
	case len(p.buf) > 0:
		return 1
	case p.writers == 0:
		return 0
	}
	return -EAGAIN
}

func (k *Kernel) hasRoom(t *Thread, p *pipe) int64 {
	if p.readers == 0 {
		k.sendThreadSignalLocked(t, sigPIPE, sigInfo{code: siKernel})
		return -EPIPE
	}
	if p.filled || len(p.buf) >= pipeSize {
		return -EAGAIN
	}
	return 1
}

func (p *pipe) drop(n int) { p.buf = append(p.buf[:0:0], p.buf[n:]...) }

func (k *Kernel) pipeToPipe(t *Thread, in, out *openFile, n uint64, flags uint32, keep bool) int64 {
	nonblock := flags&spliceNonblock != 0 || (in.flags|out.flags)&oNonblock != 0
	p, q := in.pipe, out.pipe
	// Both must be ready at the same moment.
	r := k.pipeWait(t, nonblock, func() int64 {
		if r := p.hasData(); r == -EAGAIN || r == 0 && q.readers > 0 {
			return r
		}
		return k.hasRoom(t, q) // (without readers EPIPE, even at the end of the data)
	})
	if r <= 0 {
		return r
	}
	m := min(int(n), len(p.buf), pipeSize-len(q.buf))
	q.buf = append(q.buf, p.buf[:m]...)
	if !keep {
		p.drop(m)
	}
	k.anyChangedLocked()
	return int64(m)
}

// offsetArg reads an offset of the caller's, or gives the file's own.
func (k *Kernel) offsetArg(t *Thread, f *openFile, va, n uint64) (int64, int64) {
	off := f.off
	if va != 0 {
		if f.kind != fileInode && !(f.kind == fileDevice && f.dev.seekable()) {
			return 0, -EINVAL
		}
		v, err := k.readU64(t.p, va)
		if err != nil {
			return 0, -EFAULT
		}
		if off = int64(v); off < 0 {
			return 0, -EINVAL
		}
	}
	if off > math.MaxInt64-int64(n) {
		return 0, -EINVAL
	}
	return off, 0
}

// setOffset stores where the transfer ended.
func (k *Kernel) setOffset(t *Thread, f *openFile, va uint64, off int64) int64 {
	if va == 0 {
		if f.kind == fileInode {
			f.off = off
		}
		return 0
	}
	var b [8]byte
	put64(b[:], uint64(off))
	if k.copyOutLocked(t.p, va, b[:]) != nil {
		return -EFAULT
	}
	return 0
}

func (k *Kernel) pipeToFile(t *Thread, in, out *openFile, outOff, n uint64, flags uint32) int64 {
	if out.flags&oAppend != 0 {
		return -EINVAL
	}
	off, e := k.offsetArg(t, out, outOff, n)
	if e != 0 {
		return e
	}
	null := false
	switch out.kind {
	case fileInode, fileSocket:
	case fileDevice:
		if d, ok := out.dev.(memDev); ok {
			if d.minor != 3 && d.minor != 5 {
				return -EINVAL
			}
			null = true
		} else if _, ok := out.dev.(*tty); !ok {
			return -EINVAL
		}
	default:
		return -EINVAL
	}
	p := in.pipe
	if r := k.pipeWait(t, flags&spliceNonblock != 0 || in.flags&oNonblock != 0, p.hasData); r <= 0 {
		return r
	}
	b := append([]byte(nil), p.buf[:min(int(n), len(p.buf))]...)
	w := int64(len(b))
	if !null {
		p.taken = true // the write may wait
		if out.kind == fileInode {
			own := out.off
			out.off = off
			w = k.writeKernelBytes(t, out, b)
			out.off = own
		} else {
			w = k.writeKernelBytes(t, out, b)
		}
		p.taken = false
	}
	if w > 0 {
		p.drop(int(w))
	}
	k.anyChangedLocked()
	if w <= 0 {
		return w
	}
	k.fileEvent(in, inAccess)
	k.fileEvent(out, inModify)
	if e := k.setOffset(t, out, outOff, off+w); e != 0 {
		return e
	}
	return w
}

func (k *Kernel) fileToPipe(t *Thread, in *openFile, inOff uint64, out *openFile, n uint64, flags uint32) int64 {
	off, e := k.offsetArg(t, in, inOff, n)
	if e != 0 {
		return e
	}
	switch in.kind {
	case fileInode:
		if !in.ino.isReg() {
			return -EINVAL
		}
	case fileSocket:
	case fileDevice:
		if d, ok := in.dev.(memDev); !ok || d.minor != 5 {
			return -EINVAL
		}
	default:
		return -EINVAL
	}
	q := out.pipe
	if r := k.pipeWait(t, flags&spliceNonblock != 0 || out.flags&oNonblock != 0, func() int64 { return k.hasRoom(t, q) }); r <= 0 {
		return r
	}
	m := min(int(n), pipeSize-len(q.buf))
	var b []byte
	switch in.kind {
	case fileInode:
		if b, e = k.readAt(in.ino, off, int64(m)); e != 0 {
			return e
		}
	case fileDevice:
		b = make([]byte, m)
	case fileSocket:
		q.filled = true // the read may wait
		fl := 0
		if in.sock.ux != nil && flags&spliceNonblock != 0 {
			fl = msgDontwait
		}
		b, _, _, e = k.sockRecv(t, in, in.sock, m, fl)
		q.filled = false
		k.anyChangedLocked()
		releaseFiles(t.scmIn)
		t.scmIn = nil
		if e != 0 {
			return e
		}
		if len(b) > 0 && q.readers == 0 { // they left meanwhile; the bytes are gone, as with read and write
			return k.hasRoom(t, q)
		}
	}
	if len(b) == 0 {
		return 0
	}
	q.buf = append(q.buf, b...)
	k.anyChangedLocked()
	k.fileEvent(in, inAccess)
	k.fileEvent(out, inModify)
	if e := k.setOffset(t, in, inOff, off+int64(len(b))); e != 0 {
		return e
	}
	return int64(len(b))
}
