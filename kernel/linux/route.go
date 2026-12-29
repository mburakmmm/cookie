package linux

import (
	"cmp"
	"errors"
	"slices"

	knet "cookie/kernel/net"
)

// Routes in rtnetlink. The card's own (its subnet, its router) are in
// netlink.go; here are all others: to what is behind a tun, through other
// neighbors of the card, to nowhere, and those of other tables (rules.go). One
// way for each destination and metric; the local table cannot be changed.

const (
	rtnhOnlink = 4
)

// nlRoutes are all tables but the local one for IPv4, in Linux's order: by destination, the
// longer prefix first, then by metric.
func (w *netNS) nlRoutes() []nlRoute {
	r := w.cardRoutes4()
	for i := range r {
		r[i].table, r[i].typ = knet.TableMain, knet.RouteUnicast
	}
	for _, x := range w.Routes() {
		if x.Dst.Is4() {
			r = append(r, info4(x))
		}
	}
	slices.SortStableFunc(r, func(a, b nlRoute) int {
		return cmp.Or(cmp.Compare(a.table&255, b.table&255), cmp.Compare(a.dst.U32(), b.dst.U32()), cmp.Compare(b.dstLen, a.dstLen), cmp.Compare(a.metric, b.metric))
	})
	return r
}

func info4(x knet.Route) nlRoute {
	return nlRoute{dst: x.Dst, dstLen: x.Plen, gw: x.Gw, src: x.Src, proto: x.Proto, scope: x.Scope, metric: x.Metric, hasPrio: x.Metric != 0, oif: x.Ifindex, table: x.Table, typ: max(x.Type, knet.RouteUnicast)}
}

// added6 are the added routes for IPv6.
func (w *netNS) added6() (l []knet.Route) {
	for _, x := range w.Routes() {
		if !x.Dst.Is4() {
			l = append(l, x)
		}
	}
	return l
}

// nlAdded6 is such a route's message.
func nlAdded6(typ, flags uint16, seq, pid uint32, x knet.Route) []byte {
	r := knet.Route6Info{Dst: x.Dst, Plen: x.Plen, Gw: x.Gw, Ifindex: x.Ifindex, Proto: x.Proto, Metric: x.Metric}
	failed := int64(0)
	switch x.Type {
	case knet.RouteBlackhole:
		failed = -EINVAL
	case knet.RouteUnreachable:
		failed = -EHOSTUNREACH
	case knet.RouteProhibit:
		failed = -EACCES
	case knet.RouteThrow:
		failed = -EAGAIN
	}
	if failed != 0 {
		r.Ifindex = knet.IfLo
	}
	return nlRoute6(typ, flags, seq, pid, r, x.Table, max(x.Type, knet.RouteUnicast), int32(failed), x.Src)
}

// nlRoute is RTM_NEWROUTE and RTM_DELROUTE.
func (w *netNS) nlRoute(add bool, flags uint16, body []byte) int64 {
	if len(body) < 12 {
		return -EINVAL
	}
	fam, size, any := body[0], 4, knet.Any4
	switch fam {
	case afInet:
	case afInet6:
		size, any = 16, knet.Any6
	default:
		return -EAFNOSUPPORT
	}
	at := parseAttrs(body[12:])
	table := uint32(body[4])
	if v := at[rtaTable]; len(v) >= 4 {
		table = le32(v)
	}
	if table == 0 {
		table = rtTableMain
	}
	switch body[7] {
	case knet.RouteUnicast, knet.RouteBlackhole, knet.RouteUnreachable, knet.RouteProhibit, knet.RouteThrow:
	case 0:
		if add {
			return -EINVAL
		}
	default:
		return -EOPNOTSUPP
	}
	if table == rtTableLocal || body[3] != 0 {
		return -EOPNOTSUPP
	}
	nowhere := body[7] > knet.RouteUnicast
	for k := range at {
		switch k {
		case rtaDst, rtaOif, rtaGateway, rtaPriority, rtaPrefsrc, rtaTable:
		case rtaPref, rtaCacheinfo:
			if fam != afInet6 {
				return -EOPNOTSUPP
			}
		default:
			return -EOPNOTSUPP
		}
	}
	bad := false
	addr := func(k uint16) knet.IP {
		v, ok := at[k]
		switch {
		case !ok:
			return any
		case len(v) != size:
			bad = true
			return any
		case size == 4:
			return knet.From4(v)
		}
		return knet.From16(v)
	}
	num := func(k uint16) (uint32, bool) {
		if v := at[k]; len(v) >= 4 {
			return le32(v), true
		}
		return 0, false
	}
	r := knet.Route{Dst: addr(rtaDst), Plen: int(body[1]), Gw: addr(rtaGateway), Src: addr(rtaPrefsrc), Proto: body[5], Scope: body[6], Type: body[7], Table: table}
	if bad || r.Plen > size*8 {
		return -EINVAL
	}
	oif, hasOif := num(rtaOif)
	prio, hasPrio := num(rtaPriority)
	r.Ifindex, r.Metric = int(oif), prio
	cardGw := func() bool { // the card's router
		_, _, gw, _, _ := w.Config()
		return fam == afInet && r.Plen == 0 && table == rtTableMain && !nowhere && w.nic && (!hasOif || oif == 2) && (gw.IsZero() || !hasPrio && !add || w.gwMetric == prio)
	}
	if add {
		if nowhere {
			if fam == afInet && (hasOif || !r.Gw.IsZero()) {
				return -EINVAL
			}
			r.Ifindex, r.Gw = 0, any
		} else if !hasOif {
			if r.Gw.IsZero() {
				return -ENODEV
			}
			if r.Ifindex = w.Neighbor(r.Gw); r.Ifindex == 0 {
				if fam == afInet6 {
					return -EHOSTUNREACH
				}
				return -ENETUNREACH
			}
		}
		if r.Ifindex == 2 && cardGw() {
			return w.nlChangeRoute(true, flags, body)
		}
		if !nowhere && (w.ifName(r.Ifindex) == "" || r.Ifindex == 1) {
			return -ENODEV
		}
		if fam == afInet6 && !hasPrio {
			r.Metric = 1024
		}
		if r.Ifindex == 2 && fam == afInet && table == rtTableMain {
			if ip, mask, _, _, _ := w.Config(); r.Plen == maskLen(mask) && r.Metric == 0 && !ip.IsZero() && knet.SameNet4(r.Dst, ip, mask) {
				return -EEXIST // its subnet
			}
		}
		e := w.AddRoute(r, le32(body[8:])&rtnhOnlink != 0, flags&nlmFExcl != 0, flags&nlmFReplace != 0, flags&nlmFCreate != 0)
		switch {
		case errors.Is(e, knet.ErrExist):
			return -EEXIST
		case errors.Is(e, knet.ErrNetDown):
			return -ENETDOWN
		case errors.Is(e, knet.ErrNotFound):
			return -ENOENT
		case errors.Is(e, knet.ErrNetUnreach) && fam == afInet6:
			return -EHOSTUNREACH
		case errors.Is(e, knet.ErrNoDev):
			return -ENODEV
		case e != nil:
			return sockErrno(e)
		}
	} else {
		old, e := w.DelRoute(func(o knet.Route) bool {
			return o.Table == table && (r.Type == 0 || max(o.Type, 1) == r.Type) && o.Dst == r.Dst && o.Plen == r.Plen && (!hasOif || o.Ifindex == r.Ifindex) && (!hasPrio || prio == 0 || o.Metric == prio) &&
				(r.Gw.IsZero() || o.Gw == r.Gw) && (r.Src.IsZero() || o.Src == r.Src) && (r.Proto == 0 || o.Proto == r.Proto) &&
				(fam == afInet6 || body[6] == 255 || o.Scope == r.Scope)
		})
		if e != nil {
			if cardGw() || r.Plen != 0 && fam == afInet && table == rtTableMain && w.onCard(r) {
				return w.nlChangeRoute(false, flags, body)
			}
			return -ESRCH
		}
		r = old
	}
	typ := uint16(rtmDelroute)
	if add {
		typ = rtmNewroute
	}
	if fam == afInet6 {
		w.nlNotify(rtmgrpIPv6, func(s, p uint32) []byte { return nlAdded6(typ, 0, s, p, r) })
		return 0
	}
	w.nlNotify(rtmgrpIPv4Route, func(s, p uint32) []byte {
		return w.nlRouteMsg(typ, 0, s, p, info4(r))
	})
	return 0
}

// onCard: r is the card's subnet.
func (w *netNS) onCard(r knet.Route) bool {
	ip, mask, _, _, _ := w.Config()
	return w.nic && !ip.IsZero() && r.Plen == maskLen(mask) && knet.SameNet4(r.Dst, ip, mask) && (r.Ifindex == 0 || r.Ifindex == 2)
}

// nlAddr is RTM_NEWADDR and RTM_DELADDR for a tun.
func (d *tunDev) nlAddr(add bool, flags uint16, body []byte) int64 {
	size := 4
	switch body[0] {
	case afInet:
	case afInet6:
		size = 16
	default:
		return -EAFNOSUPPORT
	}
	at := parseAttrs(body[8:])
	for k := range at {
		switch k {
		case ifaLocal, ifaAddress, ifaBroadcast, ifaLabel, ifaFlags, ifaCacheinfo:
		default:
			return -EOPNOTSUPP
		}
	}
	local, peer := at[ifaLocal], at[ifaAddress]
	if local == nil {
		local = peer
	}
	if peer == nil {
		peer = local
	}
	plen := int(body[1])
	if len(local) != size || len(peer) != size || plen > size*8 {
		return -EINVAL
	}
	from := knet.From4
	if size == 16 {
		from = knet.From16
	}
	return d.changeAddr(add, flags, from(local), from(peer), plen)
}
