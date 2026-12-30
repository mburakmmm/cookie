// Package net is Cookie's network stack (M06, ADR-0007; IPv6 M07R):
// Ethernet, ARP, IPv4 and IPv6, ICMP and ICMPv6 echo,
// IPv6 neighbor discovery and stateless autoconfiguration, UDP and TCP
// over both, plus loopback. It
// is ordinary Go with one mutex; the Linux socket layer (kernel/linux)
// drives it with non-blocking calls and waits on Changed for readiness.
// The link is any frame sender (virtio-net); frames come in via Input.
// Interfaces without a card, and the choice of the way: tun.go.
package net

import (
	"encoding/binary"
	"errors"
	"math/bits"
	"math/rand/v2"
	"sync"
	"time"
)

// Errors mapped to errno by the socket layer.
var (
	ErrWouldBlock   = errors.New("EAGAIN")
	ErrInProgress   = errors.New("EINPROGRESS")
	ErrConnRefused  = errors.New("ECONNREFUSED")
	ErrConnReset    = errors.New("ECONNRESET")
	ErrTimedOut     = errors.New("ETIMEDOUT")
	ErrHostUnreach  = errors.New("EHOSTUNREACH")
	ErrNetUnreach   = errors.New("ENETUNREACH")
	ErrAddrInUse    = errors.New("EADDRINUSE")
	ErrAddrNotAvail = errors.New("EADDRNOTAVAIL")
	ErrNotConn      = errors.New("ENOTCONN")
	ErrDestAddrReq  = errors.New("EDESTADDRREQ")
	ErrIsConn       = errors.New("EISCONN")
	ErrPipe         = errors.New("EPIPE")
	ErrInval        = errors.New("EINVAL")
	ErrMsgSize      = errors.New("EMSGSIZE")
	ErrNoProto      = errors.New("ENOPROTOOPT")
	ErrNoBufs       = errors.New("ENOBUFS")
	ErrAlready      = errors.New("EALREADY")
)

// ErrBusy is a link's answer when it has taken a frame, but its queue is
// getting full. It calls Room once there is room again: until then TCP waits,
// and leaves the rest of the queue to others.
var ErrBusy = errors.New("the link's queue is nearly full")

// Link sends Ethernet frames.
type Link interface {
	Send(frame []byte) error
}

const (
	ethARP, ethIPv4, ethIPv6 = 0x0806, 0x0800, 0x86dd
	protoICMP, protoTCP      = 1, 6
	protoUDP                 = 17
	ephemeralLo, ephemeralHi = 32768, 60999
	mtu                      = 1500
	arpRetry                 = time.Second
	arpTries                 = 3
)

// Stack is one network stack instance.
type Stack struct {
	icmpLeft float64 // unreachable: how many may go now
	icmpAt   time.Time

	mu      sync.Mutex
	link    Link
	MAC     [6]byte
	ip      IP
	mask    IP
	gw      IP
	up      bool
	off     bool // no carrier
	loUp    bool
	arp     neighbors
	arpWait map[IP]*arpPending
	udp     map[uint16][]*UDPConn
	tcp     map[tcpKey]*TCPConn
	listen  map[uint16][]*TCPConn
	binds   map[uint16][]*TCPConn // what bind(2) gave away
	nextEph uint16
	loopq   [][]byte
	busy    bool          // the link has just answered ErrBusy
	blocked []*TCPConn    // they wait for Room
	batch   bool          // between Begin and End
	ackDue  []*TCPConn    // they owe an acknowledgement at its end
	quiet   bool          // (mu) the call found nothing to do: unlock announces nothing
	packet  []*PacketConn // AF_PACKET sockets (packet.go)
	raw     []*RawConn    // SOCK_RAW sockets (raw.go)
	changed chan struct{}
	done    chan struct{}
	v6      v6state // IPv6 addresses, neighbors, router (ipv6.go)

	frags    map[fragKey]*frags // frag.go
	fragUsed int
	exc      map[IP]*exception // neigh.go

	tuns     []*Tun // tun.go
	rules    []Rule // nil: the usual ones
	routes   []Route
	gwMetric uint32
	lastIf   int
	in       int // (mu) the interface that the packet at hand came through

	// DropEvery drops every n-th outbound TCP segment (test hook for
	// retransmission; 0 = never).
	DropEvery int
	tcpOut    int

	Stats Stats
}

// Stats counts packets for the kernel's reports.
type Stats struct {
	RxFrames, TxFrames, RxDropped, BadChecksum, ARPRequests uint64
	TCPRetransmits, TCPResets, Dropped                      uint64
	RxBytes, TxBytes, LoPackets, LoBytes                    uint64
}

type arpPending struct {
	frames [][]byte // IPv4 packets waiting for the MAC
	tries  int
	conns  []*TCPConn
	since  time.Time
}

// New creates a stack on link (nil: loopback only).
func New(link Link, mac [6]byte) *Stack {
	s := &Stack{link: link, MAC: mac, arp: neighbors{}, arpWait: map[IP]*arpPending{}, frags: map[fragKey]*frags{}, exc: map[IP]*exception{},
		udp: map[uint16][]*UDPConn{}, tcp: map[tcpKey]*TCPConn{}, listen: map[uint16][]*TCPConn{}, binds: map[uint16][]*TCPConn{},
		changed: make(chan struct{}, 1), done: make(chan struct{}), nextEph: ephemeralLo}
	s.v6.init()
	go s.timers()
	return s
}

// Changed delivers a value whenever socket readiness may have changed.
func (s *Stack) Changed() <-chan struct{} { return s.changed }

// Close ends a stack that nothing uses any more (once).
func (s *Stack) Close() { close(s.done) }

// Done is closed with it.
func (s *Stack) Done() <-chan struct{} { return s.done }

func (s *Stack) notify() {
	select {
	case s.changed <- struct{}{}:
	default:
	}
}

// Configure sets the interface address (ifconfig/route ioctls).
func (s *Stack) Configure(ip, mask, gw IP, up bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !ip.IsZero() || !up {
		s.ip = ip
	}
	if !mask.IsZero() {
		s.mask = mask
	}
	if !gw.IsZero() {
		s.gw = gw
	}
	s.setUpLocked(up)
}

// SetLink puts the stack on another card, or takes it away (nil). The
// interface is down then and has no address; connections stay, and end as
// those whose packets are lost.
func (s *Stack) SetLink(link Link, mac [6]byte) {
	s.mu.Lock()
	defer s.unlock()
	s.setUpLocked(false)
	s.ip, s.mask, s.gw = Any4, Any4, Any4
	s.arp, s.arpWait, s.exc = neighbors{}, map[IP]*arpPending{}, map[IP]*exception{}
	s.link, s.MAC, s.off = link, mac, false
}

// SetCarrier says whether the cable is plugged in: without it nothing is sent.
// When it is again, IPv6 begins anew.
func (s *Stack) SetCarrier(on bool) {
	s.mu.Lock()
	defer s.unlock()
	was := s.off
	if s.off = !on; was && on {
		s.another()
	}
}

// Carrier: the cable is plugged in.
func (s *Stack) Carrier() bool { s.mu.Lock(); defer s.mu.Unlock(); return !s.off }

// SetLoopback brings lo up or down.
func (s *Stack) SetLoopback(up bool) { s.mu.Lock(); s.loUp = up; s.mu.Unlock() }

// Config returns the interface configuration.
func (s *Stack) Config() (ip, mask, gw IP, up, loUp bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ip, s.mask, s.gw, s.up, s.loUp
}

func checksum(b []byte, sum uint32) uint16 {
	if len(b) >= 32 { // 8 bytes at a time: ones' complement sums fold
		var t, c uint64
		for len(b) >= 32 {
			t, c = bits.Add64(t, binary.BigEndian.Uint64(b), c)
			t, c = bits.Add64(t, binary.BigEndian.Uint64(b[8:]), c)
			t, c = bits.Add64(t, binary.BigEndian.Uint64(b[16:]), c)
			t, c = bits.Add64(t, binary.BigEndian.Uint64(b[24:]), c)
			b = b[32:]
		}
		t = t>>32 + t&0xffffffff + c
		t = t>>16 + t&0xffff
		t = t>>16 + t&0xffff
		sum += uint32(t>>16 + t&0xffff)
	}
	for len(b) >= 2 {
		sum += uint32(binary.BigEndian.Uint16(b))
		b = b[2:]
	}
	if len(b) == 1 {
		sum += uint32(b[0]) << 8
	}
	for sum>>16 != 0 {
		sum = sum&0xffff + sum>>16
	}
	return ^uint16(sum)
}

// pseudo is the checksum of the TCP/UDP/ICMPv6 pseudo-header (RFC 768 /
// RFC 8200 8.1) for a segment of n bytes.
func pseudo(src, dst IP, proto byte, n int) uint32 {
	var sum uint32
	add := func(b []byte) {
		for i := 0; i < len(b); i += 2 {
			sum += uint32(binary.BigEndian.Uint16(b[i:]))
		}
	}
	if src.Is4() && dst.Is4() {
		add(src.b[12:])
		add(dst.b[12:])
	} else {
		add(src.b[:])
		add(dst.b[:])
		sum += uint32(n) >> 16
	}
	return sum + uint32(proto) + uint32(n)&0xffff
}

// local reports whether dst is one of our addresses.
func (s *Stack) local(dst IP) bool {
	if !dst.Is4() {
		return s.local6(dst)
	}
	return dst.IsLoopback() && s.loUp || s.up && dst == s.ip && !s.ip.IsZero() || s.localTun(dst)
}

// srcFor picks the source address for dst; an error: no route.
func (s *Stack) srcFor(dst IP, w Way) (IP, error) {
	switch {
	case dst == Loopback6:
		return dst, s.lo()
	case dst.Is4() && dst.IsLoopback():
		return V4(127, 0, 0, 1), s.lo()
	case s.local(dst):
		return dst, nil
	}
	p, e := s.route(dst, w)
	if e != nil {
		if dst.Is4() {
			return Any4, e
		}
		return Any6, e
	}
	return p.src, nil
}

func (s *Stack) lo() error {
	if !s.loUp {
		return ErrNetUnreach
	}
	return nil
}

// Input processes one received Ethernet frame (from the driver).
func (s *Stack) Input(frame []byte) {
	s.mu.Lock()
	defer s.unlock()
	s.in = IfCard
	s.Stats.RxFrames++
	s.Stats.RxBytes += uint64(len(frame))
	if len(frame) < 14 {
		s.Stats.RxDropped++
		return
	}
	dst := frame[0:6]
	if !(isBroadcast(dst) || [6]byte(dst) == s.MAC || dst[0] == 0x33 && dst[1] == 0x33) { // 33:33: IPv6 multicast
		return
	}
	if len(s.packet) > 0 {
		s.packetInput(frame)
	}
	switch binary.BigEndian.Uint16(frame[12:]) {
	case ethARP:
		s.arpInput(frame[14:], frame[:6])
	case ethIPv4:
		s.ipInput(append([]byte(nil), frame[14:]...))
	case ethIPv6:
		s.ip6Input(append([]byte(nil), frame[14:]...), frame[6:12])
	}
}

// unlock delivers queued loopback packets, then releases the lock and
// announces the change, unless the holder found nothing to do (quiet): a
// blocked reader calls Read again at every announcement, so announcing its
// own empty Read would wake it for ever.
func (s *Stack) unlock() {
	quiet := s.quiet && len(s.loopq) == 0
	s.quiet, s.in = false, IfLo
	for len(s.loopq) > 0 {
		p := s.loopq[0]
		s.loopq = s.loopq[1:]
		s.Stats.LoPackets++
		s.Stats.LoBytes += uint64(len(p))
		if p[0]>>4 == 6 {
			s.ip6Input(p, s.MAC[:])
		} else {
			s.ipInput(p)
		}
	}
	s.mu.Unlock()
	if !quiet {
		s.notify()
	}
}

func isBroadcast(m []byte) bool {
	return m[0] == 0xff && m[1] == 0xff && m[2] == 0xff && m[3] == 0xff && m[4] == 0xff && m[5] == 0xff
}

func (s *Stack) arpInput(p, mac []byte) {
	if len(p) < 28 || binary.BigEndian.Uint16(p[0:]) != 1 || binary.BigEndian.Uint16(p[2:]) != ethIPv4 || p[4] != 6 || p[5] != 4 {
		return
	}
	op := binary.BigEndian.Uint16(p[6:])
	var smac [6]byte
	copy(smac[:], p[8:14])
	sip, tip := From4(p[14:18]), From4(p[24:28])
	if !s.up || s.ip.IsZero() {
		return
	}
	if !sip.IsZero() {
		// Who asks for others is not noted, or one stranger could fill the table.
		if s.arp[sip] != nil || s.arpWait[sip] != nil || tip == s.ip {
			s.arp.set(sip, smac, op == 2 && tip == s.ip && [6]byte(mac) == s.MAC, reachTime)
		}
		if w := s.arpWait[sip]; w != nil {
			delete(s.arpWait, sip)
			for _, f := range w.frames {
				s.sendEth(smac, ethIPv4, f)
			}
		}
	}
	if op == 1 && tip == s.ip { // request for us: reply
		r := make([]byte, 28)
		copy(r, p[:6])
		binary.BigEndian.PutUint16(r[6:], 2)
		ours, theirs := s.ip.As4(), sip.As4()
		copy(r[8:], s.MAC[:])
		copy(r[14:], ours[:])
		copy(r[18:], smac[:])
		copy(r[24:], theirs[:])
		s.sendEth(smac, ethARP, r)
	}
}

func (s *Stack) sendEth(dst [6]byte, typ uint16, payload []byte) {
	if s.link == nil || s.off {
		return
	}
	f := make([]byte, 14+len(payload))
	copy(f, dst[:])
	copy(f[6:], s.MAC[:])
	binary.BigEndian.PutUint16(f[12:], typ)
	copy(f[14:], payload)
	s.transmit(f)
}

func (s *Stack) transmit(f []byte) {
	err := s.link.Send(f)
	if errors.Is(err, ErrBusy) {
		s.busy = true
	} else if err != nil {
		return
	}
	s.Stats.TxFrames++
	s.Stats.TxBytes += uint64(len(f))
}

// Room says that the link's queue, which was nearly full, has room again.
func (s *Stack) Room() {
	s.mu.Lock()
	defer s.unlock()
	l := s.blocked
	s.blocked = nil
	for _, c := range l {
		c.blocked = false
	}
	for _, c := range l {
		c.output()
	}
}

// Begin says that several frames come at once, until End: one
// acknowledgement for all of them is enough.
func (s *Stack) Begin() { s.mu.Lock(); s.batch = true; s.mu.Unlock() }

// End is the end of what Begin began.
func (s *Stack) End() {
	s.mu.Lock()
	defer s.unlock()
	s.batch = false
	s.quiet = len(s.ackDue) == 0
	for _, c := range s.ackDue {
		if c.owes > 0 && c.state != stClosed {
			c.send(c.sndNxt, tcpACK, nil, false)
		}
		c.owes = 0
	}
	s.ackDue = s.ackDue[:0]
}

func (s *Stack) arpRequest(ip IP) { s.arpTo(ip, [6]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff}) }

// ipOutput sends an IPv4 or IPv6 packet (header built here); conn is told
// when the next hop cannot be resolved.
func (s *Stack) ipOutput(src, dst IP, proto byte, payload []byte, conn *TCPConn, w Way) error {
	if !dst.Is4() {
		return s.ip6Output(src, dst, proto, payload, conn, 0, w)
	}
	p := ip4Packet(src, dst, proto, 64, 0, payload)
	if w.NoDF {
		mayCut(p)
	}
	return s.ip4Send(p, dst, conn, w)
}

// ip4Reply answers an ICMP message with its own type of service.
func (s *Stack) ip4Reply(src, dst IP, tos byte, m []byte) {
	s.ip4Send(mayCut(ip4Packet(src, dst, protoICMP, 64, tos, m)), dst, nil, Way{})
}

// mayCut lets routers cut the packet, which then has a number.
func mayCut(p []byte) []byte {
	binary.BigEndian.PutUint16(p[4:], uint16(rand.Uint32()))
	p[6], p[7], p[10], p[11] = 0, 0, 0, 0
	binary.BigEndian.PutUint16(p[10:], checksum(p[:20], 0))
	return p
}

// ip4Packet puts an IPv4 header before payload.
func ip4Packet(src, dst IP, proto, ttl, tos byte, payload []byte) []byte {
	p := make([]byte, 20+len(payload))
	p[0], p[1] = 0x45, tos
	binary.BigEndian.PutUint16(p[2:], uint16(len(p)))
	binary.BigEndian.PutUint16(p[6:], 0x4000) // DF: never in fragments, so the ID says nothing (RFC 6864)
	p[8], p[9] = ttl, proto
	s4, d4 := src.As4(), dst.As4()
	copy(p[12:], s4[:])
	copy(p[16:], d4[:])
	binary.BigEndian.PutUint16(p[10:], checksum(p[:20], 0))
	copy(p[20:], payload)
	return p
}

// ip4Send sends a complete IPv4 packet towards dst.
func (s *Stack) ip4Send(p []byte, dst IP, conn *TCPConn, by Way) error {
	if s.local(dst) {
		s.loopq = append(s.loopq, p)
		return nil
	}
	by.src = From4(p[12:])
	way, e := s.route(dst, by)
	if e != nil {
		return e
	}
	most := mtu
	if way.tun != nil {
		most = way.tun.mtu
	}
	if x := s.exception(dst); x != nil && x.mtu > 0 {
		most = min(most, x.mtu)
	}
	l := [][]byte{p}
	if len(p) > most && p[0] == 0x45 {
		l = split4(p, most)
	}
	if way.tun != nil {
		for _, p := range l {
			e = errors.Join(e, way.tun.send(p))
		}
		return e
	}
	hop := way.hop
	if dst == bcast4 || dst.u32() == s.ip.u32()|^s.mask.u32() {
		for _, p := range l {
			s.sendEth([6]byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff}, ethIPv4, p)
		}
		return nil
	}
	if n := s.arp.out(hop); n != nil {
		if conn != nil {
			conn.near = n
		}
		for _, p := range l {
			s.sendEth(n.mac, ethIPv4, p)
		}
		return nil
	}
	w := s.arpWait[hop]
	if w == nil {
		w = &arpPending{since: time.Now()}
		s.arpWait[hop] = w
		s.arpRequest(hop)
		w.tries = 1
	}
	for _, p := range l {
		w.wait(p, nil)
	}
	if conn != nil {
		w.conns = append(w.conns, conn)
	}
	return nil
}

func (s *Stack) ipInput(p []byte) {
	if len(p) < 20 || p[0]>>4 != 4 {
		s.Stats.RxDropped++
		return
	}
	ihl := int(p[0]&0xf) * 4
	total := int(binary.BigEndian.Uint16(p[2:]))
	if ihl < 20 || total < ihl || total > len(p) {
		s.Stats.RxDropped++
		return
	}
	if checksum(p[:ihl], 0) != 0 {
		s.Stats.BadChecksum++
		return
	}
	src, dst := From4(p[12:16]), From4(p[16:20])
	if !s.local(dst) && dst != bcast4 {
		return
	}
	if fo := binary.BigEndian.Uint16(p[6:]); fo&0x3fff != 0 { // more, or not the first
		if p = s.frag4(p, ihl, total); p == nil {
			return
		}
		ihl, total = int(p[0]&15)*4, len(p)
	}
	body := p[ihl:total]
	if len(s.raw) > 0 {
		s.rawInput(src, dst, p[9], p[8], p[:total], body)
	}
	switch p[9] {
	case protoICMP:
		s.icmpInput(src, dst, p[1], body)
	case protoUDP:
		s.udpInput(src, dst, body, p[:total])
	case protoTCP:
		s.tcpInput(src, dst, body)
	default:
		if dst != bcast4 && !s.hasRaw(p[9], false) {
			s.complain(src, dst, p[:total], 3, 2, 0) // protocol unreachable
		}
	}
}

func (s *Stack) icmpInput(src, dst IP, tos byte, b []byte) {
	if len(b) < 8 || checksum(b, 0) != 0 {
		return
	}
	if h := 8 + int(b[min(8, len(b)-1)]&15)*4; b[0] == 3 && len(b) >= 36 && b[8]>>4 == 4 && h >= 28 && len(b) >= h+8 {
		from, to := From4(b[20:24]), From4(b[24:28])
		switch {
		case b[1] == 4: // too long to be sent on (RFC 1191; 0: an old router that does not say how long)
			s.tooBig(from, to, b[17], b[h:], int(binary.BigEndian.Uint16(b[6:])))
		case b[17] == protoTCP:
			e := map[byte]error{0: ErrNetUnreach, 2: ErrNoProto, 3: ErrConnRefused, 6: ErrNetUnreach, 9: ErrNetUnreach, 11: ErrNetUnreach}[b[1]]
			if e == nil {
				e = ErrHostUnreach
			}
			s.tcpGone(from, to, b[h:], e)
		case b[1] == 3 && b[17] == protoUDP:
			s.portGone(from, to, binary.BigEndian.Uint16(b[h:]), binary.BigEndian.Uint16(b[h+2:]))
		}
	}
	if b[0] == 8 && dst != bcast4 { // echo request -> reply (none to a broadcast, as Linux)
		r := append([]byte(nil), b...)
		r[0] = 0
		r[2], r[3] = 0, 0
		binary.BigEndian.PutUint16(r[2:], checksum(r, 0))
		s.ip4Reply(dst, src, tos, r)
	}
}

// ephemeral returns a free local port for proto (udp or tcp).
func (s *Stack) ephemeral(used func(uint16) bool) (uint16, error) {
	for i := 0; i < ephemeralHi-ephemeralLo+1; i++ {
		p := s.nextEph
		s.nextEph++
		if s.nextEph > ephemeralHi {
			s.nextEph = ephemeralLo
		}
		if !used(p) {
			return p, nil
		}
	}
	return 0, ErrAddrInUse
}

// timers drives ARP retries, TCP retransmission, persist and TIME_WAIT.
func (s *Stack) timers() {
	for {
		select {
		case <-s.done:
			return
		case <-time.After(50 * time.Millisecond):
		}
		s.mu.Lock()
		now := time.Now()
		for ip, w := range s.arpWait {
			if now.Sub(w.since) < time.Duration(w.tries)*arpRetry {
				continue
			}
			if w.tries >= arpTries {
				delete(s.arpWait, ip)
				for _, c := range w.conns {
					c.fail(ErrHostUnreach)
				}
				continue
			}
			w.tries++
			s.arpRequest(ip)
		}
		s.arp.tick(now, arpRetry, s.arpAsk, func(IP) {})
		s.oldFrags(now)
		s.v6.tick(s, now)
		for _, c := range s.tcp {
			c.tick(now)
		}
		s.unlock()
	}
}

// Counts reports the live connections (resource accounting): TCP
// connections in any state (TIME_WAIT included), UDP, and packet and raw
// sockets.
func (s *Stack) Counts() (tcp, udp, packet int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, l := range s.udp {
		udp += len(l)
	}
	return len(s.tcp), udp, len(s.packet) + len(s.raw)
}
