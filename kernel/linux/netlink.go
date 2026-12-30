package linux

import (
	"encoding/binary"
	"math/bits"
	"slices"

	knet "cookie/kernel/net"
)

// NETLINK_ROUTE sockets (rtnetlink, M07H): what ip(8), ifupdown and DHCP
// client scripts use to see and set links, IPv4 addresses and routes.
// The model is the one the stack has: "lo" (index 1), "eth0" (index 2,
// when there is a NIC) and the interfaces of tun.go; one IPv4 address on
// eth0, the loopback address on lo, any on the others; routes: route.go.
// Requests outside it (a second address on eth0, renaming, eth0's MTU) are
// refused with EOPNOTSUPP rather than accepted without effect. Changes need privilege (CAP_NET_ADMIN: uid 0).
// Notifications go to sockets bound to RTMGRP_LINK, RTMGRP_IPV4_IFADDR
// and RTMGRP_IPV4_ROUTE.

const (
	afPacket = 17

	netlinkRoute  = 0
	netlinkUevent = 15 // sysdev.go

	nlmsgNoop, nlmsgError, nlmsgDone = 1, 2, 3

	nlmFRequest, nlmFMulti, nlmFAck = 1, 2, 4
	nlmFDump                        = 0x300
	nlmFReplace, nlmFExcl           = 0x100, 0x200
	nlmFCreate                      = 0x400

	rtmNewlink, rtmDellink, rtmGetlink, rtmSetlink = 16, 17, 18, 19
	rtmNewaddr, rtmDeladdr, rtmGetaddr             = 20, 21, 22
	rtmNewroute, rtmDelroute, rtmGetroute          = 24, 25, 26

	iflaAddress, iflaBroadcast, iflaIfname, iflaMtu = 1, 2, 3, 4
	iflaTxqlen, iflaOperstate, iflaLinkmode         = 13, 16, 17
	iflaLinkinfo                                    = 18
	ifaAddress, ifaLocal, ifaLabel, ifaBroadcast    = 1, 2, 3, 4
	rtaDst, rtaOif, rtaGateway, rtaPriority         = 1, 4, 5, 6
	rtaPrefsrc, rtaTable                            = 7, 15

	iffLowerUp = 0x10000 // the other IFF_* and ARPHRD_* are in socket.go

	ifOperUnknown, ifOperDown = 0, 2
	ifOperUp                  = 6

	rtTableMain, rtTableLocal          = 254, 255
	rtprotKernel, rtprotBoot           = 2, 3
	rtScopeUniverse, rtScopeLink       = 0, 253
	rtScopeHost                        = 254
	rtnUnicast, rtnLocal, rtnBroadcast = 1, 2, 3

	rtmgrpLink, rtmgrpIPv4Ifaddr, rtmgrpIPv4Route = 0x1, 0x10, 0x40
)

type netlinkSock struct {
	k      *Kernel
	net    *netNS
	proto  int
	portID uint32
	groups uint32
	q      []nlDgram // queued datagrams (one per reply or notification)
	held   int       // bytes in q
	opts   uint32    // bit: the option of this number is on
	filter []bpfInsn
	lost   bool // more than fits: the next recv says ENOBUFS
}

// nlDgram is one datagram and who sent it: the kernel (port 0, nobody) or,
// on the uevent sockets, a program.
type nlDgram struct {
	b     []byte
	port  uint32
	group uint32
	cred  ucred
}

// Options of a netlink socket (SOL_NETLINK).
const (
	nlOptPktinfo, nlOptBroadcastError, nlOptNoEnobufs = 3, 4, 5
	nlOptMemberships                                  = 9
	nlOptCapAck, nlOptExtAck, nlOptStrict             = 10, 11, 12

	nlmFCapped = 0x100
)

// nlNet is the kernel-side netlink state the stack does not keep.
type nlNet struct {
	socks    []*netlinkSock
	nextPort uint32
	wiphys   uint32 // Wi-Fi cards so far
}

func (k *Kernel) newNetlink(t *Thread, typ, proto int) (*netlinkSock, int64) {
	if typ != sockRaw && typ != sockDgram {
		return nil, -ESOCKTNOSUPPORT
	}
	if proto != netlinkRoute && proto != netlinkGeneric && proto != netlinkUevent {
		return nil, -EPROTONOSUPPORT // (no audit...)
	}
	n := &netlinkSock{k: k, net: t.netw(k), proto: proto}
	k.nl.socks = append(k.nl.socks, n)
	return n, 0
}

func (n *netlinkSock) autobind(pid int) {
	if n.portID != 0 {
		return
	}
	used := func(id uint32) bool {
		for _, o := range n.k.nl.socks {
			if o.portID == id && o.proto == n.proto && o.net == n.net {
				return true
			}
		}
		return false
	}
	if id := uint32(pid); !used(id) { // the first socket of a process gets its pid, as Linux
		n.portID = id
		return
	}
	for {
		n.k.nl.nextPort++
		if id := 0x80000000 | n.k.nl.nextPort; !used(id) {
			n.portID = id
			return
		}
	}
}

func (n *netlinkSock) sockaddr() []byte {
	b := make([]byte, 12)
	binary.LittleEndian.PutUint16(b, afNetlink)
	put32(b[4:], n.portID)
	put32(b[8:], n.groups)
	return b
}

func (n *netlinkSock) bind(t *Thread, a []byte) int64 {
	if len(a) < 12 || binary.LittleEndian.Uint16(a) != afNetlink {
		return -EINVAL
	}
	pid, groups := le32(a[4:]), le32(a[8:])
	if groups&^n.known() != 0 {
		return -EOPNOTSUPP // other multicast groups carry nothing here
	}
	if pid != 0 {
		if n.portID != 0 && n.portID != pid {
			return -EINVAL
		}
		for _, o := range n.k.nl.socks {
			if o != n && o.portID == pid && o.proto == n.proto {
				return -EADDRINUSE
			}
		}
		n.portID = pid
	} else {
		n.autobind(t.p.pid)
	}
	n.groups = groups
	return 0
}

// known are the multicast groups that there are, one bit each.
func (n *netlinkSock) known() uint32 {
	if n.proto == netlinkGeneric {
		return genlGroups
	}
	if n.proto == netlinkUevent {
		return ^uint32(0) // 1 is the kernel's; what the others carry is up to root's programs (udev)
	}
	return rtmgrpLink | rtmgrpIPv4Ifaddr | rtmgrpIPv4Route | rtmgrpIPv6Ifaddr | rtmgrpIPv6 | rtmgrpIPv4Rule | rtmgrpIPv6Rule | rtmgrpNDOpt
}

// member joins the group of this number, or leaves it.
func (n *netlinkSock) member(group uint32, in bool) int64 {
	if group < 1 || group > 32 || n.known()>>(group-1)&1 == 0 {
		return -EINVAL
	}
	if n.groups &^= 1 << (group - 1); in {
		n.groups |= 1 << (group - 1)
	}
	return 0
}

// put queues a datagram; one that is not read must not take all memory.
func (n *netlinkSock) put(d []byte) { n.accept(nlDgram{b: d, cred: ucred{set: true}}) }

func (n *netlinkSock) accept(d nlDgram) {
	if n.filter != nil {
		r := bpfRunOn(n.filter, nil, d.b)
		if r == 0 {
			return
		}
		d.b = d.b[:min(len(d.b), int(r))]
	}
	const most = 4 << 20
	if n.held+len(d.b) > most {
		n.lost = n.opts>>nlOptNoEnobufs&1 == 0
		return
	}
	n.held += len(d.b)
	n.q = append(n.q, d)
}

func (n *netlinkSock) setopt(name, v int) int64 {
	switch name {
	case nlOptPktinfo, nlOptBroadcastError, nlOptNoEnobufs, nlOptCapAck, nlOptExtAck, nlOptStrict:
		if n.opts &^= 1 << name; v != 0 {
			n.opts |= 1 << name
		}
		return 0
	}
	return -ENOPROTOOPT
}

func (n *netlinkSock) ready() uint32 {
	r := uint32(epollOut)
	if len(n.q) > 0 || n.lost {
		r |= epollIn
	}
	return r
}

func (n *netlinkSock) close() {
	s := n.k.nl.socks
	for i, o := range s {
		if o == n {
			n.k.nl.socks = append(s[:i], s[i+1:]...)
			break
		}
	}
	n.q = nil
}

func (n *netlinkSock) recv(k *Kernel, t *Thread, f *openFile, s *socket, size, flags int) ([]byte, []byte, int, int64) {
	ok, e := k.waitSock(t, f, flags&msgDontwait != 0, s.rcvtimeo, func() bool { return len(n.q) > 0 || n.lost })
	if !ok {
		return nil, nil, 0, e
	}
	if n.lost {
		n.lost = false
		return nil, nil, 0, -ENOBUFS
	}
	d := n.q[0]
	if flags&msgPeek == 0 {
		n.q = n.q[1:]
		n.held -= len(d.b)
	}
	from := make([]byte, 12) // the kernel: port 0
	binary.LittleEndian.PutUint16(from, afNetlink)
	put32(from[4:], d.port)
	put32(from[8:], d.group)
	t.scmFrom = scm{cred: d.cred}
	return d.b[:min(size, len(d.b))], from, len(d.b), 0
}

// send handles every request in b and queues the replies.
func (n *netlinkSock) send(t *Thread, b []byte, to []byte) int64 {
	var port, groups uint32
	if len(to) >= 12 {
		port, groups = le32(to[4:]), le32(to[8:])
	}
	if port != 0 || groups != 0 {
		return n.tell(t, b, port, groups)
	}
	if n.proto == netlinkUevent {
		n.autobind(t.p.pid)
		return int64(len(b)) // the kernel does not listen
	}
	n.autobind(t.p.pid)
	for off := 0; off+16 <= len(b); {
		l := int(le32(b[off:]))
		if l < 16 || off+l > len(b) {
			break
		}
		if n.proto == netlinkGeneric {
			n.k.genlRequest(t, n, b[off:off+l])
		} else {
			n.k.nlRequest(t, n, b[off:off+l])
		}
		off += (l + 3) &^ 3
	}
	n.k.anyChangedLocked()
	return int64(len(b))
}

// tell sends to other programs: to one by its port, to all in a group (as
// udev does with what it knows about a device).
func (n *netlinkSock) tell(t *Thread, b []byte, port, groups uint32) int64 {
	if !t.cred.capIn(n.net.owner, capNetAdmin) {
		return -EPERM
	}
	n.autobind(t.p.pid)
	d := nlDgram{b: slices.Clone(b), port: n.portID, cred: ucred{t.p.pid, t.cred.UID, t.cred.GID, true}}
	found := port == 0
	if groups != 0 {
		groups &= -groups // one group a message
	}
	for _, o := range n.k.nl.socks {
		if o == n || o.proto != n.proto || o.net != n.net {
			continue
		}
		if port != 0 && o.portID == port {
			o.accept(d)
			found = true
		} else if o.groups&groups != 0 {
			g := d
			g.group = groups
			o.accept(g)
		}
	}
	if !found {
		return -ECONNREFUSED
	}
	n.k.anyChangedLocked()
	return int64(len(b))
}

// --- message building ---

type nlMsg struct{ b []byte }

func newNlMsg(typ, flags uint16, seq, pid uint32, body []byte) *nlMsg {
	m := &nlMsg{b: make([]byte, 16, 256)}
	binary.LittleEndian.PutUint16(m.b[4:], typ)
	binary.LittleEndian.PutUint16(m.b[6:], flags)
	put32(m.b[8:], seq)
	put32(m.b[12:], pid)
	m.b = append(m.b, body...)
	m.align()
	return m
}

func (m *nlMsg) align() {
	for len(m.b)%4 != 0 {
		m.b = append(m.b, 0)
	}
}

func (m *nlMsg) attr(typ uint16, v []byte) {
	h := make([]byte, 4)
	binary.LittleEndian.PutUint16(h, uint16(4+len(v)))
	binary.LittleEndian.PutUint16(h[2:], typ)
	m.b = append(append(m.b, h...), v...)
	m.align()
}

func (m *nlMsg) attr32(typ uint16, v uint32) {
	var b [4]byte
	put32(b[:], v)
	m.attr(typ, b[:])
}

func (m *nlMsg) bytes() []byte {
	put32(m.b, uint32(len(m.b)))
	return m.b
}

func parseAttrs(b []byte) map[uint16][]byte {
	a := map[uint16][]byte{}
	for len(b) >= 4 {
		l := int(binary.LittleEndian.Uint16(b))
		if l < 4 || l > len(b) {
			break
		}
		a[binary.LittleEndian.Uint16(b[2:])&0x3fff] = b[4:l]
		b = b[min(len(b), (l+3)&^3):]
	}
	return a
}

func (k *Kernel) nlErr(n *netlinkSock, req []byte, errno int64) {
	body := make([]byte, 4, 20)
	put32(body, uint32(int32(errno)))
	flags := uint16(0)
	if errno != 0 && n.opts>>nlOptCapAck&1 == 0 {
		body = append(body, req...) // all of what was wrong
	} else {
		body = append(body, req[:16]...)
		if n.opts>>nlOptCapAck&1 != 0 || errno == 0 && len(req) == 16 {
			flags = nlmFCapped
		}
	}
	n.put(newNlMsg(nlmsgError, flags, le32(req[8:]), n.portID, body).bytes())
}

// --- the model ---

func (w *netNS) nlLinks() []int {
	l := []int{1}
	if w.nic {
		l = append(l, 2)
	}
	for _, d := range w.tuns {
		l = append(l, d.Index)
	}
	return l
}

func (w *netNS) nlLinkMsg(typ uint16, flags uint16, seq, pid uint32, idx int) []byte {
	if d := w.tunAt(idx); d != nil {
		return d.linkMsg(typ, flags, seq, pid)
	}
	_, _, _, up, loUp := w.Config()
	body := make([]byte, 16)
	var name string
	var iff uint32
	var hw []byte
	oper := byte(ifOperDown)
	if idx == 1 {
		name, iff, hw = "lo", iffLoopback, make([]byte, 6)
		binary.LittleEndian.PutUint16(body[2:], arphrdLoopback)
		if loUp {
			iff |= iffUp | iffRunning | iffLowerUp
			oper = ifOperUnknown
		}
	} else {
		name, iff, hw = "eth0", iffBroadcast|iffMulticast, w.MAC[:]
		binary.LittleEndian.PutUint16(body[2:], arphrdEther)
		if up {
			iff |= iffUp
			if w.Carrier() {
				iff |= iffRunning | iffLowerUp
				oper = ifOperUp
			}
		}
	}
	put32(body[4:], uint32(idx))
	put32(body[8:], iff)
	m := newNlMsg(typ, flags, seq, pid, body)
	m.attr(iflaIfname, append([]byte(name), 0))
	m.attr32(iflaTxqlen, 1000)
	m.attr(iflaOperstate, []byte{oper})
	m.attr(iflaLinkmode, []byte{0})
	m.attr32(iflaMtu, map[bool]uint32{true: 65536, false: 1500}[idx == 1])
	m.attr(iflaAddress, hw)
	if idx == 1 {
		m.attr(iflaBroadcast, make([]byte, 6))
	} else {
		m.attr(iflaBroadcast, []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff})
	}
	return m.bytes()
}

type nlAddr struct {
	idx    int
	ip     knet.IP
	prefix int
}

func (w *netNS) nlAddrs() []nlAddr {
	ip, mask, _, _, loUp := w.Config()
	var r []nlAddr
	if w.loAddr || loUp {
		r = append(r, nlAddr{1, knet.V4(127, 0, 0, 1), 8})
	}
	if w.nic && !ip.IsZero() {
		r = append(r, nlAddr{2, ip, maskLen(mask)})
	}
	return r
}

func maskLen(m knet.IP) int { return bits.OnesCount32(m.U32()) }

func lenMask(n int) knet.IP {
	if n == 0 {
		return knet.Any4
	}
	return knet.FromU32(^uint32(0) << (32 - n))
}

func (w *netNS) nlAddrMsg(typ, flags uint16, seq, pid uint32, a nlAddr) []byte {
	body := make([]byte, 8)
	body[0], body[1] = afInet, byte(a.prefix)
	body[2] = 0x80 // IFA_F_PERMANENT
	if a.idx == 1 {
		body[3] = rtScopeHost
	}
	put32(body[4:], uint32(a.idx))
	m := newNlMsg(typ, flags, seq, pid, body)
	m.attr(ifaAddress, a.ip.Bytes())
	m.attr(ifaLocal, a.ip.Bytes())
	if a.idx == 2 {
		bc := knet.FromU32(a.ip.U32() | ^lenMask(a.prefix).U32())
		m.attr(ifaBroadcast, bc.Bytes())
		m.attr(ifaLabel, []byte("eth0\x00"))
	} else {
		m.attr(ifaLabel, []byte("lo\x00"))
	}
	return m.bytes()
}

type nlRoute struct {
	dst     knet.IP
	dstLen  int
	gw      knet.IP
	src     knet.IP
	proto   byte
	scope   byte
	metric  uint32
	hasPrio bool
	oif     int
	table   uint32 // 0: main
	typ     byte   // 0: unicast
}

// cardRoutes4 are eth0's own.
func (w *netNS) cardRoutes4() []nlRoute {
	ip, mask, gw, up, _ := w.Config()
	if !w.nic || !up || ip.IsZero() {
		return nil
	}
	var r []nlRoute
	if !gw.IsZero() {
		r = append(r, nlRoute{gw: gw, proto: rtprotBoot, scope: rtScopeUniverse, metric: w.gwMetric, hasPrio: w.gwMetric != 0, oif: 2})
	}
	net := knet.FromU32(ip.U32() & mask.U32())
	r = append(r, nlRoute{dst: net, dstLen: maskLen(mask), src: ip, proto: rtprotKernel, scope: rtScopeLink, oif: 2})
	return r
}

func (w *netNS) nlRouteMsg(typ, flags uint16, seq, pid uint32, rt nlRoute) []byte {
	body := make([]byte, 12)
	body[0], body[1], body[4], body[5], body[6], body[7] = afInet, byte(rt.dstLen), rtTableMain, rt.proto, rt.scope, max(rt.typ, rtnUnicast)
	if rt.table == 0 {
		rt.table = rtTableMain
	}
	setTable(body, rt.table)
	m := newNlMsg(typ, flags, seq, pid, body)
	m.attr32(rtaTable, rt.table)
	if rt.dstLen > 0 {
		m.attr(rtaDst, rt.dst.Bytes())
	}
	if rt.hasPrio {
		m.attr32(rtaPriority, rt.metric)
	}
	if !rt.src.IsZero() {
		m.attr(rtaPrefsrc, rt.src.Bytes())
	}
	if !rt.gw.IsZero() {
		m.attr(rtaGateway, rt.gw.Bytes())
	}
	if rt.oif != 0 {
		m.attr32(rtaOif, uint32(rt.oif))
	}
	return m.bytes()
}

// nlNotify sends a change to the sockets in group.
func (w *netNS) nlNotify(group uint32, msg func(seq, pid uint32) []byte) {
	for _, s := range w.k.nl.socks {
		if s.net == w && s.proto == netlinkRoute && s.groups&group != 0 {
			s.put(msg(0, 0))
		}
	}
}

// --- requests ---

func (k *Kernel) nlRequest(t *Thread, n *netlinkSock, req []byte) {
	w := n.net
	typ := binary.LittleEndian.Uint16(req[4:])
	flags := binary.LittleEndian.Uint16(req[6:])
	seq := le32(req[8:])
	pid := n.portID
	body := req[16:]
	if flags&nlmFRequest == 0 || typ < 16 {
		return // not a request (or NOOP/DONE/ERROR from userspace): ignored, as Linux
	}
	dump := flags&nlmFDump == nlmFDump
	reply := func(msgs ...[]byte) {
		var d []byte
		for _, m := range msgs {
			d = append(d, m...)
		}
		if dump {
			done := newNlMsg(nlmsgDone, nlmFMulti, seq, pid, make([]byte, 4))
			d = append(d, done.bytes()...)
		}
		if len(d) > 0 {
			n.put(d)
		}
	}
	result := func(e int64) {
		if e != 0 || flags&nlmFAck != 0 {
			k.nlErr(n, req, e)
		}
	}
	switch typ {
	case rtmGetlink, rtmGetaddr, rtmGetroute, rtmGetrule:
	default:
		if !t.cred.capIn(w.owner, capNetAdmin) {
			result(-EPERM)
			return
		}
	}
	switch typ {
	case rtmGetlink:
		var msgs [][]byte
		if dump {
			for _, i := range w.nlLinks() {
				msgs = append(msgs, w.nlLinkMsg(rtmNewlink, nlmFMulti, seq, pid, i))
			}
			reply(msgs...)
			return
		}
		idx, e := w.nlLinkIndex(body)
		if e != 0 {
			result(e)
			return
		}
		reply(w.nlLinkMsg(rtmNewlink, 0, seq, pid, idx))
	case rtmGetaddr:
		if !dump {
			result(-EOPNOTSUPP)
			return
		}
		fam := byte(0)
		if len(body) > 0 {
			fam = body[0]
		}
		var msgs [][]byte
		if fam == 0 || fam == afInet {
			for _, a := range w.nlAddrs() {
				msgs = append(msgs, w.nlAddrMsg(rtmNewaddr, nlmFMulti, seq, pid, a))
			}
			msgs = append(msgs, w.tunAddrs(true, seq, pid)...)
		}
		if fam == 0 || fam == afInet6 {
			for _, a := range w.nlAddrs6() {
				msgs = append(msgs, nlAddr6Msg(rtmNewaddr, nlmFMulti, seq, pid, a))
			}
			msgs = append(msgs, w.tunAddrs(false, seq, pid)...)
		}
		reply(msgs...)
	case rtmGetroute:
		if !dump {
			result(-EOPNOTSUPP) // route lookups (ip route get) are not provided
			return
		}
		fam := byte(0)
		if len(body) > 0 {
			fam = body[0]
		}
		var msgs [][]byte
		if fam == 0 || fam == afInet {
			for _, r := range w.nlRoutes() {
				msgs = append(msgs, w.nlRouteMsg(rtmNewroute, nlmFMulti, seq, pid, r))
			}
		}
		if fam == 0 || fam == afInet6 {
			for _, r := range w.nlRoutes6() {
				msgs = append(msgs, nlRoute6Msg(rtmNewroute, nlmFMulti, seq, pid, r))
			}
			for _, r := range w.added6() {
				msgs = append(msgs, nlAdded6(rtmNewroute, nlmFMulti, seq, pid, r))
			}
		}
		reply(msgs...)
	case rtmGetrule:
		if !dump {
			result(-EOPNOTSUPP)
			return
		}
		fam := byte(0)
		if len(body) > 0 {
			fam = body[0]
		}
		reply(w.nlRules(fam, seq, pid)...)
	case rtmNewrule, rtmDelrule:
		result(w.nlRule(typ == rtmNewrule, flags, body))
	case rtmNewlink, rtmSetlink:
		result(w.nlSetLink(body))
	case rtmNewaddr, rtmDeladdr:
		result(w.nlChangeAddr(typ == rtmNewaddr, flags, body))
	case rtmNewroute, rtmDelroute:
		result(w.nlRoute(typ == rtmNewroute, flags, body))
	case rtmDellink:
		idx, e := w.nlLinkIndex(body)
		if d := w.tunAt(idx); e == 0 && d != nil {
			d.remove()
		} else if e == 0 {
			e = -EOPNOTSUPP
		}
		result(e)
	default:
		result(-EOPNOTSUPP)
	}
}

func (w *netNS) nlLinkIndex(body []byte) (int, int64) {
	if len(body) < 16 {
		return 0, -EINVAL
	}
	idx := int(int32(le32(body[4:])))
	if name, ok := parseAttrs(body[16:])[iflaIfname]; ok && idx == 0 {
		idx = w.ifIndex(string(trimNul(name)))
	}
	if w.ifName(idx) == "" {
		return 0, -ENODEV
	}
	return idx, 0
}

func trimNul(b []byte) []byte {
	for i, c := range b {
		if c == 0 {
			return b[:i]
		}
	}
	return b
}

// nlSetLink: "ip link set DEV up|down" (IFF_UP in ifi_change).
func (w *netNS) nlSetLink(body []byte) int64 {
	idx, e := w.nlLinkIndex(body)
	if e != 0 {
		return e
	}
	for typ, v := range parseAttrs(body[16:]) {
		switch typ {
		case iflaIfname:
			if string(trimNul(v)) != w.ifName(idx) {
				return -EOPNOTSUPP // renaming is not provided
			}
		case iflaMtu:
			if d := w.tunAt(idx); d != nil {
				if len(v) < 4 {
					return -EINVAL
				}
				if e := d.setMTU(int(int32(le32(v)))); e != 0 {
					return e
				}
				continue
			}
			if want := map[int]uint32{1: 65536, 2: 1500}[idx]; len(v) < 4 || le32(v) != want {
				return -EOPNOTSUPP // fixed MTU
			}
		default:
			return -EOPNOTSUPP
		}
	}
	change, iff := le32(body[12:]), le32(body[8:])
	if change == 0 {
		change = ^uint32(0) // 0 means "all flags given" (old semantics)
	}
	if d := w.tunAt(idx); d != nil {
		return d.setFlags(iff&change | d.iff()&^change)
	}
	if change&^iffUp != 0 && change != ^uint32(0) {
		return -EOPNOTSUPP // promiscuous, multicast... flags are not settable
	}
	if change&iffUp == 0 {
		return 0
	}
	on := iff&iffUp != 0
	if idx == 1 {
		_, _, _, _, was := w.Config()
		w.SetLoopback(on)
		if on {
			w.loAddr = true // Linux gives lo 127.0.0.1 when it comes up
		}
		if was != on {
			w.nlNotify(rtmgrpLink, func(s, p uint32) []byte { return w.nlLinkMsg(rtmNewlink, 0, s, p, 1) })
		}
		return 0
	}
	_, _, _, was, _ := w.Config()
	w.SetUp(on)
	if was != on {
		w.nlNotify(rtmgrpLink, func(s, p uint32) []byte { return w.nlLinkMsg(rtmNewlink, 0, s, p, 2) })
	}
	return 0
}

func (w *netNS) nlChangeAddr(add bool, flags uint16, body []byte) int64 {
	if len(body) < 8 {
		return -EINVAL
	}
	if d := w.tunAt(int(le32(body[4:]))); d != nil {
		return d.nlAddr(add, flags, body)
	}
	if body[0] == afInet6 {
		return w.nlChangeAddr6(add, flags, body)
	}
	if body[0] != afInet {
		return -EAFNOSUPPORT
	}
	prefix, idx := int(body[1]), int(le32(body[4:]))
	at := parseAttrs(body[8:])
	raw := at[ifaLocal]
	if raw == nil {
		raw = at[ifaAddress]
	}
	if len(raw) != 4 || prefix > 32 {
		return -EINVAL
	}
	ip := knet.From4(raw)
	for typ := range at {
		if typ != ifaLocal && typ != ifaAddress && typ != ifaBroadcast && typ != ifaLabel && typ != 8 /* IFA_FLAGS */ && typ != 6 /* IFA_CACHEINFO */ {
			return -EOPNOTSUPP
		}
	}
	cur, mask, _, _, _ := w.Config()
	switch {
	case idx == 1:
		if ip != knet.V4(127, 0, 0, 1) || prefix != 8 {
			return -EOPNOTSUPP // lo carries 127.0.0.1/8 only
		}
		if add {
			if w.loAddr && flags&nlmFExcl != 0 {
				return -EEXIST
			}
			w.loAddr = true
		} else {
			if !w.loAddr {
				return -EADDRNOTAVAIL
			}
			w.loAddr = false
		}
		w.nlNotify(rtmgrpIPv4Ifaddr, func(s, p uint32) []byte {
			return w.nlAddrMsg(map[bool]uint16{true: rtmNewaddr, false: rtmDeladdr}[add], 0, s, p, nlAddr{1, ip, 8})
		})
		return 0
	case idx == 2 && w.nic:
	default:
		return -ENODEV
	}
	if add {
		if !cur.IsZero() {
			if cur == ip && maskLen(mask) == prefix {
				if flags&nlmFExcl != 0 {
					return -EEXIST
				}
				return 0
			}
			return -EOPNOTSUPP // one IPv4 address per interface here
		}
		if prefix == 0 {
			prefix = 32
		}
		w.SetAddr(ip, lenMask(prefix))
	} else {
		if cur.IsZero() || cur != ip {
			return -EADDRNOTAVAIL
		}
		w.SetAddr(knet.Any4, knet.Any4)
		w.SetGateway(knet.Any4) // its routes go with it, as Linux
	}
	w.nlNotify(rtmgrpIPv4Ifaddr, func(s, p uint32) []byte {
		return w.nlAddrMsg(map[bool]uint16{true: rtmNewaddr, false: rtmDeladdr}[add], 0, s, p, nlAddr{2, ip, prefix})
	})
	return 0
}

func (w *netNS) nlChangeRoute(add bool, flags uint16, body []byte) int64 {
	if len(body) < 12 {
		return -EINVAL
	}
	if body[0] != afInet {
		return -EAFNOSUPPORT
	}
	dstLen, table := int(body[1]), body[4]
	at := parseAttrs(body[12:])
	if t, ok := at[rtaTable]; ok && len(t) >= 4 {
		table = byte(le32(t))
	}
	if table != rtTableMain && table != 0 {
		return -EOPNOTSUPP // the main table only
	}
	if o, ok := at[rtaOif]; ok && (len(o) < 4 || le32(o) != 2) {
		return -EOPNOTSUPP
	}
	ip, mask, gw, _, _ := w.Config()
	if dstLen != 0 {
		// The connected subnet exists while eth0 has its address.
		d := at[rtaDst]
		if len(d) != 4 || ip.IsZero() || dstLen != maskLen(mask) || at[rtaGateway] != nil {
			return -EOPNOTSUPP // other routes are not provided
		}
		if knet.From4(d).U32() != ip.U32()&mask.U32() {
			return -EOPNOTSUPP
		}
		if add {
			return -EEXIST
		}
		return -EOPNOTSUPP // removed with the address (ip addr del)
	}
	if add {
		g := at[rtaGateway]
		if len(g) != 4 {
			return -EOPNOTSUPP // a default route needs a gateway on eth0
		}
		if !gw.IsZero() {
			if flags&nlmFExcl != 0 || flags&nlmFReplace == 0 {
				return -EEXIST
			}
		}
		if ip.IsZero() {
			return -ENETUNREACH // the gateway is not on a connected subnet
		}
		nw := knet.From4(g)
		if !knet.SameNet4(nw, ip, mask) {
			return -ENETUNREACH
		}
		w.gwMetric = 0
		if p := at[rtaPriority]; len(p) >= 4 {
			w.gwMetric = le32(p)
		}
		w.SetMetric(w.gwMetric)
		w.SetGateway(nw)
	} else {
		if gw.IsZero() {
			return -ESRCH
		}
		if g := at[rtaGateway]; len(g) == 4 && knet.From4(g) != gw {
			return -ESRCH
		}
		w.SetGateway(knet.Any4)
	}
	r := nlRoute{gw: gw, proto: rtprotBoot, metric: w.gwMetric, hasPrio: w.gwMetric != 0, oif: 2}
	if add {
		r.gw = knet.From4(at[rtaGateway]) // checked above: 4 bytes
	}
	w.nlNotify(rtmgrpIPv4Route, func(s, p uint32) []byte {
		return w.nlRouteMsg(map[bool]uint16{true: rtmNewroute, false: rtmDelroute}[add], 0, s, p, r)
	})
	return 0
}
