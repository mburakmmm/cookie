package linux

import "encoding/binary"

// NETLINK_GENERIC: a socket where families of messages are found by name.
// There are two: nlctrl, which tells about the others, and nl80211 (Wi-Fi,
// in wifi.go).

const (
	netlinkGeneric = 16

	solNetlink                                  = 270
	netlinkAddMembership, netlinkDropMembership = 1, 2

	genlCtrl, genl80211 = 0x10, 0x1c // families; programs ask for the second

	ctrlNewFamily, ctrlGetFamily = 1, 3

	ctrlFamilyID, ctrlFamilyName = 1, 2
	ctrlVersion, ctrlHdrSize     = 3, 4
	ctrlMaxAttr, ctrlOps         = 5, 6
	ctrlGroups                   = 7

	// Multicast groups: their numbers (a socket's mask has bit number-1).
	groupNotify                              = 2
	groupConfig, groupScan, groupMLME        = 3, 4, 5
	genlGroups                        uint32 = 1<<(groupNotify-1) | 1<<(groupConfig-1) | 1<<(groupScan-1) | 1<<(groupMLME-1)

	opAdmin, opDo, opDump = 1, 2, 4 // GENL_*
)

type genlOp struct {
	id    uint8
	flags uint32
}

type genlGroup struct {
	name string
	id   uint32
}

type genlFamily struct {
	id, version, maxAttr uint32
	name                 string
	ops                  []genlOp
	groups               []genlGroup
}

var genlFamilies = []*genlFamily{
	{id: genlCtrl, version: 2, maxAttr: 10, name: "nlctrl", ops: []genlOp{{ctrlGetFamily, opDo | opDump}}, groups: []genlGroup{{"notify", groupNotify}}},
	{id: genl80211, version: 1, maxAttr: nlaMax, name: "nl80211", ops: wifiOps, groups: []genlGroup{{"config", groupConfig}, {"scan", groupScan}, {"mlme", groupMLME}}},
}

// nest puts attributes into one.
func (m *nlMsg) nest(typ uint16, f func()) {
	at := len(m.b)
	m.b = append(m.b, 0, 0, 0, 0)
	binary.LittleEndian.PutUint16(m.b[at+2:], typ)
	f()
	binary.LittleEndian.PutUint16(m.b[at:], uint16(len(m.b)-at))
}

func (m *nlMsg) attr16(typ, v uint16) { m.attr(typ, binary.LittleEndian.AppendUint16(nil, v)) }
func (m *nlMsg) attrStr(typ uint16, s string) {
	m.attr(typ, append([]byte(s), 0))
}

func newGenl(family uint16, cmd, version uint8, flags uint16, seq, pid uint32) *nlMsg {
	return newNlMsg(family, flags, seq, pid, []byte{cmd, version, 0, 0})
}

func (f *genlFamily) describe(flags uint16, seq, pid uint32) []byte {
	m := newGenl(genlCtrl, ctrlNewFamily, 2, flags, seq, pid)
	m.attrStr(ctrlFamilyName, f.name)
	m.attr16(ctrlFamilyID, uint16(f.id))
	m.attr32(ctrlVersion, f.version)
	m.attr32(ctrlHdrSize, 0)
	m.attr32(ctrlMaxAttr, f.maxAttr)
	m.nest(ctrlOps, func() {
		for i, o := range f.ops {
			m.nest(uint16(i+1), func() { m.attr32(1, uint32(o.id)); m.attr32(2, o.flags) })
		}
	})
	m.nest(ctrlGroups, func() {
		for i, g := range f.groups {
			m.nest(uint16(i+1), func() { m.attr32(2, g.id); m.attrStr(1, g.name) })
		}
	})
	return m.bytes()
}

// genlRequest answers one request. What there is to say comes first, then,
// if it was asked for, that all is well; or else only the error.
func (k *Kernel) genlRequest(t *Thread, n *netlinkSock, req []byte) {
	typ, flags := binary.LittleEndian.Uint16(req[4:]), binary.LittleEndian.Uint16(req[6:])
	seq := le32(req[8:])
	if flags&nlmFRequest == 0 || typ < 16 {
		return
	}
	dump := flags&nlmFDump == nlmFDump
	out, e := k.genlDo(t, n, typ, dump, seq, req[16:])
	if e != 0 {
		k.nlErr(n, req, e)
		return
	}
	if dump { // as many as a usual buffer holds in each datagram
		out = append(out, newNlMsg(nlmsgDone, nlmFMulti, seq, n.portID, make([]byte, 4)).bytes())
		var d []byte
		for _, m := range out {
			if len(d) > 0 && len(d)+len(m) > 4096 {
				n.put(d)
				d = nil
			}
			d = append(d, m...)
		}
		n.put(d)
		return
	}
	for _, m := range out {
		n.put(m)
	}
	if flags&nlmFAck != 0 {
		k.nlErr(n, req, 0)
	}
}

func (k *Kernel) genlDo(t *Thread, n *netlinkSock, family uint16, dump bool, seq uint32, b []byte) ([][]byte, int64) {
	var f *genlFamily
	for _, x := range genlFamilies {
		if x.id == uint32(family) {
			f = x
		}
	}
	if f == nil {
		return nil, -ENOENT
	}
	if len(b) < 4 {
		return nil, -EINVAL
	}
	cmd, attrs := b[0], parseAttrs(b[4:])
	want := uint32(opDo)
	if dump {
		want = opDump
	}
	known := false
	for _, o := range f.ops {
		if o.id == cmd && o.flags&want != 0 {
			if known = true; o.flags&opAdmin != 0 && !t.cred.can(capNetAdmin) {
				return nil, -EPERM
			}
		}
	}
	if !known {
		return nil, -EOPNOTSUPP
	}
	if family == genl80211 {
		return k.wifiDo(n, cmd, dump, seq, attrs)
	}
	var out [][]byte
	for _, f := range genlFamilies {
		if dump {
			out = append(out, f.describe(nlmFMulti, seq, n.portID))
			continue
		}
		id, name := attrs[ctrlFamilyID], attrs[ctrlFamilyName]
		if id == nil && name == nil {
			return nil, -EINVAL
		}
		if len(id) >= 2 && uint32(binary.LittleEndian.Uint16(id)) == f.id || name != nil && string(trimNul(name)) == f.name {
			return [][]byte{f.describe(0, seq, n.portID)}, 0
		}
	}
	if !dump {
		return nil, -ENOENT
	}
	return out, 0
}

// genlNotify tells those who listen to a group.
func (k *Kernel) genlNotify(group uint32, m []byte) {
	told := false
	for _, s := range k.nl.socks {
		if s.proto == netlinkGeneric && s.groups>>(group-1)&1 != 0 {
			s.put(m)
			told = true
		}
	}
	if told {
		k.anyChangedLocked()
	}
}
