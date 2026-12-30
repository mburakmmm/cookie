package net

import (
	"encoding/binary"
	"math/rand/v2"
	"slices"
	"time"
)

// Multicast Listener Discovery (RFC 3810, and RFC 2710 where a router still
// speaks that): switches pass a group's packets only to where somebody said
// that he listens. The groups are those of the neighbor solicitations for our
// addresses; "all nodes" is never told.

const (
	icmp6Query, icmp6Report1, icmp6Done, icmp6Report2 = 130, 131, 132, 143

	mldIsExclude, mldToInclude, mldToExclude = 2, 3, 4 // records

	mldRobust = 2 // how often a change is told
)

var allMLDv2 = IP{[16]byte{0: 0xff, 1: 0x02, 15: 0x16}}

type group6 struct {
	ip     IP
	refs   int
	tell   int       // how often it is still told that we listen
	tellAt time.Time // when next
	askAt  time.Time // when a query for it is answered; zero: none was
}

// listen6 joins the group of ip's solicitations, leave6 leaves it.
func (s *Stack) listen6(ip IP) {
	g := solicitedNode(ip)
	v := &s.v6
	if i := slices.IndexFunc(v.groups, func(x *group6) bool { return x.ip == g }); i >= 0 {
		v.groups[i].refs++
		return
	}
	x := &group6{ip: g, refs: 1, tell: mldRobust}
	v.groups = append(v.groups, x)
	s.tellGroup(x, time.Now())
}

func (s *Stack) leave6(ip IP) {
	g := solicitedNode(ip)
	v := &s.v6
	i := slices.IndexFunc(v.groups, func(x *group6) bool { return x.ip == g })
	if i < 0 {
		return
	}
	if v.groups[i].refs--; v.groups[i].refs > 0 {
		return
	}
	v.groups = slices.Delete(v.groups, i, i+1)
	if !s.up {
		return
	}
	if time.Now().Before(v.mld1Until) {
		s.sendMLD(allRouters, icmp6Done, g, 0)
	} else {
		s.sendMLD(allMLDv2, icmp6Report2, g, mldToInclude)
	}
}

func (s *Stack) tellGroup(x *group6, now time.Time) {
	x.tell--
	x.tellAt = now.Add(time.Duration(rand.Int64N(int64(time.Second))))
	if now.Before(s.v6.mld1Until) {
		s.sendMLD(x.ip, icmp6Report1, x.ip, 0)
	} else {
		s.sendMLD(allMLDv2, icmp6Report2, x.ip, mldToExclude)
	}
}

// sendMLD sends a report on groups, all with the same record.
func (s *Stack) sendMLD(to IP, kind byte, g IP, record byte) { s.sendMLDs(to, kind, []IP{g}, record) }

func (s *Stack) sendMLDs(to IP, kind byte, l []IP, record byte) {
	if s.link == nil {
		return
	}
	var m []byte
	if kind == icmp6Report2 {
		m = make([]byte, 8, 8+20*len(l))
		m[0] = kind
		binary.BigEndian.PutUint16(m[6:], uint16(len(l)))
		for _, g := range l {
			m = append(append(m, record, 0, 0, 0), g.b[:]...)
		}
	} else {
		m = append([]byte{kind, 0, 0, 0, 0, 0, 0, 0}, l[0].b[:]...)
	}
	src := Any6 // (until our address is known to be nobody else's)
	for _, a := range s.v6.addrs {
		if a.usable() && a.ip.isLinkLocal6() {
			src = a.ip
		}
	}
	binary.BigEndian.PutUint16(m[2:], checksum(m, pseudo(src, to, protoICMPv6, len(m))))
	// The option in front has routers look at it, which are not in the group.
	s.ip6Output(src, to, protoHopOpts, append([]byte{protoICMPv6, 0, 5, 2, 0, 0, 1, 0}, m...), nil, 1, Way{})
}

// mldQuery: a router asks who listens.
func (s *Stack) mldQuery(src IP, hop byte, b []byte) {
	if len(b) < 24 || hop != 1 || !src.isLinkLocal6() {
		return
	}
	v, now := &s.v6, time.Now()
	most := time.Duration(binary.BigEndian.Uint16(b[4:]))
	if len(b) < 28 { // of the first version: it is answered so for some time
		v.mld1Until = now.Add(260 * time.Second)
	} else if most >= 32768 {
		most = (most&0xfff | 0x1000) << (most>>12&7 + 3)
	}
	most = max(most*time.Millisecond, 1)
	g := From16(b[8:24])
	for _, x := range v.groups {
		if g != Any6 && g != x.ip {
			continue
		}
		at := now.Add(time.Duration(rand.Int64N(int64(most))))
		if x.askAt.IsZero() || at.Before(x.askAt) {
			x.askAt = at
		}
	}
}

func (s *Stack) mldTick(now time.Time) {
	v := &s.v6
	var due []IP
	for _, x := range v.groups {
		if x.tell > 0 && !now.Before(x.tellAt) {
			s.tellGroup(x, now)
		}
		if !x.askAt.IsZero() && !now.Before(x.askAt) {
			x.askAt = time.Time{}
			if now.Before(v.mld1Until) {
				s.sendMLD(x.ip, icmp6Report1, x.ip, 0)
			} else {
				due = append(due, x.ip)
			}
		}
	}
	for l := range slices.Chunk(due, 60) {
		s.sendMLDs(allMLDv2, icmp6Report2, l, mldIsExclude)
	}
}
