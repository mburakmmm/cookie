package net

import (
	"encoding/binary"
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
// use_tempaddr 0). Neighbors are resolved with NS/NA (RFC 4861, 3 tries,
// 1 s apart); ::1 lives on lo. Extension headers other than hop-by-hop
// options are not processed (fragments are dropped, as IPv4 fragments
// are), MLD reports are not sent (QEMU's user network does not need
// them) and there is no neighbor unreachability detection (an entry is
// kept until the link goes down): listed in the M07R report.

const (
	protoHopOpts, protoICMPv6, protoFrag, protoNoNext = 0, 58, 44, 59

	icmp6EchoReq, icmp6EchoRep                  = 128, 129
	icmp6RS, icmp6RA, icmp6NS, icmp6NA          = 133, 134, 135, 136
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
}

type prefix6 struct {
	ip    IP
	plen  int
	until time.Time // zero: forever
}

type v6state struct {
	addrs       []*addr6
	prefixes    []prefix6
	router      IP
	routerUntil time.Time
	hopLimit    byte
	linkMTU     int
	nd          map[IP][6]byte
	ndWait      map[IP]*arpPending
	rsSent      int
	rsAt        time.Time
}

func (v *v6state) init() {
	v.nd, v.ndWait = map[IP][6]byte{}, map[IP]*arpPending{}
	v.hopLimit, v.linkMTU = defaultHopLim6, mtu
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
	v := &s.v6
	if !up {
		v.addrs, v.prefixes, v.router = nil, nil, Any6
		v.nd, v.ndWait = map[IP][6]byte{}, map[IP]*arpPending{}
		v.rsSent = 0
		return
	}
	ll := eui64(IP{[16]byte{0: 0xfe, 1: 0x80}}, s.MAC)
	s.addAddr6Locked(ll, 64, IfaFPermanent, false, time.Time{}, time.Time{})
	v.prefixes = append(v.prefixes, prefix6{ip: IP{[16]byte{0: 0xfe, 1: 0x80}}, plen: 64})
}

// addAddr6Locked adds a tentative address and starts DAD for it.
func (s *Stack) addAddr6Locked(ip IP, plen int, flags uint32, auto bool, valid, pref time.Time) *addr6 {
	now := time.Now()
	a := &addr6{ip: ip, plen: plen, flags: flags | IfaFTentative, dadUntil: now.Add(dadTime),
		valid: valid, preferred: pref, created: now, updated: now, auto: auto}
	s.v6.addrs = append(s.v6.addrs, a)
	s.sendNS(Any6, ip, false) // DAD probe: from ::, no link-layer option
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
		return s.loUp
	}
	a := s.v6.find(dst)
	return a != nil && a.usable() && s.up
}

// onLink reports whether dst is reached directly (link-local, or inside an
// on-link prefix).
func (v *v6state) onLink(dst IP) bool {
	if dst.isLinkLocal6() || dst.isMulticast6() {
		return true
	}
	for _, p := range v.prefixes {
		if sameprefix(dst, p.ip, p.plen) {
			return true
		}
	}
	return false
}

// srcFor6 picks the source for dst (RFC 6724, reduced to the cases one
// interface has: same scope first, preferred over deprecated); false when
// no address or route fits.
func (s *Stack) srcFor6(dst IP) (IP, bool) {
	v := &s.v6
	if dst == Loopback6 {
		return Loopback6, s.loUp
	}
	if a := v.find(dst); a != nil && a.usable() {
		return dst, true
	}
	if !s.up {
		return Any6, false
	}
	if !v.onLink(dst) && v.router == Any6 {
		return Any6, false // no route (ENETUNREACH)
	}
	var best *addr6
	for _, a := range v.addrs {
		if !a.usable() || a.ip.isLinkLocal6() != (dst.isLinkLocal6() || dst.isMulticast6() && dst.b[1]&0xf == 2) {
			continue
		}
		if best == nil || best.flags&IfaFDeprecated != 0 && a.flags&IfaFDeprecated == 0 {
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

// ip6Output sends an IPv6 packet; hop 0 is the default hop limit.
func (s *Stack) ip6Output(src, dst IP, nh byte, payload []byte, conn *TCPConn, hop byte) error {
	v := &s.v6
	if hop == 0 {
		hop = v.hopLimit
	}
	p := make([]byte, 40+len(payload))
	p[0] = 0x60
	binary.BigEndian.PutUint16(p[4:], uint16(len(payload)))
	p[6], p[7] = nh, hop
	copy(p[8:], src.b[:])
	copy(p[24:], dst.b[:])
	copy(p[40:], payload)
	if s.local6(dst) {
		s.loopq = append(s.loopq, p)
		return nil
	}
	if !s.up {
		return ErrNetUnreach
	}
	if dst.isMulticast6() {
		s.sendEth([6]byte{0x33, 0x33, dst.b[12], dst.b[13], dst.b[14], dst.b[15]}, ethIPv6, p)
		return nil
	}
	hopIP := dst
	if !v.onLink(dst) {
		if v.router == Any6 {
			return ErrNetUnreach
		}
		hopIP = v.router
	}
	if mac, ok := v.nd[hopIP]; ok {
		s.sendEth(mac, ethIPv6, p)
		return nil
	}
	w := v.ndWait[hopIP]
	if w == nil {
		w = &arpPending{since: time.Now(), tries: 1}
		v.ndWait[hopIP] = w
		s.sendNS(src, hopIP, true)
	}
	if len(w.frames) < 16 {
		w.frames = append(w.frames, p)
	}
	if conn != nil {
		w.conns = append(w.conns, conn)
	}
	return nil
}

// icmp6Send sends an ICMPv6 message (checksum filled in).
func (s *Stack) icmp6Send(src, dst IP, m []byte, hop byte) {
	m[2], m[3] = 0, 0
	binary.BigEndian.PutUint16(m[2:], checksum(m, pseudo(src, dst, protoICMPv6, len(m))))
	s.ip6Output(src, dst, protoICMPv6, m, nil, hop)
}

// sendNS solicits target: address resolution (to its solicited-node
// group, with our link-layer address) or, from ::, a DAD probe.
func (s *Stack) sendNS(src, target IP, lla bool) {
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
			if src, _ = s.srcFor6(target); src == Any6 {
				return
			}
		}
		m[24], m[25] = ndOptSLLA, 1
		copy(m[26:], s.MAC[:])
	}
	s.icmp6Send(src, solicitedNode(target), m, 255)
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
	if src.isMulticast6() {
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
	if nh == protoHopOpts { // skip hop-by-hop options (e.g. MLD's router alert)
		if len(body) < 8 {
			return
		}
		l := 8 * (int(body[1]) + 1)
		if l > len(body) {
			return
		}
		nh, body = body[0], body[l:]
	}
	if len(s.raw) > 0 && (dst.isMulticast6() || s.local6(dst)) {
		s.rawInput(src, dst, nh, hop, body, body)
	}
	switch nh {
	case protoICMPv6:
		s.icmp6Input(src, dst, hop, body, smac)
	case protoUDP:
		if s.local6(dst) {
			s.udpInput(src, dst, body)
		}
	case protoTCP:
		if s.local6(dst) {
			s.tcpInput(src, dst, body)
		}
	default: // fragments and other extension headers: not processed
		s.Stats.RxDropped++
	}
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
	switch b[0] {
	case icmp6EchoReq:
		if dst.isMulticast6() {
			var ok bool
			if dst, ok = s.srcFor6(src); !ok {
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
			s.learn(src, [6]byte(o[2:8]))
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
		if _, known := v.nd[target]; known || v.ndWait[target] != nil {
			s.learn(target, mac)
		}
	case icmp6RA:
		if hop != 255 || len(b) < 16 || !src.isLinkLocal6() {
			return
		}
		s.raInput(src, b, smac)
	}
}

// learn records a neighbor and sends what waited for it.
func (s *Stack) learn(ip IP, mac [6]byte) {
	v := &s.v6
	v.nd[ip] = mac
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
	if lt := binary.BigEndian.Uint16(b[6:]); lt != 0 {
		v.router, v.routerUntil = src, now.Add(time.Duration(lt)*time.Second)
	} else if v.router == src {
		v.router = Any6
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
	s.learn(src, mac)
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
	ip := eui64(pfx, s.MAC)
	if a := v.find(ip); a != nil {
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
	s.addAddr6Locked(ip, 64, 0, true, lifetime(now, valid), lifetime(now, pref))
}

// tick runs DAD completion, router solicitation, neighbor resolution
// retries and lifetimes (from the 50 ms timer loop).
func (v *v6state) tick(s *Stack, now time.Time) {
	if !s.up || s.link == nil {
		return
	}
	llReady := false
	keep := v.addrs[:0]
	for _, a := range v.addrs {
		if a.flags&IfaFTentative != 0 && a.flags&IfaFDadfailed == 0 && !now.Before(a.dadUntil) {
			a.flags &^= IfaFTentative
		}
		if !a.valid.IsZero() && !now.Before(a.valid) {
			continue // expired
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
	if llReady && v.rsSent < rsMax && now.Sub(v.rsAt) >= rsInterval {
		v.rsSent++
		v.rsAt = now
		s.sendRS()
	}
	if v.router != Any6 && !now.Before(v.routerUntil) {
		v.router = Any6
	}
	kp := v.prefixes[:0]
	for _, p := range v.prefixes {
		if p.until.IsZero() || now.Before(p.until) {
			kp = append(kp, p)
		}
	}
	v.prefixes = kp
	for ip, w := range v.ndWait {
		if now.Sub(w.since) < time.Duration(w.tries)*ndRetry {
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
		s.sendNS(Any6, ip, true)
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
	if s.loUp {
		out = append(out, Addr6Info{IP: Loopback6, Prefix: 128, Flags: IfaFPermanent, Scope: 254, Ifindex: 1,
			Valid: 0xffffffff, Preferred: 0xffffffff})
	}
	// The interface's list is ordered as Linux keeps it (ipv6_link_dev_addr):
	// wider scope first, in the order added within a scope.
	eth := make([]*addr6, len(s.v6.addrs))
	copy(eth, s.v6.addrs)
	sort.SliceStable(eth, func(i, j int) bool { return scopeRank(eth[i].ip) > scopeRank(eth[j].ip) })
	for _, a := range eth {
		f := a.flags
		if a.auto {
			f |= IfaFManagetempaddr // as Linux marks SLAAC addresses
		}
		out = append(out, Addr6Info{IP: a.ip, Prefix: a.plen, Flags: f, Scope: Scope6(a.ip), Ifindex: 2,
			Valid: secsLeft(now, a.valid), Preferred: secsLeft(now, a.preferred), Created: a.created, Updated: a.updated})
	}
	return out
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
	if v := &s.v6; v.router != Any6 {
		out = append(out, Route6Info{Plen: 0, Gw: v.router, Ifindex: 2, Proto: 9, Metric: 1024, Expires: secsLeft(now, v.routerUntil)})
	}
	return out
}

// MTU6 is the path MTU used for IPv6 on the interface.
func (s *Stack) mtu6Locked(dst IP) int {
	if s.local6(dst) {
		return 65536
	}
	return s.v6.linkMTU
}
