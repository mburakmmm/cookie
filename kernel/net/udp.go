package net

import (
	"encoding/binary"
	"hash/maphash"
	"time"
)

// UDP sockets: bind, connect (default peer and source filter), sendto,
// recvfrom with a bounded datagram queue.

const udpQueueMax = 212992 // (net.core.rmem_default)

type datagram struct {
	from Addr
	data []byte
}

// UDPConn is one UDP socket.
type UDPConn struct {
	s       *Stack
	local   Addr
	peer    Addr
	bound   bool
	conn    bool
	src     IP // of a connected one that is bound to none
	q       []datagram
	qbytes  int
	closed  bool
	refused bool  // ICMP said that nobody has the peer's port
	V6      bool  // AF_INET6 socket
	V6Only  bool  // IPV6_V6ONLY
	Reuse   bool  // SO_REUSEADDR
	Share   int64 // SO_REUSEPORT: its user's id and 1 (0: not set)
	Max     int   // SO_RCVBUF: how much may wait (0: udpQueueMax)
	Way
}

// NewUDP creates an unbound UDP socket.
func (s *Stack) NewUDP() *UDPConn { return &UDPConn{s: s} }

// NewUDP6 creates an unbound AF_INET6 UDP socket.
func (s *Stack) NewUDP6() *UDPConn { return &UDPConn{s: s, V6: true} }

func (c *UDPConn) anyAddr() Addr {
	if c.V6 {
		return Addr{IP: Any6}
	}
	return Addr{IP: Any4}
}

func (s *Stack) udpUsed(p uint16) bool { return len(s.udp[p]) > 0 }

// Bind binds to a (port 0: ephemeral).
func (c *UDPConn) Bind(a Addr) error {
	s := c.s
	s.mu.Lock()
	defer s.mu.Unlock()
	return c.bindLocked(a)
}

func (c *UDPConn) bindLocked(a Addr) error {
	s := c.s
	if c.bound {
		return ErrInval
	}
	if !c.V6 && a.IP == Any6 {
		a.IP = Any4
	}
	if !c.V6 && !a.IP.Is4() || c.V6Only && a.IP.Is4() {
		return ErrInval
	}
	if !a.IP.IsZero() && !s.local(a.IP) && a.IP != bcast4 {
		return ErrAddrNotAvail
	}
	if a.Port == 0 {
		p, err := s.ephemeral(s.udpUsed)
		if err != nil {
			return err
		}
		a.Port = p
	} else {
		for _, o := range s.udp[a.Port] {
			if !(c.Reuse && o.Reuse) && !shared(c.Share, o.Share) && overlap(o.local.IP, o.V6Only, a.IP, c.V6Only) {
				return ErrAddrInUse
			}
		}
	}
	c.local, c.bound = a, true
	s.udp[a.Port] = append(s.udp[a.Port], c)
	return nil
}

// Connect sets the default peer.
func (c *UDPConn) Connect(a Addr) error {
	s := c.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if a.IP.IsZero() && a.Port == 0 { // AF_UNSPEC: disconnect
		c.conn, c.src = false, IP{}
		return nil
	}
	if !c.V6 && !a.IP.Is4() {
		return ErrInval
	}
	if c.V6Only && a.IP.Is4() {
		return ErrNetUnreach
	}
	// Programs ask with this, without sending, which way there is and from
	// which address (C libraries sort a name's addresses so).
	src, e := s.srcFor(a.IP, c.way(c.local.IP))
	if e != nil && !a.IP.IsZero() {
		return e
	}
	if !c.bound {
		if err := c.bindLocked(c.anyAddr()); err != nil {
			return err
		}
	}
	c.peer, c.conn, c.src = a, true, src
	return nil
}

// SendTo sends one datagram (to the connected peer when to is nil).
func (c *UDPConn) SendTo(b []byte, to *Addr) (int, error) {
	s := c.s
	s.mu.Lock()
	defer s.unlock()
	dst := c.peer
	if to != nil {
		dst = *to
	} else if !c.conn {
		return 0, ErrNotConn
	}
	if len(b) > 65507 || 8+len(b)+20 > 65535 {
		return 0, ErrMsgSize
	}
	hdr := 28
	if !dst.IP.Is4() {
		hdr = 48
	}
	if len(b)+hdr > mtu6 && len(b)+hdr > s.mtuTo(dst.IP, c.Way) {
		return 0, ErrMsgSize // no fragmentation
	}
	if err := c.pending(); err != nil {
		return 0, err
	}
	if !c.V6 && !dst.IP.Is4() {
		return 0, ErrInval
	}
	if c.V6Only && dst.IP.Is4() {
		return 0, ErrNetUnreach
	}
	if !c.bound {
		if err := c.bindLocked(c.anyAddr()); err != nil {
			return 0, err
		}
	}
	src, e := s.srcFor(dst.IP, c.way(c.local.IP))
	if e != nil {
		return 0, e
	}
	if !c.local.IP.IsZero() {
		src = c.local.IP
	}
	u := make([]byte, 8+len(b))
	binary.BigEndian.PutUint16(u[0:], c.local.Port)
	binary.BigEndian.PutUint16(u[2:], dst.Port)
	binary.BigEndian.PutUint16(u[4:], uint16(len(u)))
	copy(u[8:], b)
	cs := checksum(u, pseudo(src, dst.IP, protoUDP, len(u)))
	if cs == 0 {
		cs = 0xffff
	}
	binary.BigEndian.PutUint16(u[6:], cs)
	if err := s.ipOutput(src, dst.IP, protoUDP, u, nil, c.Way); err != nil {
		return 0, err
	}
	return len(b), nil
}

// RecvFrom takes the next datagram (ErrWouldBlock if none); a short
// buffer truncates it (the rest is discarded, as on Linux).
func (c *UDPConn) RecvFrom(b []byte) (int, int, Addr, error) {
	s := c.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := c.pending(); err != nil {
		return 0, 0, Addr{}, err
	}
	if len(c.q) == 0 {
		return 0, 0, Addr{}, ErrWouldBlock
	}
	d := c.q[0]
	c.q = c.q[1:]
	c.qbytes -= len(d.data)
	n := copy(b, d.data)
	return n, len(d.data), d.from, nil
}

// Readable reports a queued datagram.
func (c *UDPConn) Readable() bool {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	return len(c.q) > 0
}

// LocalAddr / PeerAddr for getsockname / getpeername.
func (c *UDPConn) LocalAddr() Addr {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	a := c.local
	if c.conn && a.IP.IsZero() && !c.src.IsZero() {
		a.IP = c.src
	}
	return a
}

func (c *UDPConn) PeerAddr() (Addr, bool) {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	return c.peer, c.conn
}

// Close removes the socket.
func (c *UDPConn) Close() {
	s := c.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if c.bound {
		l := s.udp[c.local.Port]
		for i, o := range l {
			if o == c {
				s.udp[c.local.Port] = append(l[:i:i], l[i+1:]...)
				break
			}
		}
		if len(s.udp[c.local.Port]) == 0 {
			delete(s.udp, c.local.Port)
		}
	}
	c.closed = true
}

// Pending returns and clears the error that an ICMP message told of.
func (c *UDPConn) Pending() error {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	return c.pending()
}

func (c *UDPConn) pending() error {
	if c.refused {
		c.refused = false
		return ErrConnRefused
	}
	return nil
}

// Failed: there is such an error.
func (c *UDPConn) Failed() bool { c.s.mu.Lock(); defer c.s.mu.Unlock(); return c.refused }

// unreachable answers the packet p, whose port nobody has: ICMP port
// unreachable, at most icmpBurst at once and icmpRate in a second.
func (s *Stack) unreachable(src, dst IP, p []byte) {
	if src.IsZero() || src.isMulticast6() || src.Is4() && src.As4()[0] >= 224 || dst == bcast4 || dst.isMulticast6() {
		return
	}
	now := time.Now()
	if s.icmpLeft = min(icmpBurst, s.icmpLeft+now.Sub(s.icmpAt).Seconds()*icmpRate); s.icmpLeft < 1 {
		return
	}
	s.icmpLeft--
	s.icmpAt = now
	if src.Is4() {
		m := append([]byte{3, 3, 0, 0, 0, 0, 0, 0}, p[:min(len(p), 576-28)]...)
		binary.BigEndian.PutUint16(m[2:], checksum(m, 0))
		s.ip4Reply(dst, src, 0, m)
		return
	}
	s.icmp6Send(dst, src, append([]byte{1, 4, 0, 0, 0, 0, 0, 0}, p[:min(len(p), mtu6-48)]...), 0)
}

const icmpBurst, icmpRate = 50, 1000

// portGone: a packet of ours, src's port sp to dst's port dp, found nobody.
func (s *Stack) portGone(src, dst IP, sp, dp uint16) {
	for _, c := range s.udp[sp] {
		if c.conn && c.peer.IP == dst && c.peer.Port == dp && (c.local.IP == src || c.local.IP.IsZero()) {
			c.refused = true
			return
		}
	}
}

// udpInput takes the datagram b, of the packet p.
func (s *Stack) udpInput(src, dst IP, b, p []byte) {
	if len(b) < 8 {
		return
	}
	l := int(binary.BigEndian.Uint16(b[4:]))
	if l < 8 || l > len(b) {
		return
	}
	b = b[:l]
	if cs := binary.BigEndian.Uint16(b[6:]); cs == 0 && !src.Is4() || cs != 0 && checksum(b, pseudo(src, dst, protoUDP, l)) != 0 {
		s.Stats.BadChecksum++ // (a zero checksum is not allowed over IPv6)
		return
	}
	sp, dp := binary.BigEndian.Uint16(b[0:]), binary.BigEndian.Uint16(b[2:])
	all := dst == bcast4 || dst.isMulticast6() || dst.Is4() && dst.As4()[0]>>4 == 14
	put := func(c *UDPConn) {
		most := c.Max
		if most == 0 {
			most = udpQueueMax
		}
		if c.qbytes+l > most {
			s.Stats.Dropped++
			return
		}
		c.q = append(c.q, datagram{Addr{IP: src, Port: sp}, append([]byte(nil), b[8:]...)})
		c.qbytes += l - 8
	}
	// As Linux (compute_score): the connected one, the one with this address,
	// the one of this interface; among equals the last bound, or with
	// SO_REUSEPORT one by the sender.
	var to *UDPConn
	best, n := -1, uint32(0)
	for _, c := range s.udp[dp] {
		if !accepts(c.local.IP, c.V6Only, dst) || !s.from(c.Dev) || c.conn && (c.peer.IP != src || c.peer.Port != sp) {
			continue
		}
		score := 0
		if !c.local.IP.IsZero() {
			score += 16
		}
		if c.conn {
			score += 8
		}
		if c.Dev != 0 {
			score += 4
		}
		if dst.Is4() && !c.V6 {
			score++
		}
		switch {
		case all:
			put(c)
			to = c
		case score > best:
			to, best, n = c, score, 1
		case score == best && !c.conn && shared(to.Share, c.Share):
			if n++; flow(src, sp, dst, dp)%n == 0 {
				to = c
			}
		case score == best:
			to = c
		}
	}
	if to != nil {
		if !all {
			put(to)
		}
		return
	}
	s.unreachable(src, dst, p)
}

// NextSize is the length of the next queued datagram (FIONREAD/SIOCINQ on
// a UDP socket, as Linux: the first datagram, not the whole queue).
func (c *UDPConn) NextSize() int {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	if len(c.q) == 0 {
		return 0
	}
	return len(c.q[0].data)
}

// SetV6Only sets IPV6_V6ONLY; EINVAL once the socket is bound (Linux).
func (c *UDPConn) SetV6Only(on bool) error {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	if c.bound {
		return ErrInval
	}
	c.V6Only = on
	return nil
}

// shared: two sockets of one user that both said SO_REUSEPORT.
func shared(a, b int64) bool { return a != 0 && a == b }

// flow is a number for the packets of one sender to one port, another one
// with each start.
func flow(src IP, sp uint16, dst IP, dp uint16) uint32 {
	return uint32(maphash.Comparable(flowSeed, [2]Addr{{IP: src, Port: sp}, {IP: dst, Port: dp}}))
}

var flowSeed = maphash.MakeSeed()
