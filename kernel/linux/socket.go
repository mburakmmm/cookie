package linux

import (
	"encoding/binary"
	"errors"
	"strings"
	"time"

	knet "cookie/kernel/net"
)

// Sockets (M06, ADR-0007): AF_INET stream/dgram over kernel/net, AF_UNIX
// stream/dgram (socketpair, named and abstract addresses), the interface
// ioctls ifconfig/route use, socket options, sendmsg/recvmsg without
// control messages. Blocking calls wait on the kernel's readiness channel,
// which the stack's Changed signal refreshes.

const (
	afUnix, afInet, afInet6, afNetlink = 1, 2, 10, 16
	sockStream, sockDgram, sockRaw     = 1, 2, 3
	sockSeqpacket                      = 5
	sockNonblock, sockCloexec          = 0x800, 0x80000
	msgPeek, msgTrunc, msgDontwait     = 2, 0x20, 0x40
	msgWaitall, msgNosignal            = 0x100, 0x4000
	solSocket, ipprotoTCP, ipprotoIP   = 1, 6, 0
	ipprotoIPv6, ipv6V6only            = 41, 26
	ipMTUDiscover, ipMTU               = 10, 14
	ipv6MTUDiscover, ipv6MTU           = 23, 24
	ipv6Dontfrag                       = 62
	soReuseaddr, soType, soError       = 2, 3, 4
	soSndbuf, soRcvbuf, soKeepalive    = 7, 8, 9
	soRcvtimeo, soSndtimeo, soLinger   = 20, 21, 13
	soBindtodevice                     = 25
	soAcceptconn, soProtocol, soDomain = 30, 38, 39
	soReuseport, soBroadcast           = 15, 6
	soMark, soSndbufF, soRcvbufF       = 36, 32, 33
	rmemMax                            = 212992 // net.core.rmem_max
	tcpNodelay, tcpCork                = 1, 3
	tcpKeepidle, tcpKeepintvl          = 4, 5
	tcpKeepcnt                         = 6
	fileSocket                         = 30
)

type socket struct {
	family, typ, proto  int
	tcp                 *knet.TCPConn
	udp                 *knet.UDPConn
	ux                  *unixSock
	dontfrag            bool  // IPV6_DONTFRAG
	discover            uint8 // IP_MTU_DISCOVER and 1; 0: never set
	net                 *netNS
	ops                 sockOps // netlink, AF_PACKET, raw (sockops.go)
	bindDev             string  // SO_BINDTODEVICE
	reuse, keepalive    bool
	share               bool   // SO_REUSEPORT
	mark                uint32 // SO_MARK
	rcvbuf              int    // of a datagram socket, as it is read back
	broadcast           bool
	rcvtimeo, sndtimeo  time.Duration
	shutRD, shutWR      bool
	passcred, passpidfd bool
	stamp               int    // SO_TIMESTAMP or SO_TIMESTAMPNS
	node                *inode // what locks on it are on
	id                  uint64 // inode number (fstat, /proc/<pid>/fd "socket:[id]")
}

// sockErrno maps stack errors to errno.
func sockErrno(err error) int64 {
	switch {
	case err == nil:
		return 0
	case errors.Is(err, knet.ErrWouldBlock):
		return -EAGAIN
	case errors.Is(err, knet.ErrInProgress):
		return -EINPROGRESS
	case errors.Is(err, knet.ErrConnRefused):
		return -ECONNREFUSED
	case errors.Is(err, knet.ErrConnReset):
		return -ECONNRESET
	case errors.Is(err, knet.ErrTimedOut):
		return -ETIMEDOUT
	case errors.Is(err, knet.ErrHostUnreach):
		return -EHOSTUNREACH
	case errors.Is(err, knet.ErrNetUnreach):
		return -ENETUNREACH
	case errors.Is(err, knet.ErrAddrInUse):
		return -EADDRINUSE
	case errors.Is(err, knet.ErrAddrNotAvail):
		return -EADDRNOTAVAIL
	case errors.Is(err, knet.ErrDestAddrReq):
		return -EDESTADDRREQ
	case errors.Is(err, knet.ErrNotConn):
		return -ENOTCONN
	case errors.Is(err, knet.ErrIsConn):
		return -EISCONN
	case errors.Is(err, knet.ErrPipe):
		return -EPIPE
	case errors.Is(err, knet.ErrMsgSize):
		return -EMSGSIZE
	case errors.Is(err, knet.ErrAlready):
		return -EALREADY
	case errors.Is(err, knet.ErrNoProto):
		return -ENOPROTOOPT
	case errors.Is(err, knet.ErrNoBufs):
		return -ENOBUFS
	case errors.Is(err, knet.ErrAccess):
		return -EACCES
	case errors.Is(err, knet.ErrNetDown):
		return -ENETDOWN
	}
	return -EINVAL
}

// Net is the network stack.
func (k *Kernel) Net() *knet.Stack { return k.net.Stack }

func (k *Kernel) netEvents(w *netNS) {
	s := w.Stack
	for {
		select {
		case <-s.Done():
			return
		case <-s.Changed():
		}
		k.mu.Lock()
		for _, e := range w.News6() {
			w.nlEvent6(e)
		}
		k.anyChangedLocked()
		k.mu.Unlock()
	}
}

func (k *Kernel) sockOf(t *Thread, fd int) (*openFile, *socket, int64) {
	e := t.p.fds.fd[fd]
	if e == nil {
		return nil, nil, -EBADF
	}
	if e.f.kind != fileSocket {
		return nil, nil, -ENOTSOCK
	}
	return e.f, e.f.sock, 0
}

func (k *Kernel) installSocket(t *Thread, s *socket, flags int) int64 {
	pipeIDs++ // one inode number space with pipes (sockfs and pipefs are distinct on Linux; numbers stay unique)
	s.id = pipeIDs
	s.net.socks++
	f := &openFile{k: k, kind: fileSocket, flags: oRDWR | flags&oNonblock, sock: s}
	return t.p.fds.install(f, flags&sockCloexec != 0)
}

func (k *Kernel) sysSocket(t *Thread, family, typ, proto int) int64 {
	flags := typ & (sockNonblock | sockCloexec)
	typ &^= sockNonblock | sockCloexec
	s := &socket{family: family, typ: typ, proto: proto, net: t.netw(k)}
	switch family {
	case afInet, afInet6:
		v6 := family == afInet6
		switch {
		case typ == sockStream && (proto == 0 || proto == ipprotoTCP):
			s.proto = ipprotoTCP
			if s.tcp = s.net.NewTCP(); v6 {
				s.tcp = s.net.NewTCP6()
			}
		case typ == sockDgram && (proto == 0 || proto == 17):
			s.proto = 17
			if s.udp = s.net.NewUDP(); v6 {
				s.udp = s.net.NewUDP6()
			}
		case typ == sockRaw:
			r, e := k.newRaw(t, s, proto)
			if e != 0 {
				return e
			}
			s.ops = r
		case typ == sockDgram && (proto == 1 && !v6 || proto == 58 && v6):
			return -EACCES // net.ipv4.ping_group_range is "1 0", as Linux has it: nobody may open a ping socket
		case typ == sockStream || typ == sockDgram:
			return -EPROTONOSUPPORT
		default:
			return -ESOCKTNOSUPPORT
		}
	case afUnix:
		if typ == sockRaw {
			typ = sockDgram // (as Linux)
			s.typ = typ
		}
		if typ != sockStream && typ != sockDgram && typ != sockSeqpacket {
			return -ESOCKTNOSUPPORT
		}
		if proto != 0 && proto != afUnix {
			return -EPROTONOSUPPORT
		}
		s.proto, s.ux = 0, &unixSock{typ: typ, ll: t.ll}
	case afNetlink:
		n, e := k.newNetlink(t, typ, proto)
		if e != 0 {
			return e
		}
		s.ops = n
	case afBluetooth:
		h, e := k.newBluetooth(typ, proto)
		if e != 0 {
			return e
		}
		s.ops = h
	case afPacket:
		p, e := k.newPacket(t, s.net, typ, proto)
		if e != 0 {
			return e
		}
		s.ops = p
	default:
		return -EAFNOSUPPORT
	}
	return k.installSocket(t, s, flags)
}

// sockAddrBytes reads a caller's socket address as it is (sockops).
func (k *Kernel) sockAddrBytes(t *Thread, va, n uint64) ([]byte, int64) {
	if va == 0 {
		return nil, 0
	}
	if n > 128 {
		return nil, -EINVAL
	}
	b := make([]byte, n)
	if k.copyInLocked(t.p, va, b) != nil {
		return nil, -EFAULT
	}
	return b, 0
}

// ---------------------------------------------------------------------------
// Addresses
// ---------------------------------------------------------------------------

// readSockaddrIn reads a sockaddr_in (AF_INET socket) or sockaddr_in6
// (AF_INET6 socket; IPv4 peers as ::ffff:a.b.c.d). It returns 1 for
// AF_UNSPEC. An IPv6 link-local address needs its interface (scope id 2,
// eth0), as Linux.
func (k *Kernel) readSockaddrIn(t *Thread, s *socket, va uint64, n uint64) (knet.Addr, int64) {
	need := uint64(16)
	if s.family == afInet6 {
		need = 24 // SIN6_LEN_RFC2133
	}
	if n < 2 {
		return knet.Addr{}, -EINVAL
	}
	var fb [2]byte
	if k.copyInLocked(t.p, va, fb[:]) != nil {
		return knet.Addr{}, -EFAULT
	}
	fam := binary.LittleEndian.Uint16(fb[:])
	if fam == 0 { // AF_UNSPEC
		return knet.Addr{}, 1
	}
	if n < need {
		return knet.Addr{}, -EINVAL
	}
	b := make([]byte, min(n, uint64(28)))
	if k.copyInLocked(t.p, va, b) != nil {
		return knet.Addr{}, -EFAULT
	}
	return decodeSockaddrIn(s, b)
}

// decodeSockaddrIn: b is as long as the family's address, and not AF_UNSPEC.
func decodeSockaddrIn(s *socket, b []byte) (knet.Addr, int64) {
	fam := binary.LittleEndian.Uint16(b)
	if int(fam) != s.family {
		return knet.Addr{}, -EAFNOSUPPORT
	}
	if fam == afInet {
		return knet.Addr{IP: knet.From4(b[4:8]), Port: binary.BigEndian.Uint16(b[2:])}, 0
	}
	a := knet.Addr{IP: knet.From16(b[8:24]), Port: binary.BigEndian.Uint16(b[2:])}
	if len(b) >= 28 {
		a.Scope = le32(b[24:])
	}
	if a.IP.IsLinkLocal() {
		switch a.Scope {
		case 0:
			return knet.Addr{}, -EINVAL
		case 2: // eth0
		default:
			return knet.Addr{}, -ENODEV
		}
	}
	return a, 0
}

// sockaddrFor is a's sockaddr in the socket's family.
func sockaddrFor(s *socket, a knet.Addr) []byte {
	if s.family == afInet6 {
		b := make([]byte, 28)
		binary.LittleEndian.PutUint16(b[0:], afInet6)
		binary.BigEndian.PutUint16(b[2:], a.Port)
		ip := a.IP.As16()
		if a.IP == knet.Any4 {
			ip = knet.Any6.As16() // the unbound wildcard reads as ::
		}
		copy(b[8:], ip[:])
		if a.IP.IsLinkLocal() {
			put32(b[24:], 2)
		}
		return b
	}
	b := make([]byte, 16)
	binary.LittleEndian.PutUint16(b[0:], afInet)
	binary.BigEndian.PutUint16(b[2:], a.Port)
	ip := a.IP.As4()
	copy(b[4:], ip[:])
	return b
}

// writeAddr stores addr at va (truncated to *lenVA), and the full length.
func (k *Kernel) writeAddr(t *Thread, va, lenVA uint64, addr []byte) int64 {
	if va == 0 || lenVA == 0 {
		return 0
	}
	var lb [4]byte
	if k.copyInLocked(t.p, lenVA, lb[:]) != nil {
		return -EFAULT
	}
	l := int(int32(le32(lb[:])))
	if l < 0 {
		return -EINVAL
	}
	if k.copyOutLocked(t.p, va, addr[:min(l, len(addr))]) != nil {
		return -EFAULT
	}
	put32(lb[:], uint32(len(addr)))
	if k.copyOutLocked(t.p, lenVA, lb[:]) != nil {
		return -EFAULT
	}
	return 0
}

// ---------------------------------------------------------------------------
// bind / listen / accept / connect
// ---------------------------------------------------------------------------

func (k *Kernel) sysBind(t *Thread, fd int, va, n uint64) int64 {
	_, s, e := k.sockOf(t, fd)
	if e != 0 {
		return e
	}
	if s.ux != nil {
		return k.unixBind(t, s.net, s.ux, va, n)
	}
	if s.ops != nil {
		a, e := k.sockAddrBytes(t, va, n)
		if e != 0 {
			return e
		}
		return s.ops.bind(t, a)
	}
	a, e := k.readSockaddrIn(t, s, va, n)
	if e < 0 {
		return e
	}
	if e == 1 {
		return -EAFNOSUPPORT
	}
	if a.Port != 0 && a.Port < 1024 && !t.cred.capIn(s.net.owner, capNetBindService) {
		return -EACCES
	}
	if s.tcp != nil {
		if e := t.llPort(a.Port, llBindTCP); e != 0 {
			return e
		}
		return sockErrno(s.tcp.Bind(a, s.reuse))
	}
	return sockErrno(s.udp.Bind(a))
}

func (k *Kernel) sysListen(t *Thread, fd, backlog int) int64 {
	_, s, e := k.sockOf(t, fd)
	if e != 0 {
		return e
	}
	switch {
	case s.tcp != nil:
		return sockErrno(s.tcp.Listen(backlog))
	case s.ux != nil && s.typ != sockDgram:
		return k.unixListen(t, s.ux, backlog)
	}
	return -EOPNOTSUPP
}

// waitSock blocks until ready() or the timeout (0: none); false with the
// errno to return.
func (k *Kernel) waitSock(t *Thread, f *openFile, nonblock bool, timeout time.Duration, ready func() bool) (bool, int64) {
	var deadline time.Time
	if timeout > 0 {
		deadline = time.Now().Add(timeout)
	}
	for !ready() {
		if nonblock || f.flags&oNonblock != 0 {
			return false, -EAGAIN
		}
		d := time.Duration(-1)
		if timeout > 0 {
			if d = time.Until(deadline); d <= 0 {
				return false, -EAGAIN
			}
		}
		woken, timedOut := k.blockLocked(t, k.fdChange, d)
		if timedOut {
			continue
		}
		if !woken {
			return false, k.restartOrEINTR(t, timeout == 0)
		}
	}
	return true, 0
}

func (k *Kernel) sysAccept4(t *Thread, fd int, va, lenVA uint64, flags int) int64 {
	if flags&^(sockNonblock|sockCloexec) != 0 {
		return -EINVAL
	}
	f, s, e := k.sockOf(t, fd)
	if e != 0 {
		return e
	}
	if s.ux != nil {
		return k.unixAccept(t, f, s, va, lenVA, flags)
	}
	if s.tcp == nil {
		return -EOPNOTSUPP
	}
	if !s.tcp.Listening() {
		return -EINVAL
	}
	var c *knet.TCPConn
	ok, e := k.waitSock(t, f, false, s.rcvtimeo, func() bool {
		var err error
		c, err = s.tcp.Accept()
		return err == nil
	})
	if !ok {
		return e
	}
	ns := &socket{net: s.net, family: s.family, typ: sockStream, proto: ipprotoTCP, tcp: c}
	peer, _ := c.PeerAddr()
	if e := k.writeAddr(t, va, lenVA, sockaddrFor(s, peer)); e != 0 {
		c.Close()
		return e
	}
	return k.installSocket(t, ns, flags)
}

func (k *Kernel) sysConnect(t *Thread, fd int, va, n uint64) int64 {
	f, s, e := k.sockOf(t, fd)
	if e != 0 {
		return e
	}
	if s.ux != nil {
		return k.unixConnect(t, f, s, va, n)
	}
	if s.ops != nil {
		a, e := k.sockAddrBytes(t, va, n)
		if e != 0 {
			return e
		}
		if _, ok := s.ops.(*netlinkSock); ok && len(a) >= 12 && le32(a[4:]) == 0 {
			return 0 // the kernel: already the only peer
		}
		if r, ok := s.ops.(*rawSock); ok {
			return r.connect(a)
		}
		return -EOPNOTSUPP
	}
	a, e := k.readSockaddrIn(t, s, va, n)
	if e < 0 {
		return e
	}
	if s.udp != nil {
		if e == 1 {
			return sockErrno(s.udp.Connect(knet.Addr{}))
		}
		return sockErrno(s.udp.Connect(a))
	}
	if e == 1 {
		return -EAFNOSUPPORT
	}
	if e := t.llPort(a.Port, llConnectTCP); e != 0 {
		return e
	}
	err := s.tcp.Connect(a)
	if !errors.Is(err, knet.ErrInProgress) {
		return sockErrno(err)
	}
	if f.flags&oNonblock != 0 {
		return -EINPROGRESS
	}
	ok, e := k.waitSock(t, f, false, s.sndtimeo, func() bool { return !s.tcp.Connecting() })
	if !ok {
		if e == -EAGAIN {
			return -EINPROGRESS // SO_SNDTIMEO expired: Linux reports EINPROGRESS
		}
		return e
	}
	if s.tcp.Connected() {
		return 0
	}
	if err := s.tcp.Pending(); err != nil {
		return sockErrno(err)
	}
	return -ECONNREFUSED
}

// ---------------------------------------------------------------------------
// send / receive
// ---------------------------------------------------------------------------

func (k *Kernel) sockSend(t *Thread, f *openFile, s *socket, b []byte, flags int, to *knet.Addr, toUnix string) int64 {
	if s.shutWR {
		if flags&msgNosignal == 0 {
			k.sendThreadSignalLocked(t, sigPIPE, sigInfo{code: siKernel})
		}
		return -EPIPE
	}
	nonblock := flags&msgDontwait != 0
	if s.ux != nil {
		return k.unixSend(t, f, s, b, nonblock, toUnix, flags)
	}
	if s.ops != nil { // write(2)/send(2) without an address
		return s.ops.send(t, b, nil)
	}
	if s.udp != nil {
		n, err := s.udp.SendTo(b, to)
		return k.pipeErr(t, flags, int64(n), err)
	}
	if to != nil && !s.tcp.Connected() {
		return -ENOTCONN
	}
	var done int
	for done < len(b) || len(b) == 0 {
		var n int
		var err error
		ok, e := k.waitSock(t, f, nonblock || done > 0 && f.flags&oNonblock != 0, s.sndtimeo, func() bool {
			n, err = s.tcp.Write(b[done:])
			return !errors.Is(err, knet.ErrWouldBlock)
		})
		if !ok {
			if done > 0 {
				return int64(done)
			}
			return e
		}
		if err != nil {
			if done > 0 {
				return int64(done)
			}
			return k.pipeErr(t, flags, 0, err)
		}
		done += n
		if len(b) == 0 {
			break
		}
	}
	return int64(done)
}

// pipeErr raises SIGPIPE for EPIPE unless MSG_NOSIGNAL.
func (k *Kernel) pipeErr(t *Thread, flags int, n int64, err error) int64 {
	if err == nil {
		return n
	}
	if errors.Is(err, knet.ErrPipe) && flags&msgNosignal == 0 {
		k.sendThreadSignalLocked(t, sigPIPE, sigInfo{code: siKernel})
	}
	return sockErrno(err)
}

// sockRecv returns data, the sender (for datagrams) and the full datagram
// length (MSG_TRUNC).
func (k *Kernel) sockRecv(t *Thread, f *openFile, s *socket, n int, flags int) ([]byte, []byte, int, int64) {
	nonblock := flags&msgDontwait != 0
	if s.ux != nil {
		releaseFiles(t.scmIn) // left by a read(2)/recv(2): dropped, as Linux
		t.scmIn, t.scmFrom = nil, scm{}
		return k.unixRecv(t, f, s, n, flags)
	}
	if s.ops != nil {
		return s.ops.recv(k, t, f, s, n, flags)
	}
	buf := make([]byte, n)
	if s.udp != nil {
		var got, full int
		var from knet.Addr
		var rerr error
		ok, e := k.waitSock(t, f, nonblock, s.rcvtimeo, func() bool {
			var err error
			got, full, from, err = s.udp.RecvFrom(buf)
			rerr = err
			return !errors.Is(err, knet.ErrWouldBlock)
		})
		if !ok {
			return nil, nil, 0, e
		}
		if rerr != nil {
			return nil, nil, 0, sockErrno(rerr)
		}
		return buf[:got], sockaddrFor(s, from), full, 0
	}
	if s.shutRD {
		return nil, nil, 0, 0
	}
	var got int
	var rerr error
	ok, e := k.waitSock(t, f, nonblock, s.rcvtimeo, func() bool {
		got, rerr = s.tcp.Read(buf)
		return !errors.Is(rerr, knet.ErrWouldBlock)
	})
	if !ok {
		return nil, nil, 0, e
	}
	if rerr != nil {
		return nil, nil, 0, sockErrno(rerr)
	}
	return buf[:got], nil, got, 0
}

func (k *Kernel) sysSendto(t *Thread, fd int, buf, n uint64, flags int, va, alen uint64) int64 {
	f, s, e := k.sockOf(t, fd)
	if e != 0 {
		return e
	}
	if n > 1<<20 {
		n = 1 << 20
	}
	b := make([]byte, n)
	if k.copyInLocked(t.p, buf, b) != nil {
		return -EFAULT
	}
	if s.ops != nil {
		a, e := k.sockAddrBytes(t, va, alen)
		if e != 0 {
			return e
		}
		return s.ops.send(t, b, a)
	}
	var to *knet.Addr
	toUnix := ""
	if va != 0 {
		if s.ux != nil {
			p, e := k.readSockaddrUn(t, va, alen)
			if e != 0 {
				return e
			}
			toUnix = p
		} else {
			a, e := k.readSockaddrIn(t, s, va, alen)
			if e < 0 {
				return e
			}
			if s.tcp == nil {
				to = &a
			}
		}
	}
	return k.sockSend(t, f, s, b, flags, to, toUnix)
}

func (k *Kernel) sysRecvfrom(t *Thread, fd int, buf, n uint64, flags int, va, lenVA uint64) int64 {
	f, s, e := k.sockOf(t, fd)
	if e != 0 {
		return e
	}
	if n > 1<<20 {
		n = 1 << 20
	}
	data, from, full, e := k.sockRecv(t, f, s, int(n), flags)
	releaseFiles(t.scmIn) // recv(2)/recvfrom(2) drop passed descriptions
	t.scmIn = nil
	if e != 0 {
		return e
	}
	if s.ops != nil && flags&msgTrunc != 0 {
		if len(data) > 0 && k.copyOutLocked(t.p, buf, data) != nil {
			return -EFAULT
		}
		if from != nil {
			if e := k.writeAddr(t, va, lenVA, from); e != 0 {
				return e
			}
		}
		return int64(full)
	}
	if len(data) > 0 && k.copyOutLocked(t.p, buf, data) != nil {
		return -EFAULT
	}
	if from != nil {
		if e := k.writeAddr(t, va, lenVA, from); e != 0 {
			return e
		}
	}
	if flags&msgTrunc != 0 && s.typ != sockStream {
		return int64(full)
	}
	return int64(len(data))
}

// struct msghdr: name, namelen, iov, iovlen, control, controllen, flags.
func (k *Kernel) sysSendmsg(t *Thread, fd int, msg uint64, flags int) int64 {
	f, s, e := k.sockOf(t, fd)
	if e != 0 {
		return e
	}
	var m [56]byte
	if k.copyInLocked(t.p, msg, m[:]) != nil {
		return -EFAULT
	}
	iov, e := k.readIovec(t, le64(m[16:]), int(le64(m[24:])))
	if e != 0 {
		return e
	}
	var b []byte
	for _, v := range iov {
		x := make([]byte, v.len)
		if k.copyInLocked(t.p, v.base, x) != nil {
			return -EFAULT
		}
		b = append(b, x...)
	}
	if s.ops != nil {
		a, e := k.sockAddrBytes(t, le64(m[0:]), uint64(le32(m[8:])))
		if e != 0 {
			return e
		}
		return s.ops.send(t, b, a)
	}
	if le64(m[40:]) != 0 {
		if s.ux == nil {
			return -EINVAL // no control messages are provided on IP sockets
		}
		files, e := k.parseControl(t, le64(m[32:]), le64(m[40:]))
		if e != 0 {
			return e
		}
		t.scmOut = files
		defer func() { releaseFiles(t.scmOut); t.scmOut, t.scmCred = nil, ucred{} }() // not consumed: an error before queueing
	}
	var to *knet.Addr
	toUnix := ""
	if name := le64(m[0:]); name != 0 {
		if s.ux != nil {
			p, e := k.readSockaddrUn(t, name, uint64(le32(m[8:])))
			if e != 0 {
				return e
			}
			toUnix = p
		} else if s.udp != nil {
			a, e := k.readSockaddrIn(t, s, name, uint64(le32(m[8:])))
			if e < 0 {
				return e
			}
			to = &a
		}
	}
	return k.sockSend(t, f, s, b, flags, to, toUnix)
}

func (k *Kernel) sysRecvmsg(t *Thread, fd int, msg uint64, flags int) int64 {
	f, s, e := k.sockOf(t, fd)
	if e != 0 {
		return e
	}
	var m [56]byte
	if k.copyInLocked(t.p, msg, m[:]) != nil {
		return -EFAULT
	}
	iov, e := k.readIovec(t, le64(m[16:]), int(le64(m[24:])))
	if e != 0 {
		return e
	}
	total := 0
	for _, v := range iov {
		total += int(v.len)
	}
	data, from, full, e := k.sockRecv(t, f, s, min(total, 1<<20), flags&^msgCmsgCloexec)
	if e != 0 {
		return e
	}
	files := t.scmIn
	t.scmIn = nil
	r, isRaw := s.ops.(*rawSock)
	var hop []byte
	var hopTrunc bool
	if isRaw {
		hop, hopTrunc = r.hopMsg(int(min(le64(m[40:]), 4096))) // of the packet just taken, before the lock may be dropped
	}
	room := int(min(le64(m[40:]), 1<<20))
	if le64(m[32:]) == 0 {
		room = 0
	}
	if _, nl := s.ops.(*netlinkSock); s.ux == nil && s.passcred && !nl { // (what the kernel says itself comes from nobody: pid 0, uid 0)
		t.scmFrom = scm{cred: ucred{set: true}}
	}
	ctl, ctrunc := k.deliverScm(t, s, t.scmFrom, files, room, flags&msgCmsgCloexec != 0)
	if isRaw {
		ctl, ctrunc = hop, hopTrunc
	}
	if len(ctl) > 0 && k.copyOutLocked(t.p, le64(m[32:]), ctl) != nil {
		return -EFAULT
	}
	off := 0
	for _, v := range iov {
		if off >= len(data) {
			break
		}
		c := min(int(v.len), len(data)-off)
		if k.copyOutLocked(t.p, v.base, data[off:off+c]) != nil {
			return -EFAULT
		}
		off += c
	}
	mflags := uint32(0)
	if full > len(data) && (s.typ != sockStream || s.ops != nil) {
		mflags |= msgTrunc
	}
	var out [56]byte
	copy(out[:], m[:])
	if name := le64(m[0:]); name != 0 && from != nil {
		l := min(int(le32(m[8:])), len(from))
		if k.copyOutLocked(t.p, name, from[:l]) != nil {
			return -EFAULT
		}
		put32(out[8:], uint32(len(from)))
	} else {
		put32(out[8:], 0)
	}
	put64(out[40:], uint64(len(ctl)))
	if ctrunc {
		mflags |= msgCtrunc
	}
	put32(out[48:], mflags)
	if k.copyOutLocked(t.p, msg, out[:]) != nil {
		return -EFAULT
	}
	if flags&msgTrunc != 0 && (s.typ != sockStream || s.ops != nil) {
		return int64(full)
	}
	return int64(len(data))
}

func (k *Kernel) sysShutdown(t *Thread, fd, how int) int64 {
	_, s, e := k.sockOf(t, fd)
	if e != 0 {
		return e
	}
	if how < 0 || how > 2 {
		return -EINVAL
	}
	rd, wr := how == 0 || how == 2, how == 1 || how == 2
	switch {
	case s.ops != nil:
		if r, ok := s.ops.(*rawSock); ok {
			if _, conn := r.c.Peer(); !conn {
				return -ENOTCONN
			}
		} else if _, ok := s.ops.(*netlinkSock); !ok {
			return -EOPNOTSUPP
		}
	case s.tcp != nil:
		if err := s.tcp.Shutdown(rd, wr); err != nil {
			return sockErrno(err)
		}
	case s.ux != nil:
		if e := k.unixShutdown(s.ux, rd, wr); e != 0 {
			return e
		}
	case s.udp != nil:
		if _, ok := s.udp.PeerAddr(); !ok {
			return -ENOTCONN
		}
	}
	s.shutRD, s.shutWR = s.shutRD || rd, s.shutWR || wr
	k.anyChangedLocked()
	return 0
}

func (k *Kernel) sysGetsockname(t *Thread, fd int, va, lenVA uint64, peer bool) int64 {
	_, s, e := k.sockOf(t, fd)
	if e != 0 {
		return e
	}
	if s.ux != nil {
		a, ok := s.ux.addr(peer)
		if peer && !ok {
			return -ENOTCONN
		}
		return k.writeAddr(t, va, lenVA, a)
	}
	if s.ops != nil {
		if n, ok := s.ops.(*netlinkSock); ok {
			if peer {
				b := make([]byte, 12)
				put32(b, afNetlink)
				return k.writeAddr(t, va, lenVA, b)
			}
			n.autobind(t.p.pid)
		} else if r, ok := s.ops.(*rawSock); ok && peer {
			ip, conn := r.c.Peer()
			if !conn || r.peerPort == 0 { // (inet_dport tells Linux)
				return -ENOTCONN
			}
			return k.writeAddr(t, va, lenVA, sockaddrFor(s, knet.Addr{IP: ip, Port: r.peerPort}))
		} else if peer {
			return -ENOTCONN
		}
		return k.writeAddr(t, va, lenVA, s.ops.sockaddr())
	}
	var a knet.Addr
	if peer {
		ok := false
		if s.tcp != nil {
			a, ok = s.tcp.PeerAddr()
		} else {
			a, ok = s.udp.PeerAddr()
		}
		if !ok {
			return -ENOTCONN
		}
	} else if s.tcp != nil {
		a = s.tcp.LocalAddr()
	} else {
		a = s.udp.LocalAddr()
	}
	return k.writeAddr(t, va, lenVA, sockaddrFor(s, a))
}

// ---------------------------------------------------------------------------
// Options
// ---------------------------------------------------------------------------

func readTimeval(b []byte) time.Duration {
	return time.Duration(le64(b))*time.Second + time.Duration(le64(b[8:]))*time.Microsecond
}

func (k *Kernel) sysSetsockopt(t *Thread, fd, level, name int, va, n uint64) int64 {
	_, s, e := k.sockOf(t, fd)
	if e != 0 {
		return e
	}
	if n > 64 {
		n = 64
	}
	b := make([]byte, n)
	if k.copyInLocked(t.p, va, b) != nil {
		return -EFAULT
	}
	ival := func() (int, int64) {
		if len(b) < 4 {
			return 0, -EINVAL
		}
		return int(int32(le32(b))), 0
	}
	if r, ok := s.ops.(*rawSock); ok && level != solSocket {
		return r.setsockopt(level, name, b)
	}
	if nl, ok := s.ops.(*netlinkSock); ok && level == solNetlink && (name == netlinkAddMembership || name == netlinkDropMembership) {
		v, e := ival()
		if e != 0 {
			return e
		}
		return nl.member(uint32(v), name == netlinkAddMembership)
	} else if ok && level == solNetlink {
		v, e := ival()
		if e != 0 {
			return e
		}
		return nl.setopt(name, v)
	} else if ok && level == solSocket && (name == soAttachFilter || name == soDetachFilter) {
		if name == soDetachFilter {
			if nl.filter == nil {
				return -ENOENT
			}
			nl.filter = nil
			return 0
		}
		p, e := k.readFilter(t, b)
		if e == 0 {
			nl.filter = p
		}
		return e
	}
	switch {
	case level == solSocket && name == soBindtodevice && (s.family == afInet || s.family == afInet6):
		// What the machine sends itself (127.0.0.0/8, its own addresses) is
		// not excluded from a socket that is bound to another interface.
		if s.bindDev != "" && !t.cred.capIn(s.net.owner, capNetRaw) {
			return -EPERM
		}
		name := string(trimNul(b))
		idx := s.net.ifIndex(name)
		if name != "" && idx == 0 {
			return -ENODEV
		}
		s.bindDev = name
		switch {
		case s.tcp != nil:
			s.tcp.BindDev(idx)
		case s.udp != nil:
			s.udp.BindDev(idx)
		}
		if r, ok := s.ops.(*rawSock); ok {
			r.c.BindDev(idx)
		}
	case level == solSocket && (name == soReuseaddr || name == soReuseport || name == soKeepalive || name == soBroadcast):
		v, e := ival()
		if e != 0 {
			return e
		}
		switch name {
		case soReuseaddr:
			s.reuse = v != 0
			if s.udp != nil {
				s.udp.SetReuse(s.reuse)
			}
		case soReuseport:
			s.share = v != 0
			id := int64(0)
			if s.share {
				id = int64(t.cred.EUID) + 1
			}
			if s.udp != nil {
				s.udp.SetShare(id)
			} else if s.tcp != nil {
				s.tcp.SetShare(id)
			}
		case soKeepalive:
			s.keepalive = v != 0
			if s.tcp != nil {
				s.tcp.SetKeep(func(x *knet.Keep) { x.On = v != 0 })
			}
		case soBroadcast:
			s.broadcast = v != 0
		}
	case level == solSocket && (name == soPasscred || name == soPasspidfd || (name == soTimestamp || name == soTimestampns) && s.ux != nil):
		v, e := ival()
		if e != 0 {
			return e
		}
		switch name {
		case soPasscred:
			s.passcred = v != 0
		case soPasspidfd:
			s.passpidfd = v != 0
		default:
			if s.stamp = 0; v != 0 {
				s.stamp = name
			}
		}
		if s.ux != nil {
			s.ux.passcred = s.passcred || s.passpidfd
		}
	case level == solSocket && (name == soRcvtimeo || name == soSndtimeo):
		if len(b) < 16 {
			return -EINVAL
		}
		d := readTimeval(b)
		if d < 0 {
			return -EDOM
		}
		if name == soRcvtimeo {
			s.rcvtimeo = d
		} else {
			s.sndtimeo = d
		}
	case level == solSocket && name == soMark:
		v, e := ival()
		if e != 0 {
			return e
		}
		if !t.cred.capIn(s.net.owner, capNetRaw) && !t.cred.capIn(s.net.owner, capNetAdmin) {
			return -EPERM
		}
		s.mark = uint32(v)
		if s.udp != nil {
			s.udp.SetMark(s.mark)
		} else if s.tcp != nil {
			s.tcp.SetMark(s.mark)
		} else if r, ok := s.ops.(*rawSock); ok {
			r.c.SetMark(s.mark)
		}
	case level == solSocket && (name == soRcvbuf || name == soRcvbufF) && s.udp != nil:
		v, e := ival()
		if e != 0 {
			return e
		}
		if name == soRcvbuf {
			v = int(min(uint32(v), rmemMax))
		} else if !t.cred.capIn(s.net.owner, capNetAdmin) {
			return -EPERM
		}
		s.rcvbuf = max(min(max(v, 0), 1<<30-1)*2, 2304)
		s.udp.SetMax(s.rcvbuf)
	case level == solSocket && (name == soRcvbufF || name == soSndbufF) && !t.cred.capIn(s.net.owner, capNetAdmin):
		return -EPERM
	case level == solSocket && (name == soRcvbuf || name == soSndbuf || name == soLinger || name == soRcvbufF || name == soSndbufF):
		// accepted: these buffers are fixed (64 KiB; what is sent in datagrams
		// does not wait), linger is not applied
	case level == ipprotoTCP && name == tcpCork && s.tcp != nil:
		v, e := ival()
		if e != 0 {
			return e
		}
		s.tcp.SetCork(v != 0)
	case level == ipprotoTCP && name >= tcpKeepidle && name <= tcpKeepcnt && s.tcp != nil:
		v, e := ival()
		if e != 0 {
			return e
		}
		if v < 1 || v > 32767 || name == tcpKeepcnt && v > 127 {
			return -EINVAL
		}
		s.tcp.SetKeep(func(x *knet.Keep) {
			switch name {
			case tcpKeepidle:
				x.Idle = time.Duration(v) * time.Second
			case tcpKeepintvl:
				x.Every = time.Duration(v) * time.Second
			case tcpKeepcnt:
				x.Count = v
			}
		})
	case level == ipprotoTCP && name == tcpNodelay && s.tcp != nil:
		v, e := ival()
		if e != 0 {
			return e
		}
		s.tcp.NoDelay = v != 0 // segments are never delayed (no Nagle)
	case level == ipprotoIPv6 && name == ipv6V6only && s.family == afInet6 && s.ops == nil:
		v, e := ival()
		if e != 0 {
			return e
		}
		if s.tcp != nil {
			return sockErrno(s.tcp.SetV6Only(v != 0))
		}
		return sockErrno(s.udp.SetV6Only(v != 0))
	case s.udp != nil && (level == ipprotoIP && name == ipMTUDiscover || level == ipprotoIPv6 && s.family == afInet6 && (name == ipv6MTUDiscover || name == ipv6Dontfrag)):
		v, e := ival()
		if e != 0 {
			return e
		}
		if name == ipv6Dontfrag {
			s.dontfrag = v != 0
			s.udp.Set(func(c *knet.UDPConn) { c.Whole = s.dontfrag || c.Probe || s.discover == 3 })
			return 0
		}
		if v < 0 || v > 5 { // DONT, WANT, DO, PROBE, INTERFACE, OMIT
			return -EINVAL
		}
		s.discover = uint8(v) + 1
		s.udp.Set(func(c *knet.UDPConn) { // (4 and 5: routers may cut it, whatever they say of the way)
			c.Whole, c.Probe, c.NoDF = s.dontfrag || v >= 2 && v <= 4, v == 3 || v == 4, v == 0 || v >= 4
		})
	case level == ipprotoIP && s.family == afInet && s.ops == nil:
		// IP_TOS, IP_TTL...: accepted without effect
	default:
		return -ENOPROTOOPT
	}
	return 0
}

const soAttachFilter, soDetachFilter, soCookie = 26, 27, 57

// room is the length at va, of a buffer for a result.
func (k *Kernel) room(t *Thread, va uint64) uint32 {
	var b [4]byte
	if k.copyInLocked(t.p, va, b[:]) != nil {
		return 0
	}
	return le32(b[:])
}

// readFilter takes a struct sock_fprog.
func (k *Kernel) readFilter(t *Thread, b []byte) ([]bpfInsn, int64) {
	if len(b) < 16 {
		return nil, -EINVAL
	}
	n := int(le16(b))
	if n == 0 || n > bpfMaxInsns {
		return nil, -EINVAL
	}
	c := make([]byte, 8*n)
	if k.copyInLocked(t.p, le64(b[8:]), c) != nil {
		return nil, -EFAULT
	}
	p := make([]bpfInsn, n)
	for i := range p {
		p[i] = bpfInsn{le16(c[8*i:]), c[8*i+2], c[8*i+3], le32(c[8*i+4:])}
	}
	if !bpfCheck(p) {
		return nil, -EINVAL
	}
	for _, in := range p { // (what Linux tells about a packet by loads from "before" it is not provided)
		if c := in.code & 0xe7; (c == bpfLD|bpfABS || c == bpfLD|bpfIND) && in.k >= 0xffe00000 {
			return nil, -EINVAL
		}
	}
	return p, 0
}

func (k *Kernel) sysGetsockopt(t *Thread, fd, level, name int, va, lenVA uint64) int64 {
	_, s, e := k.sockOf(t, fd)
	if e != 0 {
		return e
	}
	i32 := func(v int) []byte { b := make([]byte, 4); put32(b, uint32(v)); return b }
	b2i := func(v bool) int {
		if v {
			return 1
		}
		return 0
	}
	var out []byte
	if r, ok := s.ops.(*rawSock); ok && level != solSocket {
		if out, e = r.getsockopt(level, name); e != 0 {
			return e
		}
		return k.writeAddr(t, va, lenVA, out)
	}
	if nl, ok := s.ops.(*netlinkSock); ok && level == solNetlink {
		switch name {
		case nlOptPktinfo, nlOptBroadcastError, nlOptNoEnobufs, nlOptCapAck, nlOptExtAck, nlOptStrict:
			return k.writeAddr(t, va, lenVA, i32(int(nl.opts>>name&1)))
		case nlOptMemberships:
			return k.writeAddr(t, va, lenVA, i32(int(nl.groups)))
		}
		return -ENOPROTOOPT
	}
	switch {
	case level == solSocket && name == soType:
		out = i32(s.typ)
	case level == solSocket && name == soBindtodevice:
		out = []byte(s.bindDev)
		if len(out) > 0 {
			out = append(out, 0)
		}
	case level == solSocket && name == soPeercred:
		out = k.peerCredOpt(t, s)
	case level == solSocket && name == soPasscred:
		out = i32(b2i(s.passcred))
	case level == solSocket && name == soPasspidfd:
		out = i32(b2i(s.passpidfd))
	case level == solSocket && (name == soTimestamp || name == soTimestampns) && s.ux != nil:
		out = i32(b2i(s.stamp == name))
	case level == solSocket && name == soPeergroups:
		return k.peerGroups(t, s, va, lenVA)
	case level == solSocket && name == soPeerpidfd:
		if s.ux == nil || !s.ux.peerCred.set {
			return -ENODATA
		}
		p := k.procs[s.ux.peerCred.pid]
		if p == nil || p.reaped {
			return -ESRCH
		}
		fd := k.installPidfd(t, p, 0)
		if fd < 0 {
			return fd
		}
		out = i32(int(fd))
	case level == solSocket && name == soCookie:
		if le := k.room(t, lenVA); le < 8 {
			return -EINVAL
		}
		out = make([]byte, 8)
		put64(out, s.id)
	case level == solSocket && name == soDomain:
		out = i32(s.family)
	case level == solSocket && name == soProtocol:
		out = i32(s.proto)
	case level == solSocket && name == soError:
		v := 0
		if s.tcp != nil {
			v = int(-sockErrno(s.tcp.Pending()))
		} else if s.udp != nil {
			v = int(-sockErrno(s.udp.Pending()))
		}
		out = i32(v)
	case level == solSocket && name == soReuseaddr:
		out = i32(b2i(s.reuse))
	case level == solSocket && name == soReuseport:
		out = i32(b2i(s.share))
	case level == solSocket && name == soMark:
		out = i32(int(int32(s.mark)))
	case level == solSocket && name == soRcvbuf && s.udp != nil:
		if out = i32(rmemMax); s.rcvbuf != 0 {
			out = i32(s.rcvbuf)
		}
	case level == solSocket && name == soKeepalive:
		on := s.keepalive
		if s.tcp != nil {
			on = s.tcp.KeepNow().On // (a connection has it from the socket that listened)
		}
		out = i32(b2i(on))
	case level == ipprotoTCP && name >= tcpKeepidle && name <= tcpKeepcnt && s.tcp != nil:
		x := s.tcp.KeepNow()
		out = i32(map[int]int{tcpKeepidle: int(x.Idle / time.Second), tcpKeepintvl: int(x.Every / time.Second), tcpKeepcnt: x.Count}[name])
	case level == solSocket && name == soAcceptconn:
		out = i32(b2i(s.tcp != nil && s.tcp.Listening() || s.ux != nil && s.ux.listening))
	case level == solSocket && (name == soRcvbuf || name == soSndbuf):
		out = i32(2 * 65536) // Linux reports twice the usable size
	case level == solSocket && (name == soRcvtimeo || name == soSndtimeo):
		d := s.rcvtimeo
		if name == soSndtimeo {
			d = s.sndtimeo
		}
		out = make([]byte, 16)
		put64(out, uint64(d/time.Second))
		put64(out[8:], uint64(d%time.Second/time.Microsecond))
	case level == ipprotoTCP && name == tcpNodelay && s.tcp != nil:
		out = i32(b2i(s.tcp.NoDelay))
	case level == ipprotoTCP && name == tcpCork && s.tcp != nil:
		out = i32(b2i(s.tcp.Corked()))
	case s.udp != nil && (level == ipprotoIP && name == ipMTUDiscover || level == ipprotoIPv6 && s.family == afInet6 && name == ipv6MTUDiscover):
		out = i32(1) // IP_PMTUDISC_WANT
		if s.discover != 0 {
			out = i32(int(s.discover) - 1)
		}
	case s.udp != nil && level == ipprotoIPv6 && s.family == afInet6 && name == ipv6Dontfrag:
		out = i32(b2i(s.dontfrag))
	case (s.udp != nil || s.tcp != nil) && s.ops == nil && (level == ipprotoIP && name == ipMTU || level == ipprotoIPv6 && s.family == afInet6 && name == ipv6MTU):
		n, ok := 0, false
		if s.tcp != nil {
			n, ok = s.tcp.PathMTU()
		} else {
			n, ok = s.udp.PathMTU()
		}
		if !ok {
			return -ENOTCONN
		}
		out = i32(n)
	case level == ipprotoIPv6 && name == ipv6V6only && s.family == afInet6 && s.ops == nil:
		on := s.udp != nil && s.udp.V6Only
		if s.tcp != nil {
			on = s.tcp.V6Only
		}
		out = i32(b2i(on))
	default:
		return -ENOPROTOOPT
	}
	return k.writeAddr(t, va, lenVA, out)
}

// sockReady: poll/epoll readiness of a socket.
func (s *socket) ready() uint32 {
	var r uint32
	switch {
	case s.tcp != nil:
		rd, wr, hup, errp := s.tcp.Ready()
		if s.shutRD || s.tcp.Ended() {
			r |= epollRdhup
		}
		if rd {
			r |= epollIn
		}
		if wr {
			r |= epollOut
		}
		if hup {
			r |= epollHup
		}
		if errp {
			r |= epollErr
		}
	case s.udp != nil:
		r = epollOut
		if s.udp.Readable() {
			r |= epollIn
		}
		if s.udp.Failed() {
			r |= epollErr
		}
	case s.ux != nil:
		r = s.ux.ready()
	case s.ops != nil:
		r = s.ops.ready()
	}
	return r
}

func (s *socket) close() {
	if w := s.net; w != nil {
		if s.ux != nil && w.abstract[s.ux.path] == s.ux {
			delete(w.abstract, s.ux.path)
		}
		if w.socks--; w.socks == 0 {
			defer w.k.nsGC()
		}
	}
	switch {
	case s.tcp != nil:
		s.tcp.Close()
	case s.udp != nil:
		s.udp.Close()
	case s.ux != nil:
		s.ux.close()
	case s.ops != nil:
		s.ops.close()
	}
}

// ---------------------------------------------------------------------------
// Interface ioctls (SIOC*): the "lo" and "eth0" interfaces
// ---------------------------------------------------------------------------

const (
	siocAddrt, siocDelrt             = 0x890b, 0x890c
	siocGifconf, siocGifflags        = 0x8912, 0x8913
	siocSifflags, siocGifaddr        = 0x8914, 0x8915
	siocSifaddr, siocGifbrdaddr      = 0x8916, 0x8919
	siocSifbrdaddr, siocGifnetmask   = 0x891a, 0x891b
	siocSifnetmask, siocGifmetric    = 0x891c, 0x891d
	siocGifmtu, siocGifhwaddr        = 0x8921, 0x8927
	siocSifmtu, siocGifname          = 0x8922, 0x8910
	siocGifdstaddr, siocSifdstaddr   = 0x8917, 0x8918
	siocGifindex                     = 0x8933
	siocGiftxqlen                    = 0x8942
	iffUp, iffBroadcast, iffLoopback = 1, 2, 8
	iffRunning, iffMulticast         = 0x40, 0x1000
	arphrdEther, arphrdLoopback      = 1, 772
)

func (k *Kernel) ifIoctl(t *Thread, w *netNS, cmd uint32, arg uint64) int64 {
	if cmd == siocAddrt || cmd == siocDelrt {
		return k.routeIoctl(t, w, cmd, arg)
	}
	if cmd == siocGifconf {
		return k.ifconf(t, w, arg)
	}
	if cmd < 0x8900 || cmd > 0x89ff {
		return -ENOTTY // not a socket ioctl (TIOCGWINSZ on a socketpair: scp's ssh)
	}
	var r [40]byte
	if k.copyInLocked(t.p, arg, r[:]) != nil {
		return -EFAULT
	}
	name := strings.TrimRight(string(r[:16]), "\x00")
	if cmd == siocGifname {
		if name = w.ifName(int(int32(le32(r[16:])))); name == "" {
			return -ENODEV
		}
		clear(r[:16])
		copy(r[:], name)
		if k.copyOutLocked(t.p, arg, r[:]) != nil {
			return -EFAULT
		}
		return 0
	}
	if d := w.tunAt(w.ifIndex(name)); d != nil {
		return d.ifIoctl(k, t, cmd, arg, r[:])
	}
	ip, mask, gw, up, loUp := w.Config()
	_ = gw
	var isLo bool
	switch name {
	case "lo":
		isLo = true
	case "eth0":
		if !w.nic {
			return -ENODEV
		}
	default:
		return -ENODEV
	}
	setAddr := func(a knet.IP) {
		clear(r[16:32])
		binary.LittleEndian.PutUint16(r[16:], afInet)
		copy(r[20:], a.Bytes())
	}
	priv := func() int64 {
		if !t.cred.capIn(w.owner, capNetAdmin) {
			return -EPERM
		}
		return 0
	}
	sinAddr := func() knet.IP { return knet.From4(r[20:24]) }
	switch cmd {
	case siocGifflags:
		var f uint16
		if isLo {
			f = iffLoopback
			if loUp {
				f |= iffUp | iffRunning
			}
		} else {
			f = iffBroadcast | iffMulticast
			if up {
				f |= iffUp
				if w.Carrier() {
					f |= iffRunning
				}
			}
		}
		clear(r[16:])
		binary.LittleEndian.PutUint16(r[16:], f)
	case siocSifflags:
		if e := priv(); e != 0 {
			return e
		}
		on := binary.LittleEndian.Uint16(r[16:])&iffUp != 0
		if isLo {
			w.SetLoopback(on)
			w.loAddr = w.loAddr || on // Linux gives lo 127.0.0.1 when it comes up
		} else {
			w.Configure(ip, mask, knet.Any4, on)
		}
		return 0
	case siocGifaddr:
		if isLo {
			setAddr(knet.V4(127, 0, 0, 1))
		} else {
			if ip.IsZero() {
				return -EADDRNOTAVAIL
			}
			setAddr(ip)
		}
	case siocSifaddr:
		if e := priv(); e != 0 {
			return e
		}
		if isLo {
			return 0
		}
		w.Configure(sinAddr(), mask, knet.Any4, up)
		return 0
	case siocGifnetmask:
		if isLo {
			setAddr(knet.V4(255, 0, 0, 0))
		} else {
			setAddr(mask)
		}
	case siocSifnetmask:
		if e := priv(); e != 0 {
			return e
		}
		if !isLo {
			w.Configure(ip, sinAddr(), knet.Any4, up)
		}
		return 0
	case siocGifbrdaddr:
		if isLo {
			setAddr(knet.Any4)
		} else {
			setAddr(knet.FromU32(ip.U32() | ^mask.U32()))
		}
	case siocSifbrdaddr:
		return priv() // the broadcast address follows from address and mask
	case siocGifmtu:
		clear(r[16:])
		if isLo {
			put32(r[16:], 65536)
		} else {
			put32(r[16:], 1500)
		}
	case siocGifmetric:
		clear(r[16:])
	case siocGiftxqlen:
		clear(r[16:])
		put32(r[16:], 1000) // the queue length netlink reports too (fixed)
	case siocGifhwaddr:
		clear(r[16:])
		if isLo {
			binary.LittleEndian.PutUint16(r[16:], arphrdLoopback)
		} else {
			binary.LittleEndian.PutUint16(r[16:], arphrdEther)
			copy(r[18:], w.MAC[:])
		}
	case siocGifindex:
		clear(r[16:])
		if isLo {
			put32(r[16:], 1)
		} else {
			put32(r[16:], 2)
		}
	default:
		return -ENOTTY
	}
	if k.copyOutLocked(t.p, arg, r[:]) != nil {
		return -EFAULT
	}
	return 0
}

// struct ifconf { int len; char *buf; } listing lo and eth0 with addresses.
func (k *Kernel) ifconf(t *Thread, w *netNS, arg uint64) int64 {
	var c [16]byte
	if k.copyInLocked(t.p, arg, c[:]) != nil {
		return -EFAULT
	}
	ip, _, _, _, _ := w.Config()
	type ent struct {
		name string
		ip   knet.IP
	}
	ents := []ent{{"lo", knet.V4(127, 0, 0, 1)}}
	if w.nic && !ip.IsZero() {
		ents = append(ents, ent{"eth0", ip})
	}
	for _, d := range w.tuns {
		for _, a := range d.State().Addrs {
			if a.IP.Is4() {
				ents = append(ents, ent{d.name, a.IP})
			}
		}
	}
	var out []byte
	for _, e := range ents {
		r := make([]byte, 40)
		copy(r, e.name)
		binary.LittleEndian.PutUint16(r[16:], afInet)
		copy(r[20:], e.ip.Bytes())
		out = append(out, r...)
	}
	buf := le64(c[8:])
	l := int(int32(le32(c[:])))
	if buf != 0 {
		out = out[:min(len(out), l/40*40)]
		if k.copyOutLocked(t.p, buf, out) != nil {
			return -EFAULT
		}
	}
	put32(c[:], uint32(len(out)))
	if k.copyOutLocked(t.p, arg, c[:4]) != nil {
		return -EFAULT
	}
	return 0
}

// struct rtentry (64-bit): pad, dst@8, gateway@24, genmask@40, flags@56.
func (k *Kernel) routeIoctl(t *Thread, w *netNS, cmd uint32, arg uint64) int64 {
	if !t.cred.capIn(w.owner, capNetAdmin) {
		return -EPERM
	}
	var r [120]byte
	if k.copyInLocked(t.p, arg, r[:]) != nil {
		return -EFAULT
	}
	dst, gw := knet.From4(r[12:16]), knet.From4(r[28:32])
	const rtfGateway = 2
	flags := binary.LittleEndian.Uint16(r[56:])
	if !dst.IsZero() || flags&rtfGateway == 0 {
		return -EOPNOTSUPP // only the default route via a gateway is kept
	}
	ip, mask, _, up, _ := w.Config()
	if cmd == siocDelrt {
		gw = knet.Any4
	} else if ip.IsZero() || gw.IsZero() || !knet.SameNet4(gw, ip, mask) {
		return -ENETUNREACH
	}
	w.Configure(ip, mask, gw, up)
	return 0
}
