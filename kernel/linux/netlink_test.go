package linux

import (
	"encoding/binary"
	"testing"

	knet "cookie/kernel/net"
)

type nopLink struct{ sent [][]byte }

func (l *nopLink) Send(f []byte) error {
	l.sent = append(l.sent, append([]byte(nil), f...))
	return nil
}

func nlReq(typ, flags uint16, seq uint32, body []byte, attrs ...[]byte) []byte {
	m := newNlMsg(typ, flags|nlmFRequest, seq, 0, body)
	for _, a := range attrs {
		m.attr(binary.LittleEndian.Uint16(a), a[2:])
	}
	return m.bytes()
}

func at(typ uint16, v []byte) []byte {
	b := make([]byte, 2, 2+len(v))
	binary.LittleEndian.PutUint16(b, typ)
	return append(b, v...)
}

// msgs splits a reply datagram into (type, payload) pairs.
func msgs(d []byte) (out [][2]any) {
	for len(d) >= 16 {
		l := int(le32(d))
		out = append(out, [2]any{binary.LittleEndian.Uint16(d[4:]), d[16:l]})
		d = d[(l+3)&^3:]
	}
	return
}

func nlTestKernel(nic bool) (*Kernel, *Thread, *netlinkSock, *nopLink) {
	link := &nopLink{}
	k := &Kernel{fdChange: make(chan struct{}), net: &netNS{Stack: knet.New(link, [6]byte{0x52, 0x54, 0, 0x12, 0x34, 0x56}), nic: nic}}
	k.net.k = k
	t := &Thread{p: &Process{pid: 7}}
	n, e := k.newNetlink(t, sockRaw, netlinkRoute)
	if e != 0 {
		panic(e)
	}
	n.autobind(7)
	return k, t, n, link
}

func (n *netlinkSock) take() []byte {
	if len(n.q) == 0 {
		return nil
	}
	d := n.q[0]
	n.q = n.q[1:]
	return d
}

// rtnetlink as ip(8) and udhcpc's script use it: link dump, link up,
// address add (EEXIST twice), default route, dumps, delete, permissions.
func TestNetlinkRoute(t *testing.T) {
	k, th, n, _ := nlTestKernel(true)
	k.nlRequest(th, n, nlReq(rtmGetlink, nlmFDump, 1, make([]byte, 16)))
	r := msgs(n.take())
	if len(r) != 3 || r[0][0] != uint16(rtmNewlink) || r[2][0] != uint16(nlmsgDone) {
		t.Fatalf("link dump: %v", r)
	}
	if name := parseAttrs(r[1][1].([]byte)[16:])[iflaIfname]; string(trimNul(name)) != "eth0" {
		t.Fatalf("second link: %q", name)
	}
	up := make([]byte, 16)
	put32(up[4:], 2)
	put32(up[8:], iffUp)
	put32(up[12:], iffUp)
	k.nlRequest(th, n, nlReq(rtmNewlink, nlmFAck, 2, up))
	if r := msgs(n.take()); len(r) != 1 || r[0][0] != uint16(nlmsgError) || le32(r[0][1].([]byte)) != 0 {
		t.Fatalf("link up ack: %v", r)
	}
	addr := []byte{afInet, 24, 0, 0, 2, 0, 0, 0}
	ip := []byte{10, 0, 2, 15}
	k.nlRequest(th, n, nlReq(rtmNewaddr, nlmFAck|nlmFCreate|nlmFExcl, 3, addr, at(ifaLocal, ip), at(ifaAddress, ip)))
	if r := msgs(n.take()); le32(r[0][1].([]byte)) != 0 {
		t.Fatalf("addr add: errno %d", int32(le32(r[0][1].([]byte))))
	}
	k.nlRequest(th, n, nlReq(rtmNewaddr, nlmFAck|nlmFCreate|nlmFExcl, 4, addr, at(ifaLocal, ip)))
	if r := msgs(n.take()); int32(le32(r[0][1].([]byte))) != -EEXIST {
		t.Fatalf("second add: want EEXIST, got %d", int32(le32(r[0][1].([]byte))))
	}
	if got, mask, _, _, _ := k.net.Config(); got != (knet.V4(10, 0, 2, 15)) || mask != (knet.V4(255, 255, 255, 0)) {
		t.Fatalf("stack address %v/%v", got, mask)
	}
	rt := []byte{afInet, 0, 0, 0, rtTableMain, rtprotBoot, rtScopeUniverse, rtnUnicast, 0, 0, 0, 0}
	var prio [4]byte
	put32(prio[:], 205)
	k.nlRequest(th, n, nlReq(rtmNewroute, nlmFAck|nlmFCreate|nlmFExcl, 5, rt, at(rtaGateway, []byte{10, 0, 2, 2}), at(rtaPriority, prio[:])))
	if r := msgs(n.take()); le32(r[0][1].([]byte)) != 0 {
		t.Fatalf("route add: errno %d", int32(le32(r[0][1].([]byte))))
	}
	k.nlRequest(th, n, nlReq(rtmGetroute, nlmFDump, 6, make([]byte, 12)))
	r = msgs(n.take())
	if len(r) != 4 { // default, 10.0.2.0/24, fe80::/64 (AF_UNSPEC dumps both families), DONE
		t.Fatalf("route dump: %d messages", len(r))
	}
	if b := r[2][1].([]byte); b[0] != afInet6 || b[1] != 64 {
		t.Fatalf("IPv6 link-local route: family %d len %d", b[0], b[1])
	}
	if g := parseAttrs(r[0][1].([]byte)[12:])[rtaGateway]; string(g) != string([]byte{10, 0, 2, 2}) {
		t.Fatalf("default route gateway %v", g)
	}
	k.nlRequest(th, n, nlReq(rtmGetaddr, nlmFDump, 7, []byte{afInet, 0, 0, 0, 0, 0, 0, 0}))
	if r := msgs(n.take()); len(r) != 2 { // eth0 + DONE (lo is down and has no address yet)
		t.Fatalf("addr dump: %d messages", len(r))
	}
	// Unprivileged changes are refused; dumps are not.
	th.cred.EUID = 1000
	k.nlRequest(th, n, nlReq(rtmDeladdr, 0, 8, addr, at(ifaLocal, ip)))
	if r := msgs(n.take()); int32(le32(r[0][1].([]byte))) != -EPERM {
		t.Fatalf("unprivileged delete: %v", r)
	}
	th.cred.EUID = 0
	k.nlRequest(th, n, nlReq(rtmDeladdr, nlmFAck, 9, addr, at(ifaLocal, ip)))
	if r := msgs(n.take()); le32(r[0][1].([]byte)) != 0 {
		t.Fatalf("addr delete: %v", r)
	}
	if got, _, gw, _, _ := k.net.Config(); !got.IsZero() || !gw.IsZero() {
		t.Fatalf("after delete: %v via %v", got, gw)
	}
	// Outside the model: a second route is refused, not accepted silently.
	k.nlRequest(th, n, nlReq(rtmNewroute, nlmFAck, 10, []byte{afInet, 16, 0, 0, rtTableMain, 0, 0, rtnUnicast, 0, 0, 0, 0}, at(rtaDst, []byte{192, 168, 0, 0})))
	if r := msgs(n.take()); int32(le32(r[0][1].([]byte))) != -EOPNOTSUPP {
		t.Fatalf("other route: %v", r)
	}
}

// AF_PACKET: frames for us and broadcasts reach matching sockets; cooked
// sends get an Ethernet header.
func TestPacketSocket(t *testing.T) {
	link := &nopLink{}
	s := knet.New(link, [6]byte{0x52, 0x54, 0, 0x12, 0x34, 0x56})
	c := s.NewPacket(ethPIP, true)
	f := append([]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff, 1, 2, 3, 4, 5, 6, 0x08, 0x00}, []byte("dhcp-offer")...)
	s.Input(f)
	s.Input(append([]byte{9, 9, 9, 9, 9, 9, 1, 2, 3, 4, 5, 6, 0x08, 0x00}, 'x')) // not for us
	buf := make([]byte, 64)
	n, full, info, err := c.Recv(buf)
	if err != nil || string(buf[:n]) != "dhcp-offer" || full != n || !info.Broadcast || info.Src != [6]byte{1, 2, 3, 4, 5, 6} {
		t.Fatalf("recv %q %v %+v", buf[:n], err, info)
	}
	if _, _, _, err := c.Recv(buf); err == nil {
		t.Fatal("a frame for another MAC was delivered")
	}
	if _, err := c.Send([]byte("discover"), [6]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff}, ethPIP); err != nil {
		t.Fatal(err)
	}
	if len(link.sent) != 1 || string(link.sent[0][14:]) != "discover" || link.sent[0][12] != 0x08 {
		t.Fatalf("sent %q", link.sent)
	}
	c.Close()
	s.Input(f)
	if _, _, _, err := c.Recv(buf); err == nil {
		t.Fatal("closed socket still receives")
	}
}

// SCM_RIGHTS on a stream pair: the description travels with its bytes, a
// read stops at them, and a socket closed with descriptions in flight
// releases them.
func TestUnixRights(t *testing.T) {
	k := &Kernel{fdChange: make(chan struct{}), procs: map[int]*Process{}}
	th := &Thread{p: &Process{pid: 3, fds: newFDTable()}}
	a := &unixSock{typ: sockStream, connected: true}
	b := &unixSock{typ: sockStream, connected: true, peer: a}
	a.peer = b
	sa, sb := &socket{family: afUnix, typ: sockStream, ux: a}, &socket{family: afUnix, typ: sockStream, ux: b}
	f := &openFile{k: k, kind: fileSocket, sock: sa}
	passed := &openFile{k: k, kind: filePipe, pipe: &pipe{}, refs: 1}
	k.unixSend(th, f, sa, []byte("head"), true, "", 0)
	passed.refs++
	th.scmOut = []*openFile{passed}
	k.unixSend(th, f, sa, []byte("FD"), true, "", 0)
	k.unixSend(th, f, sa, []byte("tail"), true, "", 0)
	d, _, _, _ := k.unixRecv(th, f, sb, 100, 0)
	if string(d) != "head" || th.scmIn != nil {
		t.Fatalf("first read %q (rights %v): must stop before the passed fd", d, th.scmIn)
	}
	d, _, _, _ = k.unixRecv(th, f, sb, 100, 0)
	if string(d) != "FD" || len(th.scmIn) != 1 || th.scmIn[0] != passed {
		t.Fatalf("second read %q rights %v", d, th.scmIn)
	}
	ctl, trunc := k.deliverRights(th, th.scmIn, 64, false)
	th.scmIn = nil
	if trunc || len(ctl) != 20 || le32(ctl[16:]) != 0 || th.p.fds.fd[0].f != passed || passed.refs != 2 {
		t.Fatalf("cmsg %x trunc=%v refs=%d", ctl, trunc, passed.refs)
	}
	d, _, _, _ = k.unixRecv(th, f, sb, 100, 0)
	if string(d) != "tail" {
		t.Fatalf("third read %q", d)
	}
	// In flight when the receiver closes: the reference is dropped.
	passed.refs++
	th.scmOut = []*openFile{passed}
	k.unixSend(th, f, sa, []byte("x"), true, "", 0)
	b.close()
	if passed.refs != 2 {
		t.Fatalf("refs after close %d", passed.refs)
	}
}
