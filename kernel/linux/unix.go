package linux

import (
	"encoding/binary"
	"strings"
)

// AF_UNIX sockets: stream (connected pairs with 64 KiB per direction) and
// datagram; addresses are filesystem paths (an S_IFSOCK inode created by
// bind) or abstract names (leading NUL); socketpair. No SCM_RIGHTS or
// SO_PEERCRED (report).

const unixBuf = 64 << 10

type unixSock struct {
	typ       int
	path      string // bound name ("" unbound; "@x" abstract)
	ino       *inode
	peer      *unixSock
	listening bool
	backlog   int
	accept    []*unixSock
	rx        []byte      // stream: bytes from the peer
	dq        []unixDgram // datagram queue
	dqBytes   int
	peerGone  bool // stream: the peer closed (EOF / EPIPE)
	wrShut    bool // our write side is shut (peer reads EOF)
	rdShut    bool
	closed    bool
	connected bool
}

type unixDgram struct {
	from string
	data []byte
}

func (u *unixSock) addr(peer bool) ([]byte, bool) {
	x := u
	if peer {
		if u.peer == nil {
			return nil, false
		}
		x = u.peer
	}
	return sockaddrUn(x.path), true
}

func sockaddrUn(path string) []byte {
	b := []byte{afUnix, 0}
	if strings.HasPrefix(path, "@") {
		b = append(b, 0)
		b = append(b, path[1:]...)
	} else if path != "" {
		b = append(b, path...)
		b = append(b, 0)
	}
	return b
}

// readSockaddrUn returns "path" or "@abstract".
func (k *Kernel) readSockaddrUn(t *Thread, va, n uint64) (string, int64) {
	if n < 3 || n > 110 {
		return "", -EINVAL
	}
	b := make([]byte, n)
	if k.copyInLocked(t.p, va, b) != nil {
		return "", -EFAULT
	}
	if binary.LittleEndian.Uint16(b) != afUnix {
		return "", -EINVAL
	}
	p := b[2:]
	if p[0] == 0 {
		return "@" + string(p[1:]), 0
	}
	if i := strings.IndexByte(string(p), 0); i >= 0 {
		p = p[:i]
	}
	return string(p), 0
}

func (k *Kernel) unixLookup(t *Thread, path string) (*unixSock, int64) {
	if strings.HasPrefix(path, "@") {
		u := k.abstract[path]
		if u == nil {
			return nil, -ECONNREFUSED
		}
		return u, 0
	}
	res, e := k.lookupLocked(t, lookupReq{dirfd: atFDCWD, path: path, follow: true})
	if e != 0 {
		return nil, e
	}
	if res.ino.mode&sIFMT != sIFSOCK {
		return nil, -ECONNREFUSED
	}
	if !permitted(t.p.cred, res.ino, mayWrite, false) {
		return nil, -EACCES
	}
	u := k.unixBound[res.ino]
	if u == nil || u.closed {
		return nil, -ECONNREFUSED
	}
	return u, 0
}

func (k *Kernel) unixBind(t *Thread, u *unixSock, va, n uint64) int64 {
	path, e := k.readSockaddrUn(t, va, n)
	if e != 0 {
		return e
	}
	if u.path != "" {
		return -EINVAL
	}
	if strings.HasPrefix(path, "@") {
		if k.abstract[path] != nil {
			return -EADDRINUSE
		}
		k.abstract[path] = u
		u.path = path
		return 0
	}
	res, e := k.lookupLocked(t, lookupReq{dirfd: atFDCWD, path: path, wantParent: true})
	if e != 0 {
		return e
	}
	if res.ino != nil {
		return -EADDRINUSE
	}
	if !permitted(t.p.cred, res.parent, mayWrite|mayExec, false) {
		return -EACCES
	}
	i, e := k.newChildLocked(t.p, res.parent, res.last, sIFSOCK|(0777&^uint32(t.p.umask)))
	if e != 0 {
		return e
	}
	u.path, u.ino = path, i
	k.unixBound[i] = u
	return 0
}

func (k *Kernel) unixListen(u *unixSock, backlog int) int64 {
	if u.path == "" {
		return -EINVAL
	}
	if backlog <= 0 || backlog > 4096 {
		backlog = 16
	}
	u.listening, u.backlog = true, backlog
	return 0
}

func (k *Kernel) unixConnect(t *Thread, s *socket, va, n uint64) int64 {
	u := s.ux
	path, e := k.readSockaddrUn(t, va, n)
	if e != 0 {
		return e
	}
	srv, e := k.unixLookup(t, path)
	if e != 0 {
		return e
	}
	if srv.typ != u.typ {
		return -EPROTOTYPE
	}
	if u.typ == sockDgram {
		u.peer, u.connected = srv, true
		return 0
	}
	if u.connected {
		return -EISCONN
	}
	if !srv.listening {
		return -ECONNREFUSED
	}
	if len(srv.accept) >= srv.backlog {
		return -EAGAIN // Linux: EAGAIN for a full AF_UNIX backlog
	}
	// The server side of the connection, waiting in the accept queue.
	n2 := &unixSock{typ: sockStream, path: srv.path, peer: u, connected: true}
	u.peer, u.connected = n2, true
	srv.accept = append(srv.accept, n2)
	k.anyChangedLocked()
	return 0
}

func (k *Kernel) unixAccept(t *Thread, f *openFile, s *socket, va, lenVA uint64, flags int) int64 {
	u := s.ux
	if !u.listening {
		return -EINVAL
	}
	ok, e := k.waitSock(t, f, false, s.rcvtimeo, func() bool { return len(u.accept) > 0 })
	if !ok {
		return e
	}
	c := u.accept[0]
	u.accept = u.accept[1:]
	if e := k.writeAddr(t, va, lenVA, sockaddrUn(c.peer.path)); e != 0 {
		return e
	}
	return k.installSocket(t, &socket{family: afUnix, typ: sockStream, ux: c}, flags)
}

func (k *Kernel) unixSend(t *Thread, f *openFile, s *socket, b []byte, nonblock bool, to string, flags int) int64 {
	u := s.ux
	if u.typ == sockDgram {
		dst := u.peer
		if to != "" {
			var e int64
			if dst, e = k.unixLookup(t, to); e != 0 {
				return e
			}
		}
		if dst == nil || dst.closed {
			if dst == nil {
				return -ENOTCONN
			}
			return -ECONNREFUSED
		}
		if len(b) > unixBuf {
			return -EMSGSIZE
		}
		ok, e := k.waitSock(t, f, nonblock, s.sndtimeo, func() bool { return dst.dqBytes+len(b) <= unixBuf || dst.closed })
		if !ok {
			return e
		}
		dst.dq = append(dst.dq, unixDgram{u.path, append([]byte(nil), b...)})
		dst.dqBytes += len(b)
		k.anyChangedLocked()
		return int64(len(b))
	}
	if !u.connected {
		return -ENOTCONN
	}
	done := 0
	for done < len(b) {
		p := u.peer
		if u.peerGone || p == nil || p.closed || p.rdShut {
			if done > 0 {
				return int64(done)
			}
			if flags&msgNosignal == 0 {
				k.sendThreadSignalLocked(t, sigPIPE, sigInfo{code: siKernel})
			}
			return -EPIPE
		}
		ok, e := k.waitSock(t, f, nonblock || done > 0 && f.flags&oNonblock != 0, s.sndtimeo, func() bool {
			return len(p.rx) < unixBuf || u.peerGone || p.closed
		})
		if !ok {
			if done > 0 {
				return int64(done)
			}
			return e
		}
		if u.peerGone || p.closed {
			continue
		}
		n := min(unixBuf-len(p.rx), len(b)-done)
		p.rx = append(p.rx, b[done:done+n]...)
		done += n
		k.anyChangedLocked()
	}
	return int64(done)
}

func (k *Kernel) unixRecv(t *Thread, f *openFile, s *socket, n int, flags int) ([]byte, []byte, int, int64) {
	u := s.ux
	nonblock := flags&msgDontwait != 0
	if u.typ == sockDgram {
		ok, e := k.waitSock(t, f, nonblock, s.rcvtimeo, func() bool { return len(u.dq) > 0 })
		if !ok {
			return nil, nil, 0, e
		}
		d := u.dq[0]
		if flags&msgPeek == 0 {
			u.dq = u.dq[1:]
			u.dqBytes -= len(d.data)
		}
		k.anyChangedLocked()
		return d.data[:min(n, len(d.data))], sockaddrUn(d.from), len(d.data), 0
	}
	if !u.connected {
		return nil, nil, 0, -ENOTCONN
	}
	ok, e := k.waitSock(t, f, nonblock, s.rcvtimeo, func() bool {
		return len(u.rx) > 0 || u.peerGone || u.rdShut || u.peer != nil && u.peer.wrShut
	})
	if !ok {
		return nil, nil, 0, e
	}
	m := min(n, len(u.rx))
	out := append([]byte(nil), u.rx[:m]...)
	if flags&msgPeek == 0 {
		u.rx = u.rx[m:]
	}
	k.anyChangedLocked()
	return out, nil, m, 0
}

func (k *Kernel) unixShutdown(u *unixSock, rd, wr bool) int64 {
	if !u.connected && u.typ == sockStream {
		return -ENOTCONN
	}
	if rd {
		u.rdShut = true
	}
	if wr {
		u.wrShut = true
	}
	return 0
}

func (u *unixSock) ready() uint32 {
	var r uint32
	if u.typ == sockDgram {
		r = epollOut
		if len(u.dq) > 0 {
			r |= epollIn
		}
		return r
	}
	if u.listening {
		if len(u.accept) > 0 {
			r |= epollIn
		}
		return r
	}
	if len(u.rx) > 0 || u.peerGone || u.rdShut || u.peer != nil && u.peer.wrShut {
		r |= epollIn
	}
	if u.connected && !u.peerGone && u.peer != nil && len(u.peer.rx) < unixBuf {
		r |= epollOut
	}
	if u.peerGone {
		r |= epollHup
	}
	return r
}

func (u *unixSock) close() {
	u.closed = true
	if u.peer != nil && u.typ == sockStream {
		u.peer.peerGone = true
	}
	for _, c := range u.accept {
		c.peer.peerGone = true
	}
}

func (k *Kernel) sysSocketpair(t *Thread, family, typ, proto int, sv uint64) int64 {
	flags := typ & (sockNonblock | sockCloexec)
	typ &^= sockNonblock | sockCloexec
	if family != afUnix {
		return -EAFNOSUPPORT
	}
	if typ != sockStream && typ != sockDgram {
		return -ESOCKTNOSUPPORT
	}
	if proto != 0 {
		return -EPROTONOSUPPORT
	}
	a := &unixSock{typ: typ, connected: true}
	b := &unixSock{typ: typ, connected: true, peer: a}
	a.peer = b
	fa := k.installSocket(t, &socket{family: afUnix, typ: typ, ux: a}, flags)
	if fa < 0 {
		return fa
	}
	fb := k.installSocket(t, &socket{family: afUnix, typ: typ, ux: b}, flags)
	if fb < 0 {
		t.p.fds.close(int(fa))
		return fb
	}
	var out [8]byte
	put32(out[:], uint32(fa))
	put32(out[4:], uint32(fb))
	if k.copyOutLocked(t.p, sv, out[:]) != nil {
		t.p.fds.close(int(fa))
		t.p.fds.close(int(fb))
		return -EFAULT
	}
	return 0
}
