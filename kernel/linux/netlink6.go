package linux

import (
	"fmt"
	"strings"
	"time"

	knet "cookie/kernel/net"
)

// IPv6 in rtnetlink (RTM_GETADDR / RTM_GETROUTE dumps, AF_INET6) and
// /proc/net/if_inet6. The addresses and routes are the stack's own (link
// local, SLAAC, the RA default router, ::1); changing eth0's through
// netlink (ip -6 addr add) is not provided and answers EOPNOTSUPP, and no
// notifications come of what changes there by itself.

const (
	ifaCacheinfo, ifaFlags = 6, 8
	rtaCacheinfo, rtaPref  = 12, 20
	rtprotRA               = 9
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
	m.attr(rtaPref, []byte{0}) // ICMPV6_ROUTER_PREF_MEDIUM
	return m.bytes()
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
