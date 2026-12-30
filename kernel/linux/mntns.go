package linux

import (
	"fmt"
	"slices"
)

// Mount namespaces, and how mounts and unmounts spread between copies of a
// tree (mount_namespaces(7), "shared subtrees").
//
// Every mount belongs to a namespace (nil: the first). Copies made while a
// mount was shared form a peer group: what is mounted or unmounted below one
// happens below all. A slave of a group hears of it but does not tell.

const (
	msUnbindable, msPrivate, msSlave, msShared = 1 << 17, 1 << 18, 1 << 19, 1 << 20
	msSilent                                   = 1 << 15
	msPropagation                              = msUnbindable | msPrivate | msSlave | msShared
	// what a less privileged namespace may not take off (MNT_LOCK_*)
	msLockable = msRdonly | msNosuid | msNodev | msNoexec // (not nosymfollow)
)

type mntNS struct {
	nsBase
	anon bool // of a tree that is attached nowhere
	root *mount
	ver  uint64 // moves with every change (poll on mountinfo)
}

type peerGroup struct{ id int }

// members are the mounts of a peer group.
func (k *Kernel) members(g *peerGroup) (out []*mount) {
	for _, m := range k.allMounts() {
		if m.peer == g {
			out = append(out, m)
		}
	}
	return
}

func (k *Kernel) slaves(g *peerGroup) (out []*mount) {
	for _, m := range k.allMounts() {
		if m.master == g {
			out = append(out, m)
		}
	}
	return
}

// allMounts: k.mounts leaves out the first root.
func (k *Kernel) allMounts() []*mount { return append([]*mount{k.rootMnt}, k.mounts...) }

func (k *Kernel) share(m *mount) {
	if m.peer == nil {
		// the lowest free number, as Linux's ida gives it
		id := 1
		for k.peerIDs[id] {
			id++
		}
		if k.peerIDs == nil {
			k.peerIDs = map[int]bool{}
		}
		k.peerIDs[id] = true
		m.peer = &peerGroup{id}
	}
	m.unbindable = false
}

// unshareMount takes m out of its peer group; the group's slaves lose their
// master when nobody is left (they become slaves of its master).
func (k *Kernel) unshareMount(m *mount) {
	g := m.peer
	if m.peer = nil; g == nil || len(k.members(g)) > 0 {
		return
	}
	delete(k.peerIDs, g.id)
	for _, s := range k.slaves(g) {
		s.master = m.master
	}
}

// propagation changes how m spreads (change_mnt_propagation).
func (k *Kernel) propagation(m *mount, kind uint64) {
	switch kind {
	case msShared:
		k.share(m)
	case msSlave:
		if g := m.peer; g != nil {
			alone := len(k.members(g)) == 1
			k.unshareMount(m)
			if !alone {
				m.master = g
			}
		}
	default:
		k.unshareMount(m)
		m.master = nil
	}
	m.unbindable = kind == msUnbindable
}

// children of m in the order they were mounted, those on the same point from
// the lowest up.
func (k *Kernel) children(m *mount) (out []*mount) {
	done := map[*inode]bool{}
	for _, x := range k.mounts {
		if x.parent != m || done[x.point] {
			continue
		}
		done[x.point] = true
		var pile []*mount
		for y := k.mountAt[mkey{m, x.point}]; y != nil; y = y.under {
			pile = append(pile, y)
		}
		slices.Reverse(pile)
		out = append(out, pile...)
	}
	return
}

type cloneHow int

const (
	cloneSame    cloneHow = iota // a peer of a shared one, a slave like a slave
	cloneSlave                   // a slave of the original
	cloneToSlave                 // a slave of a shared one (a namespace of other users)
	clonePrivate
)

func (k *Kernel) cloneMount(m *mount, root *inode, how cloneHow) *mount {
	c := &mount{fstype: m.fstype, source: m.source, flags: m.flags, lock: m.lock, lockAtime: m.lockAtime, root: root, ext: m.ext, tm: m.tm, by: m.by, sb: m.sb}
	switch {
	case how == cloneSlave || how == cloneToSlave && m.peer != nil:
		c.master = m.peer
	case how != clonePrivate:
		c.peer, c.master, c.unbindable = m.peer, m.master, m.unbindable
	}
	return c
}

// tree is a mount with those on it, not (yet) attached anywhere.
type tree struct {
	m     *mount
	point *inode
	below []*tree
}

func (t *tree) each(f func(*mount)) {
	f(t.m)
	for _, c := range t.below {
		c.each(f)
	}
}

func (k *Kernel) treeOf(m *mount) *tree {
	t := &tree{m: m, point: m.point}
	for _, c := range k.children(m) {
		t.below = append(t.below, k.treeOf(c))
	}
	return t
}

// copyTree copies t, which shows root. all: the unbindable too.
func (k *Kernel) copyTree(t *tree, root *inode, how cloneHow, all bool, seen map[*mount]*mount) *tree {
	c := &tree{m: k.cloneMount(t.m, root, how), point: t.point}
	if seen != nil {
		seen[t.m] = c.m
	}
	for _, b := range t.below {
		if b.m.unbindable && !all || root != t.m.root && !within(b.point, root) {
			continue
		}
		cc := k.copyTree(b, b.m.root, how, all, seen)
		cc.m.locked = b.m.locked
		c.below = append(c.below, cc)
	}
	return c
}

func (k *Kernel) attachTree(t *tree, pm *mount, point *inode) {
	k.attach(t.m, pm, point)
	for _, c := range t.below {
		k.attachTree(c, t.m, c.point)
	}
}

// heard are the mounts that hear of what happens below m, without m itself.
func (k *Kernel) heard(m *mount) (out []*mount) {
	if m == nil || m.peer == nil {
		return nil
	}
	have := map[*mount]bool{m: true}
	var visit func(g *peerGroup)
	add := func(x *mount) {
		if !have[x] {
			have[x] = true
			out = append(out, x)
		}
	}
	visit = func(g *peerGroup) {
		for _, x := range k.members(g) {
			add(x)
		}
		for _, s := range k.slaves(g) {
			if have[s] {
				continue
			}
			add(s)
			if s.peer != nil {
				visit(s.peer)
			}
		}
	}
	visit(m.peer)
	return
}

// graft attaches t at (pm, point) and at the same place of every copy of pm
// that is to hear of it (attach_recursive_mnt).
func (k *Kernel) graft(t *tree, pm *mount, point *inode) {
	if pm.peer == nil {
		k.attachTree(t, pm, point)
		return
	}
	t.each(k.share)
	type put struct {
		t  *tree
		at *mount
	}
	puts := []put{{t, pm}}
	done := map[*mount]bool{pm: true}
	var visit func(g *peerGroup, src *tree)
	visit = func(g *peerGroup, src *tree) {
		for _, d := range k.members(g) {
			if done[d] {
				continue
			}
			done[d] = true
			if within(point, d.root) {
				puts = append(puts, put{k.copyTree(src, src.m.root, cloneSame, true, nil), d})
			}
		}
		for _, d := range k.slaves(g) {
			if done[d] {
				continue
			}
			done[d] = true
			c := src
			if within(point, d.root) {
				c = k.copyTree(src, src.m.root, cloneSlave, true, nil)
				if d.peer != nil {
					c.each(k.share)
				}
				puts = append(puts, put{c, d})
			}
			if d.peer != nil {
				visit(d.peer, c)
			}
		}
	}
	visit(pm.peer, t)
	for _, p := range puts {
		if p.at.ns.ownerNS() != pm.ns.ownerNS() { // (into less privileged hands)
			p.t.each((*mount).lockFlags)
			p.t.m.locked = false
		}
		k.attachTree(p.t, p.at, point)
	}
}

func (n *mntNS) ownerNS() *userNS {
	if n == nil {
		return nil
	}
	return n.owner
}

func (k *Kernel) nsRoot(n *mntNS) *mount {
	if n == nil {
		return k.rootMnt
	}
	return n.root
}

// bindLocked: MS_BIND. Without MS_REC the mounts below the source are not
// carried over; with it, each is copied. A directory goes on a directory and
// a non-directory on a non-directory (graft_tree's ENOTDIR). The new mount
// keeps the source mount's flags (util-linux applies "bind,ro" with a second
// remount).
func (k *Kernel) bindLocked(res lookupRes, tm *mount, target *inode, rec bool) int64 {
	c, e := k.copyFrom(res, tm.ns, rec)
	if e != 0 {
		return e
	}
	if res.ino.isDir() != target.isDir() {
		return -ENOTDIR
	}
	k.graft(c, tm, target)
	return 0
}

// copyFrom copies the mount at res, with what is on it or without, for ns.
func (k *Kernel) copyFrom(res lookupRes, ns *mntNS, rec bool) (*tree, int64) {
	sm := res.mnt
	if sm == nil || sm.unbindable {
		return nil, -EINVAL
	}
	src := k.treeOf(sm)
	if !rec {
		for _, b := range src.below {
			if b.m.locked && within(b.point, res.ino) {
				return nil, -EINVAL // it would show what they hide
			}
		}
		src.below = nil
	}
	if !sm.in(ns) && res.ino.nsKind == 0 {
		return nil, -EINVAL
	}
	return k.copyTree(src, res.ino, cloneSame, false, nil), 0
}

func (k *Kernel) moveMount(t *Thread, srcVA uint64, tm *mount, target *inode) int64 {
	src, e := k.pathArg(t, srcVA)
	if e != 0 {
		return e
	}
	res, e := k.lookupLocked(t, lookupReq{dirfd: atFDCWD, path: src, follow: true})
	if e != 0 {
		return e
	}
	return k.moveTo(t, res.mnt, res.ino, tm, target, false)
}

// moveTo puts the tree of mount m, which i has to be the root of, at (tm,
// target), or under what is there. It comes from the same namespace or, whole,
// from none (open_tree, fsmount).
func (k *Kernel) moveTo(t *Thread, m *mount, i *inode, tm *mount, target *inode, beneath bool) int64 {
	if m == nil || i != m.root || m.locked || tm.ns != t.nss().mnt || m.detached {
		return -EINVAL // the source must be a mount point
	}
	if loose := m.parent == nil && m.ns != nil && m.ns.anon; !loose && (m.parent == nil || m.ns != tm.ns || m.parent.peer != nil) {
		return -EINVAL
	}
	if m.root.isDir() != target.isDir() {
		return -EINVAL
	}
	if beneath {
		top := tm
		if target != top.root || top.parent == nil || top.locked || top == t.fsys().rootM || top.parent == k.nsRoot(tm.ns) || top.parent.peer != nil {
			return -EINVAL
		}
		for x := m; x != nil; x = x.parent {
			if x == top {
				return -EINVAL
			}
		}
		tr := k.treeOf(m)
		k.lift(tr)
		k.attachTree(tr, top.parent, top.point) // on top, and then what was there on it
		m.under, top.under = top.under, m
		k.mountAt[mkey{top.parent, top.point}] = top
		return 0
	}
	tr := k.treeOf(m)
	if tm.peer != nil {
		bad := false
		tr.each(func(x *mount) { bad = bad || x.unbindable })
		if bad {
			return -EINVAL
		}
	}
	for x := tm; x != nil; x = x.parent { // no moving a mount below itself
		if x == m {
			return -ELOOP
		}
	}
	k.lift(tr)
	k.graft(tr, tm, target)
	return 0
}

// lift takes a tree off its place, whole.
func (k *Kernel) lift(t *tree) {
	for _, c := range slices.Backward(t.below) {
		k.lift(c)
	}
	k.detach(t.m)
	t.m.detached = false
}

func (k *Kernel) sysPivotRoot(t *Thread, newVA, oldVA uint64) int64 {
	if t.ll != nil && t.ll.anyFS {
		return -EPERM
	}
	if !t.cred.capIn(t.nss().mnt.ownerNS(), capSysAdmin) {
		return -EPERM
	}
	var at [2]lookupRes
	for i, va := range []uint64{newVA, oldVA} {
		p, e := k.pathArg(t, va)
		if e != 0 {
			return e
		}
		if at[i], e = k.lookupLocked(t, lookupReq{dirfd: atFDCWD, path: p, follow: true}); e != 0 {
			return e
		}
		if !at[i].ino.isDir() {
			return -ENOTDIR
		}
	}
	nw, old, fs := at[0], at[1], t.fsys()
	rm, ns := fs.rootM, t.nss().mnt
	switch {
	case old.mnt.peer != nil, nw.mnt.parent != nil && nw.mnt.parent.peer != nil, rm.parent != nil && rm.parent.peer != nil,
		!rm.in(ns), !nw.mnt.in(ns), nw.mnt.locked:
		return -EINVAL
	case nw.ino.unlinked:
		return -ENOENT
	case nw.mnt == rm || old.mnt == rm:
		return -EBUSY
	case fs.root != rm.root, rm.parent == nil, nw.ino != nw.mnt.root, nw.mnt.parent == nil,
		!k.below(old.mnt, old.ino, nw.mnt, nw.ino), !k.below(nw.mnt, nw.ino, rm, rm.root):
		return -EINVAL
	}
	nt := k.treeOf(nw.mnt)
	k.lift(nt)
	rp, rpoint := rm.parent, rm.point
	rt := k.treeOf(rm)
	k.lift(rt)
	if rm.locked {
		nw.mnt.locked, rm.locked = true, false
	}
	k.attachTree(nt, rp, rpoint)
	k.attachTree(rt, old.mnt, old.ino)
	k.eachFS(func(f *fsState) { // chroot_fs_refs
		if f.rootM == rm && f.root == rm.root {
			f.rootM, f.root = nw.mnt, nw.ino
		}
		if f.cwdM == rm && f.cwd == rm.root {
			f.cwdM, f.cwd = nw.mnt, nw.ino
		}
	})
	return 0
}

// below: is (m, i) in the tree under (top, ti)?
func (k *Kernel) below(m *mount, i *inode, top *mount, ti *inode) bool {
	for m != top {
		if m.parent == nil {
			return false
		}
		m, i = m.parent, m.point
	}
	return within(i, ti)
}

func (k *Kernel) eachFS(f func(*fsState)) {
	done := map[*fsState]bool{}
	do := func(s *fsState) {
		if s != nil && !done[s] {
			done[s] = true
			f(s)
		}
	}
	for _, p := range k.procs {
		if p.zombie {
			continue
		}
		do(p.fsState)
		for _, t := range p.threads {
			do(t.fs)
		}
	}
}

// umountLocked takes the mount at res away, and its copies where it was
// propagated to.
// in: is m mounted in ns, and not taken off since (check_mnt)?
func (m *mount) in(ns *mntNS) bool { return m.ns == ns && !m.detached }

func (k *Kernel) umountLocked(res lookupRes, flags int) int64 {
	m := res.mnt
	if m == nil || res.ino != m.root || m.parent == nil || m.locked {
		return -EINVAL // not a mount point (or not one's own to take)
	}
	all := k.subtree(m)
	if flags&mntDetach == 0 {
		if len(all) > 1 || k.mountBusy(m) {
			return -EBUSY // submounts or users (MNT_DETACH takes the whole tree lazily)
		}
	}
	in := map[*mount]bool{}
	for _, x := range all {
		in[x] = true
	}
	for i := 0; i < len(all); i++ {
		x := all[i]
		for _, d := range k.heard(x.parent) {
			c := k.mountAt[mkey{d, x.point}]
			if c == nil || in[c] || c.root != x.root {
				continue
			}
			if flags&mntDetach == 0 && len(k.subtree(c)) == 1 && k.mountBusy(c) {
				return -EBUSY
			}
			in[c] = true
			all = append(all, c)
		}
	}
	// (one that something else is mounted on stays)
	for again := true; again; {
		again = false
		for _, x := range k.mounts {
			if in[x.parent] && !in[x] {
				if i := slices.Index(all, x.parent); i >= 0 {
					all, again = slices.Delete(all, i, i+1), true
					delete(in, x.parent)
				}
			}
		}
	}
	return k.takeOff(all, flags&mntDetach != 0)
}

// takeOff removes mounts, in the order parents, children.
func (k *Kernel) takeOff(all []*mount, lazy bool) int64 {
	// ext2: the volume is written back and released with its last mount,
	// and never while in use (its cache would go), even when detached.
	for _, x := range all {
		if x.ext != nil && k.lastOfFS(x, all) && k.mountBusy(x) {
			return -EBUSY
		}
	}
	k.sayUnmount(all)
	for i := len(all) - 1; i >= 0; i-- {
		x := all[i]
		last := x.ext != nil && k.lastOfFS(x, all[:i+1])
		k.detach(x)
		k.propagation(x, msPrivate)
		if x.root.fz != nil {
			k.fuseUnmounted(x.root)
		}
		if last {
			if err := x.ext.unmount(); err != nil {
				fmt.Fprintf(k.log, "[linux] umount %s: %v\n", x.fstype, err)
				return -EIO
			}
		}
		if x.fstype == "devpts" && !k.devptsMounted(x.root) {
			k.devptsUnmounted(x.root)
		}
		if x.tm != nil && x.tm != k.devTm && !slices.ContainsFunc(k.mounts, func(y *mount) bool { return y.tm == x.tm }) {
			k.goneTmpfs = append(k.goneTmpfs, x.tm)
		}
	}
	k.reapTmpfs()
	return 0
}

// sayUnmount tells the inotify watches in the file systems that nobody shows
// any more once all are off.
func (k *Kernel) sayUnmount(all []*mount) {
	if k.watching == 0 {
		return
	}
	for _, x := range all {
		key := fsKey(x.root)
		if !x.root.synth && !slices.ContainsFunc(k.mounts, func(m *mount) bool { return fsKey(m.root) == key && !slices.Contains(all, m) }) {
			k.fsGone(func(i *inode) bool { return fsKey(i) == key })
		}
	}
}

// mayMount: who administers the namespace he is in.
func (t *Thread) mayMount() bool { return t.cred.capIn(t.nss().mnt.ownerNS(), capSysAdmin) }

// copyMntNS gives t a namespace of its own with a copy of every mount.
func (k *Kernel) copyMntNS(old *mntNS, owner *userNS, fs *fsState) *mntNS {
	n := &mntNS{nsBase: nsBase{id: k.nsID(), owner: owner}}
	how := cloneSame
	if old.ownerNS() != owner {
		how = cloneToSlave
	}
	seen := map[*mount]*mount{}
	top := k.nsRoot(old)
	c := k.copyTree(k.treeOf(top), top.root, how, true, seen)
	if how == cloneToSlave {
		c.each((*mount).lockFlags)
		c.m.locked = false
	}
	k.liveNS = append(k.liveNS, n)
	n.root = c.m
	c.m.ns = n
	k.mountID(c.m)
	k.mounts = append(k.mounts, c.m)
	for _, b := range c.below {
		k.attachTree(b, c.m, b.point)
	}
	if m := seen[fs.rootM]; m != nil {
		fs.rootM = m
	}
	if m := seen[fs.cwdM]; m != nil {
		fs.cwdM = m
	}
	return n
}

// dropMntNS: nobody is in it any more.
// touch: the table of mounts is another one now (poll on mountinfo).
func (k *Kernel) touch(n *mntNS) { *k.mountsVer(n) = *k.mountsVer(n) + 1 }

func (k *Kernel) mountsVer(n *mntNS) *uint64 {
	if n == nil {
		return &k.firstVer // of the first namespace
	}
	return &n.ver
}

func (k *Kernel) dropMntNS(n *mntNS) {
	all := k.subtree(n.root)
	on := map[*mount]*mount{}
	for _, m := range all {
		on[m] = m.parent
	}
	e := k.takeOff(all, true)
	if n.anon { // whoever is inside goes on seeing the whole tree
		for _, m := range all {
			if p := on[m]; p != nil && m.ext == nil {
				if p.kids == nil {
					p.kids = map[*inode]*mount{}
				}
				p.kids[m.point] = m
			}
		}
	}
	if e != 0 {
		fmt.Fprintf(k.log, "[linux] a mount namespace could not be taken down: %d\n", e)
	}
	k.mounts = slices.DeleteFunc(k.mounts, func(m *mount) bool { return m == n.root })
	if n.root != nil && n.root.root.fz != nil {
		k.fuseUnmounted(n.root.root)
	}
}

// covered from a namespace of other users: a new proc or sysfs would show
// what is hidden (mount_too_revealing).
func (k *Kernel) tooRevealing(n *mntNS, fstype string, flags uint64) bool {
	if n.ownerNS() == nil {
		return false
	}
	for _, m := range k.mounts {
		if m.ns != n || m.fstype != fstype || m.root.parent != m.root || m.lock&msRdonly&^flags != 0 {
			continue
		}
		hidden := false
		for _, c := range k.children(m) {
			if c.locked && !(c.point.isDir() && c.point.dyn == nil && len(c.point.ents) == 0) {
				hidden = true
			}
		}
		if !hidden {
			return false
		}
	}
	return true
}

func propagationText(k *Kernel, m *mount, fs *fsState) (s string) {
	if m.peer != nil {
		s += fmt.Sprintf(" shared:%d", m.peer.id)
	}
	if m.master != nil {
		s += fmt.Sprintf(" master:%d", m.master.id)
	}
	if m.unbindable {
		s += " unbindable"
	}
	return
}
