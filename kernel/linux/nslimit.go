package linux

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"

	"cookie/shim"
)

// How many namespaces a user may have made: /proc/sys/user (namespaces(7)). A
// user namespace has limits of its own for each user in it, and what is made
// inside of it counts for whoever made it, outside, too.

// Kinds with a limit.
const (
	limUser = iota
	limMnt
	limUTS
	limIPC
	limPID
	limNet
	limCgroup
	limKinds
)

var limNames = [limKinds]string{"user", "mnt", "uts", "ipc", "pid", "net", "cgroup"}

// nsLimits of a user namespace, as far as they were set: value+1.
type nsLimits [limKinds]int64

func (k *Kernel) nsMost(n *userNS, kind int) *int64 {
	if n == nil {
		return &k.nsMax[kind]
	}
	return &n.most[kind]
}

func (k *Kernel) nsLimit(n *userNS, kind int) int64 {
	switch v := *k.nsMost(n, kind); {
	case v != 0:
		return v - 1
	case n == nil:
		return shim.MaxTasks / 2
	}
	return math.MaxInt32
}

// nsMade are those made of one kind; the gone ones are taken out now and then.
type nsMade struct {
	l    []*nsBase
	next int // when there are this many
}

func (k *Kernel) nsMadeOne(b *nsBase, kind int) {
	k.nsMade[kind].l = append(k.nsMade[kind].l, b)
}

// nsSweep takes out those that nobody is in, holds open or has mounted, and
// that are not around or the owner of one that is there. maker is about to be
// used. Not while one is made: nobody is in it yet.
func (k *Kernel) nsSweep(maker *userNS) {
	k.nsGC()
	used := map[*nsBase]bool{}
	user := func(n *userNS) {
		for ; n != nil && !used[&n.nsBase]; n = n.parent {
			used[&n.nsBase] = true
		}
	}
	user(maker)
	pid := func(n *pidNS) {
		for ; n != nil && !used[&n.nsBase]; n = n.parent {
			used[&n.nsBase] = true
		}
	}
	add := func(n *nsSet) {
		if n == nil {
			return
		}
		if n.uts != nil {
			used[&n.uts.nsBase] = true
		}
		if n.cgroup != nil {
			used[&n.cgroup.nsBase] = true
		}
		pid(n.children)
	}
	for _, p := range k.procs {
		pid(p.pidNS)
		user(p.cred.ns)
		if !p.zombie {
			add(p.ns)
		}
		for _, t := range p.threads {
			add(t.ns)
			user(t.cred.ns)
		}
	}
	for _, o := range k.liveNS { // (nsGC knows of these)
		switch n := o.(type) {
		case *mntNS:
			used[&n.nsBase] = true
		case *netNS:
			used[&n.nsBase] = true
		case *ipcNS:
			used[&n.nsBase] = true
		}
	}
	for _, m := range k.mounts {
		user(m.by)
		switch n := m.root.nsObj.(type) {
		case *utsNS:
			used[&n.nsBase] = true
		case *cgroupNS:
			used[&n.nsBase] = true
		case *pidNS:
			pid(n)
		case *userNS:
			user(n)
		}
	}
	for kind := limKinds - 1; kind >= 0; kind-- { // user namespaces last: the others have owners
		m := &k.nsMade[kind]
		for _, b := range m.l {
			if b.node != nil && b.node.openCount > 0 {
				used[b] = true
			}
		}
		if kind == limUser {
			for _, b := range m.l {
				if used[b] {
					user(b.owner)
				}
			}
		}
		m.l = slices.DeleteFunc(m.l, func(b *nsBase) bool { return !used[b] })
		m.next = 2*len(m.l) + 16
		if kind != limUser {
			for _, b := range m.l {
				user(b.owner)
			}
		}
	}
}

// countsAt: does one that uid made in owner count for user u of at?
func countsAt(owner *userNS, uid uint32, at *userNS, u uint32) bool {
	for ; owner.level() > at.level(); owner = owner.parent {
		uid = owner.owner
	}
	return owner == at && uid == u
}

// nsRoom: may uid make one more of a kind in owner?
func (k *Kernel) nsRoom(kind int, owner *userNS, uid uint32) bool {
	m := &k.nsMade[kind]
	full := func() bool {
		for n, u := owner, uid; ; n, u = n.parent, n.owner {
			most, have := k.nsLimit(n, kind), int64(0)
			if most <= int64(len(m.l)) {
				for _, b := range m.l {
					if countsAt(b.owner, b.by, n, u) {
						have++
					}
				}
				if have >= most {
					return true
				}
			}
			if n == nil {
				return false
			}
		}
	}
	if len(m.l) <= m.next && !full() {
		return true
	}
	k.nsSweep(owner)
	return !full()
}

// nsMayMake: room for all that flags name (not user namespaces).
func (k *Kernel) nsMayMake(flags uint64, c *Cred) bool {
	for _, x := range [...]struct {
		flag uint64
		kind int
	}{{cloneNewNS, limMnt}, {cloneNewUTS, limUTS}, {cloneNewIPC, limIPC}, {cloneNewPID, limPID}, {cloneNewCgroup, limCgroup}, {cloneNewNet, limNet}} {
		if flags&x.flag != 0 && !k.nsRoom(x.kind, c.ns, c.EUID) {
			return false
		}
	}
	return true
}

// sysctlUser is /proc/sys/user: the limits of the reader's user namespace,
// which he may change who has CAP_SYS_RESOURCE there.
func (k *Kernel) sysctlUser() *inode {
	names := func(*Kernel, *Process) (l []string) {
		for _, n := range limNames {
			l = append(l, "max_"+n+"_namespaces")
		}
		slices.SortFunc(l, cmp.Compare[string])
		return l
	}
	d := k.staticDir(nil)
	d.dyn = &dynDir{names, func(k *Kernel, p *Process, name string) *inode {
		kind := slices.Index(limNames[:], strings.TrimSuffix(strings.TrimPrefix(name, "max_"), "_namespaces"))
		if kind < 0 || name != "max_"+limNames[kind]+"_namespaces" {
			return nil
		}
		c := p.cred
		if p.reader != nil {
			c = p.reader.cred
		}
		n := c.ns
		i := k.sysctl(func(k *Kernel, _ *Process) string { return fmt.Sprintln(k.nsLimit(n, kind)) }, func(k *Kernel, _ *Thread, b []byte) int64 {
			v, err := strconv.ParseInt(strings.TrimSpace(string(b)), 0, 64)
			if err != nil || v < 0 || v > math.MaxInt32 {
				return -EINVAL
			}
			*k.nsMost(n, kind) = v + 1
			return int64(len(b))
		})
		if c.has(capSysResource) {
			i.uid = c.FSUID
		} else if c.FSUID == 0 {
			i.uid = noID
		}
		return i
	}, nil}
	return d
}
