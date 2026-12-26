package linux

// Pipes and FIFOs (fs/pipe.c semantics): a 64 KiB buffer, writes of up to
// PIPE_BUF bytes are atomic, a read with no writer left returns EOF, a write
// with no reader left raises SIGPIPE and fails with EPIPE, O_NONBLOCK gives
// EAGAIN (or a partial write), readiness feeds poll/select/epoll.

const (
	pipeSize = 65536
	pipeBuf  = 4096
)

type pipe struct {
	buf              []byte
	readers, writers int
	taken, filled    bool   // a splice waits with the read end, with the write end
	id               uint64 // for /proc/<pid>/fd links
	node             *inode // the pipefs inode, made when /proc/<pid>/fd/N is followed
	uid, gid         uint32 // its owner: the creator (pipefs: mode 0600)
}

// magicTarget is what following /proc/<pid>/fd/N reaches (proc_fd_link):
// the open file's inode, even when unlinked; for a pipe its pipefs inode,
// which opens as a FIFO on the same pipe (bash's /dev/fd/63). Other kinds
// have no inode here: the textual target is used (sockets, anon inodes).
func (k *Kernel) magicTarget(f *openFile) *inode {
	switch f.kind {
	case fileInode, fileDevice: // (nil: the console that init starts with)
		return f.ino
	case filePipe:
		if f.ino != nil { // a named pipe: its own inode
			return f.ino
		}
		p := f.pipe
		if p.node == nil {
			p.node = k.fs.newInode(sIFIFO|0600, p.uid, p.gid)
			p.node.ino = p.id
			p.node.fifo = p
			p.node.synth = true
		}
		return p.node
	}
	return nil
}

var pipeIDs uint64

func (k *Kernel) sysPipe2(t *Thread, fds uint64, flags int) int64 {
	if flags&^(oCloexec|oNonblock|oDirect) != 0 {
		return -EINVAL
	}
	if flags&oDirect != 0 {
		return -EINVAL // packet mode pipes are not provided
	}
	pipeIDs++
	p := &pipe{readers: 1, writers: 1, id: pipeIDs, uid: t.p.cred.FSUID, gid: t.p.cred.FSGID}
	r := &openFile{k: k, kind: filePipe, flags: oRDONLY | flags&oNonblock, pipe: p}
	w := &openFile{k: k, kind: filePipe, flags: oWRONLY | flags&oNonblock, pipe: p}
	rfd := t.p.fds.install(r, flags&oCloexec != 0)
	if rfd < 0 {
		return rfd
	}
	wfd := t.p.fds.install(w, flags&oCloexec != 0)
	if wfd < 0 {
		t.p.fds.close(int(rfd))
		return wfd
	}
	var b [8]byte
	put32(b[:], uint32(rfd))
	put32(b[4:], uint32(wfd))
	if k.copyOutLocked(t.p, fds, b[:]) != nil {
		t.p.fds.close(int(rfd))
		t.p.fds.close(int(wfd))
		return -EFAULT
	}
	return 0
}

func (p *pipe) ready(writer bool) uint32 {
	if writer {
		if p.readers == 0 {
			return epollOut | epollErr
		}
		if pipeSize-len(p.buf) >= pipeBuf {
			return epollOut
		}
		return 0
	}
	r := uint32(0)
	if len(p.buf) > 0 {
		r |= epollIn
	}
	if p.writers == 0 {
		r |= epollHup
	}
	return r
}

func (k *Kernel) pipeRead(t *Thread, p *pipe, f *openFile, buf, n uint64) int64 {
	if n == 0 {
		return 0
	}
	orig := t.regs.X[0]
	for len(p.buf) == 0 || p.taken {
		if p.writers == 0 && !p.taken {
			return 0
		}
		if f.flags&oNonblock != 0 {
			return -EAGAIN
		}
		if woken, _ := k.blockLocked(t, k.fdChange, -1); !woken {
			return k.restartOrEINTR(t, true, orig)
		}
	}
	m := min(int(n), len(p.buf))
	if k.copyOutLocked(t.p, buf, p.buf[:m]) != nil {
		return -EFAULT
	}
	p.buf = append(p.buf[:0:0], p.buf[m:]...)
	k.anyChangedLocked()
	return int64(m)
}

func (k *Kernel) pipeWrite(t *Thread, p *pipe, f *openFile, buf, n uint64) int64 {
	if n == 0 {
		return 0
	}
	orig := t.regs.X[0]
	var done uint64
	for done < n {
		if p.readers == 0 {
			k.sendThreadSignalLocked(t, sigPIPE, sigInfo{code: siKernel})
			if done > 0 {
				return int64(done)
			}
			return -EPIPE
		}
		free := uint64(pipeSize - len(p.buf))
		need := uint64(1)
		if n-done <= pipeBuf {
			need = n - done // atomic: all of it or nothing
		}
		if free < need || p.filled {
			if f.flags&oNonblock != 0 {
				if done > 0 {
					return int64(done)
				}
				return -EAGAIN
			}
			woken, _ := k.blockLocked(t, k.fdChange, -1)
			if !woken {
				if done > 0 {
					return int64(done)
				}
				return k.restartOrEINTR(t, true, orig)
			}
			continue
		}
		m := min(free, n-done)
		b := make([]byte, m)
		if k.copyInLocked(t.p, buf+done, b) != nil {
			if done > 0 {
				return int64(done)
			}
			return -EFAULT
		}
		p.buf = append(p.buf, b...)
		done += m
		k.anyChangedLocked()
	}
	return int64(done)
}

// openFIFO opens one end of a named pipe. A blocking open waits for the
// other end (O_RDWR never waits); O_WRONLY|O_NONBLOCK without a reader is
// ENXIO.
func (k *Kernel) openFIFO(t *Thread, ino *inode, f *openFile) int64 {
	if ino.fifo == nil {
		ino.fifo = &pipe{}
	}
	p := ino.fifo
	f.kind, f.pipe = filePipe, p
	isPipe := p.node == ino // pipefs (reached through /proc/<pid>/fd): never waits, as fifo_open
	switch f.flags & oAccmode {
	case oRDONLY:
		p.readers++
		k.anyChangedLocked()
		for !isPipe && p.writers == 0 && f.flags&oNonblock == 0 {
			if woken, _ := k.blockLocked(t, k.fdChange, -1); !woken {
				p.readers--
				return -EINTR
			}
		}
	case oWRONLY:
		if !isPipe && p.readers == 0 && f.flags&oNonblock != 0 {
			return -ENXIO
		}
		p.writers++
		k.anyChangedLocked()
		for !isPipe && p.readers == 0 {
			if woken, _ := k.blockLocked(t, k.fdChange, -1); !woken {
				p.writers--
				return -EINTR
			}
		}
	default:
		p.readers++
		p.writers++
		k.anyChangedLocked()
	}
	return 0
}
