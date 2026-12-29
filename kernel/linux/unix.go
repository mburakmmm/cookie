package linux

import (
	"encoding/binary"
	"strings"
)

// AF_UNIX sockets: stream (connected pairs with 64 KiB per direction) and
// datagram; addresses are filesystem paths (an S_IFSOCK inode created by
// bind) or abstract names (leading NUL); socketpair. SCM_RIGHTS and
// SO_PEERCRED: scm.go.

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
	peerCred  ucred        // SO_PEERCRED
	ownCred   ucred        // the listener's, given to connecting clients
	rxBase    int64        // stream offset of rx[0]
	rights    []rightsMark // SCM_RIGHTS on rx
}

type unixDgram struct {
	from  string
	data  []byte
	files []*openFile // SCM_RIGHTS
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

func (k *Kernel) unixLookup(t *Thread, w *netNS, path string) (*unixSock, int64) {
	if strings.HasPrefix(path, "@") {
		u := w.abstract[path]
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
	if !permitted(t.cred, res.ino, mayWrite, false) {
		return nil, -EACCES
	}
	u := k.unixBound[res.ino]
	if u == nil || u.closed {
		return nil, -ECONNREFUSED
	}
	return u, 0
}

func (k *Kernel) unixBind(t *Thread, w *netNS, u *unixSock, va, n uint64) int64 {
	path, e := k.readSockaddrUn(t, va, n)
	if e != 0 {
		return e
	}
	if u.path != "" {
		return -EINVAL
	}
	if strings.HasPrefix(path, "@") {
		if w.abstract[path] != nil {
			return -EADDRINUSE
		}
		w.abstract[path] = u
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
	if !permitted(t.cred, res.parent, mayWrite|mayExec, false) {
		return -EACCES
	}
	i, e := k.newChildLocked(t, res.pmnt, res.parent, res.last, sIFSOCK|(0777&^uint32(t.fsys().umask)))
	if e != 0 {
		return e
	}
	u.path, u.ino = path, i
	k.unixBound[i] = u
	return 0
}

func (k *Kernel) unixListen(t *Thread, u *unixSock, backlog int) int64 {
	if u.path == "" {
		return -EINVAL
	}
	if backlog <= 0 || backlog > 4096 {
		backlog = 16
	}
	u.listening, u.backlog, u.ownCred = true, backlog, credOf(t)
	return 0
}

func (k *Kernel) unixConnect(t *Thread, s *socket, va, n uint64) int64 {
	u := s.ux
	path, e := k.readSockaddrUn(t, va, n)
	if e != 0 {
		return e
	}
	srv, e := k.unixLookup(t, s.net, path)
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
	n2 := &unixSock{typ: sockStream, path: srv.path, peer: u, connected: true, peerCred: credOf(t)}
	u.peer, u.connected, u.peerCred = n2, true, srv.ownCred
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
	return k.installSocket(t, &socket{net: s.net, family: afUnix, typ: sockStream, ux: c}, flags)
}

func (k *Kernel) unixSend(t *Thread, f *openFile, s *socket, b []byte, nonblock bool, to string, flags int) int64 {
	u := s.ux
	files := t.scmOut // SCM_RIGHTS from sendmsg: attached to the first bytes queued
	t.scmOut = nil
	defer func() { releaseFiles(files) }()
	if u.typ == sockDgram {
		dst := u.peer
		if to != "" {
			var e int64
			if dst, e = k.unixLookup(t, s.net, to); e != 0 {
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
		dst.dq = append(dst.dq, unixDgram{u.path, append([]byte(nil), b...), files})
		files = nil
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
		if files != nil {
			at := p.rxBase + int64(len(p.rx))
			p.rights = append(p.rights, rightsMark{at, at + int64(n), files})
			files = nil
		}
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
			t.scmIn = d.files
		} else {
			t.scmIn = refFiles(d.files)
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
	// Descriptions in flight: returned with the bytes they came with; the
	// read stops at the end of those bytes, and before the next ones.
	for i, r := range u.rights {
		if r.at >= u.rxBase+int64(m) {
			break
		}
		if r.at > u.rxBase {
			m = int(r.at - u.rxBase) // stop before them
			break
		}
		m = min(m, int(r.end-u.rxBase))
		if flags&msgPeek == 0 {
			t.scmIn = r.files
			u.rights = append(u.rights[:i:i], u.rights[i+1:]...)
		} else {
			t.scmIn = refFiles(r.files)
		}
		break
	}
	out := append([]byte(nil), u.rx[:m]...)
	if flags&msgPeek == 0 {
		u.rx = u.rx[m:]
		u.rxBase += int64(m)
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

func refFiles(fs []*openFile) []*openFile {
	for _, f := range fs {
		f.refs++
	}
	return append([]*openFile(nil), fs...)
}

func (u *unixSock) close() {
	u.closed = true
	for _, r := range u.rights { // in flight to us: nobody will receive them
		releaseFiles(r.files)
	}
	for _, d := range u.dq {
		releaseFiles(d.files)
	}
	u.rights, u.dq = nil, nil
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
	a := &unixSock{typ: typ, connected: true, peerCred: credOf(t)}
	b := &unixSock{typ: typ, connected: true, peer: a, peerCred: credOf(t)}
	a.peer = b
	fa := k.installSocket(t, &socket{net: t.netw(k), family: afUnix, typ: typ, ux: a}, flags)
	if fa < 0 {
		return fa
	}
	fb := k.installSocket(t, &socket{net: t.netw(k), family: afUnix, typ: typ, ux: b}, flags)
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
