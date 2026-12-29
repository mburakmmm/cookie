package linux

import (
	"encoding/binary"

	knet "cookie/kernel/net"
)

// AF_INET and AF_INET6 SOCK_RAW (raw(7), net/raw.go): ping, traceroute's
// ICMP side, and programs that open one only for interface ioctls. Not
// provided, with an error: IP_RECVERR and the error queue, IP_PKTINFO,
// SO_TIMESTAMP, IP options, fragmentation (EMSGSIZE).

const (
	solRaw, ipprotoICMP, ipprotoICMPv6            = 255, 1, 58
	icmpFilter, icmp6Filter                       = 1, 1
	ipTOS, ipTTL, ipHdrincl, ipRecvTTL, ipMultTTL = 1, 2, 3, 12, 33
	ipv6Checksum, ipv6UnicastHops, ipv6MultHops   = 7, 16, 18
	ipv6RecvHoplimit, ipv6Hoplimit                = 51, 52
	ipv62292Hoplimit                              = 8
)

type rawSock struct {
	k        *Kernel
	sk       *socket
	c        *knet.RawConn
	peerPort uint16
	unnamed  bool // disconnected: getsockname shows no protocol
	recvHop  bool // IP_RECVTTL, IPV6_RECVHOPLIMIT
	recvOld  bool // IPV6_2292HOPLIMIT
	hop      byte // of the packet received last
}

func (k *Kernel) newRaw(t *Thread, s *socket, proto int) (*rawSock, int64) {
	if proto < 0 || proto > 255 {
		return nil, -EINVAL
	}
	if proto == 0 {
		return nil, -EPROTONOSUPPORT
	}
	if !t.cred.capIn(s.net.owner, capNetRaw) {
		return nil, -EPERM // CAP_NET_RAW
	}
	return &rawSock{k: k, sk: s, c: s.net.NewRaw(byte(proto), s.family == afInet6)}, 0
}

// addr reads a socket address; e is 1 for AF_UNSPEC.
func (r *rawSock) addr(b []byte) (knet.Addr, int64) {
	need := 16
	if r.sk.family == afInet6 {
		need = 24
	}
	if len(b) >= 2 && binary.LittleEndian.Uint16(b) == 0 {
		return knet.Addr{}, 1
	}
	if len(b) < need {
		return knet.Addr{}, -EINVAL
	}
	return decodeSockaddrIn(r.sk, b)
}

func (r *rawSock) bind(t *Thread, b []byte) int64 {
	a, e := r.addr(b)
	if e == 1 {
		return -EAFNOSUPPORT
	} else if e != 0 {
		return e
	}
	return sockErrno(r.c.Bind(a.IP))
}

func (r *rawSock) connect(b []byte) int64 {
	a, e := r.addr(b)
	if e == 1 {
		r.c.Disconnect()
		r.peerPort, r.unnamed = 0, true
		return 0
	} else if e != 0 {
		return e
	}
	if e := sockErrno(r.c.Connect(a.IP)); e != 0 {
		return e
	}
	r.peerPort = a.Port
	return 0
}

func (r *rawSock) send(t *Thread, b []byte, to []byte) int64 {
	if r.sk.shutWR {
		return -EPIPE
	}
	if p := r.sk.proto; len(b) < 2 && (p == ipprotoICMP && r.sk.family == afInet || p == ipprotoICMPv6 && r.sk.family == afInet6) && !r.c.HdrIncl {
		return -EFAULT // Linux reads the message's type and code first
	}
	var dst *knet.IP
	if to != nil {
		if r.sk.family == afInet && len(to) >= 16 && binary.LittleEndian.Uint16(to) == 0 {
			to = append([]byte{afInet, 0}, to[2:]...) // raw(7): AF_UNSPEC is taken as AF_INET
		}
		a, e := r.addr(to)
		if e == 1 {
			return -EINVAL
		} else if e != 0 {
			return e
		}
		dst = &a.IP
	}
	if to := dst; r.sk.family == afInet && !r.sk.broadcast {
		if to == nil {
			if p, ok := r.c.Peer(); ok {
				to = &p
			}
		}
		if to != nil && r.sk.net.isBroadcast4(*to) {
			return -EACCES // SO_BROADCAST is not set
		}
	}
	if err := r.c.SendTo(b, dst); err != nil {
		return sockErrno(err)
	}
	return int64(len(b))
}

func (w *netNS) isBroadcast4(a knet.IP) bool {
	ip, mask, _, up, _ := w.Config()
	return a.U32() == 0xffffffff || up && !ip.IsZero() && mask.U32() != 0xffffffff && a.U32() == ip.U32()|^mask.U32()
}

func (r *rawSock) recv(k *Kernel, t *Thread, f *openFile, s *socket, n, flags int) ([]byte, []byte, int, int64) {
	buf := make([]byte, n)
	var got, full int
	var from knet.IP
	var err error
	nonblock := flags&msgDontwait != 0
	ok, e := k.waitSock(t, f, nonblock, s.rcvtimeo, func() bool {
		got, full, from, r.hop, err = r.c.Recv(buf, flags&msgPeek != 0)
		return err == nil || s.shutRD && !nonblock && f.flags&oNonblock == 0 // (EAGAIN comes first, as Linux)
	})
	if !ok {
		return nil, nil, 0, e
	}
	if err != nil {
		return nil, nil, 0, 0 // shutdown(SHUT_RD)
	}
	return buf[:got], sockaddrFor(s, knet.Addr{IP: from}), full, 0
}

// hopMsg is the control messages with the last packet's hops, if wanted.
func (r *rawSock) hopMsg(room int) (out []byte, trunc bool) {
	put := func(level, typ uint32) { // put_cmsg: a message that does not fit is cut
		if room < 16 {
			trunc = true
			return
		}
		n := min(20, room)
		trunc = trunc || n < 20
		b := make([]byte, 24)
		put64(b, uint64(n))
		put32(b[8:], level)
		put32(b[12:], typ)
		put32(b[16:], uint32(r.hop))
		b = b[:min(24, room)]
		out, room = append(out, b...), room-len(b)
	}
	v6 := r.sk.family == afInet6
	if r.recvHop && !v6 {
		put(ipprotoIP, ipTTL)
	} else if r.recvHop {
		put(ipprotoIPv6, ipv6Hoplimit)
	}
	if r.recvOld {
		put(ipprotoIPv6, ipv62292Hoplimit)
	}
	return out, trunc
}

func (r *rawSock) sockaddr() []byte {
	n := r.sk.proto // inet_sport holds the protocol, as Linux
	if r.unnamed {
		n = 0
	}
	return sockaddrFor(r.sk, knet.Addr{IP: r.c.Local(), Port: uint16(n)})
}

func (r *rawSock) ready() uint32 {
	e := uint32(epollOut)
	if r.c.NextSize() >= 0 || r.sk.shutRD {
		e |= epollIn
	}
	return e
}

func (r *rawSock) close() { r.c.Close() }

func (r *rawSock) setsockopt(level, name int, b []byte) int64 {
	v, v6 := 0, r.sk.family == afInet6
	switch {
	case len(b) >= 4:
		v = int(int32(le32(b)))
	case len(b) >= 1 && level == ipprotoIP:
		v = int(b[0]) // the IPv4 options may be one byte long
	case level == ipprotoIP && (name == ipTTL || name == ipMultTTL):
		return -EINVAL
	case level == ipprotoIPv6 || level == solRaw && name == ipv6Checksum:
		return -EINVAL
	}
	e := int64(0)
	r.c.Set(func(c *knet.RawConn) {
		switch {
		case level == ipprotoIP && !v6 && name == ipTOS:
			c.TOS = byte(v)
		case level == ipprotoIP && !v6 && name == ipTTL:
			if e = -EINVAL; v == -1 || v >= 1 && v <= 255 {
				c.TTL, e = v, 0
			}
		case level == ipprotoIP && !v6 && name == ipMultTTL:
			if v == -1 {
				v = 1
			}
			if e = -EINVAL; v >= 0 && v <= 255 {
				c.MultTTL, e = v, 0
			}
		case level == ipprotoIP && !v6 && name == ipHdrincl:
			c.HdrIncl = v != 0
		case level == ipprotoIP && !v6 && name == ipRecvTTL:
			r.recvHop = v != 0
		case level == solRaw && !v6 && name == icmpFilter:
			if e = -EOPNOTSUPP; r.sk.proto == ipprotoICMP {
				var w [4]byte
				put32(w[:], c.Filter[0])
				copy(w[:], b)
				c.Filter[0], e = le32(w[:]), 0
			}
		case (level == solRaw || level == ipprotoIPv6) && v6 && name == ipv6Checksum:
			if level == ipprotoIPv6 && r.sk.proto == ipprotoICMPv6 || v > 0 && v&1 != 0 {
				e = -EINVAL
			} else {
				c.CsumOff = max(v, -1)
			}
		case level == ipprotoIPv6 && v6 && (name == ipv6UnicastHops || name == ipv6MultHops):
			if v < -1 || v > 255 {
				e = -EINVAL
			} else if name == ipv6UnicastHops {
				c.TTL = v // (0 is sent as the default hop limit)
			} else if c.MultTTL = v; v == -1 {
				c.MultTTL = 1
			}
		case level == ipprotoIPv6 && v6 && name == ipv6RecvHoplimit:
			r.recvHop = v != 0
		case level == ipprotoIPv6 && v6 && name == ipv62292Hoplimit:
			r.recvOld = v != 0
		case level == ipprotoICMPv6 && v6 && name == icmp6Filter && r.sk.proto == ipprotoICMPv6:
			var w [32]byte
			for i, x := range c.Filter {
				put32(w[4*i:], x)
			}
			copy(w[:], b)
			for i := range c.Filter {
				c.Filter[i] = le32(w[4*i:])
			}
		default:
			e = -ENOPROTOOPT
		}
	})
	return e
}

func (r *rawSock) getsockopt(level, name int) ([]byte, int64) {
	v6 := r.sk.family == afInet6
	out := make([]byte, 4)
	b2i := map[bool]int{true: 1}
	r.c.Set(func(c *knet.RawConn) {
		v := 0
		switch {
		case level == ipprotoIP && !v6 && name == ipTOS:
			v = int(c.TOS)
		case level == ipprotoIP && !v6 && name == ipTTL, level == ipprotoIPv6 && v6 && name == ipv6UnicastHops:
			if v = c.TTL; v < 0 {
				v = 64
			}
		case level == ipprotoIP && !v6 && name == ipMultTTL, level == ipprotoIPv6 && v6 && name == ipv6MultHops:
			v = c.MultTTL
		case level == ipprotoIP && !v6 && name == ipHdrincl:
			v = b2i[c.HdrIncl]
		case level == ipprotoIP && !v6 && name == ipRecvTTL, level == ipprotoIPv6 && v6 && name == ipv6RecvHoplimit:
			v = b2i[r.recvHop]
		case level == ipprotoIPv6 && v6 && name == ipv62292Hoplimit:
			v = b2i[r.recvOld]
		case level == solRaw && !v6 && name == icmpFilter && r.sk.proto == ipprotoICMP:
			v = int(c.Filter[0])
		case (level == solRaw || level == ipprotoIPv6) && v6 && name == ipv6Checksum:
			v = c.CsumOff
		case level == ipprotoICMPv6 && v6 && name == icmp6Filter && r.sk.proto == ipprotoICMPv6:
			out = make([]byte, 32)
			for i, x := range c.Filter {
				put32(out[4*i:], x)
			}
			return
		default:
			out = nil
			return
		}
		put32(out, uint32(v))
	})
	if out == nil && level == solRaw && !v6 && name == icmpFilter {
		return nil, -EOPNOTSUPP
	} else if out == nil {
		return nil, -ENOPROTOOPT
	}
	return out, 0
}
