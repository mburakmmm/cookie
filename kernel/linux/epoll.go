package linux

import (
	"time"
)

// eventfd and epoll for EL0 processes (fs/eventfd.c, fs/eventpoll.c
// semantics): counter and semaphore modes, blocking and O_NONBLOCK, the
// overflow limit, level- and edge-triggered readiness, EPOLLONESHOT,
// timeouts and the temporary signal mask of epoll_pwait.

const (
	fileConsole = iota
	fileEventfd
	fileEpoll

	efdSemaphore = 1

	epollIn, epollPri, epollOut, epollErr, epollHup = 0x1, 0x2, 0x4, 0x8, 0x10
	epollRdnorm, epollWrnorm, epollWrband           = 0x40, 0x100, 0x200
	epollRdhup                                      = 0x2000
	epollET, epollOneshot                           = 1 << 31, 1 << 30
	epollExclusive, epollWakeup                     = 1 << 28, 1 << 29
	epollCtlAdd, epollCtlDel, epollCtlMod           = 1, 2, 3
)

type eventfd struct {
	count uint64
	sem   bool
}

type epItem struct {
	fd      int
	f       *openFile
	events  uint32
	data    uint64
	lastGen uint64 // generation of f when last reported (edge-triggered)
	seen    uint32 // readiness bits seen since the last report (edge-triggered)
	off     bool   // EPOLLONESHOT fired: disabled until EPOLL_CTL_MOD
}

type epollSet struct {
	items map[epKey]*epItem
}

// epKey: an epoll item is the pair (fd, open file description), as on Linux.
// A closed fd whose number is reused for another file is a different item;
// an item stays registered while its file lives (a dup elsewhere) and is
// dropped once the file is released.
type epKey struct {
	fd int
	f  *openFile
}

// fileChangedLocked records a readiness change of f and wakes every wait.
func (k *Kernel) fileChangedLocked(f *openFile) {
	f.gen++
	k.anyChangedLocked()
}

func (k *Kernel) sysEventfd2(t *Thread, initval uint32, flags int) int64 {
	if flags&^(efdSemaphore|oCloexec|oNonblock) != 0 {
		return -EINVAL
	}
	f := &openFile{k: k, kind: fileEventfd, flags: oRDWR | flags&oNonblock, ev: &eventfd{count: uint64(initval), sem: flags&efdSemaphore != 0}}
	return t.p.fds.install(f, flags&oCloexec != 0)
}

func (k *Kernel) eventfdRead(t *Thread, f *openFile, buf, n uint64) int64 {
	if n < 8 {
		return -EINVAL
	}
	for f.ev.count == 0 {
		if f.flags&oNonblock != 0 {
			return -EAGAIN
		}
		if woken, _ := k.blockLocked(t, k.fdChange, -1); !woken {
			return k.restartOrEINTR(t, true)
		}
	}
	v := f.ev.count
	if f.ev.sem {
		v = 1
	}
	var b [8]byte
	put64(b[:], v)
	if k.copyOutLocked(t.p, buf, b[:]) != nil {
		return -EFAULT
	}
	f.ev.count -= v
	k.fileChangedLocked(f)
	return 8
}

func (k *Kernel) eventfdWrite(t *Thread, f *openFile, buf, n uint64) int64 {
	if n < 8 {
		return -EINVAL
	}
	var b [8]byte
	if k.copyInLocked(t.p, buf, b[:]) != nil {
		return -EFAULT
	}
	v := le64(b[:])
	if v == ^uint64(0) {
		return -EINVAL
	}
	for f.ev.count+v < f.ev.count || f.ev.count+v > 0xfffffffffffffffe {
		if f.flags&oNonblock != 0 {
			return -EAGAIN
		}
		if woken, _ := k.blockLocked(t, k.fdChange, -1); !woken {
			return k.restartOrEINTR(t, true)
		}
	}
	f.ev.count += v
	k.fileChangedLocked(f)
	return 8
}

func (k *Kernel) sysEpollCreate1(t *Thread, flags int) int64 {
	if flags&^oCloexec != 0 {
		return -EINVAL
	}
	f := &openFile{k: k, kind: fileEpoll, flags: oRDWR, ep: &epollSet{items: map[epKey]*epItem{}}}
	return t.p.fds.install(f, flags&oCloexec != 0)
}

func (k *Kernel) sysEpollCtl(t *Thread, epfd, op, fd int, evp uint64) int64 {
	e := t.p.fds.fd[epfd]
	o := t.p.fds.fd[fd]
	if e == nil || o == nil {
		return -EBADF
	}
	if e.f.kind != fileEpoll || epfd == fd {
		return -EINVAL
	}
	if o.f.kind == fileEpoll {
		return -EINVAL // nested epoll is not provided in M03
	}
	set := e.f.ep
	var events uint32
	var data uint64
	if op != epollCtlDel {
		var b [epollEventSize]byte
		if k.copyInLocked(t.p, evp, b[:]) != nil {
			return -EFAULT
		}
		events, data = le32(b[:]), le64(b[epollEventData:])
	}
	if r := set.ctl(op, fd, o.f, events, data); r != 0 {
		return r
	}
	k.fileChangedLocked(e.f) // a waiter must re-evaluate the set
	return 0
}

// ctl applies one EPOLL_CTL_* operation for (fd, f).
func (set *epollSet) ctl(op, fd int, f *openFile, events uint32, data uint64) int64 {
	key := epKey{fd, f}
	it := set.items[key]
	switch op {
	case epollCtlAdd:
		if it != nil {
			return -EEXIST
		}
		set.items[key] = &epItem{fd: fd, f: f, events: events, data: data, lastGen: ^uint64(0)}
	case epollCtlMod:
		if it == nil {
			return -ENOENT
		}
		if events&epollExclusive != 0 {
			return -EINVAL
		}
		it.events, it.data, it.off, it.lastGen, it.seen = events, data, false, ^uint64(0), 0
	case epollCtlDel:
		if it == nil {
			return -ENOENT
		}
		delete(set.items, key)
	default:
		return -EINVAL
	}
	return 0
}

// collect returns the ready events of set (at most max).
func (set *epollSet) collect(max int) (out [][2]uint64) {
	for key, it := range set.items {
		if len(out) == max {
			break
		}
		if it.f.refs == 0 { // the file was closed: Linux drops it from the set
			delete(set.items, key)
			continue
		}
		if it.off {
			continue
		}
		r := it.f.readyLocked()
		if r&epollIn != 0 {
			r |= epollRdnorm
		}
		if r&epollOut != 0 {
			r |= epollWrnorm
		}
		r &= it.events | epollErr | epollHup
		if it.events&epollET != 0 {
			// An edge is new activity on the file (its generation moved: an
			// I/O call, an eventfd write) or a readiness bit that was not
			// there before (a FIN, data or send space arriving from the
			// peer or the network). Bits that dropped are forgotten so a
			// later rise is an edge again.
			rising := r &^ it.seen
			it.seen &= r
			if r == 0 || it.lastGen == it.f.gen && rising == 0 {
				continue // no new edge since the last report
			}
			it.lastGen, it.seen = it.f.gen, r
		} else if r == 0 {
			continue
		}
		if it.events&epollOneshot != 0 {
			it.off = true
		}
		out = append(out, [2]uint64{uint64(r), it.data})
	}
	return out
}

func (k *Kernel) sysEpollPwait(t *Thread, epfd int, evs uint64, max, timeout int, sigmask, sigsize uint64) int64 {
	e := t.p.fds.fd[epfd]
	if e == nil {
		return -EBADF
	}
	if e.f.kind != fileEpoll || max <= 0 || max > 0x7fffffff/epollEventSize {
		return -EINVAL
	}
	if sigmask != 0 {
		if sigsize != 8 {
			return -EINVAL
		}
		m, err := k.readU64(t.p, sigmask)
		if err != nil {
			return -EFAULT
		}
		old := t.mask
		t.savedMask = &old
		t.mask = m &^ unblockable
	}
	var deadline time.Time
	if timeout > 0 {
		deadline = time.Now().Add(time.Duration(timeout) * time.Millisecond)
	}
	for {
		if got := e.f.ep.collect(max); len(got) > 0 {
			b := make([]byte, epollEventSize*len(got))
			for i, g := range got {
				put32(b[i*epollEventSize:], uint32(g[0]))
				put64(b[i*epollEventSize+epollEventData:], g[1])
			}
			if k.copyOutLocked(t.p, evs, b) != nil {
				return -EFAULT
			}
			return int64(len(got))
		}
		if timeout == 0 {
			return 0
		}
		d := time.Duration(-1)
		if timeout > 0 {
			if d = time.Until(deadline); d <= 0 {
				return 0
			}
		}
		if woken, timedOut := k.blockLocked(t, k.fdChange, d); timedOut {
			return 0
		} else if !woken {
			return -EINTR // epoll_wait is never restarted (ERESTARTNOHAND)
		}
	}
}
