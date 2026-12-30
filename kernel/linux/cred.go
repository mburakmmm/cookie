package linux

import (
	"fmt"
	"math/bits"
	"sort"
	"strings"
)

// Credentials: ids, capabilities and user namespaces.
//
// Ids are kept as the first namespace sees them (Linux's kuid_t); what a
// program says and hears goes through the maps of its own namespace. The
// first one is nil here: it has no maps.

const (
	capChown, capDacOverride, capDacReadSearch, capFowner, capFsetid = 0, 1, 2, 3, 4
	capKill, capSetgid, capSetuid, capSetpcap, capLinuxImmutable     = 5, 6, 7, 8, 9
	capNetBindService, capNetAdmin, capNetRaw                        = 10, 12, 13
	capSysChroot, capSysPtrace, capSysAdmin, capSysBoot              = 18, 19, 21, 22
	capSysTTYConfig                                                  = 26
	capSysNice, capSysResource, capSysTime, capMknod                 = 23, 24, 25, 27
	capSetfcap, capMacAdmin, capSyslog                               = 31, 33, 34
	capLast                                                          = 40 // CAP_CHECKPOINT_RESTORE, Linux 6.12
	capAll                                                           = 1<<(capLast+1) - 1

	// what setfsuid takes and gives (CAP_FS_SET)
	capFS = 1<<capChown | 1<<capMknod | 1<<capDacOverride | 1<<capDacReadSearch | 1<<capFowner | 1<<capFsetid | 1<<capLinuxImmutable | 1<<32 /* MAC_OVERRIDE */
)

const (
	secNoroot, secNoSetuidFixup, secKeepCaps, secNoAmbient = 1, 4, 16, 64
	secLocks                                               = 0xaa
)

const noID = ^uint32(0)

var overflowUID, overflowGID = 65534, 65534 // /proc/sys/kernel/overflowuid

// Cred holds the credentials of a process.
type Cred struct {
	UID, EUID, SUID uint32
	GID, EGID, SGID uint32
	Groups          []uint32 // supplementary groups
	// File system ids (setfsuid/setfsgid): used for every file access
	// check and for new files' owners. They follow the effective ids
	// whenever those change (fsSyncUID/fsSyncGID), as on Linux.
	FSUID, FSGID uint32

	caps                bool // the sets below hold; without it they follow the uids
	eff, perm, inh, amb uint64
	dropped             uint64 // from the bounding set, so that nothing is a full one
	sec                 uint32 // securebits
	ns                  *userNS
}

func (c *Cred) fsSyncUID() { c.FSUID = c.EUID }
func (c *Cred) fsSyncGID() { c.FSGID = c.EGID }

// explicit fills in the sets of a process that began with ids only: all for
// root, none for others.
func (c Cred) explicit() Cred {
	if c.caps {
		return c
	}
	root := c.ns.root(false)
	c.caps = true
	if c.EUID == root {
		c.eff = capAll
	}
	if c.UID == root || c.EUID == root || c.SUID == root {
		c.perm = capAll
	}
	return c
}

func (c *Cred) bounding() uint64 { return capAll &^ c.dropped }

// capIn: does c have a capability over what belongs to namespace ns?
// (cap_capable)
func (c Cred) capIn(ns *userNS, n int) bool {
	for {
		if ns == c.ns {
			return c.explicit().eff&(1<<n) != 0
		}
		if ns.level() <= c.ns.level() {
			return false
		}
		if ns.parent == c.ns && ns.owner == c.EUID { // whoever made it has all in it
			return true
		}
		ns = ns.parent
	}
}

// can is for what belongs to the machine; has for the caller's own namespace.
func (c Cred) can(n int) bool { return c.capIn(nil, n) }
func (c Cred) has(n int) bool { return c.capIn(c.ns, n) }

// canOn: a capability over an inode reaches as far as the caller's namespace
// knows its owners (capable_wrt_inode_uidgid).
func (c Cred) canOn(i *inode, n int) bool {
	return c.has(n) && c.ns.knows(i.uid, false) && c.ns.knows(i.gid, true)
}

func (c Cred) owns(i *inode) bool { return c.FSUID == i.uid || c.canOn(i, capFowner) }

// setIDs changes the user ids, and what follows from it for the capabilities
// (cap_task_fix_setuid).
func (c *Cred) setIDs(f func(*Cred)) {
	*c = c.explicit()
	old, root := *c, c.ns.root(false)
	f(c)
	if c.sec&secNoSetuidFixup != 0 || root == noID {
		return
	}
	if (old.UID == root || old.EUID == root || old.SUID == root) && c.UID != root && c.EUID != root && c.SUID != root {
		if c.sec&secKeepCaps == 0 {
			c.perm, c.eff = 0, 0
		}
		c.amb = 0
	}
	if old.EUID == root && c.EUID != root {
		c.eff = 0
	} else if old.EUID != root && c.EUID == root {
		c.eff = c.perm
	}
}

// setFSUID is setfsuid's part.
func (c *Cred) setFSUID(id uint32) {
	*c = c.explicit()
	old, root := c.FSUID, c.ns.root(false)
	c.FSUID = id
	if c.sec&secNoSetuidFixup != 0 || root == noID {
		return
	}
	if old == root && id != root {
		c.eff &^= capFS
	} else if old != root && id == root {
		c.eff |= c.perm & capFS
	}
}

// exec is what execve makes of the credentials (cap_bprm_creds_from_file);
// old: those of the caller. It says whether the
// program is to be careful (AT_SECURE).
func (c *Cred) exec(old Cred, noNewPrivs bool) (secure bool) {
	*c = c.explicit()
	root := c.ns.root(false)
	c.perm = 0
	eff := false
	if c.sec&secNoroot == 0 && root != noID {
		if c.EUID == root || c.UID == root {
			c.perm = c.bounding() | c.inh
		}
		eff = c.EUID == root
	}
	setid := c.EUID != old.UID || c.EGID != old.GID
	if setid && noNewPrivs { // (after the above, as Linux: a root that is only effective keeps its capabilities)
		c.EUID, c.EGID = c.UID, c.GID
		c.perm &= old.explicit().perm
	}
	if setid {
		c.amb = 0
	}
	c.SUID, c.SGID = c.EUID, c.EGID
	c.fsSyncUID()
	c.fsSyncGID()
	c.perm |= c.amb
	c.eff = c.amb
	if eff {
		c.eff = c.perm
	}
	c.sec &^= secKeepCaps
	return setid || c.UID != root && (eff || c.perm != c.amb)
}

func (c Cred) subset(o Cred) bool { // cred_cap_issubset: c has nothing that o lacks
	c, o = c.explicit(), o.explicit()
	if c.ns == o.ns {
		return c.perm&^o.perm == 0
	}
	for ns := c.ns; ns != nil; ns = ns.parent {
		if ns.parent == o.ns && ns.owner == o.EUID {
			return true
		}
	}
	return false
}

func (k *Kernel) sysCap(t *Thread, hdr, data uint64, set bool) int64 {
	const v1, v2, v3 = 0x19980330, 0x20071026, 0x20080522
	var h [8]byte
	if k.copyInLocked(t.p, hdr, h[:]) != nil {
		return -EFAULT
	}
	words := 2
	switch le32(h[:]) {
	case v1:
		words = 1
	case v2, v3:
	default:
		put32(h[:], v3)
		if k.copyOutLocked(t.p, hdr, h[:4]) != nil {
			return -EFAULT
		}
		if data == 0 && !set {
			return 0
		}
		return -EINVAL
	}
	pid := int(int32(le32(h[4:])))
	if pid < 0 {
		return -EINVAL
	}
	var b [24]byte
	if !set {
		o, e := k.schedTarget(t, pid)
		if e != 0 {
			return e
		}
		c := o.cred.explicit()
		for i := range words {
			put32(b[i*12:], uint32(c.eff>>(32*i)))
			put32(b[i*12+4:], uint32(c.perm>>(32*i)))
			put32(b[i*12+8:], uint32(c.inh>>(32*i)))
		}
		if data != 0 && k.copyOutLocked(t.p, data, b[:12*words]) != nil {
			return -EFAULT
		}
		return 0
	}
	if pid != 0 && pid != t.vtid() {
		return -EPERM
	}
	if k.copyInLocked(t.p, data, b[:12*words]) != nil {
		return -EFAULT
	}
	var eff, perm, inh uint64
	for i := range words {
		eff |= uint64(le32(b[i*12:])) << (32 * i)
		perm |= uint64(le32(b[i*12+4:])) << (32 * i)
		inh |= uint64(le32(b[i*12+8:])) << (32 * i)
	}
	eff, perm, inh = eff&capAll, perm&capAll, inh&capAll
	c := t.cred.explicit()
	switch { // cap_capset
	case !c.has(capSetpcap) && inh&^(c.inh|c.perm) != 0,
		inh&^(c.inh|c.bounding()) != 0,
		perm&^c.perm != 0,
		eff&^perm != 0:
		return -EPERM
	}
	c.eff, c.perm, c.inh = eff, perm, inh
	c.amb &= perm & inh
	t.setCred(c)
	return 0
}

// setCred is commit_creds: a process whose ids changed, or that got more, is
// not looked into by others any more.
func (t *Thread) setCred(c Cred) {
	p, o := t.p, t.cred
	if o.EUID != c.EUID || o.EGID != c.EGID || o.FSUID != c.FSUID || o.FSGID != c.FSGID || !c.subset(o) {
		p.undumpable = true
		p.deathSig = 0
	}
	t.cred = c
	if t.tid == p.pid {
		p.cred = c
	}
}

const (
	prSetPdeathsig, prGetPdeathsig, prGetDumpable, prSetDumpable = 1, 2, 3, 4
	prGetKeepcaps, prSetKeepcaps, prSetName, prGetName           = 7, 8, 15, 16
	prGetSeccomp, prSetSeccomp, prCapbsetRead, prCapbsetDrop     = 21, 22, 23, 24
	prGetSecurebits, prSetSecurebits                             = 27, 28
	prSetTimerslack, prGetTimerslack                             = 29, 30
	prSetSubreaper, prGetSubreaper, prSetNNP, prGetNNP           = 36, 37, 38, 39
	prCapAmbient                                                 = 47
)

// credPrctl: prctl's calls about capabilities.
func (k *Kernel) credPrctl(t *Thread, op int, a2, a3, a4, a5 uint64) (int64, bool) {
	c := t.cred.explicit()
	switch op {
	case prSetPdeathsig:
		if a2 > nsig {
			return -EINVAL, true
		}
		t.p.deathSig = int(a2)
		return 0, true
	case prGetPdeathsig:
		var b [4]byte
		put32(b[:], uint32(t.p.deathSig))
		if k.copyOutLocked(t.p, a2, b[:]) != nil {
			return -EFAULT, true
		}
		return 0, true
	case prSetNNP:
		if a2 != 1 || a3|a4|a5 != 0 {
			return -EINVAL, true
		}
		t.noNewPrivs = true
		return 0, true
	case prGetNNP:
		if a2|a3|a4|a5 != 0 {
			return -EINVAL, true
		}
		return int64(b2i(t.noNewPrivs)), true
	case prGetSeccomp:
		return int64(t.seccompMode()), true
	case prSetSeccomp:
		switch a2 {
		case 1:
			return k.seccompStrict(t), true
		case 2:
			return k.seccompFilter(t, 0, a3), true
		}
		return -EINVAL, true
	case prSetSubreaper:
		t.p.subreaper = a2 != 0
		return 0, true
	case prGetSubreaper:
		var b [4]byte
		put32(b[:], uint32(b2i(t.p.subreaper)))
		if k.copyOutLocked(t.p, a2, b[:]) != nil {
			return -EFAULT, true
		}
		return 0, true
	case prCapbsetRead:
		if a2 > capLast {
			return -EINVAL, true
		}
		return int64(c.bounding() >> a2 & 1), true
	case prCapbsetDrop:
		if !c.has(capSetpcap) {
			return -EPERM, true
		}
		if a2 > capLast {
			return -EINVAL, true
		}
		c.dropped |= 1 << a2
	case prGetKeepcaps:
		return int64(c.sec >> 4 & 1), true
	case prSetKeepcaps:
		if a2 > 1 {
			return -EINVAL, true
		}
		if c.sec&(secKeepCaps<<1) != 0 {
			return -EPERM, true
		}
		c.sec = c.sec&^secKeepCaps | uint32(a2)*secKeepCaps
	case prGetSecurebits:
		return int64(c.sec), true
	case prSetSecurebits:
		n := uint32(a2)
		switch {
		case a2&^0xff != 0, // what is not known
			(c.sec&secLocks)>>1&(c.sec^n) != 0, // a locked one changes
			c.sec&secLocks&^n != 0,             // a lock is opened
			!c.has(capSetpcap):
			return -EPERM, true
		}
		c.sec = n
	case prCapAmbient:
		const isSet, raise, lower, clearAll = 1, 2, 3, 4
		if a2 == clearAll {
			if a3|a4|a5 != 0 {
				return -EINVAL, true
			}
			c.amb = 0
			break
		}
		if a3 > capLast || a4|a5 != 0 {
			return -EINVAL, true
		}
		b := uint64(1) << a3
		switch a2 {
		case isSet:
			return int64(c.amb >> a3 & 1), true
		case raise:
			if c.perm&c.inh&b == 0 || c.sec&secNoAmbient != 0 {
				return -EPERM, true
			}
			c.amb |= b
		case lower:
			c.amb &^= b
		default:
			return -EINVAL, true
		}
	default:
		return 0, false
	}
	t.setCred(c)
	return 0, true
}

// --- user namespaces ----------------------------------------------------------------

type idRange struct{ in, out, n uint32 } // out: as the first namespace has it

type userNS struct {
	nsBase
	parent       *userNS
	owner, group uint32 // of who made it
	depth        int
	maps         [2][]idRange // of users and of groups; nil until they are written
	below        [2][]idRange // the same as written: out is the parent's
	noSetgroups  bool
	ownerFcap    bool // whoever made it had CAP_SETFCAP
	most         nsLimits
}

func (n *userNS) level() int {
	if n == nil {
		return 0
	}
	return n.depth
}

// out is the id of the first namespace for one of n's.
func (n *userNS) out(id uint32, gid bool) uint32 {
	if n == nil || id == noID {
		return id
	}
	for _, r := range n.maps[b2i(gid)] {
		if id-r.in < r.n && id >= r.in {
			return r.out + (id - r.in)
		}
	}
	return noID
}

// in is n's id for one of the first namespace; noID: it has none.
func (n *userNS) in(id uint32, gid bool) uint32 {
	if n == nil || id == noID {
		return id
	}
	for _, r := range n.maps[b2i(gid)] {
		if id >= r.out && id-r.out < r.n {
			return r.in + (id - r.out)
		}
	}
	return noID
}

// show is what a program of n is told (from_kuid_munged).
func (n *userNS) show(id uint32, gid bool) uint32 {
	if v := n.in(id, gid); v != noID || n == nil {
		return v
	}
	if gid {
		return uint32(overflowGID)
	}
	return uint32(overflowUID)
}

func (n *userNS) knows(id uint32, gid bool) bool { return n == nil || n.in(id, gid) != noID }
func (n *userNS) root(gid bool) uint32           { return n.out(0, gid) }

// nsID numbers a namespace, as its file in /proc/PID/ns shows it; Linux gives
// the first ones fixed numbers and counts on from there.
func (k *Kernel) nsID() uint64 {
	k.nsLast++
	return 0xf0000000 + 0x80 + k.nsLast
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// createUserNS makes one for the caller, who becomes all-powerful in it.
func (k *Kernel) createUserNS(c *Cred, chrooted bool) int64 {
	if c.ns.level() >= 32 || !k.nsRoom(limUser, c.ns, c.EUID) {
		return -ENOSPC
	}
	if chrooted {
		return -EPERM
	}
	if !c.ns.knows(c.EUID, false) || !c.ns.knows(c.EGID, true) {
		return -EPERM
	}
	*c = c.explicit()
	n := &userNS{parent: c.ns, owner: c.EUID, group: c.EGID, depth: c.ns.level() + 1, ownerFcap: c.eff&(1<<capSetfcap) != 0, nsBase: nsBase{id: k.nsID(), owner: c.ns, by: c.EUID}}
	k.nsMadeOne(&n.nsBase, limUser)
	if c.ns != nil {
		n.noSetgroups = c.ns.noSetgroups
	}
	c.enter(n)
	return 0
}

// enter: all capabilities in n, none outside (set_cred_user_ns).
func (c *Cred) enter(n *userNS) {
	c.ns, c.caps, c.sec = n, true, 0
	c.eff, c.perm, c.inh, c.amb, c.dropped = capAll, capAll, 0, 0, 0
}

// mapText is /proc/PID/uid_map as seen from the namespace of whoever opened it.
func (n *userNS) mapText(viewer *userNS, gid bool) string {
	if n == nil {
		return fmt.Sprintf("%10d %10d %10d\n", 0, 0, noID)
	}
	if viewer == n {
		viewer = n.parent
	}
	var b strings.Builder
	for _, r := range n.maps[b2i(gid)] {
		lower := viewer.in(r.out, gid)
		fmt.Fprintf(&b, "%10d %10d %10d\n", r.in, lower, r.n)
	}
	return b.String()
}

// setMap writes the map, once (map_write). w is who writes, and opened the
// file with the credentials o.
func (n *userNS) setMap(w, o Cred, b []byte, gid bool) int64 {
	i := b2i(gid)
	if len(b) >= 4096 {
		return -EINVAL
	}
	if n == nil || n.maps[i] != nil {
		return -EPERM
	}
	if !o.capIn(n, capSysAdmin) {
		return -EPERM
	}
	if w.ns != n && w.ns != n.parent {
		return -EPERM
	}
	var l []idRange
	for _, line := range strings.Split(strings.TrimSuffix(string(b), "\n"), "\n") {
		var r idRange
		f := strings.Fields(line)
		if len(f) != 3 || len(l) >= 340 {
			return -EINVAL
		}
		for j, p := range []*uint32{&r.in, &r.out, &r.n} {
			v, ok := parseU32(f[j])
			if !ok {
				return -EINVAL
			}
			*p = v
		}
		if r.in == noID || r.out == noID || r.n == 0 || r.in+r.n-1 < r.in || r.out+r.n-1 < r.out || r.in+r.n-1 == noID || r.out+r.n-1 == noID {
			return -EINVAL
		}
		for _, q := range l {
			if r.in <= q.in+q.n-1 && q.in <= r.in+r.n-1 || r.out <= q.out+q.n-1 && q.out <= r.out+r.n-1 {
				return -EINVAL
			}
		}
		l = append(l, r)
	}
	if !n.mayMap(w, o, l, gid) {
		return -EPERM
	}
	n.below[i] = append([]idRange(nil), l...)
	for j := range l {
		first := n.parent.out(l[j].out, gid)
		if first == noID || n.parent.out(l[j].out+l[j].n-1, gid) != first+l[j].n-1 {
			return -EPERM // (all of it has to be known outside, in one piece)
		}
		l[j].out = first
	}
	sort.Slice(l, func(a, b int) bool { return l[a].in < l[b].in })
	n.maps[i] = l
	return 0
}

// mayMap: one's own id, or with CAP_SETUID outside (new_idmap_permitted).
func (n *userNS) mayMap(w, o Cred, l []idRange, gid bool) bool {
	if !gid { // verify_root_map: who maps the outer root needs CAP_SETFCAP
		for _, r := range l {
			if r.out == 0 {
				if w.ns == n && !n.ownerFcap || w.ns != n && !o.capIn(n.parent, capSetfcap) {
					return false
				}
			}
		}
	}
	if len(l) == 1 && l[0].n == 1 && o.EUID == n.owner {
		id := n.parent.out(l[0].out, gid)
		if !gid && id == o.EUID || gid && n.noSetgroups && id == o.EGID {
			return true
		}
	}
	c := capSetuid
	if gid {
		c = capSetgid
	}
	return w.capIn(n.parent, c) && o.capIn(n.parent, c)
}

func parseU32(s string) (uint32, bool) {
	v := uint64(0)
	for _, c := range []byte(s) {
		if c < '0' || c > '9' {
			return 0, false
		}
		if v = v*10 + uint64(c-'0'); bits.Len64(v) > 32 {
			return 0, false
		}
	}
	return uint32(v), s != ""
}

// --- changing the ids -----------------------------------------------------------------

const noChange = ^uint32(0)

// ids brings what a program named to the first namespace's ids; noChange stays.
func (c *Cred) ids(gid bool, v ...*uint32) bool {
	for _, p := range v {
		if *p != noChange {
			if *p = c.ns.out(*p, gid); *p == noID {
				return false
			}
		}
	}
	return true
}

func setCap(gid bool) int {
	if gid {
		return capSetgid
	}
	return capSetuid
}

func (t *Thread) changeIDs(gid bool, r, e, s uint32) {
	c := t.cred
	if gid {
		c.GID, c.EGID, c.SGID = r, e, s
		c.fsSyncGID()
	} else {
		c.setIDs(func(c *Cred) { c.UID, c.EUID, c.SUID = r, e, s })
		c.fsSyncUID()
	}
	t.setCred(c)
}

func (c *Cred) three(gid bool) (r, e, s uint32) {
	if gid {
		return c.GID, c.EGID, c.SGID
	}
	return c.UID, c.EUID, c.SUID
}

// setid is setuid and setgid.
func (k *Kernel) setid(t *Thread, id uint32, gid bool) int64 {
	c := t.cred
	if id == noChange || !c.ids(gid, &id) {
		return -EINVAL
	}
	r, _, s := c.three(gid)
	switch {
	case c.has(setCap(gid)):
		t.changeIDs(gid, id, id, id)
	case id == r || id == s:
		t.changeIDs(gid, r, id, s)
	default:
		return -EPERM
	}
	return 0
}

// setres implements setresuid/setresgid: unprivileged callers may only pick
// among their current real, effective and saved ids.
func (k *Kernel) setres(t *Thread, r, e, s uint32, gid bool) int64 {
	c := t.cred
	if !c.ids(gid, &r, &e, &s) {
		return -EINVAL
	}
	or, oe, os := c.three(gid)
	n := [3]uint32{or, oe, os}
	for i, v := range [3]uint32{r, e, s} {
		if v == noChange {
			continue
		}
		if v != or && v != oe && v != os && !c.has(setCap(gid)) {
			return -EPERM
		}
		n[i] = v
	}
	t.changeIDs(gid, n[0], n[1], n[2])
	return 0
}

// setre is setreuid/setregid: the real id may become the effective id; the
// saved id follows the effective id when the real id changes or it differs
// from it.
func (k *Kernel) setre(t *Thread, r, e uint32, gid bool) int64 {
	c := t.cred
	if !c.ids(gid, &r, &e) {
		return -EINVAL
	}
	or, oe, os := c.three(gid)
	priv := c.has(setCap(gid))
	nr, ne, ns := or, oe, os
	if r != noChange {
		if r != or && r != oe && !priv {
			return -EPERM
		}
		nr = r
	}
	if e != noChange {
		if e != or && e != oe && e != os && !priv {
			return -EPERM
		}
		ne = e
	}
	if r != noChange || e != noChange && e != or {
		ns = ne
	}
	t.changeIDs(gid, nr, ne, ns)
	return 0
}

// setfs is setfsuid/setfsgid: always the previous id; it changes when the
// caller is privileged or names its real, effective, saved or current fs id.
func (k *Kernel) setfs(t *Thread, id uint32, gid bool) int64 {
	c := t.cred
	old := c.FSUID
	if gid {
		old = c.FSGID
	}
	r, e, s := c.three(gid)
	said := int64(c.ns.show(old, gid))
	if id == noChange || !c.ids(gid, &id) || id != r && id != e && id != s && id != old && !c.has(setCap(gid)) {
		return said
	}
	if gid {
		c.FSGID = id
	} else {
		c.setFSUID(id)
	}
	t.setCred(c)
	return said
}

func (k *Kernel) sysGetres(t *Thread, a, b, c uint64, gid bool) int64 {
	r, e, s := t.cred.three(gid)
	for i, va := range []uint64{a, b, c} {
		var w [4]byte
		put32(w[:], t.cred.ns.show([3]uint32{r, e, s}[i], gid))
		if k.copyOutLocked(t.p, va, w[:]) != nil {
			return -EFAULT
		}
	}
	return 0
}

func (k *Kernel) sysGetgroups(t *Thread, n int, list uint64) int64 {
	g := t.cred.Groups
	if n < 0 {
		return -EINVAL
	}
	if n == 0 {
		return int64(len(g))
	}
	if n < len(g) {
		return -EINVAL
	}
	b := make([]byte, 4*len(g))
	for i, x := range g {
		put32(b[i*4:], t.cred.ns.show(x, true))
	}
	if len(b) > 0 && k.copyOutLocked(t.p, list, b) != nil {
		return -EFAULT
	}
	return int64(len(g))
}

func (k *Kernel) sysSetgroups(t *Thread, n int, list uint64) int64 {
	c := t.cred
	if !c.has(capSetgid) || c.ns != nil && (c.ns.maps[1] == nil || c.ns.noSetgroups) {
		return -EPERM
	}
	if n < 0 || n > 65536 {
		return -EINVAL
	}
	b := make([]byte, 4*n)
	if n > 0 && k.copyInLocked(t.p, list, b) != nil {
		return -EFAULT
	}
	g := make([]uint32, n)
	for i := range g {
		if g[i] = c.ns.out(le32(b[i*4:]), true); g[i] == noID {
			return -EINVAL
		}
	}
	sort.Slice(g, func(a, b int) bool { return g[a] < g[b] })
	c.Groups = g
	t.setCred(c)
	return 0
}

// mayTrace: and Landlock lets a thread look only into what comes from its own
// domain.
func (t *Thread) mayTrace(o *Process, fs bool) bool {
	return mayTrace(t.cred, o, fs) && o.domain().within(t.ll)
}

// mayTrace is ptrace_may_access: with the caller's fs ids, or its real ones.
func mayTrace(c Cred, o *Process, fs bool) bool {
	uid, gid := c.UID, c.GID
	if fs {
		uid, gid = c.FSUID, c.FSGID
	}
	tc := o.cred
	if !(uid == tc.UID && uid == tc.EUID && uid == tc.SUID && gid == tc.GID && gid == tc.EGID && gid == tc.SGID) && !c.capIn(tc.ns, capSysPtrace) {
		return false
	}
	if o.undumpable && !c.capIn(tc.ns, capSysPtrace) {
		return false
	}
	return tc.subset(c) || c.capIn(tc.ns, capSysPtrace)
}

// setSetgroups writes /proc/PID/setgroups: "deny" lets one who may not set
// groups map its own group (user_namespaces(7)).
func (n *userNS) setSetgroups(c Cred, b []byte) int64 {
	if !c.capIn(n, capSysAdmin) {
		return -EACCES
	}
	allow := false
	switch strings.TrimRight(string(b), " \t\n") {
	case "allow":
		allow = true
	case "deny":
	default:
		return -EINVAL
	}
	switch {
	case allow && n != nil && n.noSetgroups, !allow && (n == nil || n.maps[1] != nil):
		return -EPERM
	case !allow:
		n.noSetgroups = true
	}
	return 0
}
