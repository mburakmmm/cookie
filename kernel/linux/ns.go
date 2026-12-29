package linux

import (
	"fmt"
	"slices"
)

// Namespaces (namespaces(7)): user, mnt, uts, ipc, pid, net and cgroup. The
// first of each kind is nil. There are no time namespaces.

const (
	cloneNewTime                                           = 0x80
	cloneNewCgroup, cloneNewUTS, cloneNewIPC, cloneNewUser = 0x2000000, 0x4000000, 0x8000000, 0x10000000
	cloneNewPID, cloneNewNet, cloneIO                      = 0x20000000, 0x40000000, 0x80000000
	// those that take CAP_SYS_ADMIN
	cloneNewAdmin = cloneNewNS | cloneNewCgroup | cloneNewUTS | cloneNewIPC | cloneNewPID | cloneNewNet
	cloneNewAll   = cloneNewAdmin | cloneNewUser
)

type nsBase struct {
	id    uint64
	owner *userNS
	by    uint32 // who made it
	node  *inode // its file, once somebody asked
}

type utsNS struct {
	nsBase
	host, domain string
}

// ipcNS has message queues of its own (mqueue.go); there are no System V
// objects here.
type ipcNS struct {
	nsBase
	mq *mqFS // once somebody asked
}

// nsSet is what a thread is in; a set does not change once made.
type nsSet struct {
	uts      *utsNS
	ipc      *ipcNS
	mnt      *mntNS
	children *pidNS // where the next child is born
	net      *netNS
	cgroup   *cgroupNS
}

// fsState: root, working directory and umask (CLONE_FS shares it).
type fsState struct {
	cwd, root   *inode
	cwdM, rootM *mount // the mounts cwd and root are reached through
	umask       int
}

// fsys and nss are the thread's own, or the process's.
func (t *Thread) fsys() *fsState {
	if t.fs != nil {
		return t.fs
	}
	return t.p.fsState
}

func (t *Thread) nss() *nsSet {
	if t.ns != nil {
		return t.ns
	}
	return t.p.nss()
}

func (p *Process) nss() *nsSet {
	if p.ns != nil {
		return p.ns
	}
	return &nsSet{}
}

// setNS: of a process with one thread it is the process's.
func (t *Thread) setNS(n *nsSet) {
	if len(t.p.threads) <= 1 {
		t.p.ns, t.ns = n, nil
		return
	}
	t.ns = n
}

func (t *Thread) ownFS() {
	c := *t.fsys()
	if len(t.p.threads) <= 1 {
		t.p.fsState, t.fs = &c, nil
		return
	}
	t.fs = &c
}

// fsShared: does anybody else use t's root and working directory?
func (k *Kernel) fsShared(t *Thread) bool {
	for _, p := range k.procs {
		for _, o := range p.threads {
			if o != t && o.fsys() == t.fsys() {
				return true
			}
		}
	}
	return false
}

func (k *Kernel) hostOf(n *utsNS) *utsNS {
	if n == nil {
		return &k.uts
	}
	return n
}

// newNamespaces makes those that flags name, for credentials c (which a new
// user namespace has already changed). fs is changed with the mounts.
func (k *Kernel) newNamespaces(t *Thread, flags uint64, c *Cred, fs *fsState) (*nsSet, int64) {
	old := *t.nss()
	if flags&cloneNewAdmin == 0 {
		return &old, 0
	}
	if !c.has(capSysAdmin) {
		return nil, -EPERM
	}
	n := old
	if flags&cloneNewPID != 0 {
		if n.children != t.p.pidNS {
			return nil, -EINVAL // made one before, and is still outside of it
		}
		if n.children.level() >= 32 {
			return nil, -ENOSPC
		}
	}
	if !k.nsMayMake(flags, c) {
		return nil, -ENOSPC
	}
	base := func() nsBase { return nsBase{id: k.nsID(), owner: c.ns, by: c.EUID} }
	if flags&cloneNewNS != 0 {
		n.mnt = k.copyMntNS(old.mnt, c.ns, fs)
		n.mnt.by = c.EUID
		k.nsMadeOne(&n.mnt.nsBase, limMnt)
	}
	if flags&cloneNewUTS != 0 {
		o := k.hostOf(old.uts)
		n.uts = &utsNS{base(), o.host, o.domain}
		k.nsMadeOne(&n.uts.nsBase, limUTS)
	}
	if flags&cloneNewIPC != 0 {
		n.ipc = &ipcNS{nsBase: base()}
		k.liveNS = append(k.liveNS, n.ipc)
		k.nsMadeOne(&n.ipc.nsBase, limIPC)
	}
	if flags&cloneNewPID != 0 {
		n.children = k.newPidNS(old.children, base())
		k.nsMadeOne(&n.children.nsBase, limPID)
	}
	if flags&cloneNewCgroup != 0 {
		n.cgroup = k.newCgroupNS(t.p, base())
		k.nsMadeOne(&n.cgroup.nsBase, limCgroup)
	}
	if flags&cloneNewNet != 0 {
		n.net = k.newNetNS(base())
		k.nsMadeOne(&n.net.nsBase, limNet)
	}
	return &n, 0
}

func (k *Kernel) sysUnshare(t *Thread, flags uint64) int64 {
	if flags&cloneNewUser != 0 {
		flags |= cloneThread | cloneFS
	}
	if flags&cloneVM != 0 {
		flags |= cloneSighand
	}
	if flags&cloneSighand != 0 {
		flags |= cloneThread
	}
	if flags&cloneNewNS != 0 {
		flags |= cloneFS
	}
	if flags&^(cloneThread|cloneFS|cloneSighand|cloneVM|cloneFiles|cloneSysvsem|cloneNewAll) != 0 {
		return -EINVAL
	}
	if flags&(cloneThread|cloneSighand|cloneVM) != 0 && len(t.p.threads) > 1 {
		return -EINVAL
	}
	if flags&cloneFiles != 0 && len(t.p.threads) > 1 {
		return -EINVAL // (a thread with descriptors of its own: not here)
	}
	c := t.cred
	if flags&cloneNewUser != 0 {
		if e := k.createUserNS(&c, k.chrooted(t)); e != 0 {
			return e
		}
	}
	fs := *t.fsys()
	n, e := k.newNamespaces(t, flags, &c, &fs)
	if e != 0 {
		return e
	}
	if flags&cloneFS != 0 {
		t.ownFS()
		*t.fsys() = fs
	}
	if flags&cloneFiles != 0 {
		t.p.fds = t.p.fds.unshare()
	}
	if flags&cloneNewUser != 0 {
		t.setCred(c)
	}
	if flags&cloneNewAdmin != 0 {
		t.setNS(n)
		k.nsGC()
	}
	return 0
}

// chrooted: not at the root of the mounts (current_chrooted).
func (k *Kernel) chrooted(t *Thread) bool {
	m, i, _ := k.cross(k.nsRoot(t.nss().mnt), k.nsRoot(t.nss().mnt).root)
	fs := t.fsys()
	return fs.rootM != m || fs.root != i
}

// nsKinds in the order of /proc/PID/ns.
var nsKinds = []struct {
	name  string
	flag  uint64
	first uint64 // the number of the first (PROC_*_INIT_INO; mnt and net are counted)
}{
	1: {"cgroup", cloneNewCgroup, 0xeffffffb}, 2: {"ipc", cloneNewIPC, 0xefffffff}, 3: {"mnt", cloneNewNS, 0xf0000000},
	4: {"net", cloneNewNet, 0xf0000001}, 5: {"pid", cloneNewPID, 0xeffffffc}, 6: {"user", cloneNewUser, 0xeffffffd},
	7: {"uts", cloneNewUTS, 0xeffffffe},
}

const (
	kindCgroup, kindIPC, kindMnt, kindNet, kindPID, kindUser, kindUTS = 1, 2, 3, 4, 5, 6, 7
)

// base gives the common part of a namespace of a kind; nil: the first.
func (k *Kernel) nsBaseOf(kind int, o any) *nsBase {
	switch n := o.(type) {
	case *cgroupNS:
		if n != nil {
			return &n.nsBase
		}
	case *ipcNS:
		if n != nil {
			return &n.nsBase
		}
	case *mntNS:
		if n != nil {
			return &n.nsBase
		}
	case *netNS:
		if n != nil {
			return &n.nsBase
		}
	case *pidNS:
		if n != nil {
			return &n.nsBase
		}
	case *userNS:
		if n != nil {
			return &n.nsBase
		}
	case *utsNS:
		if n != nil {
			return &n.nsBase
		}
	}
	b := &k.firstNS[kind]
	b.id = nsKinds[kind].first
	return b
}

// nsNode is the file of a namespace: it keeps it alive while it is open or
// mounted somewhere.
func (k *Kernel) nsNode(kind int, o any) *inode {
	b := k.nsBaseOf(kind, o)
	if b.node == nil {
		i := k.fs.newInode(sIFREG|0444, 0, 0)
		i.ino, i.synth, i.dev, i.parent = b.id, true, 4, i
		i.nsKind, i.nsObj = kind, o
		i.readErr = EINVAL
		b.node = i
	}
	return b.node
}

func nsText(i *inode) string { return fmt.Sprintf("%s:[%d]", nsKinds[i.nsKind].name, i.ino) }

// nsOf: the namespace of a kind that thread t is in.
func (t *Thread) nsOf(kind int) any {
	n := t.nss()
	switch kind {
	case kindCgroup:
		return n.cgroup
	case kindIPC:
		return n.ipc
	case kindMnt:
		return n.mnt
	case kindNet:
		return n.net
	case kindPID:
		return t.p.pidNS
	case kindUser:
		return t.cred.ns
	}
	return n.uts
}

// nsDir is /proc/PID/ns.
func (k *Kernel) nsDir(o *Process, t *Thread, uid, gid uint32) *inode {
	d := k.fs.newInode(sIFDIR|0511, uid, gid)
	d.synth = true
	names := []string{}
	for _, x := range nsKinds[1:] {
		names = append(names, x.name)
	}
	names = slices.Insert(names, 5, "pid_for_children")
	d.dyn = &dynDir{
		list: func(k *Kernel, p *Process) []string { return names },
		lookup: func(k *Kernel, p *Process, name string) *inode {
			th := t
			if th == nil {
				th = o.threads[o.pid]
			}
			if !slices.Contains(names, name) || th == nil {
				return nil
			}
			var node *inode
			if name == "pid_for_children" {
				node = k.nsNode(kindPID, th.nss().children)
			} else {
				kind := slices.IndexFunc(nsKinds, func(x struct {
					name  string
					flag  uint64
					first uint64
				}) bool {
					return x.name == name
				})
				node = k.nsNode(kind, th.nsOf(kind))
			}
			l := k.dynLink(func(*Kernel, *Process) string { return nsText(node) })
			l.uid, l.gid = uid, gid
			l.fdRef, l.guard = &openFile{kind: fileInode, ino: node, mnt: k.nsMount()}, o
			return l
		},
	}
	return d
}

// nsMount is the place that all their files are reached through.
func (k *Kernel) nsMount() *mount {
	if k.nsfs == nil {
		k.nsfs = &mount{fstype: "nsfs", source: "nsfs", detached: true}
	}
	return k.nsfs
}

// nsIoctl: ioctl_ns(2).
func (k *Kernel) nsIoctl(t *Thread, i *inode, cmd uint32, arg uint64) int64 {
	const getUser, getParent, getType, getOwner = 0xb701, 0xb702, 0xb703, 0xb704
	open := func(kind int, o any) int64 {
		f := &openFile{k: k, kind: fileInode, ino: k.nsNode(kind, o), mnt: k.nsMount(), flags: oRDONLY, refs: 0}
		fd := t.p.fds.install(f, true)
		if fd < 0 {
			return -EMFILE
		}
		f.counted = true
		f.ino.openCount++
		return int64(fd)
	}
	switch cmd {
	case getUser:
		o := k.nsBaseOf(i.nsKind, i.nsObj).owner
		if u, ok := i.nsObj.(*userNS); ok {
			if u == nil {
				return -EPERM
			}
			o = u.parent
		}
		if !o.under(t.cred.ns) {
			return -EPERM
		}
		return open(kindUser, o)
	case getParent:
		switch n := i.nsObj.(type) {
		case *userNS:
			if n == nil || !n.parent.under(t.cred.ns) {
				return -EPERM
			}
			return open(kindUser, n.parent)
		case *pidNS:
			if n == nil || !n.parent.under(t.p.pidNS) {
				return -EPERM
			}
			return open(kindPID, n.parent)
		}
		return -EINVAL
	case getType:
		return int64(nsKinds[i.nsKind].flag)
	case getOwner:
		u, ok := i.nsObj.(*userNS)
		if !ok {
			return -EINVAL
		}
		id := uint32(0)
		if u != nil {
			id = u.owner
		}
		var b [4]byte
		put32(b[:], t.cred.ns.show(id, false))
		if k.copyOutLocked(t.p, arg, b[:]) != nil {
			return -EFAULT
		}
		return 0
	}
	return -ENOTTY
}

// under: is n the namespace top or one below it?
func (n *userNS) under(top *userNS) bool {
	for ; n != top; n = n.parent {
		if n == nil {
			return false
		}
	}
	return true
}

func (k *Kernel) sysSetns(t *Thread, fd int, flags uint64) int64 {
	e := t.p.fds.fd[fd]
	if e == nil {
		return -EBADF
	}
	type one struct {
		kind int
		o    any
	}
	var into []one
	switch {
	case e.f.kind == filePidfd:
		if flags == 0 || flags&^cloneNewAll != 0 {
			return -EINVAL
		}
		o := e.f.pidfd
		lead := o.threads[o.pid]
		if o.zombie || lead == nil {
			return -ESRCH
		}
		if !t.mayTrace(o, false) {
			return -EPERM
		}
		for _, kind := range []int{kindUser, kindMnt, kindUTS, kindIPC, kindPID, kindCgroup, kindNet} {
			if flags&nsKinds[kind].flag != 0 {
				into = append(into, one{kind, lead.nsOf(kind)})
			}
		}
	case e.f.ino != nil && e.f.ino.nsKind != 0:
		if flags != 0 && flags != nsKinds[e.f.ino.nsKind].flag {
			return -EINVAL
		}
		into = append(into, one{e.f.ino.nsKind, e.f.ino.nsObj})
	default:
		return -EINVAL
	}
	c, n, fs := t.cred, *t.nss(), *t.fsys()
	newFS := false
	for _, x := range into {
		if x.kind == kindUser {
			u := x.o.(*userNS)
			switch {
			case u == c.ns, len(t.p.threads) > 1, k.fsShared(t):
				return -EINVAL
			case !c.capIn(u, capSysAdmin):
				return -EPERM
			}
			c = c.explicit()
			c.enter(u)
			continue
		}
		if !c.capIn(k.nsBaseOf(x.kind, x.o).owner, capSysAdmin) || !c.has(capSysAdmin) {
			return -EPERM
		}
		switch o := x.o.(type) {
		case *mntNS:
			if !c.has(capSysChroot) {
				return -EPERM
			}
			if k.fsShared(t) {
				return -EINVAL
			}
			top := k.nsRoot(o)
			m, i, _ := k.cross(top, top.root)
			n.mnt, newFS = o, true
			fs.rootM, fs.root, fs.cwdM, fs.cwd = m, i, m, i
		case *utsNS:
			n.uts = o
		case *ipcNS:
			n.ipc = o
		case *netNS:
			n.net = o
		case *cgroupNS:
			n.cgroup = o
		case *pidNS:
			if !o.under(t.p.pidNS) {
				return -EINVAL
			}
			n.children = o
		}
	}
	if newFS {
		t.ownFS()
		*t.fsys() = fs
	}
	t.setNS(&n)
	t.setCred(c)
	k.nsGC()
	return 0
}

// nsGC takes down the namespaces nobody is in: their mounts go, their network
// stops. The other kinds are only memory.
func (k *Kernel) nsGC() {
	if len(k.liveNS) == 0 {
		return
	}
	for again := true; again; { // (a mount can have held another)
		again = false
		used := map[any]bool{}
		add := func(n *nsSet) {
			if n != nil {
				used[n.mnt], used[n.net], used[n.ipc] = true, true, true
			}
		}
		for _, p := range k.procs {
			if !p.zombie {
				add(p.ns)
			}
			for _, t := range p.threads {
				add(t.ns)
			}
		}
		for _, m := range k.mounts {
			if m.root.nsObj != nil {
				used[m.root.nsObj] = true
			}
			if f := m.root.mqOf(); f != nil {
				used[f.of] = true
			}
		}
		for i := len(k.liveNS) - 1; i >= 0; i-- {
			o := k.liveNS[i]
			var b *nsBase
			switch n := o.(type) {
			case *mntNS:
				b = &n.nsBase
			case *netNS:
				b = &n.nsBase
			case *ipcNS:
				b = &n.nsBase
				if n.mq != nil && n.mq.busy() {
					continue
				}
			}
			if n, ok := o.(*netNS); ok && n.socks > 0 {
				continue
			}
			if used[o] || b.node != nil && b.node.openCount > 0 {
				continue
			}
			k.liveNS = slices.Delete(k.liveNS, i, i+1)
			switch n := o.(type) {
			case *mntNS:
				k.dropMntNS(n)
				again = true
			case *ipcNS:
				if n.mq != nil {
					for len(n.mq.queues) > 0 {
						k.queueGone(n.mq.queues[0])
					}
				}
			case *netNS:
				n.Close()
			}
		}
	}
}
