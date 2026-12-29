package linux

import (
	"errors"
	"math"

	knet "cookie/kernel/net"
)

// Policy rules in rtnetlink (ip-rule(8); linux/fib_rules.h). Refused with
// EOPNOTSUPP: goto and nop, realms, tos, ports and protocols, ranges of users.
// The first rule, the local table's, is always there.

const (
	rtmNewrule, rtmDelrule, rtmGetrule = 32, 33, 34

	fraDst, fraSrc, fraIifname, fraPriority = 1, 2, 3, 6
	fraFwmark, fraFlow, fraSuppressIfgroup  = 10, 11, 13
	fraSuppressPlen, fraTable, fraFwmask    = 14, 15, 16
	fraOifname, fraProtocol                 = 17, 21

	fibRuleInvert, fibRuleIifDetached, fibRuleOifDetached = 2, 8, 16

	rtmgrpIPv4Rule, rtmgrpIPv6Rule = 0x80, 0x40000
	rtTableCompat                  = 252
)

func (w *netNS) nlRuleMsg(typ, flags uint16, seq, pid uint32, r knet.Rule) []byte {
	body := make([]byte, 12)
	body[0], body[1], body[2], body[7] = afInet, byte(r.DstLen), byte(r.SrcLen), r.Action
	if r.V6 {
		body[0] = afInet6
	}
	if body[4] = byte(r.Table); r.Table > 255 {
		body[4] = rtTableCompat
	}
	f := uint32(0)
	if r.Invert {
		f |= fibRuleInvert
	}
	if r.Iif != "" && w.ifIndex(r.Iif) == 0 {
		f |= fibRuleIifDetached
	}
	if r.Oif != "" && w.ifIndex(r.Oif) == 0 {
		f |= fibRuleOifDetached
	}
	put32(body[8:], f)
	m := newNlMsg(typ, flags, seq, pid, body)
	m.attr32(fraTable, r.Table)
	m.attr32(fraSuppressPlen, uint32(r.Suppress))
	m.attr(fraProtocol, []byte{r.Proto})
	if r.Iif != "" {
		m.attr(fraIifname, append([]byte(r.Iif), 0))
	}
	if r.Oif != "" {
		m.attr(fraOifname, append([]byte(r.Oif), 0))
	}
	if r.Prio != 0 {
		m.attr32(fraPriority, r.Prio)
	}
	if r.Mark != 0 {
		m.attr32(fraFwmark, r.Mark)
	}
	if r.Mark != 0 || r.Mask != 0 {
		m.attr32(fraFwmask, r.Mask)
	}
	if r.DstLen != 0 {
		m.attr(fraDst, r.Dst.Bytes())
	}
	if r.SrcLen != 0 {
		m.attr(fraSrc, r.Src.Bytes())
	}
	return m.bytes()
}

// nlRules are the messages of all rules of a family (0: both).
func (w *netNS) nlRules(fam byte, seq, pid uint32) (l [][]byte) {
	for _, v6 := range []bool{false, true} {
		if fam == afInet && v6 || fam == afInet6 && !v6 {
			continue
		}
		local := knet.Rule{V6: v6, Table: knet.TableLocal, Action: knet.RuleTable, Proto: rtprotKernel, Suppress: -1}
		l = append(l, w.nlRuleMsg(rtmNewrule, nlmFMulti, seq, pid, local))
		for _, r := range w.Rules() {
			if r.V6 == v6 {
				l = append(l, w.nlRuleMsg(rtmNewrule, nlmFMulti, seq, pid, r))
			}
		}
	}
	return l
}

// nlRule is RTM_NEWRULE and RTM_DELRULE.
func (w *netNS) nlRule(add bool, flags uint16, body []byte) int64 {
	if len(body) < 12 {
		return -EINVAL
	}
	r := knet.Rule{V6: body[0] == afInet6, DstLen: int(body[1]), SrcLen: int(body[2]), Table: uint32(body[4]), Action: body[7], Suppress: -1}
	size, from := 4, knet.From4
	if r.V6 {
		size, from = 16, knet.From16
	} else if body[0] != afInet {
		return -EAFNOSUPPORT
	}
	if body[3] != 0 || le32(body[8:])&^fibRuleInvert != 0 {
		return -EOPNOTSUPP
	}
	r.Invert = le32(body[8:])&fibRuleInvert != 0
	at := parseAttrs(body[12:])
	_, hasPrio := at[fraPriority]
	_, hasMask := at[fraFwmask]
	_, hasTable := at[fraTable]
	hasTable = hasTable || r.Table != 0
	_, hasSup := at[fraSuppressPlen]
	for k, v := range at {
		n := 4
		switch k {
		case fraDst, fraSrc:
			n = size
		case fraProtocol:
			n = 1
		case fraIifname, fraOifname:
			n = 1
			if len(v) > 16 {
				return -EINVAL
			}
		case fraPriority, fraFwmark, fraFwmask, fraTable, fraSuppressPlen:
		case fraFlow: // realms: none
			if len(v) >= 4 && le32(v) == 0 {
				continue
			}
			return -EOPNOTSUPP
		case fraSuppressIfgroup:
			if len(v) >= 4 && le32(v) == math.MaxUint32 {
				continue
			}
			return -EOPNOTSUPP
		default:
			return -EOPNOTSUPP
		}
		if len(v) < n {
			return -EINVAL
		}
		switch k {
		case fraDst:
			r.Dst = from(v[:n])
		case fraSrc:
			r.Src = from(v[:n])
		case fraIifname:
			r.Iif = string(trimNul(v))
		case fraOifname:
			r.Oif = string(trimNul(v))
		case fraPriority:
			r.Prio = le32(v)
		case fraFwmark:
			if r.Mark = le32(v); r.Mark != 0 && !hasMask {
				r.Mask = math.MaxUint32
			}
		case fraFwmask:
			r.Mask = le32(v)
		case fraTable:
			r.Table = le32(v)
		case fraSuppressPlen:
			r.Suppress = int32(le32(v))
		case fraProtocol:
			r.Proto = v[0]
		}
	}
	if r.DstLen > size*8 || r.SrcLen > size*8 || r.DstLen != 0 && at[fraDst] == nil || r.SrcLen != 0 && at[fraSrc] == nil {
		return -EINVAL
	}
	if r.DstLen == 0 {
		r.Dst = knet.IP{}
	}
	if r.SrcLen == 0 {
		r.Src = knet.IP{}
	}
	typ := uint16(rtmNewrule)
	if add {
		switch r.Action {
		case knet.RuleTable:
			if r.Table == 0 && r.V6 {
				return -EINVAL
			}
		case knet.RuleBlackhole, knet.RuleUnreachable, knet.RuleProhibit, 0: // (0 refuses, as Linux)
		default:
			return -EOPNOTSUPP
		}
		got, e := w.AddRule(r, !hasPrio, flags&nlmFExcl != 0)
		if e != nil {
			return -EEXIST
		}
		r = got
	} else {
		typ = rtmDelrule
		old, e := w.DelRule(func(o knet.Rule) bool {
			return o.V6 == r.V6 && (r.Action == 0 || o.Action == r.Action) && (!hasTable || r.Table == 0 || o.Table == r.Table) && (!hasPrio || o.Prio == r.Prio) &&
				(r.Iif == "" || o.Iif == r.Iif) && (r.Oif == "" || o.Oif == r.Oif) && (r.Mark == 0 || o.Mark == r.Mark) && (r.Mask == 0 || o.Mask == r.Mask) &&
				(r.DstLen == 0 || o.DstLen == r.DstLen && o.Dst == r.Dst) && (r.SrcLen == 0 || o.SrcLen == r.SrcLen && o.Src == r.Src) &&
				(!hasSup || r.Suppress == -1 || o.Suppress == r.Suppress) && (r.Proto == 0 || o.Proto == r.Proto)
		})
		if errors.Is(e, knet.ErrNotFound) {
			return -ENOENT
		}
		r = old
	}
	group := uint32(rtmgrpIPv4Rule)
	if r.V6 {
		group = rtmgrpIPv6Rule
	}
	w.nlNotify(group, func(s, p uint32) []byte { return w.nlRuleMsg(typ, 0, s, p, r) })
	return 0
}

// setTable puts the table's number into a struct rtmsg.
func setTable(body []byte, table uint32) {
	if body[4] = byte(table); table > 255 {
		body[4] = rtTableCompat
	}
}
