package net

import (
	"encoding/binary"
	"slices"
)

// Raw IP sockets (SOCK_RAW): a RawConn gets a copy of every packet of its
// protocol that is addressed to this host, before the protocol itself sees
// it, and sends whole IP payloads (or, with HdrIncl, whole IPv4 packets).
// What is longer than its way allows goes in fragments, but for whole packets.

const (
	rawQueueMax = 212992 // net.core.rmem_default
	rawOverhead = 256    // counted per packet, so that empty ones are bounded too
	ProtoRaw    = 255    // IPPROTO_RAW: only sends
)

type rawPacket struct {
	from IP
	hop  byte
	data []byte
}

// RawConn is one raw socket. The exported fields are options; they are set
// and read with Set (or before the socket is used).
type RawConn struct {
	s      *Stack
	proto  byte
	V6     bool
	local  IP // zero: any
	peer   IP
	conn   bool
	q      []rawPacket
	qbytes int

	Way
	HdrIncl      bool      // IP_HDRINCL: the caller writes the IPv4 header
	TTL, MultTTL int       // -1: the default
	TOS          byte      // IPv4 only
	Filter       [8]uint32 // bit n: ICMP messages of type n are not received
	CsumOff      int       // IPv6: where the kernel puts and checks the checksum (-1: nowhere)
}

// NewRaw opens a raw socket for an IP protocol.
func (s *Stack) NewRaw(proto byte, v6 bool) *RawConn {
	c := &RawConn{s: s, proto: proto, V6: v6, TTL: -1, MultTTL: 1, CsumOff: -1, HdrIncl: proto == ProtoRaw, local: Any4}
	if v6 {
		c.local = Any6
		if proto == protoICMPv6 {
			c.CsumOff = 2
		}
	}
	s.mu.Lock()
	s.raw = append(s.raw, c)
	s.mu.Unlock()
	return c
}

// Set changes options under the stack's lock.
func (c *RawConn) Set(f func(*RawConn)) { c.s.mu.Lock(); f(c); c.s.mu.Unlock() }

// rawInput copies a received packet to the raw sockets: p is the whole
// IPv4 packet, or the payload of an IPv6 one; body is the payload.
func (s *Stack) rawInput(src, dst IP, proto, hop byte, p, body []byte) {
	for _, c := range s.raw {
		if c.V6 == dst.Is4() || c.proto != proto || !s.from(c.Dev) || !c.local.IsZero() && c.local != dst || c.conn && c.peer != src {
			continue
		}
		if proto == protoICMP && !c.V6 || proto == protoICMPv6 && c.V6 {
			if len(body) < 1 || (c.V6 || body[0] < 32) && c.Filter[body[0]>>5]&(1<<(body[0]&31)) != 0 {
				continue
			}
		}
		if c.V6 && c.CsumOff >= 0 && (c.CsumOff+2 > len(body) || checksum(body, pseudo(src, dst, proto, len(body))) != 0) {
			continue
		}
		if c.qbytes+len(p)+rawOverhead > rawQueueMax {
			s.Stats.Dropped++
			continue
		}
		c.q = append(c.q, rawPacket{src, hop, append([]byte(nil), p...)})
		c.qbytes += len(p) + rawOverhead
	}
}

// Bind sets the local address (zero: any).
func (c *RawConn) Bind(ip IP) error {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	if !ip.IsZero() && !c.s.local(ip) && ip != bcast4 {
		return ErrAddrNotAvail
	}
	c.local = ip
	return nil
}

// Connect sets the default destination, the only source received from.
func (c *RawConn) Connect(ip IP) error {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	if c.V6 == ip.Is4() {
		return ErrInval // ::ffff:a.b.c.d is not reached through IPv6
	}
	if ip.IsZero() {
		ip = c.loopback()
	}
	src, e := c.s.srcFor(ip, c.Way)
	if e != nil {
		return e
	}
	if c.local.IsZero() {
		c.local = src
	}
	c.peer, c.conn = ip, true
	return nil
}

// Disconnect forgets the peer and the address (connect to AF_UNSPEC).
func (c *RawConn) Disconnect() {
	c.s.mu.Lock()
	c.conn, c.local = false, Any4
	if c.V6 {
		c.local = Any6
	}
	c.s.mu.Unlock()
}

func (c *RawConn) loopback() IP { // where Linux sends what is for "any"
	if c.V6 {
		return Loopback6
	}
	return V4(127, 0, 0, 1)
}

// Peer reports the connected address.
func (c *RawConn) Peer() (IP, bool) { c.s.mu.Lock(); defer c.s.mu.Unlock(); return c.peer, c.conn }

// Local reports the bound address.
func (c *RawConn) Local() IP { c.s.mu.Lock(); defer c.s.mu.Unlock(); return c.local }

// hasRaw: a program takes this protocol itself.
func (s *Stack) hasRaw(proto byte, v6 bool) bool {
	return slices.ContainsFunc(s.raw, func(c *RawConn) bool { return c.V6 == v6 && c.proto == proto })
}

// SendTo sends b to dst (nil: the peer).
func (c *RawConn) SendTo(b []byte, to *IP) error {
	s := c.s
	s.mu.Lock()
	defer s.unlock()
	dst := c.peer
	if to != nil {
		dst = *to
	} else if !c.conn {
		return ErrDestAddrReq
	}
	if c.V6 == dst.Is4() {
		return ErrInval
	}
	if dst.IsZero() {
		dst = c.loopback()
	}
	hdr := 20
	if c.V6 {
		hdr = 40
	} else if c.HdrIncl {
		hdr = 0
	}
	if len(b) > 65535 || hdr != 40 && len(b)+hdr > 65535 || c.HdrIncl && len(b) > s.mtuTo(dst, c.Way) {
		return ErrMsgSize
	}
	src, e := s.srcFor(dst, c.Way)
	if e != nil {
		return e
	}
	if !c.local.IsZero() {
		src = c.local
	}
	if c.V6 {
		m := append([]byte(nil), b...)
		if o := c.CsumOff; o >= 0 {
			if o+2 > len(m) {
				return ErrInval
			}
			m[o], m[o+1] = 0, 0
			cs := checksum(m, pseudo(src, dst, c.proto, len(m)))
			if cs == 0 {
				cs = 0xffff
			}
			binary.BigEndian.PutUint16(m[o:], cs)
		}
		hop := c.TTL
		if dst.isMulticast6() {
			hop = c.MultTTL
		}
		return s.ip6Output(src, dst, c.proto, m, nil, byte(max(hop, 0)), c.Way)
	}
	if !c.HdrIncl {
		ttl := c.TTL
		if b4 := dst.As4(); b4[0]>>4 == 14 {
			ttl = c.MultTTL
		}
		if ttl < 0 {
			ttl = 64
		}
		p := ip4Packet(src, dst, c.proto, byte(ttl), c.TOS, b)
		return s.ip4Send(p, dst, nil, c.Way)
	}
	if len(b) < 20 || int(b[0]&15)*4 > len(b) || b[0]&15 < 5 {
		return ErrInval
	}
	p := append([]byte(nil), b...)
	binary.BigEndian.PutUint16(p[2:], uint16(len(p)))
	if From4(p[12:16]).IsZero() {
		s4 := src.As4()
		copy(p[12:], s4[:])
	}
	p[10], p[11] = 0, 0
	binary.BigEndian.PutUint16(p[10:], checksum(p[:int(p[0]&15)*4], 0))
	return s.ip4Send(p, dst, nil, c.Way)
}

// Recv takes the oldest packet (peek: leaves it): the bytes copied, the
// packet's length, its sender and its remaining hops.
func (c *RawConn) Recv(b []byte, peek bool) (n, full int, from IP, hop byte, err error) {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	if len(c.q) == 0 {
		return 0, 0, IP{}, 0, ErrWouldBlock
	}
	p := c.q[0]
	if !peek {
		c.q = c.q[1:]
		c.qbytes -= len(p.data) + rawOverhead
	}
	return copy(b, p.data), len(p.data), p.from, p.hop, nil
}

// NextSize is the length of the next packet (SIOCINQ); -1: none.
func (c *RawConn) NextSize() int {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	if len(c.q) == 0 {
		return -1
	}
	return len(c.q[0].data)
}

// Close removes the socket.
func (c *RawConn) Close() {
	s := c.s
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, o := range s.raw {
		if o == c {
			s.raw = append(s.raw[:i:i], s.raw[i+1:]...)
			break
		}
	}
	c.q = nil
}

// Counters are an interface's traffic, as /proc/net/dev shows it.
type Counters struct{ RxPackets, RxBytes, RxDropped, TxPackets, TxBytes uint64 }

// Traffic reports the counters of the NIC and of the loopback interface.
func (s *Stack) Traffic() (eth, lo Counters) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t := &s.Stats
	return Counters{t.RxFrames, t.RxBytes, t.RxDropped, t.TxFrames, t.TxBytes},
		Counters{t.LoPackets, t.LoBytes, 0, t.LoPackets, t.LoBytes}
}
