package linux

import (
	"encoding/binary"

	knet "cookie/kernel/net"
)

// Socket families beyond TCP/UDP/AF_UNIX (M07H): NETLINK_ROUTE
// (netlink.go), AF_PACKET (link-level frames for DHCP clients) and
// AF_INET SOCK_RAW. They plug into the generic socket calls through
// sockOps; the address bytes are passed as the caller gave them.

type sockOps interface {
	bind(t *Thread, addr []byte) int64
	send(t *Thread, b []byte, to []byte) int64
	recv(k *Kernel, t *Thread, f *openFile, s *socket, n, flags int) (data, from []byte, full int, e int64)
	sockaddr() []byte
	ready() uint32
	close()
}

// htons/ntohs for the 16-bit protocol fields of AF_PACKET.
func swap16(v int) uint16 { return uint16(v)<<8 | uint16(v)>>8 }

// --- AF_PACKET ---

const (
	packetHost, packetBroadcast = 0, 1
	ethPIP                      = 0x0800
)

type packetSock struct {
	pc     *knet.PacketConn
	cooked bool
	proto  uint16
	ifidx  int // bound interface (0: any; only eth0 exists at link level)
}

func (k *Kernel) newPacket(t *Thread, typ, proto int) (*packetSock, int64) {
	if t.p.cred.EUID != 0 {
		return nil, -EPERM // CAP_NET_RAW
	}
	if typ != sockRaw && typ != sockDgram {
		return nil, -ESOCKTNOSUPPORT
	}
	if !k.netNIC || !k.net.HasLink() {
		return nil, -ENETDOWN // no NIC to send frames on
	}
	p := swap16(proto)
	return &packetSock{pc: k.net.NewPacket(p, typ == sockDgram), cooked: typ == sockDgram, proto: p}, 0
}

// struct sockaddr_ll: family, protocol (be16), ifindex, hatype, pkttype,
// halen, addr[8].
func (p *packetSock) bind(t *Thread, a []byte) int64 {
	if len(a) < 12 || binary.LittleEndian.Uint16(a) != afPacket {
		return -EINVAL
	}
	idx := int(int32(le32(a[4:])))
	if idx != 0 && idx != 2 {
		return -ENODEV // lo has no link-level frames here
	}
	p.ifidx = idx
	if pr := binary.BigEndian.Uint16(a[2:]); pr != 0 {
		p.proto = pr
		p.pc.SetProto(pr)
	}
	return 0
}

func (p *packetSock) send(t *Thread, b []byte, to []byte) int64 {
	var dst [6]byte
	proto := p.proto
	if p.cooked {
		if len(to) < 20 || binary.LittleEndian.Uint16(to) != afPacket {
			return -EINVAL // a cooked send needs the destination address
		}
		if idx := int(int32(le32(to[4:]))); idx != 2 && !(idx == 0 && p.ifidx == 2) {
			return -ENXIO
		}
		if to[11] != 6 {
			return -EINVAL
		}
		copy(dst[:], to[12:18])
		proto = binary.BigEndian.Uint16(to[2:])
	} else if len(to) >= 8 {
		if idx := int(int32(le32(to[4:]))); idx != 2 && idx != 0 {
			return -ENXIO
		}
	}
	n, err := p.pc.Send(b, dst, proto)
	if err != nil {
		return sockErrno(err)
	}
	return int64(n)
}

func (p *packetSock) recv(k *Kernel, t *Thread, f *openFile, s *socket, n, flags int) ([]byte, []byte, int, int64) {
	if flags&msgPeek != 0 {
		return nil, nil, 0, -EOPNOTSUPP
	}
	buf := make([]byte, n)
	var got, full int
	var info knet.PacketInfo
	ok, e := k.waitSock(t, f, flags&msgDontwait != 0, s.rcvtimeo, func() bool {
		var err error
		got, full, info, err = p.pc.Recv(buf)
		return err == nil
	})
	if !ok {
		return nil, nil, 0, e
	}
	from := make([]byte, 20)
	binary.LittleEndian.PutUint16(from, afPacket)
	binary.BigEndian.PutUint16(from[2:], info.Proto)
	put32(from[4:], 2)
	binary.LittleEndian.PutUint16(from[8:], arphrdEther)
	from[10] = packetHost
	if info.Broadcast {
		from[10] = packetBroadcast
	}
	from[11] = 6
	copy(from[12:], info.Src[:])
	return buf[:got], from, full, 0
}

func (p *packetSock) sockaddr() []byte {
	b := make([]byte, 20)
	binary.LittleEndian.PutUint16(b, afPacket)
	binary.BigEndian.PutUint16(b[2:], p.proto)
	put32(b[4:], uint32(p.ifidx))
	binary.LittleEndian.PutUint16(b[8:], arphrdEther)
	return b
}

func (p *packetSock) ready() uint32 {
	r := uint32(epollOut)
	if p.pc.Readable() {
		r |= epollIn
	}
	return r
}

func (p *packetSock) close() { p.pc.Close() }

// --- AF_INET SOCK_RAW ---

// rawSock is an AF_INET SOCK_RAW socket. Programs open one for interface
// ioctls (udhcpc's udhcp_read_interface); sending and receiving raw IP is
// not provided and fails with EOPNOTSUPP rather than dropping data.
type rawSock struct{ v6 bool }

func (k *Kernel) newRaw(t *Thread, proto int) (*rawSock, int64) {
	if t.p.cred.EUID != 0 {
		return nil, -EPERM // CAP_NET_RAW
	}
	if proto < 0 || proto > 255 {
		return nil, -EINVAL
	}
	return &rawSock{}, 0
}

func (*rawSock) bind(*Thread, []byte) int64         { return -EOPNOTSUPP }
func (*rawSock) send(*Thread, []byte, []byte) int64 { return -EOPNOTSUPP }
func (*rawSock) recv(*Kernel, *Thread, *openFile, *socket, int, int) ([]byte, []byte, int, int64) {
	return nil, nil, 0, -EOPNOTSUPP
}
func (r *rawSock) sockaddr() []byte {
	if r.v6 {
		b := make([]byte, 28)
		binary.LittleEndian.PutUint16(b, afInet6)
		return b
	}
	b := make([]byte, 16)
	binary.LittleEndian.PutUint16(b, afInet)
	return b
}
func (*rawSock) ready() uint32 { return epollOut }
func (*rawSock) close()        {}
