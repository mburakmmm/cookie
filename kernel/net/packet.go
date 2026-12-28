package net

import (
	"encoding/binary"
)

// Packet sockets (AF_PACKET): link-level access to the NIC for programs
// that must talk before they have an address (DHCP clients). A PacketConn
// receives every frame the NIC accepts (our MAC or broadcast) whose
// EtherType matches its protocol (EthAll: any), as Linux's packet_rcv;
// cooked (SOCK_DGRAM) connections get the payload, raw ones the frame.
// Frames this host sends are not looped back to them (no PACKET_OUTGOING).

const (
	EthAll         = 0x0003
	packetQueueMax = 256 << 10
)

// PacketInfo describes a received frame (struct sockaddr_ll).
type PacketInfo struct {
	Proto     uint16
	Src       [6]byte
	Broadcast bool
}

type packetFrame struct {
	info PacketInfo
	data []byte
}

// PacketConn is one packet socket.
type PacketConn struct {
	s      *Stack
	proto  uint16
	cooked bool
	q      []packetFrame
	qbytes int
	closed bool
}

// NewPacket opens a packet socket for EtherType proto (0: receives nothing
// until bound to a protocol, as Linux).
func (s *Stack) NewPacket(proto uint16, cooked bool) *PacketConn {
	c := &PacketConn{s: s, proto: proto, cooked: cooked}
	s.mu.Lock()
	s.packet = append(s.packet, c)
	s.mu.Unlock()
	return c
}

// SetProto changes the protocol filter (bind with sll_protocol).
func (c *PacketConn) SetProto(p uint16) { c.s.mu.Lock(); c.proto = p; c.s.mu.Unlock() }

// HasLink reports whether there is a NIC to send on.
func (s *Stack) HasLink() bool { return s.link != nil }

// packetInput hands an accepted frame to the matching packet sockets.
func (s *Stack) packetInput(frame []byte) {
	typ := binary.BigEndian.Uint16(frame[12:])
	for _, c := range s.packet {
		if c.closed || c.proto == 0 || c.proto != EthAll && c.proto != typ {
			continue
		}
		d := frame
		if c.cooked {
			d = frame[14:]
		}
		if c.qbytes+len(d) > packetQueueMax {
			s.Stats.Dropped++
			continue
		}
		var src [6]byte
		copy(src[:], frame[6:12])
		c.q = append(c.q, packetFrame{PacketInfo{typ, src, isBroadcast(frame[0:6])}, append([]byte(nil), d...)})
		c.qbytes += len(d)
	}
}

// Send transmits one frame: cooked, b is the payload for dst/proto; raw,
// b is a whole Ethernet frame (its source MAC is ours, as the NIC sends it).
func (c *PacketConn) Send(b []byte, dst [6]byte, proto uint16) (int, error) {
	s := c.s
	s.mu.Lock()
	defer s.unlock()
	if s.link == nil {
		return 0, ErrNetUnreach
	}
	if c.cooked {
		if len(b) > mtu {
			return 0, ErrMsgSize
		}
		s.sendEth(dst, proto, b)
		return len(b), nil
	}
	if len(b) < 14 || len(b) > 14+mtu {
		return 0, ErrMsgSize
	}
	f := append([]byte(nil), b...)
	if !s.off && s.link.Send(f) == nil {
		s.Stats.TxFrames++
		s.Stats.TxBytes += uint64(len(f))
	}
	return len(b), nil
}

// Recv takes the oldest queued frame into buf; full is its whole length.
func (c *PacketConn) Recv(buf []byte) (n, full int, info PacketInfo, err error) {
	s := c.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(c.q) == 0 {
		return 0, 0, PacketInfo{}, ErrWouldBlock
	}
	f := c.q[0]
	c.q = c.q[1:]
	c.qbytes -= len(f.data)
	return copy(buf, f.data), len(f.data), f.info, nil
}

// Readable reports whether a frame is queued.
func (c *PacketConn) Readable() bool { c.s.mu.Lock(); defer c.s.mu.Unlock(); return len(c.q) > 0 }

// Close removes the socket.
func (c *PacketConn) Close() {
	s := c.s
	s.mu.Lock()
	defer s.mu.Unlock()
	c.closed = true
	for i, o := range s.packet {
		if o == c {
			s.packet = append(s.packet[:i], s.packet[i+1:]...)
			break
		}
	}
	c.q = nil
}

// SetAddr sets the interface address and mask (netlink RTM_NEWADDR /
// RTM_DELADDR: a zero ip removes it).
func (s *Stack) SetAddr(ip, mask IP) {
	s.mu.Lock()
	s.ip, s.mask = ip, mask
	s.mu.Unlock()
	s.notify()
}

// SetGateway sets (zero: removes) the default route's gateway.
func (s *Stack) SetGateway(gw IP) { s.mu.Lock(); s.gw = gw; s.mu.Unlock(); s.notify() }

// SetUp brings the NIC up or down (the address stays, as Linux).
func (s *Stack) SetUp(up bool) { s.mu.Lock(); s.setUpLocked(up); s.mu.Unlock(); s.notify() }
