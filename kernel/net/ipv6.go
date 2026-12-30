package net

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"math/bits"
	"math/rand/v2"
	"slices"
	"sort"
	"time"
)

// IPv6 (RFC 8200) on the one Ethernet interface, with the Linux 6.12
// host behaviour: when the link comes up it takes a link-local address
// fe80::/64 from its MAC (EUI-64, addr_gen_mode 0) and runs duplicate
// address detection (one Neighbor Solicitation, RetransTimer 1 s), then
// solicits routers (3 RS, 4 s apart). A Router Advertisement gives the
// default router, on-link prefixes and, for prefixes with the A flag,
// stateless addresses (RFC 4862, EUI-64, no temporary addresses: Linux's
// use_tempaddr 0), or such as say nothing of the card (RFC 7217,
// addr_gen_mode 2 and 3). Neighbors: neigh.go; groups: mld.go; fragments:
// frag.go. ::1 lives on lo. Not here: DHCPv6 (it is for programs, and none of
// ours does it), route information options (Linux leaves them out too unless
// told), programs' own multicast groups.

const (
	protoHopOpts, protoICMPv6, protoFrag, protoNoNext = 0, 58, 44, 59
	protoRouting, protoDstOpts                        = 43, 60

	icmp6EchoReq, icmp6EchoRep                  = 128, 129
	icmp6RS, icmp6RA, icmp6NS, icmp6NA          = 133, 134, 135, 136
	icmp6Unreach, icmp6TooBig, icmp6Param       = 1, 2, 4
	icmp6Redirect                               = 137
	ndOptSLLA, ndOptTLLA, ndOptPrefix, ndOptMTU = 1, 2, 3, 5

	// ifa_flags (linux/if_addr.h)
	IfaFDadfailed      = 0x08
	IfaFDeprecated     = 0x20
	IfaFTentative      = 0x40
	IfaFPermanent      = 0x80
	IfaFManagetempaddr = 0x100

	dadTime        = time.Second     // RetransTimer x dad_transmits (1)
	rsInterval     = 4 * time.Second // rtr_solicit_interval
	rsMax          = 3
	ndRetry        = time.Second
	ndTries        = 3
	twoHours       = 2 * time.Hour
	mtu6           = 1280 // the IPv6 minimum; the link's 1500 is used when known
	defaultHopLim6 = 64
	mostAddr6      = 16 // max_addresses
	dadAgain       = 3  // idgen_retries
)

var (
	allNodes   = IP{[16]byte{0: 0xff, 1: 0x02, 15: 1}}
	allRouters = IP{[16]byte{0: 0xff, 1: 0x02, 15: 2}}
)

type addr6 struct {
	ip               IP
	plen             int
	flags            uint32
	dadUntil         time.Time
	valid, preferred time.Time // zero: forever
	created, updated time.Time
	auto             bool // from a Router Advertisement (dynamic)
	made             int  // how often another was tried in its place (RFC 7217)
	told             bool // the programs know of it
}

type prefix6 struct {
	ip    IP
	plen  int
	until time.Time // zero: forever
	set   bool      // it came with an address that was given
}

type v6state struct {
	addrs     []*addr6
	prefixes  []prefix6
	routers   []router6
	hopLimit  byte
	linkMTU   int
	reach     time.Duration // how long a neighbor counts as reachable
	retrans   time.Duration
	nd        neighbors
	ndWait    map[IP]*arpPending
	rsSent    int
	rsAt      time.Time
	groups    []*group6
	mld1Until time.Time
	news      []Event6

	off     bool // disable_ipv6
	loOff   bool
	genMode int // addr_gen_mode
	secret  IP  // stable_secret; Any6: none
}

type router6 struct {
	ip    IP
	until time.Time
	pref  int       // 1 high, 0 medium, -1 low (RFC 4191)
	bad   time.Time // it did not answer: others go first until then
}

// Address generation (addr_gen_mode).
const (
	GenEUI64, GenNone, GenStable, GenRandom = 0, 1, 2, 3
)

// Event6 is something that changed by itself: an address that came or went,
// a default route, or an option of a Router Advertisement that is for
// programs (the name servers, say).
type Event6 struct {
	Gone  bool
	Addr  *Addr6Info
	Route *Route6Info
	Opt   []byte
	Src   IP   // with Opt: the router
	Code  byte // and the ICMPv6 type
}

func (s *Stack) news6(e Event6) {
	if v := &s.v6; len(v.news) < 64 {
		v.news = append(v.news, e)
	}
}

// News6 takes what changed.
func (s *Stack) News6() []Event6 {
	s.mu.Lock()
	defer s.mu.Unlock()
	l := s.v6.news
	s.v6.news = nil
	return l
}

func (s *Stack) tell6(a *addr6, gone bool) {
	if gone && !a.told {
		return
	}
	a.told = !gone
	i := a.info(time.Now())
	s.news6(Event6{Gone: gone, Addr: &i})
}

// router is the one that packets for elsewhere go to.
func (v *v6state) router(now time.Time) IP {
	best := -1
	for i, r := range v.routers {
		if best < 0 {
			best = i
			continue
		}
		b := v.routers[best]
		if a, c := now.Before(r.bad), now.Before(b.bad); a != c && c || a == c && r.pref > b.pref {
			best = i
		}
	}
	if best < 0 {
		return Any6
	}
	return v.routers[best].ip
}

func (v *v6state) init() {
	v.nd, v.ndWait = neighbors{}, map[IP]*arpPending{}
	v.hopLimit, v.linkMTU, v.reach, v.retrans = defaultHopLim6, mtu, reachTime, ndRetry
}

// identify makes the address in a prefix of 64 bits, the made'th.
func (s *Stack) identify(prefix IP, made int) (IP, bool) {
	v := &s.v6
	switch v.genMode {
	case GenEUI64:
		return eui64(prefix, s.MAC), made == 0
	case GenNone:
		if prefix.isLinkLocal6() {
			return Any6, false
		}
		return eui64(prefix, s.MAC), made == 0
	case GenRandom:
		if v.secret == Any6 {
			binary.BigEndian.PutUint64(v.secret.b[:], rand.Uint64())
			binary.BigEndian.PutUint64(v.secret.b[8:], rand.Uint64())
		}
	case GenStable:
		if v.secret == Any6 {
			return Any6, false
		}
	}
	a := prefix
	for try := byte(0); ; try++ {
		h := sha256.New()
		h.Write(prefix.b[:8])
		h.Write(s.MAC[:])
		h.Write([]byte{byte(made), try})
		h.Write(v.secret.b[:])
		copy(a.b[8:], h.Sum(nil))
		// Not those that are kept for other uses (RFC 5453).
		if id := binary.BigEndian.Uint64(a.b[8:]); id != 0 && id>>7 != 0xfdffffffffffff80>>7 && id>>24 != 0x02005efffe {
			return a, true
		}
	}
}

// eui64 is the interface identifier of mac (RFC 4291 appendix A).
func eui64(prefix IP, mac [6]byte) IP {
	a := prefix
	a.b[8], a.b[9], a.b[10], a.b[11] = mac[0]^0x02, mac[1], mac[2], 0xff
	a.b[12], a.b[13], a.b[14], a.b[15] = 0xfe, mac[3], mac[4], mac[5]
	return a
}

func solicitedNode(a IP) IP {
	return IP{[16]byte{0: 0xff, 1: 0x02, 11: 1, 12: 0xff, 13: a.b[13], 14: a.b[14], 15: a.b[15]}}
}

func sameprefix(a, b IP, plen int) bool {
	for i := 0; i < plen/8; i++ {
		if a.b[i] != b.b[i] {
			return false
		}
	}
	if r := plen % 8; r != 0 {
		m := byte(0xff << (8 - r))
		return a.b[plen/8]&m == b.b[plen/8]&m
	}
	return true
}

// setUpLocked brings the interface up or down. Up: a link-local address
// is configured (DAD first). Down: every IPv6 address of the interface,
// its router and neighbors go, as Linux's addrconf_ifdown.
func (s *Stack) setUpLocked(up bool) {
	was := s.up
	s.up = up
	if s.link == nil || up == was {
		return
	}
	if !up {
		s.cardRoutes(false)
		s.flush6()
		return
	}
	s.begin6()
}

var linkLocal6 = IP{[16]byte{0: 0xfe, 1: 0x80}}

func (s *Stack) begin6() {
	v := &s.v6
	if v.off {
		return
	}
	v.prefixes = append(v.prefixes, prefix6{ip: linkLocal6, plen: 64})
	if ll, ok := s.identify(linkLocal6, 0); ok {
		s.addAddr6Locked(ll, 64, IfaFPermanent, false, time.Time{}, time.Time{})
	}
}

// flush6 takes every address, router and neighbor of the card.
func (s *Stack) flush6() {
	v := &s.v6
	for _, a := range v.addrs {
		s.tell6(a, true)
	}
	for _, r := range v.routers {
		s.tellRouter(r, true)
	}
	v.addrs, v.prefixes, v.routers, v.groups, v.mld1Until = nil, nil, nil, nil, time.Time{}
	v.hopLimit, v.linkMTU, v.reach, v.retrans = defaultHopLim6, mtu, reachTime, ndRetry
	v.nd, v.ndWait = neighbors{}, map[IP]*arpPending{}
	v.rsSent, v.rsAt = 0, time.Time{}
}

func (s *Stack) tellRouter(r router6, gone bool) {
	s.news6(Event6{Gone: gone, Route: &Route6Info{Gw: r.ip, Ifindex: IfCard, Proto: 9, Metric: 1024, Pref: r.pref, Expires: secsLeft(time.Now(), r.until)}})
}

// another begins anew what the last network said, when the card is connected
// again: it may be another network. (Linux leaves that to programs.)
func (s *Stack) another() {
	if !s.up || s.link == nil {
		return
	}
	v := &s.v6
	keep := v.addrs[:0:0]
	for _, a := range v.addrs {
		if !a.auto && !a.ip.isLinkLocal6() {
			keep = append(keep, a)
		}
	}
	var on []prefix6
	for _, p := range v.prefixes {
		if p.until.IsZero() && p.set {
			on = append(on, p)
		}
	}
	v.addrs = slices.DeleteFunc(v.addrs, func(a *addr6) bool { return slices.Contains(keep, a) })
	s.flush6()
	s.arp, s.exc = neighbors{}, map[IP]*exception{}
	s.begin6()
	if v.off {
		return
	}
	v.prefixes = append(v.prefixes, on...)
	for _, a := range keep {
		a.flags |= IfaFTentative
		a.dadUntil = time.Now().Add(dadTime)
		v.addrs = append(v.addrs, a)
		s.listen6(a.ip)
		s.sendNS(Any6, a.ip, nil)
	}
}

// Conf6 are the settings of the card's IPv6 (net.ipv6.conf).
type Conf6 struct {
	Off, LoOff bool
	GenMode    int
	Secret     IP // Any6: none
}

// Conf6 returns them, and what routers said: hop limit and MTU.
func (s *Stack) Conf6() (c Conf6, hop, mtu int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v := &s.v6
	return Conf6{v.off, v.loOff, v.genMode, v.secret}, int(v.hopLimit), v.linkMTU
}

// SetConf6 changes them.
func (s *Stack) SetConf6(f func(*Conf6)) {
	s.mu.Lock()
	defer s.unlock()
	v := &s.v6
	c := Conf6{v.off, v.loOff, v.genMode, v.secret}
	f(&c)
	was := v.off
	v.off, v.loOff, v.genMode, v.secret = c.Off, c.LoOff, c.GenMode, c.Secret
	if s.up && s.link != nil && was != v.off {
		if v.off {
			s.flush6()
		} else {
			s.begin6()
		}
	}
}

// AddAddr6 gives the card an address (ip -6 addr add). Zero times: for ever.
func (s *Stack) AddAddr6(ip IP, plen int, noDAD bool, valid, preferred time.Duration, replace bool) error {
	s.mu.Lock()
	defer s.unlock()
	v := &s.v6
	if s.link == nil || !s.up || v.off {
		return ErrAccess
	}
	if ip.Is4() || ip.IsZero() || ip.isMulticast6() || ip == Loopback6 || plen < 0 || plen > 128 {
		return ErrInval
	}
	now := time.Now()
	t := func(d time.Duration) time.Time {
		if d == 0 {
			return time.Time{}
		}
		return now.Add(d)
	}
	flags := uint32(0)
	if valid == 0 {
		flags = IfaFPermanent
	}
	if a := v.find(ip); a != nil {
		if !replace {
			return ErrExist
		}
		a.valid, a.preferred, a.auto, a.updated = t(valid), t(preferred), false, now
		a.flags = a.flags&^(IfaFPermanent|IfaFDeprecated) | flags
		s.tell6(a, false)
		return nil
	}
	if len(v.addrs) >= 1024 {
		return ErrNoBufs
	}
	a := s.addAddr6Locked(ip, plen, flags, false, t(valid), t(preferred))
	if noDAD {
		a.dadUntil = now
	}
	if p := Prefix(ip, plen); plen < 128 && !slices.ContainsFunc(v.prefixes, func(x prefix6) bool { return x.ip == p && x.plen == plen }) {
		v.prefixes = append(v.prefixes, prefix6{ip: p, plen: plen, set: true})
	}
	return nil
}

// DelAddr6 takes it away.
func (s *Stack) DelAddr6(ip IP, plen int) error {
	s.mu.Lock()
	defer s.unlock()
	v := &s.v6
	i := slices.IndexFunc(v.addrs, func(a *addr6) bool { return a.ip == ip && a.plen == plen })
	if i < 0 {
		return ErrAddrNotAvail
	}
	a := v.addrs[i]
	v.addrs = slices.Delete(slices.Clone(v.addrs), i, i+1)
	s.gone6(a)
	return nil
}

// gone6: a is not in the list any more.
func (s *Stack) gone6(a *addr6) {
	v := &s.v6
	s.leave6(a.ip)
	s.tell6(a, true)
	p := Prefix(a.ip, a.plen)
	if !slices.ContainsFunc(v.addrs, func(b *addr6) bool { return b.plen == a.plen && Prefix(b.ip, b.plen) == p }) {
		v.prefixes = slices.DeleteFunc(v.prefixes, func(x prefix6) bool { return x.set && x.ip == p && x.plen == a.plen })
	}
}

// addAddr6Locked adds a tentative address and starts DAD for it.
func (s *Stack) addAddr6Locked(ip IP, plen int, flags uint32, auto bool, valid, pref time.Time) *addr6 {
	now := time.Now()
	a := &addr6{ip: ip, plen: plen, flags: flags | IfaFTentative, dadUntil: now.Add(dadTime),
		valid: valid, preferred: pref, created: now, updated: now, auto: auto}
	s.v6.addrs = append(s.v6.addrs, a)
	s.listen6(ip)
	s.sendNS(Any6, ip, nil) // DAD probe: from ::, no link-layer option
	return a
}

func (v *v6state) find(ip IP) *addr6 {
	for _, a := range v.addrs {
		if a.ip == ip {
			return a
		}
	}
	return nil
}

func (a *addr6) usable() bool { return a.flags&(IfaFTentative|IfaFDadfailed) == 0 }

func (s *Stack) local6(dst IP) bool {
	if dst == Loopback6 {
		return s.loUp && !s.v6.loOff
	}
	a := s.v6.find(dst)
	return a != nil && a.usable() && s.up || s.localTun(dst)
}

// src6 picks the card's source for dst (RFC 6724, reduced to the cases one
// interface has: same scope first, preferred over deprecated); false when
// no address fits.
func (s *Stack) src6(dst IP) (IP, bool) {
	v := &s.v6
	var best *addr6
	for _, a := range v.addrs {
		if !a.usable() || a.ip.isLinkLocal6() != (dst.isLinkLocal6() || dst.isMulticast6() && dst.b[1]&0xf == 2) {
			continue
		}
		if best == nil {
			best = a
			continue
		}
		if old, now := best.flags&IfaFDeprecated != 0, a.flags&IfaFDeprecated != 0; old != now && old || old == now && common(a.ip, dst) > common(best.ip, dst) {
			best = a
		}
	}
	if best == nil { // a global destination with only a link-local address
		for _, a := range v.addrs {
			if a.usable() {
				best = a
				break
			}
		}
	}
	if best == nil {
		return Any6, false
	}
	return best.ip, true
}

// common is how many bits at the front, of the 64 of the network, are the same.
func common(a, b IP) int {
	return bits.LeadingZeros64(binary.BigEndian.Uint64(a.b[:]) ^ binary.BigEndian.Uint64(b.b[:]))
}

// ip6Output sends an IPv6 packet; hop 0 is the default hop limit.
func (s *Stack) ip6Output(src, dst IP, nh byte, payload []byte, conn *TCPConn, hop byte, by Way) error {
	v := &s.v6
	if hop == 0 {
		hop = v.hopLimit
	}
	p := ip6Packet(src, dst, nh, hop, payload)
	if s.local6(dst) {
		s.loopq = append(s.loopq, p)
		return nil
	}
	by.src = src
	var way path
	if src != Any6 || !dst.isMulticast6() { // (what an address is asked for with, before there is one, has no route yet)
		var e error
		if way, e = s.route(dst, by); e != nil {
			return e
		}
	}
	most := v.linkMTU
	if way.tun != nil {
		most = way.tun.mtu
	}
	hopIP := way.hop
	if x := s.exception(dst); x != nil {
		if x.mtu > 0 {
			most = min(most, x.mtu)
		}
		if x.hop != Any6 && way.tun == nil && hopIP != dst {
			hopIP = x.hop
		}
	}
	l := [][]byte{p}
	if len(p) > most {
		l = split6(p, most)
	}
	if way.tun != nil {
		var e error
		for _, p := range l {
			e = errors.Join(e, way.tun.send(p))
		}
		return e
	}
	if dst.isMulticast6() {
		for _, p := range l {
			s.sendEth([6]byte{0x33, 0x33, dst.b[12], dst.b[13], dst.b[14], dst.b[15]}, ethIPv6, p)
		}
		return nil
	}
	if n := v.nd.out(hopIP); n != nil {
		if conn != nil {
			conn.near = n
		}
		for _, p := range l {
			s.sendEth(n.mac, ethIPv6, p)
		}
		return nil
	}
	w := v.ndWait[hopIP]
	if w == nil {
		w = &arpPending{since: time.Now(), tries: 1}
		v.ndWait[hopIP] = w
		s.sendNS(src, hopIP, &solicit{})
	}
	for _, p := range l {
		w.wait(p, nil)
	}
	if conn != nil {
		w.conns = append(w.conns, conn)
	}
	return nil
}

func ip6Packet(src, dst IP, nh, hop byte, payload []byte) []byte {
	p := make([]byte, 40+len(payload))
	p[0] = 0x60
	binary.BigEndian.PutUint16(p[4:], uint16(len(payload)))
	p[6], p[7] = nh, hop
	copy(p[8:], src.b[:])
	copy(p[24:], dst.b[:])
	copy(p[40:], payload)
	return p
}

// icmp6Send sends an ICMPv6 message (checksum filled in).
func (s *Stack) icmp6Send(src, dst IP, m []byte, hop byte) {
	m[2], m[3] = 0, 0
	binary.BigEndian.PutUint16(m[2:], checksum(m, pseudo(src, dst, protoICMPv6, len(m))))
	s.ip6Output(src, dst, protoICMPv6, m, nil, hop, Way{})
}

// solicit says how a neighbor is asked: all that listen, or it alone.
type solicit struct{ to *neigh }

// sendNS solicits target: address resolution (to its solicited-node
// group, with our link-layer address) or, from ::, a DAD probe (how: nil).
func (s *Stack) sendNS(src, target IP, how *solicit) {
	lla := how != nil
	if s.link == nil {
		return
	}
	n := 24
	if lla {
		n += 8
	}
	m := make([]byte, n)
	m[0] = icmp6NS
	copy(m[8:], target.b[:])
	if lla {
		if a := s.v6.find(src); a == nil || !a.usable() {
			if src, _ = s.src6(target); src == Any6 {
				return
			}
		}
		m[24], m[25] = ndOptSLLA, 1
		copy(m[26:], s.MAC[:])
	}
	if how == nil || how.to == nil {
		s.icmp6Send(src, solicitedNode(target), m, 255)
		return
	}
	binary.BigEndian.PutUint16(m[2:], checksum(m, pseudo(src, target, protoICMPv6, len(m))))
	s.sendEth(how.to.mac, ethIPv6, ip6Packet(src, target, protoICMPv6, 255, m))
}

func (s *Stack) sendRS() {
	src := Any6
	for _, a := range s.v6.addrs {
		if a.usable() && a.ip.isLinkLocal6() {
			src = a.ip
		}
	}
	m := make([]byte, 8, 16)
	m[0] = icmp6RS
	if src != Any6 { // the source link-layer option only with a source address
		m = append(m, ndOptSLLA, 1)
		m = append(m, s.MAC[:]...)
	}
	s.icmp6Send(src, allRouters, m, 255)
}

// ip6Input handles one IPv6 packet; smac is the frame's source MAC.
func (s *Stack) ip6Input(p []byte, smac []byte) {
	if len(p) < 40 || p[0]>>4 != 6 {
		s.Stats.RxDropped++
		return
	}
	plen := int(binary.BigEndian.Uint16(p[4:]))
	if 40+plen > len(p) {
		s.Stats.RxDropped++
		return
	}
	nh, hop := p[6], p[7]
	src, dst := From16(p[8:24]), From16(p[24:40])
	body := p[40 : 40+plen]
	if src.isMulticast6() || s.in == IfCard && s.v6.off || s.in > IfLo && (src == Loopback6 || dst == Loopback6) {
		return
	}
	switch {
	case dst == allNodes:
	case dst.isMulticast6():
		if !s.joined(dst) {
			return
		}
	case !s.local6(dst):
		// a tentative address only takes NDP (DAD), handled below
		if a := s.v6.find(dst); a == nil || nh != protoICMPv6 {
			return
		}
	}
	p = p[:40+plen]
	at := 6 // where the number of the header at hand stands
headers:
	for n := 0; ; n++ {
		here := len(p) - len(body)
		switch nh {
		case protoHopOpts, protoDstOpts, protoRouting, protoFrag:
		default:
			break headers
		}
		if nh == protoHopOpts && n > 0 {
			s.complain(src, dst, p, icmp6Param, 1, uint32(at))
			return
		}
		if len(body) < 8 || n > 16 {
			s.Stats.RxDropped++
			return
		}
		if nh == protoFrag {
			fo := binary.BigEndian.Uint16(body[2:])
			off, more, data := int(fo&^7), fo&1 != 0, body[8:]
			if more && len(data)%8 != 0 {
				s.complain(src, dst, p, icmp6Param, 0, 4)
				return
			}
			if off+len(data) > 65535 {
				s.complain(src, dst, p, icmp6Param, 0, uint32(here+2))
				return
			}
			next := body[0]
			if off != 0 || more {
				if data, next = s.join(fragKey{src, dst, binary.BigEndian.Uint32(body[4:]), 0, s.in}, off, more, data, p, next); data == nil {
					return
				}
			}
			p, at, nh, body = ip6Packet(src, dst, next, hop, data), 6, next, nil
			body = p[40:]
			continue
		}
		l := 8 * (int(body[1]) + 1)
		if l > len(body) {
			s.Stats.RxDropped++
			return
		}
		if nh == protoRouting {
			if body[3] != 0 { // there is more of the way, but not through us
				s.complain(src, dst, p, icmp6Param, 0, uint32(here+2))
				return
			}
		} else if bad, act := badOption(body[2:l]); act > 0 {
			if act == 2 || act == 3 && !dst.isMulticast6() {
				s.complain(src, dst, p, icmp6Param, 2, uint32(here+2+bad))
			}
			return
		}
		at, nh, body = here, body[0], body[l:]
	}
	if len(s.raw) > 0 && (dst.isMulticast6() || s.local6(dst)) {
		s.rawInput(src, dst, nh, hop, body, body)
	}
	switch nh {
	case protoICMPv6:
		s.icmp6Input(src, dst, hop, body, smac)
	case protoUDP:
		if s.local6(dst) {
			s.udpInput(src, dst, body, p)
		}
	case protoTCP:
		if s.local6(dst) {
			s.tcpInput(src, dst, body)
		}
	case protoNoNext:
	default:
		s.Stats.RxDropped++
		if !dst.isMulticast6() && s.local6(dst) && !s.hasRaw(nh, true) {
			s.complain(src, dst, p, icmp6Param, 1, uint32(at))
		}
	}
}

// badOption finds an option that may not be passed over: where it is, and what
// is to happen (the two highest bits of its number: 1 throw the packet away, 2
// say so too, 3 only if it was for us alone).
func badOption(b []byte) (at, act int) {
	for at = 0; at < len(b); {
		if b[at] == 0 {
			at++
			continue
		}
		if at+1 >= len(b) || at+2+int(b[at+1]) > len(b) {
			return at, 1
		}
		if t := b[at]; t != 1 && t != 5 && t>>6 != 0 { // (filler, router alert)
			return at, int(t >> 6)
		}
		at += 2 + int(b[at+1])
	}
	return 0, 0
}

// joined: the solicited-node group of one of our (or tentative) addresses.
func (s *Stack) joined(g IP) bool {
	for _, a := range s.v6.addrs {
		if solicitedNode(a.ip) == g {
			return true
		}
	}
	return false
}

func ndOption(opts []byte, typ byte) []byte {
	for len(opts) >= 8 {
		l := int(opts[1]) * 8
		if l == 0 || l > len(opts) {
			return nil
		}
		if opts[0] == typ {
			return opts[:l]
		}
		opts = opts[l:]
	}
	return nil
}

func (s *Stack) icmp6Input(src, dst IP, hop byte, b []byte, smac []byte) {
	if len(b) < 8 || checksum(b, pseudo(src, dst, protoICMPv6, len(b))) != 0 {
		s.Stats.BadChecksum++
		return
	}
	v := &s.v6
	if s.in > IfCard && b[0] >= icmp6RS && b[0] <= 137 {
		return // no neighbors and routers there
	}
	switch b[0] {
	case icmp6Unreach, icmp6TooBig:
		if len(b) < 56 || b[8]>>4 != 6 {
			return
		}
		from, to := From16(b[16:32]), From16(b[32:48])
		if b[0] == icmp6TooBig {
			s.tooBig(from, to, b[14], b[48:], int(min(binary.BigEndian.Uint32(b[4:]), 1<<30)))
			return
		}
		if b[14] == protoTCP {
			s.tcpGone(from, to, b[48:], [...]error{ErrNetUnreach, ErrAccess, ErrHostUnreach, ErrHostUnreach, ErrConnRefused, ErrAccess, ErrAccess}[min(b[1], 6)])
		}
		if b[1] == 4 && b[14] == protoUDP {
			s.portGone(from, to, binary.BigEndian.Uint16(b[48:]), binary.BigEndian.Uint16(b[50:]))
		}
	case icmp6Query:
		s.mldQuery(src, hop, b)
	case icmp6Redirect:
		if hop != 255 || len(b) < 40 || !src.isLinkLocal6() {
			return
		}
		target, to := From16(b[8:24]), From16(b[24:40])
		if to.isMulticast6() || !target.isLinkLocal6() && target != to {
			return
		}
		way, e := s.route(to, Way{})
		if e != nil || way.tun != nil || way.hop == to { // only the router that the packets go through may say so
			return
		}
		if x := s.exception(to); x != nil && x.hop != Any6 {
			way.hop = x.hop
		}
		if way.hop != src {
			return
		}
		if o := ndOption(b[40:], ndOptTLLA); o != nil {
			s.learn(target, [6]byte(o[2:8]), false)
		}
		s.except(to).hop = target
	case icmp6EchoReq:
		if dst.isMulticast6() {
			var e error
			if dst, e = s.srcFor(src, Way{}); e != nil {
				return
			}
		}
		r := append([]byte(nil), b...)
		r[0] = icmp6EchoRep
		s.icmp6Send(dst, src, r, 0)
	case icmp6NS:
		if hop != 255 || len(b) < 24 || b[1] != 0 {
			return
		}
		target := From16(b[8:24])
		a := v.find(target)
		if a == nil {
			return
		}
		if a.flags&IfaFTentative != 0 {
			if src == Any6 { // another node runs DAD for our tentative address
				a.flags |= IfaFDadfailed
			}
			return
		}
		if o := ndOption(b[24:], ndOptSLLA); o != nil && src != Any6 {
			s.learn(src, [6]byte(o[2:8]), false)
		}
		r := make([]byte, 32)
		r[0] = icmp6NA
		to := src
		if src == Any6 {
			to = allNodes
			r[4] = 0x20 // override
		} else {
			r[4] = 0x60 // solicited, override
		}
		copy(r[8:], target.b[:])
		r[24], r[25] = ndOptTLLA, 1
		copy(r[26:], s.MAC[:])
		s.icmp6Send(target, to, r, 255)
	case icmp6NA:
		if hop != 255 || len(b) < 24 {
			return
		}
		target := From16(b[8:24])
		if a := v.find(target); a != nil {
			if a.flags&IfaFTentative != 0 {
				a.flags |= IfaFDadfailed // the address is in use elsewhere
			}
			return
		}
		mac := [6]byte(smac[:6])
		if o := ndOption(b[24:], ndOptTLLA); o != nil {
			mac = [6]byte(o[2:8])
		}
		n := v.nd[target]
		if v.ndWait[target] == nil && n == nil {
			return
		}
		if n != nil && n.mac != mac && b[4]&0x20 == 0 { // it does not claim to know better
			n.good = time.Time{}
			return
		}
		s.learn(target, mac, b[4]&0x40 != 0)
		if b[4]&0x80 == 0 { // no router (any more)
			for _, r := range v.routers {
				if r.ip == target {
					s.dropRouter(target)
					break
				}
			}
		}
	case icmp6RA:
		if hop != 255 || len(b) < 16 || !src.isLinkLocal6() {
			return
		}
		s.raInput(src, b, smac)
	}
}

func (s *Stack) dropRouter(ip IP) {
	v := &s.v6
	v.routers = slices.DeleteFunc(v.routers, func(r router6) bool {
		if r.ip == ip {
			s.tellRouter(r, true)
		}
		return r.ip == ip
	})
}

// learn records a neighbor and sends what waited for it. sure: it answered
// our question.
func (s *Stack) learn(ip IP, mac [6]byte, sure bool) {
	v := &s.v6
	v.nd.set(ip, mac, sure, v.reach)
	for i := range v.routers {
		if v.routers[i].ip == ip {
			v.routers[i].bad = time.Time{}
		}
	}
	if w := v.ndWait[ip]; w != nil {
		delete(v.ndWait, ip)
		for _, f := range w.frames {
			s.sendEth(mac, ethIPv6, f)
		}
	}
}

func lifetime(now time.Time, secs uint32) time.Time {
	if secs == 0xffffffff {
		return time.Time{}
	}
	return now.Add(time.Duration(secs) * time.Second)
}

func (s *Stack) raInput(src IP, b []byte, smac []byte) {
	v := &s.v6
	now := time.Now()
	if b[4] != 0 {
		v.hopLimit = b[4]
	}
	if ms := binary.BigEndian.Uint32(b[8:]); ms != 0 && ms <= 3600000 {
		v.reach = time.Duration(ms) * time.Millisecond
	}
	if ms := binary.BigEndian.Uint32(b[12:]); ms >= 10 && ms <= 60000 {
		v.retrans = time.Duration(ms) * time.Millisecond
	}
	i := slices.IndexFunc(v.routers, func(r router6) bool { return r.ip == src })
	if lt := binary.BigEndian.Uint16(b[6:]); lt == 0 {
		s.dropRouter(src)
	} else {
		if i < 0 && len(v.routers) < 8 {
			i = len(v.routers)
			v.routers = append(v.routers, router6{ip: src, until: now.Add(time.Duration(lt) * time.Second)})
			s.tellRouter(v.routers[i], false)
		}
		if i >= 0 {
			v.routers[i].until = now.Add(time.Duration(lt) * time.Second)
			v.routers[i].pref = map[byte]int{1: 1, 3: -1}[b[5]>>3&3]
		}
	}
	mac := [6]byte(smac[:6])
	opts := b[16:]
	for len(opts) >= 8 {
		l := int(opts[1]) * 8
		if l == 0 || l > len(opts) {
			return
		}
		o := opts[:l]
		opts = opts[l:]
		switch o[0] {
		case 25, 31: // name servers and domains (RFC 8106): for programs
			s.news6(Event6{Opt: slices.Clone(o), Src: src, Code: icmp6RA})
		case ndOptSLLA:
			mac = [6]byte(o[2:8])
		case ndOptMTU:
			if m := int(binary.BigEndian.Uint32(o[4:])); l == 8 && m >= mtu6 && m <= mtu {
				v.linkMTU = m
			}
		case ndOptPrefix:
			if l != 32 {
				continue
			}
			s.prefixInput(now, o)
		}
	}
	s.learn(src, mac, false)
	v.rsSent = rsMax // answered: stop soliciting
}

// prefixInput applies a Prefix Information option (RFC 4861 6.3.4, RFC
// 4862 5.5.3).
func (s *Stack) prefixInput(now time.Time, o []byte) {
	v := &s.v6
	plen, flags := int(o[2]), o[3]
	valid, pref := binary.BigEndian.Uint32(o[4:]), binary.BigEndian.Uint32(o[8:])
	pfx := From16(o[16:32])
	if pfx.isLinkLocal6() || pref > valid || plen > 128 {
		return
	}
	if flags&0x80 != 0 { // on-link
		found := false
		for i := range v.prefixes {
			if v.prefixes[i].ip == pfx && v.prefixes[i].plen == plen {
				found = true
				if valid == 0 {
					v.prefixes = append(v.prefixes[:i], v.prefixes[i+1:]...)
				} else {
					v.prefixes[i].until = lifetime(now, valid)
				}
				break
			}
		}
		if !found && valid != 0 {
			v.prefixes = append(v.prefixes, prefix6{ip: pfx, plen: plen, until: lifetime(now, valid)})
		}
	}
	if flags&0x40 == 0 || plen != 64 || valid == 0 {
		return
	}
	ip, ok := s.identify(Prefix(pfx, 64), 0)
	if !ok {
		return
	}
	i := slices.IndexFunc(v.addrs, func(a *addr6) bool { return a.auto && sameprefix(a.ip, pfx, 64) })
	if a := v.find(ip); a != nil && i < 0 {
		i = slices.Index(v.addrs, a)
	}
	if i >= 0 {
		a := v.addrs[i]
		if !a.auto {
			return
		}
		// 5.5.3 (e): a short valid lifetime is applied only when it is
		// longer than 2 hours or than what remains.
		left := time.Duration(1 << 62)
		if !a.valid.IsZero() {
			left = a.valid.Sub(now)
		}
		nv := lifetime(now, valid)
		switch {
		case valid == 0xffffffff || time.Duration(valid)*time.Second > twoHours || time.Duration(valid)*time.Second > left:
			a.valid = nv
		case left > twoHours:
			a.valid = now.Add(twoHours)
		}
		a.preferred = lifetime(now, pref)
		a.flags &^= IfaFDeprecated
		a.updated = now
		return
	}
	if len(v.addrs) >= mostAddr6 {
		return
	}
	s.addAddr6Locked(ip, 64, 0, true, lifetime(now, valid), lifetime(now, pref))
}

// tick runs DAD completion, router solicitation, neighbor resolution
// retries and lifetimes (from the 50 ms timer loop).
func (v *v6state) tick(s *Stack, now time.Time) {
	if !s.up || s.link == nil {
		return
	}
	llReady := false
	var gone, clash []*addr6
	keep := v.addrs[:0]
	for _, a := range v.addrs {
		if a.flags&IfaFTentative != 0 && a.flags&IfaFDadfailed == 0 && !now.Before(a.dadUntil) {
			a.flags &^= IfaFTentative
			s.tell6(a, false)
		}
		if !a.valid.IsZero() && !now.Before(a.valid) {
			gone = append(gone, a)
			continue // expired
		}
		if a.flags&IfaFDadfailed != 0 && (a.auto || a.ip.isLinkLocal6()) && v.genMode >= GenStable && a.made < dadAgain {
			gone, clash = append(gone, a), append(clash, a)
			continue // somebody has it: another
		}
		if !a.preferred.IsZero() && !now.Before(a.preferred) {
			a.flags |= IfaFDeprecated
		}
		if a.usable() && a.ip.isLinkLocal6() {
			llReady = true
		}
		keep = append(keep, a)
	}
	clear(v.addrs[len(keep):])
	v.addrs = keep
	for _, a := range gone {
		s.gone6(a)
	}
	for _, a := range clash {
		if ip, ok := s.identify(Prefix(a.ip, 64), a.made+1); ok {
			s.addAddr6Locked(ip, 64, a.flags&IfaFPermanent, a.auto, a.valid, a.preferred).made = a.made + 1
		}
	}
	s.mldTick(now)
	v.nd.tick(now, v.retrans, func(ip IP, n *neigh) { s.sendNS(Any6, ip, &solicit{n}) }, func(ip IP) {
		for i := range v.routers {
			if v.routers[i].ip == ip {
				v.routers[i].bad = now.Add(time.Minute)
			}
		}
	})
	if llReady && v.rsSent < rsMax && now.Sub(v.rsAt) >= rsInterval {
		v.rsSent++
		v.rsAt = now
		s.sendRS()
	}
	for _, r := range v.routers {
		if !now.Before(r.until) {
			s.dropRouter(r.ip)
			break // (the others at the next tick)
		}
	}
	kp := v.prefixes[:0]
	for _, p := range v.prefixes {
		if p.until.IsZero() || now.Before(p.until) {
			kp = append(kp, p)
		}
	}
	v.prefixes = kp
	for ip, w := range v.ndWait {
		if now.Sub(w.since) < time.Duration(w.tries)*v.retrans {
			continue
		}
		if w.tries >= ndTries {
			delete(v.ndWait, ip)
			for _, c := range w.conns {
				c.fail(ErrHostUnreach)
			}
			continue
		}
		w.tries++
		s.sendNS(Any6, ip, &solicit{})
	}
}

// Addr6Info describes one IPv6 address (netlink RTM_NEWADDR, if_inet6).
type Addr6Info struct {
	IP               IP
	Prefix           int
	Flags            uint32
	Scope            byte // RT_SCOPE_*
	Ifindex          int
	Valid, Preferred uint32 // seconds left, 0xffffffff: forever
	Created, Updated time.Time
}

// Route6Info describes one IPv6 route of the main table.
type Route6Info struct {
	Dst     IP
	Plen    int
	Gw      IP
	Ifindex int
	Proto   byte   // RTPROT_KERNEL 2, RTPROT_RA 9
	Metric  uint32 // 256 for prefixes, 1024 for the RA default route
	Expires uint32 // seconds, 0: none
	Pref    int    // of a router: 1 high, -1 low
}

// Scope6 is the RT_SCOPE of an IPv6 address.
func Scope6(a IP) byte {
	switch {
	case a == Loopback6:
		return 254 // host
	case a.isLinkLocal6():
		return 253 // link
	case a.b[0] == 0xfe && a.b[1]&0xc0 == 0xc0:
		return 200 // site (fec0::/10, deprecated but QEMU's default prefix)
	}
	return 0 // universe
}

func secsLeft(now, t time.Time) uint32 {
	if t.IsZero() {
		return 0xffffffff
	}
	if d := t.Sub(now); d > 0 {
		return uint32(d / time.Second)
	}
	return 0
}

// Addrs6 lists lo's ::1 (when lo is up) and the interface's addresses.
func (s *Stack) Addrs6() []Addr6Info {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	var out []Addr6Info
	if s.loUp && !s.v6.loOff {
		out = append(out, Addr6Info{IP: Loopback6, Prefix: 128, Flags: IfaFPermanent, Scope: 254, Ifindex: 1,
			Valid: 0xffffffff, Preferred: 0xffffffff})
	}
	// The interface's list is ordered as Linux keeps it (ipv6_link_dev_addr):
	// wider scope first, in the order added within a scope.
	eth := make([]*addr6, len(s.v6.addrs))
	copy(eth, s.v6.addrs)
	sort.SliceStable(eth, func(i, j int) bool { return scopeRank(eth[i].ip) > scopeRank(eth[j].ip) })
	for _, a := range eth {
		out = append(out, a.info(now))
	}
	return out
}

func (a *addr6) info(now time.Time) Addr6Info {
	f := a.flags
	if a.auto {
		f |= IfaFManagetempaddr // as Linux marks SLAAC addresses
	}
	return Addr6Info{IP: a.ip, Prefix: a.plen, Flags: f, Scope: Scope6(a.ip), Ifindex: 2,
		Valid: secsLeft(now, a.valid), Preferred: secsLeft(now, a.preferred), Created: a.created, Updated: a.updated}
}

// scopeRank is Linux's IPV6_ADDR_SCOPE_* value (link 2, site 5, global 14).
func scopeRank(a IP) int {
	switch Scope6(a) {
	case 253:
		return 2
	case 200:
		return 5
	}
	return 14
}

// Routes6 lists the main-table IPv6 routes as Linux shows them (lo's ::1
// has only a local-table route on Linux, not listed in main).
func (s *Stack) Routes6() []Route6Info {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	var out []Route6Info
	for _, p := range s.v6.prefixes {
		r := Route6Info{Dst: p.ip, Plen: p.plen, Ifindex: 2, Proto: 2, Metric: 256}
		if !p.until.IsZero() {
			r.Expires = secsLeft(now, p.until)
		}
		out = append(out, r)
	}
	for _, r := range s.v6.routers {
		out = append(out, Route6Info{Gw: r.ip, Ifindex: 2, Proto: 9, Metric: 1024, Pref: r.pref, Expires: secsLeft(now, r.until)})
	}
	return out
}
