package linux

import (
	"errors"
	"fmt"

	knet "cookie/kernel/net"
	"math"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"cookie/shim"
)

// mount / umount2 and the synthetic file systems procfs and sysfs (M05,
// ADR-0006). Mount points are crossed during path walks; ".." at the root
// of a mount leaves it. procfs and sysfs inodes are generated on lookup
// and their contents on open, in Linux 6.12 formats.

type mount struct {
	fstype, source string
	flags          uint64
	root           *inode // the directory (or, bound, the file) it shows
	parent         *mount // the mount point is reached through this mount
	point          *inode // the inode it covers
	under          *mount // an earlier mount on the same point
	ext            *volume
	tm             *tmpfs     // tmpfs.go
	id             int        // mountinfo's, given on first use
	ns             *mntNS     // mntns.go
	peer           *peerGroup // shared with them
	master         *peerGroup // a slave of theirs
	unbindable     bool
	locked         bool              // came with a namespace that others administer: not to be taken off alone
	lock           uint64            // its flags that have to stay
	lockAtime      bool              // and how it keeps access times
	kids           map[*inode]*mount // detached together with it and still on it
	sb             *super            // shared by all mounts of one file system
	uniq           uint64            // a number no other mount ever gets (statx)
	by             *userNS           // who mounted it: none of its devices but those of the first
	detached       bool              // umounted (MNT_DETACH): still usable by its users, no longer named
}

const (
	msRdonly, msNosuid, msNodev, msNoexec = 1, 2, 4, 8
	msRemount, msBind, msMove, msRec      = 32, 4096, 8192, 16384
	mntForce, mntDetach                   = 1, 2
)

// dynamic inode providers
type dynDir struct {
	list   func(k *Kernel, p *Process) []string
	lookup func(k *Kernel, p *Process, name string) *inode
	dirs   func() int // how many directories are in it, for its link count; nil: that does not change
}

// links is an inode's link count.
func (i *inode) links() uint32 {
	if i.dyn != nil && i.dyn.dirs != nil {
		return uint32(2 + i.dyn.dirs())
	}
	return i.nlink
}

func (k *Kernel) dynFile(gen func(k *Kernel, p *Process) string, mode uint32) *inode {
	i := k.fs.newInode(sIFREG|mode, 0, 0)
	i.gen, i.synth = gen, true
	return i
}

// sysctl: a 0644 generated file whose writes go to set.
func (k *Kernel) sysctl(gen func(k *Kernel, p *Process) string, set func(k *Kernel, t *Thread, b []byte) int64) *inode {
	i := k.dynFile(gen, 0644)
	i.set, i.sysctl = set, true
	return i
}

// writable is such a file that is no sysctl.
func (k *Kernel) writable(gen func(k *Kernel, p *Process) string, set func(k *Kernel, t *Thread, b []byte) int64) *inode {
	i := k.dynFile(gen, 0644)
	i.set = set
	return i
}

// numFile is a sysctl that is a number (proc_dointvec_minmax from 0).
func (k *Kernel) numFile(v *int) *inode { return k.numUpTo(v, math.MaxInt32) }

func (k *Kernel) numUpTo(v *int, most int64) *inode {
	return k.sysctl(func(*Kernel, *Process) string { return fmt.Sprintln(*v) }, func(k *Kernel, _ *Thread, b []byte) int64 {
		n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 0, 32)
		if err != nil || n < 0 || n > most {
			return -EINVAL
		}
		*v = int(n)
		return int64(len(b))
	})
}

func (k *Kernel) dynLink(target func(k *Kernel, p *Process) string) *inode {
	i := k.fs.newInode(sIFLNK|0777, 0, 0)
	i.genLink, i.synth = target, true
	return i
}

func (k *Kernel) staticDir(entries map[string]*inode) *inode {
	d := k.fs.newInode(sIFDIR|0555, 0, 0)
	d.synth = true
	names := make([]string, 0, len(entries))
	for n := range entries {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		k.fs.link(d, n, entries[n])
	}
	return d
}

// child looks name up in directory d, generating dynamic entries.
func (k *Kernel) child(p *Process, d *inode, name string) *inode {
	if d.dyn != nil {
		if c := d.dyn.lookup(k, p, name); c != nil {
			c.parent = d
			if c.isDir() {
				c.named = name
			}
			return c
		}
		return nil
	}
	if d.fz != nil {
		return k.fuseChild(d, name)
	}
	k.dirLoad(d)
	if d.x != nil && d.x.fs.fat != nil {
		name = d.x.fs.fat.entryName(d, name)
	}
	return d.ents[name]
}

// dirNames lists directory d (without "." and "..").
func (k *Kernel) dirNames(p *Process, d *inode) []string {
	if d.dyn != nil {
		return d.dyn.list(k, p)
	}
	k.dirLoad(d)
	return d.order
}

// ---------------------------------------------------------------------------
// mount
// ---------------------------------------------------------------------------

func (k *Kernel) sysMount(t *Thread, srcVA, dirVA, typeVA uint64, flags uint64, data uint64) int64 {
	if t.ll != nil && t.ll.anyFS {
		return -EPERM
	}
	if !t.mayMount() {
		return -EPERM
	}
	dir, e := k.pathArg(t, dirVA)
	if e != 0 {
		return e
	}
	res, e := k.lookupLocked(t, lookupReq{dirfd: atFDCWD, path: dir, follow: true})
	if e != 0 {
		return e
	}
	tm, target := res.mnt, res.ino
	// (a place that was taken off is ENOENT to what would mount there)
	off := tm != nil && tm.detached && flags&(msRemount|msPropagation) == 0
	if !tm.in(t.nss().mnt) && !off {
		return -EINVAL
	}
	opts := ""
	if data != 0 && flags&(msBind|msMove|msPropagation) == 0 {
		if opts, e = k.pathArg(t, data); e != 0 {
			return e
		}
	}
	if flags&msRemount != 0 {
		m := tm // the path must be the root of a mount
		if m == nil || target != m.root {
			return -EINVAL
		}
		if flags&(msNoatime|msNodiratime|msRelatime|msStrictatime) == 0 { // (as they were)
			flags |= m.flags & msAtime
		}
		if flags&msBind != 0 { // per-mount flags only (mount -o remount,bind,ro)
			return k.changeMount(m, m.flags&^perMount|mountFlags(flags)&perMount)
		}
		return k.remount(t, m, flags, opts)
	}
	if flags&msBind == 0 && flags&msPropagation != 0 {
		kind := flags & msPropagation
		if flags&^(msPropagation|msRec|msSilent) != 0 || kind&(kind-1) != 0 || tm == nil || target != tm.root {
			return -EINVAL
		}
		all := []*mount{tm}
		if flags&msRec != 0 {
			all = k.subtree(tm)
		}
		for _, m := range all {
			k.propagation(m, kind)
		}
		return 0
	}
	if off && flags&(msMove|msBind) != 0 {
		return -ENOENT
	}
	if flags&msMove != 0 {
		return k.moveMount(t, srcVA, tm, target)
	}
	if flags&msBind != 0 {
		return k.bindMount(t, srcVA, tm, target, flags&msRec != 0)
	}
	if !target.isDir() {
		return -ENOTDIR
	}
	src := ""
	if srcVA != 0 {
		if src, e = k.pathArg(t, srcVA); e != 0 {
			return e
		}
	}
	fstype, e := k.pathArg(t, typeVA)
	if e != 0 {
		return e
	}
	m, e := k.newFS(t, fstype, src, flags, opts)
	if e != 0 {
		return e
	}
	if off {
		return -ENOENT
	}
	if m.root.fz != nil && target == m.root {
		return -EBUSY // it is what is there
	}
	k.graft(&tree{m: m}, tm, target)
	return 0
}

// mountable: may t make a file system of this type?
func (k *Kernel) mountable(t *Thread, fstype string) int64 {
	if fuseType(fstype) {
		return 0
	}
	switch fstype {
	case "tmpfs", "devpts", "proc", "sysfs", "cgroup2", "mqueue": // (FS_USERNS_MOUNT)
	case "devtmpfs", "ext2", "ext3", "ext4", "vfat", "exfat", "efivarfs":
		if !t.cred.can(capSysAdmin) {
			return -EPERM
		}
	default:
		return -ENODEV
	}
	if fstype == "proc" && !t.cred.capIn(k.nsBaseOf(kindPID, t.p.pidNS).owner, capSysAdmin) ||
		fstype == "mqueue" && !t.cred.capIn(k.nsBaseOf(kindIPC, t.nss().ipc).owner, capSysAdmin) ||
		fstype == "cgroup2" && !t.cred.capIn(k.nsBaseOf(kindCgroup, t.nss().cgroup).owner, capSysAdmin) ||
		fstype == "sysfs" && !t.cred.capIn(k.nsBaseOf(kindNet, t.nss().net).owner, capSysAdmin) {
		return -EPERM
	}
	return 0
}

// newFS makes a mount of a new file system, attached nowhere yet.
func (k *Kernel) newFS(t *Thread, fstype, src string, flags uint64, opts string) (*mount, int64) {
	if e := k.mountable(t, fstype); e != 0 {
		return nil, e
	}
	if (fstype == "proc" || fstype == "sysfs") && k.tooRevealing(t.nss().mnt, fstype, flags) {
		return nil, -EPERM
	}
	var root *inode
	var mExt *volume
	var mTm *tmpfs
	if fuseType(fstype) {
		r, e := k.mountFuse(t, fstype, opts)
		if e != 0 {
			return nil, e
		}
		return &mount{fstype: fstype, source: src, flags: mountFlags(flags &^ msRec), root: r, by: t.cred.ns, sb: &super{readOnly: flags&msRdonly != 0}}, 0
	}
	switch fstype {
	case "proc":
		o, ok := parseProcOptions(opts, procOpts{})
		if !ok {
			return nil, -EINVAL
		}
		root = k.procRoot(t.p.pidNS, &o)
	case "mqueue":
		if opts != "" {
			return nil, -EINVAL
		}
		f := k.queuesOf(t.nss().ipc)
		return &mount{fstype: fstype, source: src, flags: mountFlags(flags &^ msRec), root: f.tm.root, by: t.cred.ns, sb: f.mnt.sb}, 0
	case "sysfs":
		root = k.sysRoot(t.netw(k))
	case "cgroup2":
		var e int64
		if root, e = k.cgMount(t, opts); e != 0 {
			return nil, e
		}
	case "efivarfs":
		var e int64
		if root, e = k.mountEfivarfs(); e != 0 {
			return nil, e
		}
	case "ext2", "ext3", "ext4":
		dev, e := k.blockSource(t, src)
		if e != 0 {
			return nil, e
		}
		if flags&msRdonly == 0 && readOnlyDev(dev) {
			return nil, -EACCES
		}
		if k.blockBusy(dev) {
			return nil, -EBUSY
		}
		fs, r, err := k.mountExt2(dev, k.diskID(dev), flags&msRdonly != 0, fstype)
		if err != nil {
			fmt.Fprintf(k.log, "[linux] mount %s %s: %v\n", fstype, src, err)
			return nil, -EINVAL
		}
		root = r
		root.parent = root
		mExt = &fs.volume
	case "vfat", "exfat":
		dev, e := k.blockSource(t, src)
		if e != 0 {
			return nil, e
		}
		if flags&msRdonly == 0 && readOnlyDev(dev) {
			return nil, -EACCES
		}
		if k.blockBusy(dev) {
			return nil, -EBUSY
		}
		o, err := parseFatOptions(opts, t.p)
		mountFat := k.mountFat
		if fstype == "exfat" {
			o, err = parseExfatOptions(opts, t.p)
			mountFat = k.mountExfat
		}
		var fs *fatFS
		if err == nil {
			fs, root, err = mountFat(dev, k.diskID(dev), flags&msRdonly != 0, o)
		}
		if err != nil {
			fmt.Fprintf(k.log, "[linux] mount %s %s: %v\n", fstype, src, err)
			if errors.Is(err, errFat) || errors.Is(err, errFatOption) {
				return nil, -EINVAL
			}
			return nil, ext2Errno(err)
		}
		root.parent = root
		mExt = &fs.volume
	case "devpts":
		var e int64
		if root, e = k.mountDevpts(opts); e != 0 {
			return nil, e
		}
	case "tmpfs", "devtmpfs":
		o, e := tmpfsData(opts)
		if e != 0 {
			return nil, e
		}
		if o.readOnly {
			flags |= msRdonly
		}
		if fstype == "devtmpfs" {
			mTm = k.devTmpfs()
		} else {
			if o, e = o.by(&t.cred); e != 0 {
				return nil, e
			}
			mTm = k.mountTmpfs(o)
		}
		root = mTm.root
	default:
		return nil, -ENODEV
	}
	if root.synth && root.dev == 0 && root.cg == nil {
		k.lastTmpfs++
		root.dev = anonDev(k.lastTmpfs)
	}
	return &mount{fstype: fstype, source: src, flags: mountFlags(flags &^ msRec), root: root, ext: mExt, tm: mTm, by: t.cred.ns, sb: &super{readOnly: flags&msRdonly != 0}}, 0
}

// tmpfsData reads the option string of a tmpfs mount or remount.
func tmpfsData(s string) (tmpfsOpts, int64) {
	o, ok := parseTmpfsOptions(s, ramPages())
	if !ok {
		return o, -EINVAL
	}
	return o, 0
}

// remount changes a file system and the mount it is reached by.
func (k *Kernel) remount(t *Thread, m *mount, flags uint64, opts string) int64 {
	flags = mountFlags(flags)
	if m.kept(flags) != 0 || !t.cred.capIn(m.by, capSysAdmin) {
		return -EPERM
	}
	if e := k.reconfigure(m, flags&msRdonly != 0, opts); e != 0 {
		return e
	}
	m.flags = flags &^ (msRemount | msBind)
	k.touch(m.ns)
	k.anyChangedLocked()
	return 0
}

// super is what a file system in memory is, whoever mounts it.
type super struct{ readOnly bool }

func (m *mount) superRO() bool {
	return m.sb != nil && m.sb.readOnly || m.ext != nil && m.ext.readOnly
}

// reconfigure changes the file system itself (do_remount_sb).
func (k *Kernel) reconfigure(m *mount, ro bool, opts string) int64 {
	if ro && !m.superRO() && k.writersOn(func(x *mount) bool { return x == m || m.ext != nil && x.ext == m.ext || m.sb != nil && x.sb == m.sb }) {
		return -EBUSY // open for writing somewhere: read-only would be a lie
	}
	if m.fstype == "tmpfs" {
		o, e := tmpfsData(opts)
		if e != 0 {
			return e
		}
		if e := m.tm.remount(o); e != 0 {
			return e
		}
	}
	if m.root.proc != nil {
		o, ok := parseProcOptions(opts, *m.root.proc)
		if !ok {
			return -EINVAL
		}
		*m.root.proc = o
	}
	if m.ext != nil {
		if !ro && readOnlyDev(m.ext.dev) {
			return -EACCES
		}
		if ro != m.ext.readOnly {
			// Read-only: write back and mark the volume clean (the root
			// cannot be unmounted, so this is its clean shutdown, as on
			// Linux); read-write again: not clean until the next one.
			if err := m.ext.setClean(ro); err != nil {
				return ext2Errno(err)
			}
		}
		m.ext.readOnly = ro
	}
	if m.sb == nil {
		m.sb = &super{}
	}
	m.sb.readOnly = ro
	return 0
}

const (
	msNosymfollow             = 256
	msNoatime, msNodiratime   = 1024, 2048
	msRelatime, msStrictatime = 1 << 21, 1 << 24
	msAtime                   = msNoatime | msNodiratime | msStrictatime
	perMount                  = msRdonly | msNosuid | msNodev | msNoexec | msNosymfollow | msAtime
)

// mountFlags: one way of keeping the access times, relatime when nothing is
// said (it has no bit here).
func mountFlags(f uint64) uint64 {
	if f&msStrictatime != 0 {
		f &^= msNoatime
	}
	return f &^ msRelatime
}

// kept are the flags of m that others set and flags would take off.
func (m *mount) kept(flags uint64) uint64 {
	r := m.lock &^ flags
	if m.lockAtime {
		r |= (m.flags ^ flags) & msAtime
	}
	return r
}

func (k *Kernel) changeMount(m *mount, flags uint64) int64 {
	if m.kept(flags) != 0 {
		return -EPERM
	}
	if flags&^m.flags&msRdonly != 0 && k.writersOn(func(x *mount) bool { return x == m }) {
		return -EBUSY
	}
	m.flags = flags
	k.touch(m.ns)
	k.anyChangedLocked()
	return 0
}

// lockFlags: whoever gets the mount now may not take off what it is under.
func (m *mount) lockFlags() { m.locked, m.lock, m.lockAtime = true, m.flags&msLockable, true }

// accessed is told of every read of i through m (touch_atime).
func accessed(f *openFile, i *inode) {
	if i == nil || f != nil && f.flags&oNoatime != 0 {
		return
	}
	now := wallNow()
	if f != nil && f.mnt != nil {
		fl := f.mnt.flags
		if fl&(msRdonly|msNoatime) != 0 || f.mnt.superRO() || i.isDir() && fl&msNodiratime != 0 ||
			fl&msStrictatime == 0 && i.atime.After(i.mtime) && i.atime.After(i.ctime) && now.Sub(i.atime) < 24*time.Hour {
			return
		}
	}
	i.atime = now
}

// procOpts are the options of one mounted proc.
type procOpts struct {
	hide int // hidepid
	gid  uint32
	only bool // subset=pid
}

func parseProcOptions(s string, o procOpts) (procOpts, bool) {
	for _, f := range strings.Split(s, ",") {
		key, val, has := strings.Cut(f, "=")
		switch key {
		case "", "ro", "rw":
		case "gid":
			n, err := strconv.ParseUint(val, 0, 32)
			if err != nil {
				return o, false
			}
			o.gid = uint32(n)
		case "hidepid":
			i := slices.Index([]string{"off", "noaccess", "invisible", "", "ptraceable"}, val)
			if n, err := strconv.ParseUint(val, 0, 32); err == nil {
				i = int(n)
			}
			if !has || val == "" || i < 0 || i == 3 || i > 4 {
				return o, false
			}
			o.hide = i
		case "subset":
			for _, v := range strings.Split(val, ":") {
				if v != "pid" {
					return o, false
				}
			}
			o.only = true
		default:
			return o, false
		}
	}
	return o, true
}

func (o *procOpts) text() (s string) {
	if o.gid != 0 {
		s = fmt.Sprintf(",gid=%d", o.gid)
	}
	if o.hide != 0 {
		s += ",hidepid=" + []string{"", "noaccess", "invisible", "", "ptraceable"}[o.hide]
	}
	if o.only {
		s += ",subset=pid"
	}
	return
}

// hides reports whether p, as the thread that reads, is not to see o in a
// proc that hides from level on.
func (o *procOpts) hides(p, other *Process, level int) bool {
	if o.hide < level || p == nil || p.reader == nil {
		return false
	}
	if o.hide != 4 && (p.reader.cred.FSGID == o.gid || p.reader.cred.inGroup(o.gid)) {
		return false
	}
	return other != p && !p.reader.mayTrace(other, true)
}

// attach puts m on top of whatever is mounted at (pm, point).
func (k *Kernel) attach(m *mount, pm *mount, point *inode) {
	k.touch(pm.ns)
	defer k.anyChangedLocked()
	key := mkey{pm, point}
	m.parent, m.point, m.under, m.ns = pm, point, k.mountAt[key], pm.ns
	k.mountAt[key] = m
	k.mountID(m)
	k.mounts = append(k.mounts, m)
}

// detach removes m from the mount tree (it must be on top at its point,
// which a path lookup guarantees).
func (k *Kernel) detach(m *mount) {
	k.touch(m.ns)
	defer k.anyChangedLocked()
	key := mkey{m.parent, m.point}
	if k.mountAt[key] == m {
		if m.under != nil {
			k.mountAt[key] = m.under
		} else {
			delete(k.mountAt, key)
		}
	} else { // covered: unlink it from the stack above it
		for x := k.mountAt[key]; x != nil; x = x.under {
			if x.under == m {
				x.under = m.under
				break
			}
		}
	}
	for i, x := range k.mounts {
		if x == m {
			k.mounts = append(k.mounts[:i:i], k.mounts[i+1:]...)
			break
		}
	}
	m.detached = true
}

// within reports whether i lies in the tree below (inside one file
// system) the directory top, or is top.
func within(i, top *inode) bool {
	for d := i; d != nil; d = d.parent {
		if d == top {
			return true
		}
		if d.parent == d {
			break
		}
	}
	return false
}

// bindMount implements MS_BIND (and MS_BIND|MS_REC): the tree at the
// source path appears again at (tm, target). Without MS_REC the mounts
// below the source are not carried over; with it, each is cloned onto the
// copy. A directory goes on a directory and a non-directory on a
// non-directory (graft_tree's ENOTDIR). The new mount keeps the source
// mount's flags (util-linux applies "bind,ro" with a second remount).
func (k *Kernel) bindMount(t *Thread, srcVA uint64, tm *mount, target *inode, rec bool) int64 {
	src, e := k.pathArg(t, srcVA)
	if e != 0 {
		return e
	}
	res, e := k.lookupLocked(t, lookupReq{dirfd: atFDCWD, path: src, follow: true})
	if e != 0 {
		return e
	}
	return k.bindLocked(res, tm, target, rec)
}

func (k *Kernel) sysUmount2(t *Thread, dirVA uint64, flags int) int64 {
	if !t.mayMount() {
		return -EPERM
	}
	if flags&^(mntForce|mntDetach|4|8) != 0 {
		return -EINVAL
	}
	dir, e := k.pathArg(t, dirVA)
	if e != 0 {
		return e
	}
	res, e := k.lookupLocked(t, lookupReq{dirfd: atFDCWD, path: dir, follow: flags&8 == 0})
	if e != 0 {
		return e
	}
	if t.ll != nil && t.ll.anyFS {
		return -EPERM
	}
	res.mnt, res.ino, _ = k.cross(res.mnt, res.ino) // ("." with something on it)
	if res.mnt != nil && !res.mnt.in(t.nss().mnt) {
		return -EINVAL
	}
	r := k.umountLocked(res, flags)
	k.nsGC()
	return r
}

// subtree is m and every mount below it, parents before children.
func (k *Kernel) subtree(m *mount) []*mount {
	out := []*mount{m}
	for i := 0; i < len(out); i++ {
		for _, x := range k.mounts {
			if x.parent == out[i] {
				out = append(out, x)
			}
		}
	}
	return out
}

// lastOfFS: no mount outside gone (which will be removed) shows m's ext2
// volume.
func (k *Kernel) lastOfFS(m *mount, gone []*mount) bool {
	for _, x := range k.mounts {
		if x.ext == m.ext && !slices.Contains(gone, x) {
			return false
		}
	}
	return true
}

// devptsMounted: another mount still shows the devpts instance root.
func (k *Kernel) devptsMounted(root *inode) bool {
	for _, x := range k.mounts {
		if x.fstype == "devpts" && x.root == root {
			return true
		}
	}
	return false
}

// writersOn reports whether a regular file reached through a mount that on
// selects is open for writing (a shared writable mapping holds one too).
func (k *Kernel) writersOn(on func(*mount) bool) bool {
	w := func(f *openFile) bool {
		return f != nil && f.ino != nil && f.kind == fileInode && f.ino.isReg() && f.writable() && f.mnt != nil && on(f.mnt)
	}
	for _, p := range k.procs {
		if p.zombie {
			continue
		}
		for _, e := range p.fds.fd {
			if w(e.f) {
				return true
			}
		}
		if p.mm != nil {
			for _, v := range p.mm.vmas {
				if v.shared && v.mayWrite && v.mnt != nil && on(v.mnt) {
					return true
				}
			}
		}
	}
	return false
}

// mountBusy: a process has its cwd/root or an open file inside m (reached
// through m), or, for the last mount of an ext2 volume, maps one of its
// files.
func (k *Kernel) mountBusy(m *mount) bool {
	last := m.ext != nil && k.lastOfFS(m, []*mount{m})
	for _, a := range &k.sw.areas {
		if last && a != nil && a.ino != nil && a.ino.x != nil && a.ino.x.fs == m.ext {
			return true // a swap file
		}
	}
	for _, p := range k.procs {
		if p.zombie {
			continue
		}
		if p.cwdM == m || p.rootM == m {
			return true
		}
		for _, t := range p.threads {
			if t.fs != nil && (t.fs.cwdM == m || t.fs.rootM == m) {
				return true
			}
		}
		for _, e := range p.fds.fd {
			if e.f.ino != nil && e.f.mnt == m {
				return true
			}
		}
		if p.mm != nil {
			for _, v := range p.mm.vmas {
				if v.mnt == m && v.file != nil {
					return true
				}
				if last && v.file != nil && v.file.x != nil && v.file.x.fs == m.ext {
					return true // a mapping still reads its page cache
				}
			}
		}
	}
	return false
}

func mountOpts(m *mount) string {
	o := "rw"
	if m.flags&msRdonly != 0 {
		o = "ro"
	}
	for _, f := range []struct {
		bit  uint64
		name string
	}{{msNosuid, "nosuid"}, {msNodev, "nodev"}, {msNoexec, "noexec"}, {msNoatime, "noatime"}, {msNodiratime, "nodiratime"}} {
		if m.flags&f.bit != 0 {
			o += "," + f.name
		}
	}
	if m.flags&(msNoatime|msStrictatime) == 0 {
		o += ",relatime"
	}
	if m.flags&msNosymfollow != 0 {
		o += ",nosymfollow"
	}
	return o + superOpts(m)
}

// bothOpts are those of the mount and of what is mounted (/proc/mounts).
func bothOpts(m *mount) string {
	o := mountOpts(m)
	if m.superRO() {
		o = "ro" + o[2:]
	}
	return o
}

// superOpts are those of the file system itself.
func superOpts(m *mount) (o string) {
	if m.root.proc != nil {
		o += m.root.proc.text()
	}
	if m.fstype == "tmpfs" && m.tm != nil {
		o += m.tm.text()
	}
	if m.ext != nil && m.ext.fat != nil {
		o += m.ext.fat.opts.text()
	}
	if m.root.fz != nil {
		o += m.root.fz.c.text()
	}
	if m.root.cg != nil {
		o += m.root.cg.k.cgOpts
	}
	return o
}

// The tables of mounts are split at spaces: names in them are written so
// that they have none. A program must also not take a device for a comment.
var (
	mountPath   = strings.NewReplacer(" ", `\040`, "\t", `\011`, "\n", `\012`, `\`, `\134`)
	mountSource = strings.NewReplacer(" ", `\040`, "\t", `\011`, "\n", `\012`, `\`, `\134`, "#", `\043`)
)

func (k *Kernel) mountsText(p *Process) string {
	var b strings.Builder
	ns := p.nss().mnt
	top := k.nsRoot(ns)
	if _, ok := k.pathOf(p.fsState, top, top.root); ok { // hidden after switch_root/chroot, as on Linux
		b.WriteString("rootfs / rootfs rw 0 0\n")
	}
	for _, m := range k.byAge() {
		if m.ns != ns || m == top {
			continue
		}
		path, ok := k.pathOf(p.fsState, m, m.root)
		if !ok {
			continue
		}
		src := m.source
		if src == "" {
			src = "none"
		}
		fmt.Fprintf(&b, "%s %s %s %s 0 0\n", mountSource.Replace(src), mountPath.Replace(path), m.fstype, bothOpts(m))
	}
	return b.String()
}

// devDir is the directory name in the devtmpfs d.
func (k *Kernel) devDir(d *inode, name string) *inode {
	if e := d.ents[name]; e != nil {
		return e
	}
	e := k.fs.newInode(sIFDIR|0755, 0, 0)
	k.fs.link(d, name, e)
	return e
}

// devTmpfs is the devtmpfs: there is one, and every mount shows it, even
// after all of them were unmounted (public_dev_mount).
func (k *Kernel) devTmpfs() *tmpfs {
	if k.devTm == nil {
		k.devTm = k.mountTmpfs(tmpfsOpts{})
		k.devTm.root.mode = sIFDIR | 0755
		k.populateDev(k.devTm.root)
	}
	return k.devTm
}

// populateDev creates the device nodes of a devtmpfs.
func (k *Kernel) populateDev(d *inode) {
	for _, n := range []struct {
		name         string
		major, minor uint32
		mode         uint32
	}{{"console", 5, 1, 0600}, {"tty", 5, 0, 0666}, {"ptmx", 5, 2, 0666}, {"null", 1, 3, 0666}, {"zero", 1, 5, 0666},
		{"full", 1, 7, 0666}, {"random", 1, 8, 0666}, {"urandom", 1, 9, 0666}, {"rtc0", rtcMajor, 0, 0600}, {"vhci", miscMajor, vhciMinor, 0600}, {"uhid", miscMajor, uhidMinor, 0600}, {"net/tun", miscMajor, tunMinor, 0600}, {"fuse", miscMajor, fuseMinor, 0666}} {
		i := k.fs.newInode(sIFCHR|n.mode, 0, 0)
		i.rdev = n.major<<8 | n.minor
		if dir, base, ok := strings.Cut(n.name, "/"); ok {
			k.fs.link(k.devDir(d, dir), base, i)
			continue
		}
		k.fs.link(d, n.name, i)
	}
	if name, rdev := serialTTY(); name != "" {
		i := k.fs.newInode(sIFCHR|0600, 0, 0)
		i.rdev = rdev
		k.fs.link(d, name, i)
	}
	if _, ok := shim.WatchdogInfo(); ok { // misc 10:130, and the watchdog class
		for n, rdev := range []uint32{10<<8 | 130, watchdogMajor << 8} {
			i := k.fs.newInode(sIFCHR|0600, 0, 0)
			i.rdev = rdev
			k.fs.link(d, []string{"watchdog", "watchdog0"}[n], i)
		}
	}
	if k.drm != nil {
		i := k.fs.newInode(sIFCHR|0600, 0, 0)
		i.rdev = drmMajor << 8
		k.fs.link(k.devDir(d, "dri"), "card0", i)
	}
	if k.sound != nil {
		k.soundNodes(d)
	}
	for _, v := range k.videos {
		if v != nil {
			k.videoNode(d, v)
		}
	}
	for _, in := range k.inputs {
		if in != nil {
			k.inputNode(d, in)
		}
	}
	for _, b := range k.blocks { // virtio-blk: vda, vda1..., vdb... (major 254, 16 minors each)
		k.blockNode(d, b)
	}
}

// ---------------------------------------------------------------------------
// procfs
// ---------------------------------------------------------------------------

func (k *Kernel) procRoot(ns *pidNS, opts *procOpts) *inode {
	sys := map[string]*inode{
		"seccomp": k.staticDir(map[string]*inode{"actions_avail": k.dynFile(func(*Kernel, *Process) string {
			return "kill_process kill_thread trap errno user_notif trace log allow\n"
		}, 0444)}),
		"hostname":           k.sysctl(func(k *Kernel, p *Process) string { return k.hostOf(p.nss().uts).host + "\n" }, setHostname),
		"domainname":         k.sysctl(func(k *Kernel, p *Process) string { return k.hostOf(p.nss().uts).domain + "\n" }, setDomainname),
		"randomize_va_space": k.sysctl(procRandomizeVA, (*Kernel).setRandomizeVA),
		"ostype":             k.dynFile(func(*Kernel, *Process) string { return "Linux\n" }, 0444),
		"osrelease":          k.dynFile(func(*Kernel, *Process) string { return unameRelease + "\n" }, 0444),
		"ngroups_max":        k.dynFile(func(*Kernel, *Process) string { return "65536\n" }, 0444),
		"cap_last_cap":       k.dynFile(func(*Kernel, *Process) string { return "40\n" }, 0444),
		"threads-max":        k.dynFile(func(*Kernel, *Process) string { return fmt.Sprintf("%d\n", shim.MaxTasks) }, 0444),
		"random": k.staticDir(map[string]*inode{
			"boot_id": k.dynFile(func(k *Kernel, _ *Process) string {
				if k.bootID == "" {
					k.bootID = newUUID()
				}
				return k.bootID + "\n"
			}, 0444),
			"uuid":          k.dynFile(func(*Kernel, *Process) string { return newUUID() + "\n" }, 0444),
			"entropy_avail": k.dynFile(func(*Kernel, *Process) string { return "256\n" }, 0444),
			"poolsize":      k.dynFile(func(*Kernel, *Process) string { return "256\n" }, 0444),
		}),
		"overflowuid": k.numUpTo(&overflowUID, 65535), "overflowgid": k.numUpTo(&overflowGID, 65535),
		"pid_max": k.dynFile(func(*Kernel, *Process) string { return "4194304\n" }, 0644),
		"pty": k.staticDir(map[string]*inode{
			"nr":  k.dynFile(func(k *Kernel, p *Process) string { return fmt.Sprintf("%d\n", k.ptysInUse()) }, 0444),
			"max": k.dynFile(func(*Kernel, *Process) string { return fmt.Sprintf("%d\n", ptyMax) }, 0444),
		}),
	}
	fixed := map[string]*inode{
		"self": k.dynLink(func(k *Kernel, p *Process) string {
			if n := ns.local(p.pid); n != 0 {
				return strconv.Itoa(n)
			}
			return ""
		}),
		"thread-self": k.dynLink(func(k *Kernel, p *Process) string {
			if p.reader == nil || ns.local(p.pid) == 0 {
				return ""
			}
			return fmt.Sprintf("%d/task/%d", ns.local(p.pid), ns.local(p.reader.tid))
		}),
		"meminfo": k.dynFile(procMeminfo, 0444),
		"cpuinfo": k.dynFile(procCpuinfo, 0444),
		"uptime":  k.dynFile(procUptime, 0444),
		"vmstat": k.dynFile(func(k *Kernel, _ *Process) string { // (the few that there are)
			return fmt.Sprintf("nr_free_pages %d\npswpin %d\npswpout %d\n", shim.FreeFrames(), k.sw.in, k.sw.out)
		}, 0444),
		"cmdline":    k.dynFile(func(k *Kernel, _ *Process) string { return k.Cmdline + "\n" }, 0444),
		"loadavg":    k.dynFile(procLoadavg, 0444),
		"asound":     k.procSound(),
		"version":    k.dynFile(func(*Kernel, *Process) string { return procVersion() }, 0444),
		"stat":       k.dynFile(procStat, 0444),
		"mounts":     k.mountTable(nil, func(k *Kernel, p *Process) string { return k.mountsText(p) }),
		"partitions": k.dynFile(procPartitions, 0444),
		"cgroups": k.dynFile(func(k *Kernel, _ *Process) string {
			s := "#subsys_name\thierarchy\tnum_cgroups\tenabled\n"
			for _, c := range cgNames {
				s += fmt.Sprintf("%s\t0\t%d\t1\n", c.name, k.cgRoot().descendants()+1)
			}
			return s
		}, 0444),
		"swaps": k.dynFile(procSwaps, 0444),
		"filesystems": k.dynFile(func(*Kernel, *Process) string {
			return "nodev\tsysfs\nnodev\ttmpfs\nnodev\tproc\nnodev\tcgroup2\nnodev\tdevtmpfs\nnodev\tdevpts\nnodev\tfuse\nnodev\tmqueue\nnodev\tefivarfs\n\text3\n\text2\n\text4\n\tvfat\n\texfat\n"
		}, 0444),
		"sys": k.staticDir(map[string]*inode{"kernel": k.staticDir(sys), "user": k.sysctlUser(),
			"fs": k.staticDir(map[string]*inode{"file-nr": k.dynFile(procFileNr, 0444),
				"file-max":      k.dynFile(func(*Kernel, *Process) string { return "9223372036854775807\n" }, 0444),
				"inotify":       k.staticDir(map[string]*inode{"max_queued_events": k.numFile(&inMaxQueued), "max_user_instances": k.numFile(&inMaxInstances), "max_user_watches": k.numFile(&inMaxWatches)}),
				"mqueue":        k.mqSysctls(),
				"nr_open":       k.dynFile(func(*Kernel, *Process) string { return fmt.Sprintf("%d\n", maxFDs) }, 0444),
				"pipe-max-size": k.dynFile(func(*Kernel, *Process) string { return fmt.Sprintf("%d\n", pipeSize) }, 0444)}),
			"net": k.staticDir(map[string]*inode{"ipv6": k.sysctlIPv6(), "unix": k.staticDir(map[string]*inode{"max_dgram_qlen": k.numFile(&dgramQueue)}),
				"core": k.staticDir(map[string]*inode{"somaxconn": k.numFile(&somaxconn)})}),
			// 1: memory is given out on first use and never refused beforehand.
			"vm": k.staticDir(map[string]*inode{"swappiness": k.numUpTo(&swappiness, 200),
				"overcommit_memory":         k.dynFile(func(*Kernel, *Process) string { return "1\n" }, 0444),
				"dirty_writeback_centisecs": k.sysctl(func(k *Kernel, p *Process) string { return fmt.Sprintln(k.wbEvery) }, setWriteback)}),
		}),
		"net": k.staticDir(map[string]*inode{"dev": k.dynFile(procNetDev, 0444), "route": k.dynFile(procNetRoute, 0444),
			"if_inet6": k.dynFile(procIfInet6, 0444)}),
	}
	root := k.fs.newInode(sIFDIR|0555, 0, 0)
	root.synth, root.proc = true, opts
	root.dyn = &dynDir{
		list: func(k *Kernel, p *Process) []string {
			var pids []int
			for pid, o := range k.procs {
				if opts.hides(p, o, 2) {
					continue
				}
				if pid = ns.local(pid); !o.reaped && pid != 0 {
					pids = append(pids, pid)
				}
			}
			sort.Ints(pids)
			var out []string
			for _, pid := range pids {
				out = append(out, strconv.Itoa(pid))
			}
			names := make([]string, 0, len(fixed))
			for n := range fixed {
				names = append(names, n)
			}
			sort.Strings(names)
			if opts.only {
				names = []string{"self", "thread-self"}
			}
			return append(names, out...)
		},
		lookup: func(k *Kernel, p *Process, name string) *inode {
			if i := fixed[name]; i != nil {
				if opts.only && name != "self" && name != "thread-self" {
					return nil
				}
				return i
			}
			pid, err := strconv.Atoi(name)
			if err != nil || strconv.Itoa(pid) != name {
				return nil
			}
			pid = ns.global(pid)
			o := k.procs[pid]
			if o == nil { // a thread's number: found by name, not listed (as on Linux)
				if t := k.threadByTID(pid); t != nil {
					return k.ownedDir(t.p, k.pidFiles(ns, t.p, t))
				}
			}
			if o == nil || o.reaped || opts.hides(p, o, 2) {
				return nil
			}
			d := k.pidDir(ns, o)
			d.barred = opts.hides(p, o, 1)
			return d
		},
	}
	root.parent = root
	return root
}

// pidDir builds /proc/<pid> for o (owned by its effective ids, as Linux).
func (k *Kernel) pidDir(ns *pidNS, o *Process) *inode {
	return k.ownedDir(o, k.pidFiles(ns, o, nil))
}

// exeLink is /proc/<pid>/exe: a magic link to the program's file, which
// works while the file has another name or none.
func (k *Kernel) exeLink(o *Process) *inode {
	l := k.dynLink(func(k *Kernel, p *Process) string {
		if o.exe != nil && o.exe.nlink == 0 {
			return o.exePath + " (deleted)"
		}
		return o.exePath
	})
	if o.exe != nil {
		l.fdRef, l.guard = &openFile{kind: fileInode, ino: o.exe, mnt: o.exeMnt, dent: o.exeDent}, o
	}
	return l
}

// pidFiles are the entries for a process (t nil) or for one of its threads.
func (k *Kernel) pidFiles(ns *pidNS, o *Process, t *Thread) map[string]*inode {
	priv := func(gen func(k *Kernel, o *Process) string) func(*Kernel, *Process) string {
		return func(k *Kernel, caller *Process) string { return gen(k, o) }
	}
	files := map[string]*inode{
		"stat":      k.dynFile(func(k *Kernel, c *Process) string { return procPidStat(k, ns, o, t) }, 0444),
		"status":    k.dynFile(func(k *Kernel, p *Process) string { return procPidStatus(k, ns, p.cred.ns, o, t) }, 0444),
		"auxv":      k.dynFile(priv(func(k *Kernel, o *Process) string { return string(o.auxv) }), 0400),
		"cmdline":   k.dynFile(priv(procCmdline), 0444),
		"environ":   k.dynFile(priv(func(k *Kernel, o *Process) string { return k.ownText(o, o.mm.lay.env) }), 0400),
		"maps":      k.dynFile(priv(procMaps), 0444),
		"mounts":    k.mountTable(o.nss().mnt, func(k *Kernel, p *Process) string { return k.mountsText(o) }),
		"mountinfo": k.mountTable(o.nss().mnt, func(k *Kernel, p *Process) string { return k.mountInfoText(o, t) }),
		"limits":    k.dynFile(priv(procLimits), 0444),
		"cgroup":    k.dynFile(func(k *Kernel, p *Process) string { return procCgroup(k, o) }, 0444),
		"statm":     k.dynFile(priv(procStatm), 0444),
		"exe":       k.exeLink(o),
		"cwd":       k.placeLink(o, func(f *fsState) (*mount, *inode) { return f.cwdM, f.cwd }),
		"root":      k.placeLink(o, func(f *fsState) (*mount, *inode) { return f.rootM, f.root }),
		"task":      k.taskDir(ns, o),
	}
	lead := t
	if lead == nil {
		lead = o.threads[o.pid]
	}
	if lead != nil {
		files["comm"] = k.commFile(lead)
	} else {
		files["comm"] = k.dynFile(priv(func(k *Kernel, o *Process) string { return comm(o) + "\n" }), 0644)
	}
	ouid, ogid := o.procOwner()
	files["ns"] = k.nsDir(o, t, ouid, ogid)
	for i, n := range []string{"uid_map", "gid_map"} {
		m := k.dynFile(func(k *Kernel, p *Process) string { return o.cred.ns.mapText(p.cred.ns, i == 1) }, 0644)
		m.set = func(k *Kernel, t *Thread, b []byte) int64 {
			return wrote(b, o.cred.ns.setMap(t.cred, t.cred, b, i == 1))
		}
		m.setOnce = true
		files[n] = m
	}
	mem := k.fs.newInode(sIFREG|0600, ouid, ogid)
	mem.synth, mem.procMem = true, &procMem{p: o}
	files["mem"] = mem
	sg := k.dynFile(func(k *Kernel, p *Process) string {
		return map[bool]string{false: "allow\n", true: "deny\n"}[o.cred.ns != nil && o.cred.ns.noSetgroups]
	}, 0644)
	sg.set = func(k *Kernel, t *Thread, b []byte) int64 { return wrote(b, o.cred.ns.setSetgroups(t.cred, b)) }
	files["setgroups"] = sg
	adj := k.writable(func(*Kernel, *Process) string { return fmt.Sprintln(o.oomAdj) }, func(k *Kernel, t *Thread, b []byte) int64 {
		n, err := strconv.Atoi(strings.TrimSpace(string(b)))
		if err != nil || n < -1000 || n > 1000 {
			return -EINVAL
		}
		if n < o.oomAdjMin && !t.cred.can(capSysResource) {
			return -EACCES
		}
		if o.oomAdj = n; t.cred.can(capSysResource) {
			o.oomAdjMin = n
		}
		return int64(len(b))
	})
	adj.uid, adj.gid = ouid, ogid
	files["oom_score_adj"] = adj
	files["oom_score"] = k.dynFile(func(k *Kernel, _ *Process) string { return fmt.Sprintln(k.oomScore(o)) }, 0444)
	fd := k.fs.newInode(sIFDIR|0500, ouid, ogid)
	fd.synth = true
	fd.dyn = &dynDir{
		list: func(k *Kernel, p *Process) []string {
			var n []int
			for i := range o.fds.fd {
				n = append(n, i)
			}
			sort.Ints(n)
			out := make([]string, len(n))
			for i, v := range n {
				out[i] = strconv.Itoa(v)
			}
			return out
		},
		lookup: func(k *Kernel, p *Process, name string) *inode {
			n, err := strconv.Atoi(name)
			if err != nil {
				return nil
			}
			e := o.fds.fd[n]
			if e == nil {
				return nil
			}
			l := k.dynLink(func(k *Kernel, p *Process) string { return k.fdTarget(o, e.f) })
			l.mode = sIFLNK | 0700
			l.fdRef = e.f
			l.uid, l.gid = ouid, ogid
			return l
		},
	}
	files["fd"] = fd
	info := k.fs.newInode(sIFDIR|0555, ouid, ogid)
	info.synth = true
	info.dyn = &dynDir{list: fd.dyn.list, lookup: func(k *Kernel, p *Process, name string) *inode {
		n, err := strconv.Atoi(name)
		if e := o.fds.fd[n]; err == nil && e != nil {
			return k.dynFile(func(k *Kernel, p *Process) string { return k.fdinfoText(e.f) }, 0444)
		}
		return nil
	}}
	files["fdinfo"] = info
	return files
}

// badness is what killing o would give back, in pages, weighted by its
// oom_score_adj (oom_badness). False: it may not be chosen.
func (o *Process) badness(total int64) (int64, bool) {
	if o.oomAdj == -1000 || o.mm == nil {
		return 0, false
	}
	return int64(o.mm.pagesMapped.Load()) + int64(o.oomAdj)*(total/1000), true
}

// oomScore is /proc/PID/oom_score: 0 to 2000.
func (k *Kernel) oomScore(o *Process) int64 {
	total := int64(ramPages())
	n, ok := o.badness(total)
	if !ok || o.pid == 1 {
		return 0
	}
	return (1000 + n*1000/total) * 2 / 3
}

// mountTable: poll says when it is another one (POLLERR | POLLPRI, once).
func (k *Kernel) mountTable(n *mntNS, gen func(k *Kernel, p *Process) string) *inode {
	i := k.dynFile(gen, 0444)
	i.ver, i.verOnce = k.mountsVer(n), true
	return i
}

// ownText reads a part of a program's stack that exec wrote; the program may
// have written there since (and does, to say what it is about). What it has
// put in that place of another kind, such as a file, is not read.
func (k *Kernel) ownText(o *Process, at [2]uint64) string {
	i := o.mm.find(uintptr(at[0]))
	if i < 0 || o.mm.vmas[i].kind != vmaStack || at[1] <= at[0] || uint64(o.mm.vmas[i].end) < at[1] {
		return ""
	}
	b := make([]byte, at[1]-at[0])
	if k.copyInLocked(o, at[0], b) != nil {
		return ""
	}
	return string(b)
}

// procCmdline: a program that has written over the end of its arguments goes
// on in its environment, up to the next NUL (get_mm_proctitle).
func procCmdline(k *Kernel, o *Process) string {
	lay := &o.mm.lay
	s := k.ownText(o, lay.args)
	if s == "" || s[len(s)-1] == 0 {
		return s
	}
	s = k.ownText(o, [2]uint64{lay.args[0], min(lay.env[1], lay.args[0]+pageSize)})
	if i := strings.IndexByte(s, 0); i >= 0 {
		s = s[:i+1]
	}
	return s
}

func comm(o *Process) string {
	c := o.name
	if len(c) > 15 {
		c = c[:15]
	}
	return c
}

// placeText is where an open file is now, or was last.
func (k *Kernel) placeText(fs *fsState, f *openFile) (string, bool) {
	if f.mnt == nil || f.ino.nsKind != 0 {
		return "", false
	}
	path := func(i *inode) (string, bool) {
		if s, ok := k.pathOf(fs, f.mnt, i); ok {
			return s, true
		}
		top := f.mnt // out of sight: from the top of its mounts
		for top.parent != nil {
			top = top.parent
		}
		return k.pathOf(&fsState{root: top.root, rootM: top}, f.mnt, i)
	}
	if f.ino.isDir() || f.ino == f.mnt.root {
		return path(f.ino)
	}
	d := f.dent
	if d == nil || d.dir == nil {
		return "", false
	}
	s, ok := path(d.dir)
	if s = strings.TrimSuffix(s, "/") + "/" + d.name; d.gone {
		s += " (deleted)"
	}
	return s, ok
}

func (k *Kernel) fdTarget(o *Process, f *openFile) string {
	switch f.kind {
	case fileInode:
		if s, ok := k.placeText(o.fsState, f); ok {
			return s
		}
		if f.path != "" {
			if f.ino.unlinked {
				return f.path + " (deleted)"
			}
			return f.path
		}
		if s, ok := k.pathOf(o.fsState, f.mnt, f.ino); ok {
			return s
		}
		return "anon_inode:[file]"
	case fileDevice:
		switch d := f.dev.(type) {
		case *tty:
			if d.pty != nil {
				return fmt.Sprintf("/dev/pts/%d", d.pty.idx)
			}
			return "/dev/console"
		case *ptyMaster:
			return "/dev/ptmx"
		}
		if f.ino != nil {
			if s, ok := k.pathOf(o.fsState, f.mnt, f.ino); ok {
				return s
			}
		}
		return "/dev/null"
	case filePipe:
		return fmt.Sprintf("pipe:[%d]", f.pipe.id)
	case fileEventfd:
		return "anon_inode:[eventfd]"
	case fileEpoll:
		return "anon_inode:[eventpoll]"
	case fileTimerfd:
		return "anon_inode:[timerfd]"
	case fileSignalfd:
		return "anon_inode:[signalfd]"
	case filePidfd:
		return "anon_inode:[pidfd]"
	case fileInotify:
		return "anon_inode:inotify"
	case fileNotify:
		return "anon_inode:seccomp notify"
	case fileFSContext:
		return "anon_inode:[fscontext]"
	case fileLandlock:
		return "anon_inode:[landlock-ruleset]"
	case fileSocket:
		return fmt.Sprintf("socket:[%d]", f.sock.id)
	}
	return "anon_inode:[unknown]"
}

// procState is the state of thread t, or of the process's leader.
func procState(o *Process, t *Thread) string {
	if t == nil {
		t = o.threads[o.pid]
	}
	switch {
	case o.zombie || t == nil:
		return "Z"
	case t.pt.stop:
		return "t"
	case o.stopped && t.pt.tr == nil:
		return "T"
	}
	return t.state()
}

func ticks(d time.Duration) uint64 { return uint64(d * clkTck / time.Second) }

func procPidStat(k *Kernel, ns *pidNS, o *Process, t *Thread) string {
	u, cu := k.processCPU(o)
	pid, name, nice := o.pid, comm(o), 0
	if t != nil {
		u, cu = threadCPU(t), 0
		pid, name = t.tid, t.comm()
	}
	if l := o.threads[pid]; l != nil {
		nice = l.nice
	}
	tpgid := -1
	ttyNr := 0
	if o.ctty != nil {
		tpgid, ttyNr = ns.local(o.ctty.pgrp), 5<<8|1
	}
	var vsz uint64
	for _, v := range o.mm.vmas {
		vsz += uint64(v.end - v.start)
	}
	start := ticks(o.startTime.Sub(bootTime))
	// pid (comm) state ppid pgrp session tty_nr tpgid flags minflt cminflt
	// majflt cmajflt utime stime cutime cstime priority nice num_threads
	// itrealvalue starttime vsize rss rsslim ... (proc_pid_stat(5))
	return fmt.Sprintf("%d (%s) %s %d %d %d %d %d 4194304 0 0 0 0 %d 0 %d 0 %d %d %d 0 %d %d %d 18446744073709551615 0 0 0 0 0 0 0 0 0 0 0 0 17 0 0 0 0 0 0 0 0 0 0 0 0 0 0\n",
		ns.local(pid), name, procState(o, t), ns.local(o.ppid), ns.local(o.pgid), ns.local(o.sid), ttyNr, tpgid,
		ticks(u), ticks(cu), 20+nice, nice, max(1, len(o.threads)), start, vsz, o.mm.pagesMapped.Load())
}

func procPidStatus(k *Kernel, ns *pidNS, uns *userNS, o *Process, one *Thread) string {
	if one == nil {
		one = o.threads[o.pid]
	}
	pid, name, blk, pend, cpus := o.pid, comm(o), uint64(0), uint64(0), onlineMask()
	if one != nil {
		pid, name, blk, pend, cpus = one.tid, one.comm(), one.mask, one.pending, one.cpus()
	}
	c, nnp, mode, filters := o.cred, false, 0, 0
	if one != nil {
		mode = one.seccompMode()
		if one.sc != nil {
			filters = one.sc.n
		}
		c, nnp = one.cred, one.noNewPrivs
	}
	var sigIgn, sigCgt uint64
	for s := 1; s <= nsig; s++ {
		switch h := o.sig.act[s].handler; {
		case h == sigIGN:
			sigIgn |= bit(s)
		case h > sigIGN:
			sigCgt |= bit(s)
		}
	}
	var vsz uint64
	for _, v := range o.mm.vmas {
		vsz += uint64(v.end - v.start)
	}
	c = c.explicit()
	tracer := 0
	if one != nil && one.pt.tr != nil {
		tracer = ns.local(one.pt.tr.p.pid)
	}
	state := map[string]string{"R": "R (running)", "S": "S (sleeping)", "Z": "Z (zombie)", "T": "T (stopped)", "t": "t (tracing stop)"}[procState(o, one)]
	u := func(id uint32) uint32 { return uns.show(id, false) }
	g := func(id uint32) uint32 { return uns.show(id, true) }
	groups := ""
	for i, id := range c.Groups {
		if i > 0 {
			groups += " "
		}
		groups += strconv.Itoa(int(g(id)))
	}
	return fmt.Sprintf("Name:\t%s\nUmask:\t%04o\nState:\t%s\nTgid:\t%d\nNgid:\t0\nPid:\t%d\nPPid:\t%d\nTracerPid:\t%d\n"+
		"Uid:\t%d\t%d\t%d\t%d\nGid:\t%d\t%d\t%d\t%d\nFDSize:\t%d\nGroups:\t%s\nNStgid:%s\nNSpid:%s\nNSpgid:%s\nNSsid:%s\n"+
		"VmSize:\t%8d kB\nVmLck:\t%8d kB\nVmRSS:\t%8d kB\nVmSwap:\t%8d kB\nThreads:\t%d\nSigPnd:\t%016x\nShdPnd:\t%016x\nSigBlk:\t%016x\nSigIgn:\t%016x\nSigCgt:\t%016x\n"+
		"CapInh:\t%016x\nCapPrm:\t%016x\nCapEff:\t%016x\nCapBnd:\t%016x\nCapAmb:\t%016x\nNoNewPrivs:\t%d\nSeccomp:\t%d\nSeccomp_filters:\t%d\n"+
		"Cpus_allowed:\t%x\nCpus_allowed_list:\t%s\n",
		name, o.umask, state, ns.local(o.pid), ns.local(pid), ns.local(o.ppid), tracer,
		u(c.UID), u(c.EUID), u(c.SUID), u(c.FSUID), g(c.GID), g(c.EGID), g(c.SGID), g(c.FSGID), 64, groups,
		o.nsPids(ns, o.pid), o.nsPids(ns, pid), o.nsPids(ns, o.pgid), o.nsPids(ns, o.sid),
		vsz/1024, o.mm.lockedKB(), o.mm.pagesMapped.Load()*4, o.mm.swap.out*4, max(1, len(o.threads)), pend, o.pending, blk, sigIgn, sigCgt,
		c.inh, c.perm, c.eff, c.bounding(), c.amb, b2i(nnp), mode, filters, cpus, cpuList(cpus))
}

func procMaps(k *Kernel, o *Process) string {
	var b strings.Builder
	for _, v := range o.mm.vmas {
		perm := []byte("---p")
		if v.prot&shim.ProtRead != 0 {
			perm[0] = 'r'
		}
		if v.prot&shim.ProtWrite != 0 {
			perm[1] = 'w'
		}
		if v.prot&shim.ProtExec != 0 {
			perm[2] = 'x'
		}
		if v.shared || v.shm != nil {
			perm[3] = 's'
		}
		name := ""
		switch {
		case v.shm != nil && v.file == nil:
			name = "/dev/zero (deleted)" // as Linux shows a shared anonymous mapping
		case v.name != "":
			name = v.name
		case v.file != nil:
			if s, ok := k.pathOf(o.fsState, nil, v.file); ok {
				name = s
			}
		case v.kind == vmaStack:
			name = "[stack]"
		case v.kind == vmaHeap:
			name = "[heap]"
		}
		ino := uint64(0)
		if v.file != nil {
			ino = v.file.ino
		}
		fmt.Fprintf(&b, "%08x-%08x %s %08x 00:00 %d", v.start, v.end, perm, v.off, ino)
		if name != "" {
			b.WriteString(strings.Repeat(" ", max(1, 26-len(fmt.Sprint(ino)))) + name)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func procMeminfo(k *Kernel, p *Process) string {
	s := shim.Snapshot()
	total := s.FramesTotal * 4
	free := (s.FramesTotal - s.FramesUsed) * 4
	shmem := uint64(k.fs.used) / 1024
	cached := shmem + uint64(k.pc.pages)*4 // tmpfs data and the ext2 page cache
	// MemAvailable: what a process could still get, so the kernel's
	// reserve (which user allocations never take) is not counted, as Linux
	// leaves out its watermarks.
	swTotal, swFree := k.sw.total()
	avail := uint64(k.pc.reclaimable()) * 4
	if res := uint64(shim.UserReserveFrames) * 4; free > res {
		avail += free - res
	}
	return fmt.Sprintf("MemTotal:       %8d kB\nMemFree:        %8d kB\nMemAvailable:   %8d kB\nBuffers:               0 kB\n"+
		"Cached:         %8d kB\nSwapCached:     %8d kB\nShmem:          %8d kB\nSwapTotal:      %8d kB\nSwapFree:       %8d kB\n",
		total, free, avail, cached, k.sw.nHeld*4, shmem, swTotal*4, swFree*4)
}

func procUptime(k *Kernel, p *Process) string {
	up := time.Since(bootTime).Seconds()
	idle := 0.0
	for _, c := range cpuTimes() {
		idle += c.idle.Seconds()
	}
	return fmt.Sprintf("%.2f %.2f\n", up, idle)
}

func procLoadavg(k *Kernel, p *Process) string {
	total, last := 0, 0
	for pid, o := range k.procs {
		if o.zombie {
			continue
		}
		total += len(o.threads)
		last = max(last, pid)
	}
	l := k.load
	return fmt.Sprintf("%.2f %.2f %.2f %d/%d %d\n", l[0], l[1], l[2], max(1, k.runningThreads()), total, last)
}

// runningThreads counts those that run or could.
func (k *Kernel) runningThreads() (n int) {
	for _, o := range k.procs {
		if o.zombie || o.stopped {
			continue
		}
		for _, t := range o.threads {
			if t.state() == "R" {
				n++
			}
		}
	}
	return
}

const loadEvery = 5 * time.Second

// countLoad keeps the load averages: over 1, 5 and 15 minutes.
func (k *Kernel) countLoad() {
	for range time.Tick(loadEvery) {
		k.mu.Lock()
		k.addLoad(k.runningThreads())
		k.mu.Unlock()
	}
}

func (k *Kernel) addLoad(n int) {
	for i, minutes := range []float64{1, 5, 15} {
		keep := math.Exp(-loadEvery.Minutes() / minutes)
		k.load[i] = k.load[i]*keep + float64(n)*(1-keep)
	}
}

// cpuTime is what a CPU has done: programs, the kernel, nothing.
type cpuTime struct{ user, system, idle time.Duration }

func cpuTimes() []cpuTime {
	s, up := shim.Snapshot(), time.Since(bootTime)
	l := make([]cpuTime, min(runtime.NumCPU(), len(s.CPUBusyNs)))
	for i := range l {
		busy, user := time.Duration(s.CPUBusyNs[i]), time.Duration(s.CPUUserNs[i])
		l[i] = cpuTime{user, busy - user, max(0, up-busy)}
	}
	return l
}

func procStat(k *Kernel, p *Process) string {
	var b strings.Builder
	var all cpuTime
	l, s := cpuTimes(), shim.Snapshot()
	for _, c := range l {
		all = cpuTime{all.user + c.user, all.system + c.system, all.idle + c.idle}
	}
	line := func(name string, c cpuTime) {
		fmt.Fprintf(&b, "%s %d 0 %d %d 0 0 0 0 0 0\n", name, ticks(c.user), ticks(c.system), ticks(c.idle))
	}
	line("cpu ", all)
	for i, c := range l {
		line("cpu"+strconv.Itoa(i), c)
	}
	fmt.Fprintf(&b, "intr %d\nctxt %d\nbtime %d\nprocesses %d\nprocs_running %d\nprocs_blocked 0\n",
		s.IRQs, s.ContextSwitches, wallNow().Add(-time.Since(bootTime)).Unix(), k.nextPID-1, max(1, k.runningThreads()))
	return b.String()
}

// unameRelease is the Linux ABI profile applications see (uname -r);
// the Cookie Kernel's own version is Version.
const unameRelease = "6.12.0-cookie"

// Version and Commit identify the Cookie Kernel build: set by
// scripts/build.sh from VERSION and git with the stock linker's -X.
var (
	Version = "0.0.0-unreleased"
	Commit  = "unknown"
)

func procVersion() string {
	return "Linux version 6.12.0-cookie (cookie@cookie) (go1.27.5) #1 SMP PREEMPT Cookie " + Version + "\n"
}

// ---------------------------------------------------------------------------
// sysfs (read-only subset)
// ---------------------------------------------------------------------------

func (k *Kernel) sysRoot(w *netNS) *inode {
	online := func(*Kernel, *Process) string { return fmt.Sprintf("0-%d\n", runtime.NumCPU()-1) }
	if runtime.NumCPU() == 1 {
		online = func(*Kernel, *Process) string { return "0\n" }
	}
	cpu := k.staticDir(k.cpuFiles(online))
	thp := k.staticDir(map[string]*inode{"enabled": k.dynFile(func(*Kernel, *Process) string { return "always madvise [never]\n" }, 0444)})
	devices := map[string]*inode{"system": k.staticDir(map[string]*inode{"cpu": cpu})}
	class := k.staticDir(map[string]*inode{"net": k.sysNet(w, devices)})
	root := k.staticDir(map[string]*inode{
		"devices":  k.staticDir(devices),
		"class":    class,
		"kernel":   k.staticDir(map[string]*inode{"mm": k.staticDir(map[string]*inode{"transparent_hugepage": thp})}),
		"firmware": k.sysFirmware(),
		"module":   k.sysModules(),
		"power":    k.sysPower(),
		"fs":       k.staticDir(map[string]*inode{"cgroup": k.staticDir(nil)}),
	})
	root.nsObj = w
	root.parent = root
	k.sysDevices(root)
	return root
}

// blockSource resolves a mount source path to a disk.
func (k *Kernel) blockSource(t *Thread, src string) (BlockDevice, int64) {
	if src == "" {
		return nil, -ENOTBLK
	}
	res, e := k.lookupLocked(t, lookupReq{dirfd: atFDCWD, path: src, follow: true})
	if e != 0 {
		return nil, e
	}
	if res.ino.mode&sIFMT != sIFBLK {
		return nil, -ENOTBLK
	}
	if !permitted(t.cred, res.ino, mayRead, false) {
		return nil, -EACCES
	}
	b := k.blockByRdev(res.ino.rdev)
	if b == nil {
		return nil, -ENXIO
	}
	return b.dev, 0
}

func (k *Kernel) diskID(d BlockDevice) uint32 {
	if b := k.blockByDev(d); b != nil {
		return b.rdev
	}
	return 0
}

// AddDisk registers a block device (vda, vdb... in devtmpfs) and the
// partitions of its GPT (vda1...; gpt.go).
func (k *Kernel) AddDisk(d BlockDevice, info DiskInfo) { k.addDisk(d, 254, letters("vd"), info) }

// AddSCSIDisk registers one as sda, sdb... (the first free letter), and
// returns its name.
func (k *Kernel) AddSCSIDisk(d BlockDevice, info DiskInfo) string {
	return k.addDisk(d, 8, letters("sd"), info)
}

// AddNVMeDisk registers namespace ns of the controller c, as nvme0n1...
func (k *Kernel) AddNVMeDisk(d BlockDevice, c, ns int, info DiskInfo) string {
	return k.addDisk(d, 259, func(int) string { return fmt.Sprintf("nvme%dn%d", c, ns) }, info)
}

func letters(prefix string) func(int) string {
	return func(i int) string { return prefix + string(rune('a'+i)) }
}

func (k *Kernel) addDisk(d BlockDevice, major uint32, name func(int) string, info DiskInfo) string {
	parts, _ := readPartitions(d)
	k.mu.Lock()
	defer k.mu.Unlock()
	idx := 0
	for ; idx < 15; idx++ { // (minors go up to 255)
		if k.blockByRdev(major<<8|uint32(idx*16)) == nil {
			break
		}
	}
	w := newDisk(major<<8|uint32(idx*16), name(idx), d)
	k.diskSeq++
	w.info, w.seq = info, k.diskSeq
	k.blocks = append(k.blocks, w)
	k.addPartitions(w, parts)
	k.diskNodes(d, nil)
	k.sysDisk(w)
	return w.name
}

// diskNodes makes the nodes of a disk (and its partitions) that has none,
// or removes those of the devices given.
func (k *Kernel) diskNodes(d BlockDevice, gone []*blockDev) {
	if k.devTm == nil {
		return
	}
	dev := k.devTm.root
	for _, b := range gone {
		if dev.ents[b.name] != nil {
			k.fs.unlink(dev, b.name)
		}
	}
	for _, b := range k.blocks {
		if b.disk == d && dev.ents[b.name] == nil {
			k.blockNode(dev, b)
		}
	}
}

// RemoveDisk: it was unplugged. What is open or mounted stays so, and gets
// the driver's errors.
func (k *Kernel) RemoveDisk(d BlockDevice) {
	k.mu.Lock()
	defer k.mu.Unlock()
	var keep, gone []*blockDev
	for _, b := range k.blocks {
		if b.disk == d {
			softReadOnly.Delete(b.dev)
			gone = append(gone, b)
		} else {
			keep = append(keep, b)
		}
	}
	k.blocks = keep
	k.diskNodes(d, gone)
	k.sysDiskGone(gone)
}

// /proc/net/route: the main table for IPv4 (hex, host order).
func procNetRoute(k *Kernel, p *Process) string {
	s := "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\t\tMTU\tWindow\tIRTT\n"
	w := p.netw(k)
	le := func(a knet.IP) uint32 {
		b := a.As4()
		return uint32(b[0]) | uint32(b[1])<<8 | uint32(b[2])<<16 | uint32(b[3])<<24
	}
	s = fmt.Sprintf("%-127s\n", s[:len(s)-1])
	for _, r := range w.nlRoutes() {
		if r.table != rtTableMain {
			continue
		}
		dev := w.ifName(r.oif)
		flags := 1 // RTF_UP, RTF_GATEWAY, RTF_HOST
		if !r.gw.IsZero() {
			flags |= 2
		}
		if r.dstLen == 32 {
			flags |= 4
		}
		if r.oif == 0 { // to nowhere
			dev = "*"
			if r.typ == knet.RouteUnreachable || r.typ == knet.RouteProhibit {
				flags |= 0x200 // RTF_REJECT
			}
		}
		s += fmt.Sprintf("%-127s\n", fmt.Sprintf("%s\t%08X\t%08X\t%04X\t0\t0\t%d\t%08X\t0\t0\t0", dev, le(r.dst), le(r.gw), flags, r.metric, le(lenMask(r.dstLen))))
	}
	return s
}

// blockBusy reports whether a mounted file system or an open-for-write
// raw device uses bytes of dev (blkfile.go).
func (k *Kernel) blockBusy(dev BlockDevice) bool {
	if b := k.blockByDev(dev); b != nil {
		for _, x := range k.blocks {
			if (x.writers > 0 || x.claimed) && x.overlaps(b) {
				return true
			}
		}
	}
	return k.blockMounted(dev)
}

// blockMounted: a mounted file system uses bytes of dev.
func (k *Kernel) blockMounted(dev BlockDevice) bool {
	b := k.blockByDev(dev)
	for _, x := range k.mounts {
		if x.ext == nil {
			continue
		}
		if x.ext.dev == dev {
			return true
		}
		if xb := k.blockByDev(x.ext.dev); b != nil && xb != nil && b.overlaps(xb) {
			return true
		}
	}
	return false
}

func wrote(b []byte, e int64) int64 {
	if e != 0 {
		return e
	}
	return int64(len(b))
}

// byAge: the mounts in the order they were made, as /proc lists them.
func (k *Kernel) byAge() []*mount {
	l := slices.Clone(k.mounts)
	slices.SortStableFunc(l, func(a, b *mount) int { return k.mountID(a) - k.mountID(b) })
	return l
}
