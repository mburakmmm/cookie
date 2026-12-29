package linux

import (
	"time"
)

// ppoll / pselect6 over every descriptor kind, with timeouts, the
// remaining-time update and the temporary signal mask.

const (
	pollIn, pollPri, pollOut, pollErr, pollHup, pollNval = 0x1, 0x2, 0x4, 0x8, 0x10, 0x20
	pollRdnorm, pollRdband, pollWrnorm, pollWrband       = 0x40, 0x80, 0x100, 0x200
)

// fileReady returns the EPOLL*/POLL* readiness bits of an open file.
func (f *openFile) readyLocked() uint32 {
	switch f.kind {
	case fileEventfd:
		r := uint32(0)
		if f.ev.count > 0 {
			r |= epollIn
		}
		if f.ev.count < 0xfffffffffffffffe {
			r |= epollOut
		}
		return r
	case fileEpoll:
		for _, it := range f.ep.items {
			if it.f.refs > 0 && !it.off && it.ready() != 0 {
				return epollIn
			}
		}
		return 0
	case fileTimerfd:
		if f.tfd.ticks > 0 || f.tfd.canceled {
			return epollIn
		}
		return 0
	case fileSignalfd:
		return f.sfd.ready()
	case filePidfd:
		switch {
		case f.pidfd.reaped:
			return epollIn | epollHup
		case f.pidfd.zombie:
			return epollIn
		}
		return 0
	case fileInotify:
		return f.in.ready()
	case fileLandlock, fileFSContext:
		return epollIn | epollOut | epollRdnorm | epollWrnorm
	case fileNotify:
		return f.notif.ready(f.k)
	case fileDevice:
		return f.dev.ready()
	case fileSocket:
		return f.sock.ready()
	case filePipe:
		switch f.flags & oAccmode {
		case oRDONLY:
			return f.pipe.ready(false)
		case oWRONLY:
			return f.pipe.ready(true)
		}
		return f.pipe.ready(false) | f.pipe.ready(true)
	case fileInode:
		if f.ino.mq != nil {
			return f.ino.mq.ready()
		}
		if i := f.ino; i.ver != nil && *i.ver != i.seen {
			return epollIn | epollOut | epollErr | epollPri // (kernfs_generic_poll)
		}
		return epollIn | epollOut
	}
	return 0
}

// pollBits maps readiness to what poll reports for the requested events
// (POLLERR/POLLHUP are always reported).
func pollBits(ready uint32, events uint16) uint16 {
	r := uint16(0)
	if ready&epollIn != 0 {
		r |= pollIn | pollRdnorm
	}
	if ready&epollOut != 0 {
		r |= pollOut | pollWrnorm
	}
	if ready&epollPri != 0 {
		r |= pollPri
	}
	r |= uint16(ready & (epollWrband | epollRdhup))
	r &= events
	if ready&epollErr != 0 {
		r |= pollErr
	}
	if ready&epollHup != 0 {
		r |= pollHup
	}
	return r
}

func (k *Kernel) withSigmask(t *Thread, sigmask, size uint64) int64 {
	if sigmask == 0 {
		return 0
	}
	if size != 8 {
		return -EINVAL
	}
	m, err := k.readU64(t.p, sigmask)
	if err != nil {
		return -EFAULT
	}
	old := t.mask
	t.savedMask = &old
	t.mask = m &^ unblockable
	return 0
}

func (k *Kernel) timeoutArg(t *Thread, tsp uint64) (time.Duration, int64) {
	if tsp == 0 {
		return -1, 0
	}
	return readTimespec(k, t.p, tsp)
}

func (k *Kernel) writeRemaining(t *Thread, tsp uint64, deadline time.Time) {
	if tsp == 0 {
		return
	}
	left := time.Until(deadline)
	if left < 0 {
		left = 0
	}
	var b [16]byte
	put64(b[:], uint64(left/time.Second))
	put64(b[8:], uint64(left%time.Second))
	k.copyOutLocked(t.p, tsp, b[:])
}

func (k *Kernel) sysPpoll(t *Thread, fds uint64, nfds uint64, tsp, sigmask, size uint64) int64 {
	if nfds > maxFDs {
		return -EINVAL
	}
	d, e := k.timeoutArg(t, tsp)
	if e != 0 {
		return e
	}
	return k.poll(t, fds, nfds, d, func(end time.Time) { k.writeRemaining(t, tsp, end) }, sigmask, size)
}

// poll waits for d (negative: without end); left gets the deadline to write
// the time that remains.
func (k *Kernel) poll(t *Thread, fds, nfds uint64, d time.Duration, left func(time.Time), sigmask, size uint64) int64 {
	raw := make([]byte, nfds*8)
	if k.copyInLocked(t.p, fds, raw) != nil {
		return -EFAULT
	}
	if e := k.withSigmask(t, sigmask, size); e != 0 {
		return e
	}
	deadline := time.Now().Add(d)
	for {
		n := 0
		for i := uint64(0); i < nfds; i++ {
			r := raw[i*8:]
			fd := int32(le32(r))
			events := uint16(r[4]) | uint16(r[5])<<8
			var rev uint16
			if fd >= 0 {
				if e := t.p.fds.fd[int(fd)]; e == nil {
					rev = pollNval
				} else {
					rev = pollBits(e.f.readyLocked(), events)
					if rev != 0 {
						e.f.reported()
					}
				}
			}
			r[6], r[7] = byte(rev), byte(rev>>8)
			if rev != 0 {
				n++
			}
		}
		if n > 0 || d == 0 {
			if k.copyOutLocked(t.p, fds, raw) != nil {
				return -EFAULT
			}
			if d > 0 {
				left(deadline)
			}
			return int64(n)
		}
		wait := time.Duration(-1)
		if d > 0 {
			if wait = time.Until(deadline); wait <= 0 {
				k.copyOutLocked(t.p, fds, raw)
				left(deadline)
				return 0
			}
		}
		woken, timedOut := k.blockLocked(t, k.fdChange, wait)
		if timedOut {
			continue
		}
		if !woken {
			if d > 0 {
				left(deadline)
			}
			return -EINTR // ERESTARTNOHAND
		}
	}
}

func (k *Kernel) sysPselect6(t *Thread, nfds int, rfds, wfds, efds, tsp, sigdata uint64) int64 {
	d, e := k.timeoutArg(t, tsp)
	if e != 0 {
		return e
	}
	return k.selectFDs(t, nfds, rfds, wfds, efds, d, func(end time.Time) { k.writeRemaining(t, tsp, end) }, sigdata)
}

// selectFDs: d and left as poll's.
func (k *Kernel) selectFDs(t *Thread, nfds int, rfds, wfds, efds uint64, d time.Duration, left func(time.Time), sigdata uint64) int64 {
	if nfds < 0 || nfds > maxFDs {
		return -EINVAL
	}
	var e int64
	words := (nfds + 63) / 64
	read := func(va uint64) ([]uint64, int64) {
		s := make([]uint64, words)
		if va == 0 {
			return s, 0
		}
		b := make([]byte, words*8)
		if k.copyInLocked(t.p, va, b) != nil {
			return nil, -EFAULT
		}
		for i := range s {
			s[i] = le64(b[i*8:])
		}
		return s, 0
	}
	in := [3][]uint64{}
	for i, va := range []uint64{rfds, wfds, efds} {
		if in[i], e = read(va); e != 0 {
			return e
		}
	}
	for fd := 0; fd < nfds; fd++ {
		if (in[0][fd/64]|in[1][fd/64]|in[2][fd/64])>>(fd%64)&1 != 0 && !t.p.fds.valid(fd) {
			return -EBADF
		}
	}
	if sigdata != 0 {
		var b [16]byte
		if k.copyInLocked(t.p, sigdata, b[:]) != nil {
			return -EFAULT
		}
		if e := k.withSigmask(t, le64(b[:]), le64(b[8:])); e != 0 {
			return e
		}
	}
	deadline := time.Now().Add(d)
	for {
		out := [3][]uint64{make([]uint64, words), make([]uint64, words), make([]uint64, words)}
		n := 0
		for fd := 0; fd < nfds; fd++ {
			bit := uint64(1) << (fd % 64)
			if (in[0][fd/64]|in[1][fd/64]|in[2][fd/64])&bit == 0 {
				continue
			}
			r := t.p.fds.fd[fd].f.readyLocked()
			if in[0][fd/64]&bit != 0 && r&(epollIn|epollHup|epollErr) != 0 {
				out[0][fd/64] |= bit
				n++
			}
			if in[1][fd/64]&bit != 0 && r&(epollOut|epollErr) != 0 {
				out[1][fd/64] |= bit
				n++
			}
		}
		timedOut := false
		if n == 0 && d != 0 {
			wait := time.Duration(-1)
			if d > 0 {
				wait = time.Until(deadline)
			}
			if wait != 0 && (d < 0 || wait > 0) {
				woken, to := k.blockLocked(t, k.fdChange, wait)
				if !woken && !to {
					left(deadline)
					return -EINTR
				}
				if !to {
					continue
				}
			}
			timedOut = true
		}
		_ = timedOut
		for i, va := range []uint64{rfds, wfds, efds} {
			if va == 0 {
				continue
			}
			b := make([]byte, words*8)
			for w := range out[i] {
				put64(b[w*8:], out[i][w])
			}
			if k.copyOutLocked(t.p, va, b) != nil {
				return -EFAULT
			}
		}
		if d > 0 {
			left(deadline)
		}
		return int64(n)
	}
}
