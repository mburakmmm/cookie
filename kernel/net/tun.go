package net

import (
	"encoding/binary"
	"errors"
	"slices"
	"time"
)

// Interfaces without a card, and routes.
//
// The stack has lo (1), the card (2: the fields of Stack, with ARP and
// neighbor discovery) and any number of Tuns (from 3 on). What it sends
// through a Tun waits in a queue until a program takes it, and what the
// program gives arrives as if from a wire: whole IP packets, no neighbors.
// Which interface a packet takes is the longest prefix, then the smallest
// metric, among the card's own routes (its subnet, its router) and Stack.routes.

const (
	IfLo, IfCard = 1, 2
	tunQueue     = 500 // packets (Linux's txqueuelen of a tun)

	MinMTU, MaxTunMTU = 68, 65535
)

var (
	ErrExist   = errors.New("EEXIST")
	ErrNoRoute = errors.New("ESRCH")
	ErrNetDown = errors.New("ENETDOWN")
	ErrNoDev   = errors.New("ENODEV")
	ErrIO      = errors.New("EIO")
)

// Tun is one such interface.
type Tun struct {
	s       *Stack
	Index   int
	name    string
	mtu     int
	up, off bool // off: nobody is there to take the packets
	addrs   []IfAddr
	q       [][]byte
	c       Counters
	txDrop  uint64
	gone    bool
}

// IfAddr is an address of a Tun.
type IfAddr struct {
	IP, Peer IP // Peer: the other end (IP itself: none)
	Plen     int
	Flags    uint32
	Created  time.Time
	here     bool // the machine takes what is for it
}

// Route is a route that is not the card's own.
type Route struct {
	Dst     IP
	Plen    int
	Gw, Src IP // zero: none
	Ifindex int
	Metric  uint32
	Proto   byte
	Scope   byte
	Type    byte   // RouteUnicast...; 0 is that too
	Table   uint32 // 0: TableMain
}

func (r *Route) v4() bool { return r.Dst.Is4() }

func (r *Route) contains(a IP) bool {
	if r.v4() != a.Is4() {
		return false
	}
	if r.v4() {
		return sameprefix(a, r.Dst, 96+r.Plen)
	}
	return sameprefix(a, r.Dst, r.Plen)
}

// Prefix is a with the bits after the first n gone.
func Prefix(a IP, n int) IP {
	if a.Is4() {
		n += 96
	}
	for i := range a.b {
		switch left := n - i*8; {
		case left <= 0:
			a.b[i] = 0
		case left < 8:
			a.b[i] &= 0xff << (8 - left)
		}
	}
	return a
}

// path is the way of a packet: into tun, or (nil) by the card to hop.
type path struct {
	tun      *Tun
	hop, src IP
}

// lookup finds the way to dst, which is not local, in one table, and the
// length of the route's prefix.
func (s *Stack) lookup(dst IP, w Way, table uint32) (p path, n int, err error) {
	dev := w.Dev
	best, metric := -1, uint32(0)
	kind := byte(RouteUnicast)
	try := func(plen int, m uint32, q path) {
		if plen > best || plen == best && m < metric {
			best, metric, p, kind = plen, m, q, RouteUnicast
		}
	}
	if table == TableMain && s.up && (dev == 0 || dev == IfCard) {
		if dst.Is4() {
			if !s.ip.IsZero() {
				e := path{hop: dst, src: s.ip}
				if dst == bcast4 {
					try(33, 0, e)
				} else if SameNet4(dst, s.ip, s.mask) {
					try(maskBits(s.mask), 0, e)
				}
				if !s.gw.IsZero() {
					e.hop = s.gw
					try(0, s.gwMetric, e)
				}
			}
		} else {
			v := &s.v6
			if dst.isLinkLocal6() || dst.isMulticast6() {
				try(64, 256, path{hop: dst})
			}
			for _, x := range v.prefixes {
				if sameprefix(dst, x.ip, x.plen) {
					try(x.plen, 256, path{hop: dst})
				}
			}
			if len(v.routers) > 0 {
				try(0, 1024, path{hop: v.router(time.Now())})
			}
		}
	}
	for i := range s.routes {
		r := &s.routes[i]
		if r.Table != table || !r.contains(dst) {
			continue
		}
		if r.Type > RouteUnicast {
			if r.Plen > best || r.Plen == best && r.Metric < metric {
				best, metric, p, kind = r.Plen, r.Metric, path{}, r.Type
			}
			continue
		}
		if dev != 0 && dev != r.Ifindex {
			continue
		}
		q := path{hop: dst, src: r.Src}
		if !r.Gw.IsZero() {
			q.hop = r.Gw
		}
		if r.Ifindex != IfCard {
			if q.tun = s.tun(r.Ifindex); q.tun == nil || !q.tun.up {
				continue
			}
		} else if !s.up {
			continue
		}
		try(r.Plen, r.Metric, q)
	}
	switch {
	case best < 0 || kind == RouteThrow:
		return p, best, errNoResult
	case kind == RouteBlackhole:
		return p, best, ErrInval
	case kind == RouteProhibit:
		return p, best, ErrAccess
	case kind == RouteUnreachable:
		return p, best, ErrHostUnreach
	}
	if p.src.IsZero() {
		ok := false
		if p.src, ok = s.source(p, dst); !ok {
			return p, best, ErrNetUnreach
		}
	}
	return p, best, nil
}

// source is the address that a packet to dst starts from when its route does
// not say: of the interface, near the next hop first, else any.
func (s *Stack) source(p path, dst IP) (IP, bool) {
	if p.tun == nil {
		if !dst.Is4() {
			return s.src6(dst)
		}
		return s.ip, !s.ip.IsZero()
	}
	pick := func(l []IfAddr) (IP, bool) {
		var r IP
		found := false
		for _, a := range l {
			if a.IP.Is4() != dst.Is4() || !dst.Is4() && found && a.IP.isLinkLocal6() != dst.isLinkLocal6() {
				continue
			}
			near := a.Peer == p.hop || Prefix(a.IP, a.Plen) == Prefix(p.hop, a.Plen)
			if !found || near && dst.Is4() || !dst.Is4() && r.isLinkLocal6() && !dst.isLinkLocal6() {
				r, found = a.IP, true
				if near && dst.Is4() {
					break
				}
			}
		}
		return r, found
	}
	if a, ok := pick(p.tun.addrs); ok {
		return a, true
	}
	if dst.Is4() && s.up && !s.ip.IsZero() {
		return s.ip, true
	}
	for _, t := range s.tuns {
		if a, ok := pick(t.addrs); ok && t.up {
			return a, true
		}
	}
	if !dst.Is4() {
		return s.src6(dst)
	}
	return IP{}, false
}

func maskBits(m IP) (n int) {
	for v := m.u32(); v != 0; v <<= 1 {
		n++
	}
	return n
}

// from: a socket bound to dev gets the packet at hand (what the machine sends
// itself reaches all of them).
func (s *Stack) from(dev int) bool { return dev == 0 || s.in == dev || s.in == IfLo }

// mtuTo is the longest packet that goes to dst.
func (s *Stack) mtuTo(dst IP, w Way) int { return s.wayMTU(dst, w, true) }

// wayMTU: told says whether what routers said counts.
func (s *Stack) wayMTU(dst IP, w Way, told bool) int {
	if s.local(dst) {
		return 65535
	}
	most := mtu
	p, e := s.route(dst, w)
	switch {
	case e == nil && p.tun != nil:
		most = p.tun.mtu
	case !dst.Is4():
		most = s.v6.linkMTU
	}
	if x := s.exception(dst); told && x != nil && x.mtu > 0 {
		most = min(most, x.mtu)
	}
	return most
}

// localTun: a is an address of a Tun that is up.
func (s *Stack) localTun(a IP) bool {
	for _, t := range s.tuns {
		if i := t.find(a); i >= 0 && t.addrs[i].here {
			return true
		}
	}
	return false
}

func (t *Tun) find(a IP) int {
	return slices.IndexFunc(t.addrs, func(x IfAddr) bool { return x.IP == a })
}

// send queues a packet for the program (s.mu held).
func (t *Tun) send(p []byte) error {
	if len(p) > t.mtu {
		return ErrMsgSize
	}
	if t.off || len(t.q) >= tunQueue {
		t.txDrop++
		return nil
	}
	t.q = append(t.q, p)
	t.c.TxPackets++
	t.c.TxBytes += uint64(len(p))
	return nil
}

func (s *Stack) tun(idx int) *Tun {
	for _, t := range s.tuns {
		if t.Index == idx {
			return t
		}
	}
	return nil
}

// NewTun makes an interface; it is down and has no address.
func (s *Stack) NewTun(name string) *Tun {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.lastIf = max(s.lastIf, IfCard) + 1
	t := &Tun{s: s, Index: s.lastIf, name: name, mtu: mtu}
	s.tuns = append(s.tuns, t)
	return t
}

// Tuns are the interfaces there are, in the order of their numbers.
func (s *Stack) Tuns() []*Tun { s.mu.Lock(); defer s.mu.Unlock(); return slices.Clone(s.tuns) }

// Remove takes the interface away, with its addresses and routes.
func (t *Tun) Remove() {
	t.s.mu.Lock()
	defer t.s.unlock()
	t.setUp(false)
	t.addrs, t.q, t.gone = nil, nil, true
	t.s.tuns = slices.DeleteFunc(slices.Clone(t.s.tuns), func(o *Tun) bool { return o == t })
}

// TunState is what there is to say about one.
type TunState struct {
	Name    string
	MTU     int
	Up      bool
	Carrier bool
	Count   Counters
	TxDrop  uint64
	Addrs   []IfAddr
}

func (t *Tun) State() TunState {
	t.s.mu.Lock()
	defer t.s.mu.Unlock()
	return TunState{t.name, t.mtu, t.up, !t.off, t.c, t.txDrop, slices.Clone(t.addrs)}
}

// SetUp brings it up or down: the routes and the IPv6 addresses go with it
// when it goes down, the IPv4 addresses stay (as Linux).
func (t *Tun) SetUp(on bool) {
	t.s.mu.Lock()
	defer t.s.unlock()
	t.setUp(on)
}

func (t *Tun) setUp(on bool) {
	if on == t.up {
		return
	}
	t.up = on
	if !on {
		t.q = nil
		for i := range t.addrs {
			t.addrs[i].here = false
		}
		t.s.routes = slices.DeleteFunc(t.s.routes, func(r Route) bool { return r.Ifindex == t.Index })
		t.addrs = slices.DeleteFunc(t.addrs, func(a IfAddr) bool { return !a.IP.Is4() })
		return
	}
	for i, a := range t.addrs {
		t.addrs[i].here = true
		t.subnet(a)
	}
}

// SetCarrier: somebody takes the packets.
func (t *Tun) SetCarrier(on bool) { t.s.mu.Lock(); t.off = !on; t.s.mu.Unlock() }

// MinMTU6 is what IPv6 needs.
const MinMTU6 = 1280

// SetMTU changes the longest packet.
func (t *Tun) SetMTU(n int) error {
	t.s.mu.Lock()
	defer t.s.unlock()
	if n < MinMTU || n > MaxTunMTU {
		return ErrInval
	}
	if t.mtu = n; n < MinMTU6 { // too small for IPv6, which leaves it
		t.s.routes = slices.DeleteFunc(t.s.routes, func(r Route) bool { return r.Ifindex == t.Index && !r.v4() })
		t.addrs = slices.DeleteFunc(t.addrs, func(a IfAddr) bool { return !a.IP.Is4() })
	}
	return nil
}

// subnet adds the route to what is behind a.
func (t *Tun) subnet(a IfAddr) {
	r := Route{Dst: Prefix(a.Peer, a.Plen), Plen: a.Plen, Ifindex: t.Index, Proto: 2, Table: TableMain}
	if a.IP.Is4() {
		if a.Plen == 32 && a.Peer == a.IP {
			return // it is local, and nothing else is there
		}
		r.Src, r.Scope = a.IP, 253
	} else {
		r.Metric = 256
	}
	for _, o := range t.s.routes {
		if o.Table == r.Table && o.Dst == r.Dst && o.Plen == r.Plen && o.Ifindex == r.Ifindex && o.Metric == r.Metric {
			return
		}
	}
	t.s.routes = append(t.s.routes, r)
}

// AddAddr gives it an address.
func (t *Tun) AddAddr(a IfAddr) error {
	t.s.mu.Lock()
	defer t.s.unlock()
	if t.gone {
		return ErrNoDev
	}
	if !a.IP.Is4() && t.mtu < MinMTU6 {
		return ErrInval
	}
	if a.Peer.IsZero() {
		a.Peer = a.IP
	}
	for _, o := range t.addrs {
		if o.IP == a.IP && (!a.IP.Is4() || o.Plen == a.Plen && Prefix(o.Peer, o.Plen) == Prefix(a.Peer, a.Plen)) {
			return ErrExist
		}
	}
	a.Created = time.Now()
	a.here = t.up || a.IP.Is4() // (as Linux: an IPv4 address is the machine's at once)
	if a.IP.Is4() && slices.ContainsFunc(t.addrs, func(o IfAddr) bool { return o.IP.Is4() && o.under(a) }) {
		a.Flags |= ifaFSecondary
	}
	t.addrs = append(t.addrs, a)
	if t.up {
		t.subnet(a)
	}
	return nil
}

// under: they are in the same subnet.
func (a IfAddr) under(o IfAddr) bool {
	return a.Plen == o.Plen && Prefix(a.Peer, a.Plen) == Prefix(o.Peer, o.Plen)
}

// DelAddr takes an address away (plen -1: whatever it is), and its routes;
// with the first of an IPv4 subnet go the others that are in it. They are
// returned, that one last.
func (t *Tun) DelAddr(ip IP, plen int) (gone []IfAddr, err error) {
	t.s.mu.Lock()
	defer t.s.unlock()
	i := slices.IndexFunc(t.addrs, func(o IfAddr) bool { return o.IP == ip && (plen < 0 || o.Plen == plen) })
	if i < 0 {
		return nil, ErrAddrNotAvail
	}
	a := t.addrs[i]
	t.addrs = append(t.addrs[:i:i], t.addrs[i+1:]...)
	if ip.Is4() && a.Flags&ifaFSecondary == 0 {
		t.addrs = slices.DeleteFunc(t.addrs, func(o IfAddr) bool {
			if !o.IP.Is4() || !o.under(a) {
				return false
			}
			gone = append(gone, o)
			return true
		})
	}
	gone = append(gone, a)
	last := !slices.ContainsFunc(t.addrs, func(o IfAddr) bool { return o.IP.Is4() })
	t.s.routes = slices.DeleteFunc(t.s.routes, func(r Route) bool {
		if r.v4() != ip.Is4() {
			return false
		}
		if ip.Is4() { // (also what other interfaces send from there)
			return last && r.Ifindex == t.Index || slices.ContainsFunc(gone, func(o IfAddr) bool { return r.Src == o.IP && !t.s.local(o.IP) })
		}
		return r.Ifindex == t.Index && r.Proto == 2 && r.Dst == Prefix(a.Peer, a.Plen) && r.Plen == a.Plen
	})
	if t.up {
		for _, o := range t.addrs { // what another address still reaches
			t.subnet(o)
		}
	}
	return gone, nil
}

// Input is a packet from the program. sum: it says that the transport
// checksum at start+off is still to be made (with the pseudo header's sum in
// it already), as programs do that hand over several segments in one.
func (t *Tun) Input(p []byte, sum bool, start, off int) error {
	t.s.mu.Lock()
	defer t.s.unlock()
	if !t.up {
		return ErrIO
	}
	if len(p) < 1 || p[0]>>4 != 4 && p[0]>>4 != 6 {
		return ErrInval
	}
	if sum {
		if start < 0 || off < 0 || start+off+2 > len(p) {
			return ErrInval
		}
		c := checksum(p[start:], 0)
		if c == 0 && start > 0 && p[protoAt(p)] == protoUDP {
			c = 0xffff
		}
		binary.BigEndian.PutUint16(p[start+off:], c)
	}
	t.c.RxPackets++
	t.c.RxBytes += uint64(len(p))
	t.s.in = t.Index
	if p[0]>>4 == 4 {
		t.s.ipInput(p)
	} else {
		t.s.ip6Input(p, nil)
	}
	return nil
}

func protoAt(p []byte) int {
	if p[0]>>4 == 4 {
		return min(9, len(p)-1)
	}
	return min(6, len(p)-1)
}

// Output takes the oldest packet out; nil: there is none.
func (t *Tun) Output() []byte {
	t.s.mu.Lock()
	defer t.s.mu.Unlock()
	if len(t.q) == 0 {
		return nil
	}
	p := t.q[0]
	t.q[0] = nil
	t.q = t.q[1:]
	return p
}

// Waiting is the number of packets that Output has.
func (t *Tun) Waiting() int { t.s.mu.Lock(); defer t.s.mu.Unlock(); return len(t.q) }

// Routes are those that are not the card's own.
func (s *Stack) Routes() []Route { s.mu.Lock(); defer s.mu.Unlock(); return slices.Clone(s.routes) }

// AddRoute adds r. excl: an equal one must not be there; replace: it takes
// the place of one for the same destination and metric; create: it may be new.
func (s *Stack) AddRoute(r Route, onlink, excl, replace, create bool) error {
	s.mu.Lock()
	defer s.unlock()
	if r.Table == 0 {
		r.Table = TableMain
	}
	t := s.tun(r.Ifindex)
	switch {
	case r.Type > RouteUnicast: // goes nowhere
	case t == nil && (r.Ifindex != IfCard || s.link == nil):
		return ErrNoDev
	case t != nil && !t.up || t == nil && !s.up:
		return ErrNetDown
	}
	if r.Dst != Prefix(r.Dst, r.Plen) {
		return ErrInval
	}
	if !r.Src.IsZero() && !s.local(r.Src) {
		return ErrInval
	}
	if !r.Gw.IsZero() && !onlink {
		if s.local(r.Gw) { // Linux looks into this table first, where IPv4's own addresses are not
			if !r.v4() || !slices.ContainsFunc(s.routes, func(o Route) bool {
				return o.Table == TableMain && o.Gw.IsZero() && o.Ifindex == r.Ifindex && o.contains(r.Gw)
			}) {
				return ErrInval
			}
		} else if p, e := s.gateway(r); e != nil || p.hop != r.Gw { // (the next one must be a neighbor)
			return ErrNetUnreach
		}
	}
	same := func(o Route) bool {
		return o.Table == r.Table && o.Dst == r.Dst && o.Plen == r.Plen && o.Metric == r.Metric
	}
	if i := slices.IndexFunc(s.routes, same); i >= 0 {
		switch {
		case excl || s.routes[i] == r && !replace:
			return ErrExist
		case replace:
			s.routes[i] = r
			return nil
		case !r.v4():
			return ErrExist // (several ways to one destination are not provided)
		}
		s.routes = slices.Insert(s.routes, i, r)
		return nil
	}
	if !create {
		return ErrNotFound
	}
	s.routes = append(s.routes, r)
	return nil
}

// gateway finds the way to r's next hop: in r's table, or by the rules.
func (s *Stack) gateway(r Route) (path, error) {
	if p, _, e := s.lookup(r.Gw, Way{Dev: r.Ifindex}, r.Table); e == nil {
		return p, nil
	}
	return s.ruled(r.Gw, Way{Dev: r.Ifindex})
}

// ErrNotFound: a route to replace is not there.
var ErrNotFound = errors.New("ENOENT")

// Neighbor is the interface through which a is reached directly (0: none).
func (s *Stack) Neighbor(a IP) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch p, e := s.route(a, Way{}); {
	case e != nil || p.hop != a || s.local(a):
		return 0
	case p.tun != nil:
		return p.tun.Index
	}
	return IfCard
}

// DelRoute removes the first route that match says yes to.
func (s *Stack) DelRoute(match func(Route) bool) (Route, error) {
	s.mu.Lock()
	defer s.unlock()
	i := slices.IndexFunc(s.routes, match)
	if i < 0 {
		return Route{}, ErrNoRoute
	}
	r := s.routes[i]
	s.routes = append(s.routes[:i:i], s.routes[i+1:]...)
	return r, nil
}

// cardRoutes drops the added routes by the card (v4: of IPv4 only).
func (s *Stack) cardRoutes(v4 bool) {
	s.routes = slices.DeleteFunc(s.routes, func(r Route) bool { return r.Ifindex == IfCard && (r.v4() || !v4) })
}

// BindDev binds a socket to an interface (0: any), at any time.
func (c *TCPConn) BindDev(dev int) { c.s.mu.Lock(); c.Dev = dev; c.s.mu.Unlock() }
func (c *UDPConn) BindDev(dev int) { c.s.mu.Lock(); c.Dev = dev; c.s.mu.Unlock() }
func (c *RawConn) BindDev(dev int) { c.s.mu.Lock(); c.Dev = dev; c.s.mu.Unlock() }

func (c *TCPConn) SetMark(m uint32)  { c.s.mu.Lock(); c.Mark = m; c.s.mu.Unlock() }
func (c *UDPConn) SetMark(m uint32)  { c.s.mu.Lock(); c.Mark = m; c.s.mu.Unlock() }
func (c *RawConn) SetMark(m uint32)  { c.s.mu.Lock(); c.Mark = m; c.s.mu.Unlock() }
func (c *UDPConn) SetReuse(on bool)  { c.s.mu.Lock(); c.Reuse = on; c.s.mu.Unlock() }
func (c *UDPConn) SetShare(id int64) { c.s.mu.Lock(); c.Share = id; c.s.mu.Unlock() }
func (c *UDPConn) SetMax(n int)      { c.s.mu.Lock(); c.Max = n; c.s.mu.Unlock() }
func (c *TCPConn) SetShare(id int64) { c.s.mu.Lock(); c.Share = id; c.s.mu.Unlock() }

// SetMetric is the metric of the card's default route.
func (s *Stack) SetMetric(m uint32) { s.mu.Lock(); s.gwMetric = m; s.mu.Unlock() }

const ifaFSecondary = 1
