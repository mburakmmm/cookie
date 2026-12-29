package linux

import (
	"encoding/binary"
	"fmt"
	"strings"
)

// AF_UNIX sockets: stream (connected pairs with 64 KiB per direction),
// datagram and seqpacket; addresses are filesystem paths (an S_IFSOCK inode
// created by bind) or abstract names (leading NUL); socketpair. What travels
// beside the bytes: scm.go. Not provided: MSG_OOB, SO_PEEK_OFF.

const (
	unixBuf    = 64 << 10
	unixSndbuf = 212992
	unixDgMax  = unixSndbuf - 32 // the largest datagram (SO_SNDBUF's default)
)

var (
	dgramQueue = 10 // net.unix.max_dgram_qlen: so many datagrams wait, and one more
	somaxconn  = 4096
)

type unixSock struct {
	ll                    *llDomain // of who made it
	typ                   int
	path                  string // bound name ("" unbound; "@x" abstract)
	ino                   *inode
	peer                  *unixSock
	listening             bool
	backlog               int
	accept                []*unixSock
	rx                    []byte      // stream: bytes from the peer
	dq                    []unixDgram // datagram queue
	held                  int         // what its datagrams that nobody has read take
	peerGone              bool        // stream: the peer closed (EOF / EPIPE)
	wrShut                bool        // our write side is shut (peer reads EOF)
	rdShut                bool
	closed                bool
	connected             bool
	peerCred              ucred     // SO_PEERCRED
	peerGroups, ownGroups []uint32  // SO_PEERGROUPS
	ownCred               ucred     // the listener's, given to connecting clients
	rxBase                int64     // stream offset of rx[0]
	marks                 []scmMark // what came with the bytes of rx
	reset                 bool      // the peer closed with unread bytes: ECONNRESET, once
	passcred              bool      // SO_PASSCRED or SO_PASSPIDFD
}

type unixDgram struct {
	from string
	data []byte
	scm
	by *unixSock // it counts against the sender's buffer until it is read
}

// skbSize is what a datagram takes of its sender's buffer: the buffer from
// kmalloc with 320 bytes behind the data, and 256 for the description.
func skbSize(n int) int {
	for b := 512; b <= 16384; b *= 2 {
		if n+320 <= b {
			return b + 256
		}
	}
	return 16384 + 256 + (n-(16384-320)+pageSize-1)&^(pageSize-1)
}

// packets: messages with borders (datagram, seqpacket), not a stream of bytes.
func (u *unixSock) packets() bool { return u.typ != sockStream }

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
	if path == "" {
		return []byte{afUnix, 0}
	}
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

// unixFind is unixLookup for a socket of the given type.
// keptFrom: Landlock's scope has the abstract address of u outside.
func (t *Thread) keptFrom(u *unixSock) bool {
	return strings.HasPrefix(u.path, "@") && t.ll.scopedFrom(u.ll, llAbstract)
}

func (k *Kernel) unixFind(t *Thread, w *netNS, path string, typ int) (*unixSock, int64) {
	u, e := k.unixLookup(t, w, path)
	if e == 0 && u.typ != typ {
		return nil, -EPROTOTYPE
	}
	return u, e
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

// unixAutobind gives u an abstract name that nobody has (unix_autobind).
func (k *Kernel) unixAutobind(w *netNS, u *unixSock) {
	for u.path == "" {
		w.lastAuto = (w.lastAuto + 1) & 0xfffff
		if p := fmt.Sprintf("@%05x", w.lastAuto); w.abstract[p] == nil {
			w.abstract[p], u.path = u, p
		}
	}
}

func (k *Kernel) unixBind(t *Thread, w *netNS, u *unixSock, va, n uint64) int64 {
	if n == 2 {
		var b [2]byte
		if k.copyInLocked(t.p, va, b[:]) != nil {
			return -EFAULT
		}
		if binary.LittleEndian.Uint16(b[:]) == afUnix {
			k.unixAutobind(w, u)
			return 0
		}
	}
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
	if !permitted(t.cred, res.parent, mayWrite|mayExec, false) || t.llCheck(res.pmnt, nil, res.parent, llMakeSock) != 0 {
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
	if u.path == "" || u.connected {
		return -EINVAL
	}
	if backlog < 0 || backlog > somaxconn {
		backlog = somaxconn
	}
	u.listening, u.backlog, u.ownCred = true, backlog, credOf(t)
	u.peerCred, u.ownGroups, u.peerGroups = u.ownCred, t.cred.Groups, t.cred.Groups
	k.anyChangedLocked()
	return 0
}

func (k *Kernel) unixConnect(t *Thread, f *openFile, s *socket, va, n uint64) int64 {
	u := s.ux
	if u.typ == sockDgram && n >= 2 {
		var b [2]byte
		if k.copyInLocked(t.p, va, b[:]) == nil && b == [2]byte{} { // AF_UNSPEC: no longer
			u.peer, u.connected = nil, false
			k.anyChangedLocked()
			return 0
		}
	}
	path, e := k.readSockaddrUn(t, va, n)
	if e != 0 {
		return e
	}
	if u.passcred {
		k.unixAutobind(s.net, u)
	}
	for {
		srv, e := k.unixFind(t, s.net, path, u.typ)
		if e != 0 {
			return e
		}
		if u.typ == sockDgram {
			if srv.peer != nil && srv.peer != u {
				return -EPERM
			}
			if t.keptFrom(srv) {
				return -EPERM
			}
			u.peer, u.connected = srv, true
			k.anyChangedLocked()
			return 0
		}
		switch {
		case u.connected:
			return -EISCONN
		case u.listening:
			return -EINVAL
		case !srv.listening || srv.rdShut:
			return -ECONNREFUSED
		}
		if len(srv.accept) > srv.backlog {
			ok, e := k.waitSock(t, f, false, s.sndtimeo, func() bool {
				return srv.closed || srv.rdShut || len(srv.accept) <= srv.backlog
			})
			if !ok {
				return e
			}
			continue
		}
		if t.keptFrom(srv) {
			return -EPERM
		}
		// The server side of the connection, waiting in the accept queue.
		n2 := &unixSock{typ: u.typ, path: srv.path, peer: u, connected: true, peerCred: credOf(t), peerGroups: t.cred.Groups}
		u.peer, u.connected, u.peerCred, u.peerGroups = n2, true, srv.ownCred, srv.ownGroups
		srv.accept = append(srv.accept, n2)
		k.anyChangedLocked()
		return 0
	}
}

func (k *Kernel) unixAccept(t *Thread, f *openFile, s *socket, va, lenVA uint64, flags int) int64 {
	u := s.ux
	if u.typ == sockDgram {
		return -EOPNOTSUPP
	}
	if !u.listening {
		return -EINVAL
	}
	ok, e := k.waitSock(t, f, false, s.rcvtimeo, func() bool { return len(u.accept) > 0 || u.rdShut })
	if !ok {
		return e
	}
	if len(u.accept) == 0 {
		return -EINVAL
	}
	c := u.accept[0]
	u.accept = u.accept[1:]
	k.anyChangedLocked() // there is room for one more
	if e := k.writeAddr(t, va, lenVA, sockaddrUn(c.peer.path)); e != 0 {
		return e
	}
	c.ll = t.ll
	return k.installSocket(t, &socket{net: s.net, family: afUnix, typ: u.typ, ux: c}, flags)
}

func (k *Kernel) unixSend(t *Thread, f *openFile, s *socket, b []byte, nonblock bool, to string, flags int) int64 {
	u := s.ux
	with := scm{files: t.scmOut, at: wallNow()}
	t.scmOut = nil
	defer func() { releaseFiles(with.files) }()
	explicit := t.scmCred.set
	with.cred = t.scmCred
	t.scmCred = ucred{}
	if !explicit {
		with.cred = ucred{t.p.pid, t.cred.UID, t.cred.GID, true}
	}
	if u.packets() {
		if u.passcred {
			k.unixAutobind(s.net, u)
		}
		if u.typ == sockSeqpacket {
			if !u.connected {
				return -ENOTCONN
			}
			to = ""
		}
		dst := u.peer
		if to != "" {
			var e int64
			if dst, e = k.unixFind(t, s.net, to, u.typ); e != 0 {
				return e
			}
			if dst.peer != nil && dst.peer != u || dst != u.peer && t.keptFrom(dst) {
				return -EPERM
			}
		}
		if dst == nil {
			return -ENOTCONN
		}
		if len(b) > unixDgMax {
			return -EMSGSIZE
		}
		if u.wrShut {
			return -EPIPE
		}
		ok, e := k.waitSock(t, f, nonblock, s.sndtimeo, func() bool {
			return dst.closed || dst.rdShut || u.held < unixSndbuf && (dst == u || dst.peer == u || len(dst.dq) <= dgramQueue)
		})
		if !ok {
			return e
		}
		if dst.closed {
			if u.typ == sockSeqpacket {
				return -EPIPE
			}
			if u.peer == dst {
				u.peer, u.connected = nil, false
			}
			return -ECONNREFUSED
		}
		if dst.rdShut {
			return -EPIPE
		}
		if !explicit && !u.passcred && !dst.passcred {
			with.cred = ucred{}
		}
		dst.dq = append(dst.dq, unixDgram{u.path, append([]byte(nil), b...), with, u})
		with.files = nil
		u.held += skbSize(len(b))
		k.anyChangedLocked()
		return int64(len(b))
	}
	switch {
	case to != "" && u.connected:
		return -EISCONN
	case to != "":
		return -EOPNOTSUPP
	case !u.connected:
		return -ENOTCONN
	}
	with.at = scm{}.at // (a stream has no times)
	done := 0
	for done < len(b) {
		p := u.peer
		if u.peerGone || u.wrShut || p == nil || p.closed || p.rdShut {
			if done > 0 {
				return int64(done)
			}
			if flags&msgNosignal == 0 {
				k.sendThreadSignalLocked(t, sigPIPE, sigInfo{code: siKernel})
			}
			return -EPIPE
		}
		ok, e := k.waitSock(t, f, nonblock || done > 0 && f.flags&oNonblock != 0, s.sndtimeo, func() bool {
			return len(p.rx) < unixBuf || u.peerGone || p.closed || p.rdShut || u.wrShut
		})
		if !ok {
			if done > 0 {
				return int64(done)
			}
			return e
		}
		if u.peerGone || p.closed || p.rdShut || u.wrShut {
			continue
		}
		n := min(unixBuf-len(p.rx), len(b)-done)
		if !explicit && !u.passcred && !p.passcred {
			with.cred = ucred{}
		}
		if with.files != nil || with.cred.set {
			at := p.rxBase + int64(len(p.rx))
			p.mark(scmMark{at: at, end: at + int64(n), scm: with})
			with.files = nil
		}
		p.rx = append(p.rx, b[done:done+n]...)
		done += n
		k.anyChangedLocked()
	}
	return int64(done)
}

// mark notes what comes with the next bytes. Runs of the same sender are one.
func (u *unixSock) mark(m scmMark) {
	if n := len(u.marks); n > 0 && m.files == nil {
		if l := &u.marks[n-1]; l.files == nil && !l.had && l.end == m.at && l.cred == m.cred {
			l.end = m.end
			return
		}
	}
	u.marks = append(u.marks, m)
}

func (k *Kernel) unixRecv(t *Thread, f *openFile, s *socket, n int, flags int) ([]byte, []byte, int, int64) {
	u := s.ux
	nonblock := flags&msgDontwait != 0
	if u.typ != sockDgram && !u.connected {
		if u.typ == sockSeqpacket {
			return nil, nil, 0, -ENOTCONN
		}
		return nil, nil, 0, -EINVAL
	}
	if u.packets() {
		ended := func() bool { return u.peerGone || u.rdShut || u.typ == sockSeqpacket && u.peer.wrShut }
		ok, e := k.waitSock(t, f, nonblock, s.rcvtimeo, func() bool { return len(u.dq) > 0 || ended() || u.reset })
		if !ok {
			return nil, nil, 0, e
		}
		if u.reset {
			u.reset = false
			return nil, nil, 0, -ECONNRESET
		}
		if len(u.dq) == 0 {
			if u.typ == sockDgram && (nonblock || f.flags&oNonblock != 0) {
				return nil, nil, 0, -EAGAIN
			}
			return nil, nil, 0, 0
		}
		d := u.dq[0]
		t.scmFrom = d.scm
		if flags&msgPeek == 0 {
			u.dq = u.dq[1:]
			d.by.held -= skbSize(len(d.data))
			t.scmIn = d.files
			k.anyChangedLocked()
		} else {
			t.scmIn = refFiles(d.files)
		}
		from := sockaddrUn(d.from)
		if d.from == "" {
			from = []byte{}
		}
		return d.data[:min(n, len(d.data))], from, len(d.data), 0
	}
	var out []byte
	for first := true; len(out) < n || n == 0; first = false {
		ok, e := k.waitSock(t, f, nonblock, s.rcvtimeo, func() bool {
			return len(u.rx) > 0 || u.peerGone || u.rdShut || u.peer != nil && u.peer.wrShut
		})
		if !ok {
			if len(out) > 0 {
				break
			}
			return nil, nil, 0, e
		}
		if len(u.rx) == 0 {
			if u.reset && len(out) == 0 {
				u.reset = false
				return nil, nil, 0, -ECONNRESET
			}
			break
		}
		m, stop := u.take(t, min(n-len(out), len(u.rx)), first, flags&msgPeek != 0)
		out = append(out, u.rx[:m]...)
		if flags&msgPeek != 0 {
			break
		}
		u.rx = u.rx[m:]
		u.rxBase += int64(m)
		for len(u.marks) > 0 && u.marks[0].end <= u.rxBase {
			u.marks = u.marks[1:]
		}
		k.anyChangedLocked()
		if stop || flags&msgWaitall == 0 || n == 0 {
			break
		}
	}
	if len(out) == 0 || u.peer.path == "" {
		return out, nil, len(out), 0
	}
	return out, sockaddrUn(u.peer.path), len(out), 0
}

// take says how many of the next m bytes one read gives, and hands out what
// came with them. Descriptions come once, with the first of their bytes, and
// end the read behind their last one; with SO_PASSCRED so do the bytes of
// another sender. (unix_stream_read_generic)
func (u *unixSock) take(t *Thread, m int, first, peek bool) (n int, stop bool) {
	pos, end := u.rxBase, u.rxBase+int64(m)
	who := ucred{}
	if !first {
		who = t.scmFrom.cred
	}
	known := !first
	for i := range u.marks {
		r := &u.marks[i]
		if r.at >= end {
			break
		}
		if u.passcred {
			if r.at > pos && known && who.set || r.at <= pos && known && who != r.cred {
				return int(max(r.at, u.rxBase) - u.rxBase), true
			}
			if r.at > pos && !known { // bytes of nobody known
				return int(r.at - u.rxBase), true
			}
		}
		who, known = r.cred, true
		t.scmFrom = r.scm
		if r.files != nil {
			if peek {
				t.scmIn = refFiles(r.files)
			} else {
				t.scmIn, r.files, r.had = r.files, nil, true
			}
			return int(min(end, r.end) - u.rxBase), true
		}
		pos = r.end
	}
	if first && !known {
		t.scmFrom = scm{}
	}
	return m, false
}

func (k *Kernel) unixShutdown(u *unixSock, rd, wr bool) int64 {
	u.rdShut, u.wrShut = u.rdShut || rd, u.wrShut || wr
	k.anyChangedLocked()
	return 0
}

// down: what of u is shut, by itself or by its peer.
func (u *unixSock) down() (rd, wr bool) {
	rd, wr = u.rdShut, u.wrShut
	if p := u.peer; p != nil && u.typ != sockDgram {
		rd, wr = rd || p.wrShut, wr || p.rdShut
	}
	return rd || u.peerGone, wr || u.peerGone
}

func (u *unixSock) ready() uint32 {
	var r uint32
	rd, wr := u.down()
	if rd {
		r |= epollIn | epollRdhup
	}
	if rd && wr {
		r |= epollHup
	}
	if u.reset {
		r |= epollErr
	}
	switch {
	case u.packets() && len(u.dq) > 0, u.listening && len(u.accept) > 0, len(u.rx) > 0:
		r |= epollIn
	}
	if u.typ != sockDgram && !u.connected && !u.listening {
		r |= epollHup
	}
	switch p := u.peer; {
	case u.listening:
	case u.packets():
		if u.held*4 <= unixSndbuf && (p == nil || p.closed || p.peer == u || p == u || len(p.dq) <= dgramQueue) {
			r |= epollOut | epollWrnorm | epollWrband
		}
	case p == nil || p.closed || len(p.rx) < unixBuf:
		r |= epollOut | epollWrnorm | epollWrband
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
	for _, r := range u.marks { // in flight to us: nobody will receive them
		releaseFiles(r.files)
	}
	for _, d := range u.dq {
		d.by.held -= skbSize(len(d.data))
		releaseFiles(d.files)
	}
	if u.peer != nil && u.typ != sockDgram {
		u.peer.peerGone = true
		u.peer.reset = len(u.rx) > 0 || len(u.dq) > 0
	}
	u.marks, u.dq, u.rx = nil, nil, nil
	for _, c := range u.accept {
		c.peer.peerGone, c.peer.reset = true, true
	}
}

func (k *Kernel) sysSocketpair(t *Thread, family, typ, proto int, sv uint64) int64 {
	flags := typ & (sockNonblock | sockCloexec)
	typ &^= sockNonblock | sockCloexec
	if family != afUnix {
		return -EAFNOSUPPORT
	}
	if typ == sockRaw {
		typ = sockDgram // (as Linux: "believe it or not BSD has AF_UNIX, SOCK_RAW")
	}
	if typ != sockStream && typ != sockDgram && typ != sockSeqpacket {
		return -ESOCKTNOSUPPORT
	}
	if proto != 0 && proto != afUnix {
		return -EPROTONOSUPPORT
	}
	a := &unixSock{typ: typ, connected: true, ll: t.ll, peerCred: credOf(t), peerGroups: t.cred.Groups}
	b := &unixSock{typ: typ, connected: true, ll: t.ll, peer: a, peerCred: credOf(t), peerGroups: t.cred.Groups}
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
