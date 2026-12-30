package linux

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	knet "cookie/kernel/net"
)

// IPv6 in rtnetlink (RTM_GETADDR / RTM_GETROUTE dumps, AF_INET6) and
// /proc/net/if_inet6. The addresses and routes are the stack's own (link
// local, SLAAC, the RA default router, ::1, and those given with ip -6 addr
// add). What changes by itself is told to who listens, as are the options of
// Router Advertisements that are for programs.

const (
	ifaCacheinfo, ifaFlags = 6, 8
	rtaCacheinfo, rtaPref  = 12, 20
	rtprotRA               = 9

	rtmgrpNDOpt     = 1 << 19 // RTNLGRP_ND_USEROPT
	rtmNewnduseropt = 68
)

func (w *netNS) nlAddrs6() []knet.Addr6Info {
	if !w.nic {
		var lo []knet.Addr6Info
		for _, a := range w.Addrs6() {
			if a.Ifindex == 1 {
				lo = append(lo, a)
			}
		}
		return lo
	}
	return w.Addrs6()
}

// hundredths is t as hundredths of a second since boot (ifa_cacheinfo).
func hundredths(t time.Time) uint32 {
	if t.IsZero() {
		t = bootTime
	}
	return uint32(t.Sub(bootTime) / (10 * time.Millisecond))
}

func nlAddr6Msg(typ, flags uint16, seq, pid uint32, a knet.Addr6Info) []byte {
	body := make([]byte, 8)
	body[0], body[1], body[2], body[3] = afInet6, byte(a.Prefix), byte(a.Flags), a.Scope
	put32(body[4:], uint32(a.Ifindex))
	m := newNlMsg(typ, flags, seq, pid, body)
	m.attr(ifaAddress, a.IP.Bytes())
	ci := make([]byte, 16) // struct ifa_cacheinfo
	put32(ci[0:], a.Preferred)
	put32(ci[4:], a.Valid)
	put32(ci[8:], hundredths(a.Created))
	put32(ci[12:], hundredths(a.Updated))
	m.attr(ifaCacheinfo, ci)
	m.attr32(ifaFlags, a.Flags)
	return m.bytes()
}

func (w *netNS) nlRoutes6() []knet.Route6Info {
	var out []knet.Route6Info
	for _, r := range w.Routes6() {
		if r.Ifindex == 1 || w.nic {
			out = append(out, r)
		}
	}
	return out
}

func nlRoute6Msg(typ, flags uint16, seq, pid uint32, r knet.Route6Info) []byte {
	return nlRoute6(typ, flags, seq, pid, r, rtTableMain, rtnUnicast, 0, knet.IP{})
}

func nlRoute6(typ, flags uint16, seq, pid uint32, r knet.Route6Info, table uint32, kind byte, failed int32, src knet.IP) []byte {
	body := make([]byte, 12)
	body[0], body[1], body[4], body[5], body[6], body[7] = afInet6, byte(r.Plen), rtTableMain, r.Proto, rtScopeUniverse, kind
	setTable(body, table)
	m := newNlMsg(typ, flags, seq, pid, body)
	m.attr32(rtaTable, table)
	if r.Plen > 0 {
		m.attr(rtaDst, r.Dst.Bytes())
	}
	if !src.IsZero() {
		m.attr(rtaPrefsrc, src.Bytes())
	}
	m.attr32(rtaPriority, r.Metric)
	if !r.Gw.IsZero() {
		m.attr(rtaGateway, r.Gw.Bytes())
	}
	m.attr32(rtaOif, uint32(r.Ifindex))
	ci := make([]byte, 32) // struct rta_cacheinfo: clntref, lastuse, expires (clock ticks), error, used, id, ts, tsage
	put32(ci[8:], r.Expires*100)
	put32(ci[12:], uint32(failed))
	m.attr(rtaCacheinfo, ci)
	m.attr(rtaPref, []byte{map[int]byte{1: 1, -1: 3}[r.Pref]}) // ICMPV6_ROUTER_PREF_
	return m.bytes()
}

// nlEvent6 tells of what changed by itself.
func (w *netNS) nlEvent6(e knet.Event6) {
	switch {
	case e.Addr != nil:
		typ := uint16(rtmNewaddr)
		if e.Gone {
			typ = rtmDeladdr
		}
		w.nlNotify(rtmgrpIPv6Ifaddr, func(s, p uint32) []byte { return nlAddr6Msg(typ, 0, s, p, *e.Addr) })
	case e.Route != nil:
		typ := uint16(rtmNewroute)
		if e.Gone {
			typ = rtmDelroute
		}
		w.nlNotify(rtmgrpIPv6, func(s, p uint32) []byte { return nlRoute6Msg(typ, 0, s, p, *e.Route) })
	case e.Opt != nil:
		w.nlNotify(rtmgrpNDOpt, func(s, p uint32) []byte {
			body := make([]byte, 16, 16+len(e.Opt)) // struct nduseroptmsg
			body[0], body[8] = afInet6, e.Code
			binary.LittleEndian.PutUint16(body[2:], uint16(len(e.Opt)))
			put32(body[4:], knet.IfCard)
			m := newNlMsg(rtmNewnduseropt, 0, s, p, append(body, e.Opt...))
			m.attr(1, e.Src.Bytes()) // NDUSEROPT_SRCADDR
			return m.bytes()
		})
	}
}

// nlChangeAddr6 is RTM_NEWADDR and RTM_DELADDR for the card.
func (w *netNS) nlChangeAddr6(add bool, flags uint16, body []byte) int64 {
	at := parseAttrs(body[8:])
	raw := at[ifaLocal]
	if raw == nil {
		raw = at[ifaAddress]
	}
	if len(raw) != 16 || body[1] > 128 {
		return -EINVAL
	}
	have := uint32(body[2])
	valid, pref := uint32(math.MaxUint32), uint32(math.MaxUint32)
	for typ, b := range at {
		switch {
		case typ == ifaLocal || typ == ifaAddress:
		case typ == ifaFlags && len(b) == 4:
			have = le32(b)
		case typ == ifaCacheinfo && len(b) == 16:
			if pref, valid = le32(b), le32(b[4:]); valid == 0 || pref > valid {
				return -EINVAL
			}
		default:
			return -EOPNOTSUPP
		}
	}
	const nodad = 2
	if have&^(nodad|knet.IfaFPermanent) != 0 || at[ifaAddress] != nil && at[ifaLocal] != nil && string(at[ifaAddress]) != string(at[ifaLocal]) {
		return -EOPNOTSUPP // (temporary ones, a peer)
	}
	if le32(body[4:]) == 1 {
		return -EOPNOTSUPP // lo has ::1 only
	}
	if le32(body[4:]) != knet.IfCard || !w.nic {
		return -ENODEV
	}
	ip := knet.From16(raw)
	if !add {
		return sockErrno(w.DelAddr6(ip, int(body[1])))
	}
	secs := func(n uint32) time.Duration {
		if n == math.MaxUint32 {
			return 0
		}
		return time.Duration(n) * time.Second
	}
	e := w.AddAddr6(ip, int(body[1]), have&nodad != 0, secs(valid), max(secs(pref), 1)*time.Duration(b2i(pref != math.MaxUint32)), flags&nlmFReplace != 0)
	if errors.Is(e, knet.ErrExist) {
		return -EEXIST
	}
	return sockErrno(e)
}

// procIfInet6 is /proc/net/if_inet6: address, ifindex, prefix length,
// scope (IPV6_ADDR_* bits), flags, device.
func procIfInet6(k *Kernel, p *Process) string {
	var lines []string
	w := p.netw(k)
	l := w.nlAddrs6()
	for _, d := range w.tuns {
		for _, a := range d.State().Addrs {
			if !a.IP.Is4() {
				l = append(l, d.info6(a))
			}
		}
	}
	for _, a := range l {
		scope := map[byte]int{254: 0x10, 253: 0x20, 200: 0x40}[a.Scope]
		dev := w.ifName(a.Ifindex)
		ip := a.IP.As16()
		lines = append(lines, fmt.Sprintf("%x %02x %02x %02x %02x %8s\n", ip[:], a.Ifindex, a.Prefix, scope, a.Flags&0xff, dev))
	}
	return strings.Join(lines, "")
}
