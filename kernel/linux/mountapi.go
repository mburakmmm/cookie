package linux

import (
	"crypto/rand"
	"slices"
	"strings"
	"unsafe"
)

// The calls that make, change and place mounts by descriptors (open_tree,
// move_mount, fsopen, fsconfig, fsmount, fspick, mount_setattr), and openat2,
// execveat and file handles: what programs of today begin with (M11). The
// semantics are those of Linux 6.12.

const (
	fileFSContext = 37 // openFile.kind

	resolveNoXdev, resolveNoMagiclinks, resolveNoSymlinks = 1, 2, 4
	resolveBeneath, resolveInRoot, resolveCached          = 8, 16, 32

	atRecursive = 0x8000
)

// readStruct is copy_struct_from_user: size bytes of a structure of which
// the kernel knows known; what it does not know has to be zero.
func (k *Kernel) readStruct(t *Thread, va, size uint64, least, known int) ([]byte, int64) {
	if size > pageSize {
		return nil, -E2BIG
	}
	if size < uint64(least) {
		return nil, -EINVAL
	}
	b := make([]byte, max(int(size), known))
	if k.copyInLocked(t.p, va, b[:size]) != nil {
		return nil, -EFAULT
	}
	if slices.ContainsFunc(b[known:], func(c byte) bool { return c != 0 }) {
		return nil, -E2BIG
	}
	return b[:known], 0
}

func (k *Kernel) sysOpenat2(t *Thread, dirfd int, pathVA, howVA, size uint64) int64 {
	b, e := k.readStruct(t, howVA, size, 24, 24)
	if e != 0 {
		return e
	}
	flags, mode, resolve := le64(b), le64(b[8:]), le64(b[16:])
	const known = oAccmode | oCreat | oExcl | oNoctty | oTrunc | oAppend | oNonblock | oDsync | 04000000 | oAsync | oDirect | oLargefile |
		oDirectory | oNofollow | oNoatime | oCloexec | oPath | oTmpfile
	making := flags&oCreat != 0 || flags&oTmpfile == oTmpfile
	switch {
	case flags&^known != 0, resolve&^63 != 0, resolve&resolveBeneath != 0 && resolve&resolveInRoot != 0,
		making && mode&^07777 != 0, !making && mode != 0,
		flags&oTmpfile != 0 && (flags&oDirectory == 0 || flags&oAccmode == oRDONLY || flags&oCreat != 0),
		flags&oCreat != 0 && flags&oDirectory != 0,
		flags&oPath != 0 && flags&^(oDirectory|oNofollow|oPath|oCloexec) != 0:
		return -EINVAL
	case resolve&resolveCached != 0: // what is not to wait is not tried
		return -EAGAIN
	}
	path, e := k.pathArg(t, pathVA)
	if e != 0 {
		return e
	}
	if flags&oPath == 0 {
		flags |= oLargefile
	}
	return k.openWith(t, dirfd, path, int(flags), uint32(mode), int(resolve))
}

func (k *Kernel) sysExecveat(t *Thread, dirfd int, pathVA, argvVA, envpVA uint64, flags int) (int64, bool) {
	if flags&^(atEmptyPath|atSymlinkNofollow) != 0 {
		return -EINVAL, false
	}
	path, e := k.pathArg(t, pathVA)
	if e != 0 {
		return e, false
	}
	argv, e := k.readStrings(t, argvVA)
	if e != 0 {
		return e, false
	}
	envp, e := k.readStrings(t, envpVA)
	if e != 0 {
		return e, false
	}
	return k.execAt(t, lookupReq{dirfd: dirfd, path: path, follow: flags&atSymlinkNofollow == 0, emptyOK: flags&atEmptyPath != 0}, argv, envp, 0)
}

// ---------------------------------------------------------------------------
// trees that are attached nowhere
// ---------------------------------------------------------------------------

// loosen puts tr, attached nowhere, in a namespace of its own.
func (k *Kernel) loosen(t *Thread, tr *tree) *mntNS {
	n := &mntNS{nsBase: nsBase{owner: t.cred.ns}, anon: true, root: tr.m}
	tr.m.ns = n
	k.mountID(tr.m)
	k.mounts = append(k.mounts, tr.m)
	for _, b := range tr.below {
		k.attachTree(b, tr.m, b.point)
	}
	return n
}

// dropLoose: the file that held the tree is closed.
func (k *Kernel) dropLoose(n *mntNS) {
	if n != nil && n.root != nil && n.root.ns == n {
		k.dropMntNS(n)
		n.root = nil
		k.nsGC()
	}
}

func (k *Kernel) installTree(t *Thread, m *mount, i, at *inode, name string, loose *mntNS, cloexec bool) int64 {
	f := &openFile{k: k, kind: fileInode, ino: i, mnt: m, pathOnly: true, loose: loose, dent: dentOf(i, at, name)}
	r := t.p.fds.install(f, cloexec)
	if r < 0 && loose != nil {
		k.dropLoose(loose)
	}
	return r
}

func (k *Kernel) sysOpenTree(t *Thread, dirfd int, pathVA uint64, flags uint32) int64 {
	if flags&^(1|oCloexec|atEmptyPath|atNoAutomount|atRecursive|atSymlinkNofollow) != 0 || flags&(atRecursive|1) == atRecursive {
		return -EINVAL
	}
	clone := flags&1 != 0
	if clone && !t.mayMount() {
		return -EPERM
	}
	path, e := k.pathArg(t, pathVA)
	if e != 0 {
		return e
	}
	if t.p.fds.full() {
		return -EMFILE
	}
	res, e := k.lookupLocked(t, lookupReq{dirfd: dirfd, path: path, follow: flags&atSymlinkNofollow == 0, emptyOK: flags&atEmptyPath != 0})
	if e != 0 {
		return e
	}
	if !clone {
		return k.installTree(t, res.mnt, res.ino, res.at, res.name, nil, flags&oCloexec != 0)
	}
	c, e := k.copyFrom(res, t.nss().mnt, flags&atRecursive != 0)
	if e != 0 {
		return e
	}
	return k.installTree(t, c.m, c.m.root, nil, "", k.loosen(t, c), flags&oCloexec != 0)
}

func (k *Kernel) sysMoveMount(t *Thread, fromFD int, fromVA uint64, toFD int, toVA uint64, flags uint32) int64 {
	if !t.mayMount() {
		return -EPERM
	}
	const group, beneath = 0x100, 0x200
	if flags&^0x377 != 0 || flags&(group|beneath) == group|beneath {
		return -EINVAL
	}
	var at [2]lookupRes
	for i, x := range []struct {
		fd    int
		va    uint64
		flags uint32
	}{{fromFD, fromVA, flags}, {toFD, toVA, flags >> 4}} {
		p, e := k.pathArg(t, x.va)
		if e == 0 {
			at[i], e = k.lookupLocked(t, lookupReq{dirfd: x.fd, path: p, follow: x.flags&1 != 0, emptyOK: x.flags&4 != 0})
		}
		if e != 0 {
			return e
		}
	}
	if t.ll != nil && t.ll.anyFS {
		return -EPERM
	}
	from, to := at[0], at[1]
	if from.mnt == nil || to.mnt == nil {
		return -EINVAL
	}
	if flags&group != 0 {
		return k.joinGroup(t, from, to)
	}
	if flags&beneath == 0 {
		to.mnt, to.ino, _ = k.cross(to.mnt, to.ino)
	}
	return k.moveTo(t, from.mnt, from.ino, to.mnt, to.ino, flags&beneath != 0)
}

// joinGroup gives the mount to the propagation of from (do_set_group).
func (k *Kernel) joinGroup(t *Thread, from, to lookupRes) int64 {
	f, m := from.mnt, to.mnt
	ns := t.nss().mnt
	switch {
	case !f.in(ns) || !m.in(ns):
		return -EPERM
	case from.ino != f.root, to.ino != m.root, m.peer != nil || m.master != nil, f.peer == nil && f.master == nil,
		fsKey(f.root) != fsKey(m.root), !within(m.root, f.root), slices.ContainsFunc(k.children(f), func(c *mount) bool { return c.locked && within(c.point, m.root) }):
		return -EINVAL
	}
	m.peer, m.master = f.peer, f.master
	return 0
}

// mountAttrs reads MOUNT_ATTR_* as the flags of mount(2).
func mountAttrs(a uint64) uint64 {
	f := a & (msRdonly | msNosuid | msNodev | msNoexec) // the same bits
	switch a & 0x70 {
	case 0x10:
		f |= msNoatime
	case 0x20:
		f |= msStrictatime
	}
	if a&0x80 != 0 {
		f |= msNodiratime
	}
	if a&0x200000 != 0 {
		f |= msNosymfollow
	}
	return f
}

func (k *Kernel) sysMountSetattr(t *Thread, dirfd int, pathVA uint64, flags uint32, va, size uint64) int64 {
	if flags&^(atEmptyPath|atRecursive|atSymlinkNofollow|atNoAutomount) != 0 {
		return -EINVAL
	}
	if size > pageSize {
		return -E2BIG
	}
	if size < 32 {
		return -EINVAL
	}
	if !t.mayMount() {
		return -EPERM
	}
	b, e := k.readStruct(t, va, size, 32, 32)
	if e != 0 {
		return e
	}
	set, clr, kind, userns := le64(b), le64(b[8:]), le64(b[16:]), le64(b[24:])
	if set|clr|kind == 0 {
		return 0
	}
	const known, atime, idmap = 0x3000ff, 0x70, 0x100000
	if kind&^msPropagation != 0 || kind&(kind-1) != 0 || (set|clr)&^known != 0 {
		return -EINVAL
	}
	if clr&atime != 0 {
		if v := set & atime; clr&atime != atime || v != 0 && v != 0x10 && v != 0x20 {
			return -EINVAL
		}
	} else if set&atime != 0 {
		return -EINVAL
	}
	if clr&idmap != 0 {
		return -EINVAL
	}
	if set&idmap != 0 {
		f := t.p.fds.fd[int(userns)]
		if userns > 1<<31-1 {
			return -EINVAL
		}
		if f == nil {
			return -EBADF
		}
	}
	path, e := k.pathArg(t, pathVA)
	if e != 0 {
		return e
	}
	res, e := k.lookupLocked(t, lookupReq{dirfd: dirfd, path: path, follow: flags&atSymlinkNofollow == 0, emptyOK: flags&atEmptyPath != 0})
	if e != 0 {
		return e
	}
	m := res.mnt
	if m == nil || res.ino != m.root || m.ns != t.nss().mnt && (m.ns == nil || !m.ns.anon || m.parent != nil) {
		return -EINVAL
	}
	if set&idmap != 0 {
		return -EINVAL // no file system here shows its owners as others
	}
	all := []*mount{m}
	if flags&atRecursive != 0 {
		all = k.subtree(m)
	}
	// All or none.
	next := func(m *mount) uint64 {
		off := mountAttrs(clr &^ atime)
		if clr&atime != 0 {
			off |= msNoatime | msStrictatime
		}
		return m.flags&^off | mountAttrs(set)
	}
	for _, m := range all {
		if m.kept(next(m)) != 0 {
			return -EPERM
		}
		if next(m)&^m.flags&msRdonly != 0 && k.writersOn(func(x *mount) bool { return x == m }) {
			return -EBUSY
		}
	}
	for _, m := range all {
		m.flags = next(m)
		if kind != 0 {
			k.propagation(m, kind)
		}
	}
	k.touch(m.ns)
	k.anyChangedLocked()
	return 0
}

// ---------------------------------------------------------------------------
// fsopen
// ---------------------------------------------------------------------------

type fsPhase int

const (
	fsCreate fsPhase = iota // parameters are being set
	fsMade                  // to be mounted
	fsReconf                // parameters of one that exists are being set
	fsDone                  // what comes now is a reconfiguration
	fsFailed
)

// fsContext is a file system that is being made or changed, option by option.
type fsContext struct {
	fstype string
	source string
	hasSrc bool
	flags  uint64
	opts   []string
	phase  fsPhase
	made   *mount   // not yet asked for by fsmount
	of     *mount   // reconfigured
	log    []string // what read tells
}

func (c *fsContext) say(level byte, s string) {
	if len(c.log) == 8 {
		c.log = c.log[1:]
	}
	c.log = append(c.log, string(level)+" "+s+"\n")
}

func (k *Kernel) sysFsopen(t *Thread, nameVA uint64, flags uint32) int64 {
	if !t.mayMount() {
		return -EPERM
	}
	if flags&^1 != 0 {
		return -EINVAL
	}
	name, e := k.pathArg(t, nameVA)
	if e != 0 {
		return e
	}
	if e := k.mountable(t, name); e == -ENODEV {
		return e
	}
	return t.p.fds.install(&openFile{k: k, kind: fileFSContext, flags: oRDWR, fsc: &fsContext{fstype: name}}, flags&1 != 0)
}

func (k *Kernel) sysFspick(t *Thread, dirfd int, pathVA uint64, flags uint32) int64 {
	if !t.mayMount() {
		return -EPERM
	}
	if flags&^15 != 0 {
		return -EINVAL
	}
	path, e := k.pathArg(t, pathVA)
	if e != 0 {
		return e
	}
	res, e := k.lookupLocked(t, lookupReq{dirfd: dirfd, path: path, follow: flags&2 == 0, emptyOK: flags&8 != 0})
	if e != 0 {
		return e
	}
	if res.mnt == nil || res.ino != res.mnt.root {
		return -EINVAL
	}
	c := &fsContext{fstype: res.mnt.fstype, phase: fsReconf, of: res.mnt}
	if res.mnt.superRO() {
		c.flags = msRdonly
	}
	return t.p.fds.install(&openFile{k: k, kind: fileFSContext, flags: oRDWR, fsc: c}, flags&1 != 0)
}

func (k *Kernel) sysFsconfig(t *Thread, fd int, cmd uint32, keyVA, va uint64, aux int) int64 {
	if fd < 0 {
		return -EINVAL
	}
	bad := false
	switch cmd {
	case 0: // SET_FLAG
		bad = keyVA == 0 || va != 0 || aux != 0
	case 1: // SET_STRING
		bad = keyVA == 0 || va == 0 || aux != 0
	case 2: // SET_BINARY
		bad = keyVA == 0 || va == 0 || aux <= 0 || aux > 1<<20
	case 3, 4: // SET_PATH, SET_PATH_EMPTY
		bad = keyVA == 0 || va == 0 || aux != atFDCWD && aux < 0
	case 5: // SET_FD
		bad = keyVA == 0 || va != 0 || aux < 0
	case 6, 7, 8: // CMD_CREATE, CMD_RECONFIGURE, CMD_CREATE_EXCL
		bad = keyVA != 0 || va != 0 || aux != 0
	default:
		return -EOPNOTSUPP
	}
	if bad {
		return -EINVAL
	}
	f := t.p.fds.fd[fd]
	if f == nil {
		return -EBADF
	}
	c := f.f.fsc
	if c == nil {
		return -EINVAL
	}
	str := func(va uint64) (string, int64) {
		s, err := k.readString(t.p, va, 256)
		if err == errNameTooLong {
			return "", -EINVAL
		} else if err != nil {
			return "", -EFAULT
		}
		return s, 0
	}
	var key, val string
	var e int64
	if keyVA != 0 {
		if key, e = str(keyVA); e != 0 {
			return e
		}
	}
	if cmd == 1 || cmd == 3 || cmd == 4 {
		if val, e = str(va); e != 0 {
			return e
		}
	}
	if c.phase == fsDone {
		c.phase, c.opts = fsReconf, nil
	}
	switch cmd {
	case 6, 8:
		if c.phase != fsCreate {
			return -EBUSY
		}
		if e := k.mountable(t, c.fstype); e != 0 {
			return e
		}
		c.phase = fsFailed
		if !c.hasSrc && slices.Contains([]string{"ext2", "ext3", "ext4", "vfat", "exfat"}, c.fstype) {
			c.say('e', c.fstype+": No source specified") // (as a file system on a disk says it)
			return -EINVAL
		}
		m, e := k.newFS(t, c.fstype, c.source, c.flags, strings.Join(c.opts, ","))
		if e != 0 {
			return e
		}
		if cmd == 8 && (c.fstype == "sysfs" || c.fstype == "cgroup2" || c.fstype == "devtmpfs" || c.fstype == "efivarfs") {
			return -EBUSY // it is there already
		}
		k.loosen(t, &tree{m: m})
		c.made, c.phase = m, fsMade
		return 0
	case 7:
		if c.phase != fsReconf {
			return -EBUSY
		}
		if !t.cred.capIn(c.of.by, capSysAdmin) {
			return -EPERM
		}
		c.phase = fsFailed
		if e := k.reconfigure(c.of, c.flags&msRdonly != 0, strings.Join(c.opts, ",")); e != 0 {
			return e
		}
		c.phase = fsDone
		return 0
	}
	if c.phase != fsCreate && c.phase != fsReconf {
		return -EBUSY
	}
	switch key {
	case "ro", "rw":
		c.flags &^= msRdonly
		if key == "ro" {
			c.flags |= msRdonly
		}
		return 0
	case "sync", "async", "dirsync", "lazytime", "nolazytime", "mand", "nomand":
		return 0 // (everything is written in time)
	}
	if cmd == 0 || cmd == 1 && key != "source" {
		opt := key
		if cmd == 1 {
			opt += "=" + val
		}
		if e := k.optionOK(t, c.fstype, append(slices.Clone(c.opts), opt)); e != 0 {
			if k.optionOK(t, c.fstype, []string{key + "=1"}) != 0 && k.optionOK(t, c.fstype, []string{key}) != 0 {
				c.say('e', c.fstype+": Unknown parameter '"+key+"'")
			} else {
				c.say('e', c.fstype+": Bad value for '"+key+"'")
			}
			return e
		}
		c.opts = append(c.opts, opt)
		return 0
	}
	if key == "source" {
		if cmd != 1 {
			c.say('e', c.fstype+": Non-string source")
			return -EINVAL
		}
		if c.hasSrc {
			c.say('e', "Multiple sources")
			return -EINVAL
		}
		c.source, c.hasSrc = val, true
		return 0
	}
	c.say('e', c.fstype+": Unknown parameter '"+key+"'")
	return -EINVAL
}

// optionOK: does the file system know these?
func (k *Kernel) optionOK(t *Thread, fstype string, opts []string) int64 {
	s, ok := strings.Join(opts, ","), true
	if fuseType(fstype) {
		if _, ok = parseFuse(s); !ok {
			return -EINVAL
		}
		return 0
	}
	switch fstype {
	case "tmpfs", "devtmpfs":
		_, ok = parseTmpfsOptions(s, ramPages())
	case "proc":
		_, ok = parseProcOptions(s, procOpts{})
	case "devpts": // (looked at when it is made, as by a file system of the old kind)
	case "cgroup2":
		_, ok = cgOptions(s)
	case "vfat":
		_, err := parseFatOptions(s, t.p)
		ok = err == nil
	case "exfat":
		_, err := parseExfatOptions(s, t.p)
		ok = err == nil
	case "sysfs", "efivarfs", "mqueue":
		ok = false
	}
	if !ok {
		return -EINVAL
	}
	return 0
}

func (k *Kernel) sysFsmount(t *Thread, fd int, flags, attrs uint32) int64 {
	if !t.mayMount() {
		return -EPERM
	}
	if flags&^1 != 0 || attrs&^(0xff|0x200000) != 0 {
		return -EINVAL
	}
	if a := attrs & 0x70; a != 0 && a != 0x10 && a != 0x20 {
		return -EINVAL
	}
	f := t.p.fds.fd[fd]
	if f == nil {
		return -EBADF
	}
	c := f.f.fsc
	if c == nil {
		return -EINVAL
	}
	if c.phase != fsMade {
		if c.phase == fsDone || c.phase == fsReconf {
			return -EBUSY
		}
		return -EINVAL
	}
	m := c.made
	m.flags = mountAttrs(uint64(attrs))
	if (c.fstype == "proc" || c.fstype == "sysfs") && k.tooRevealing(t.nss().mnt, c.fstype, m.flags) {
		return -EPERM
	}
	c.made, c.of, c.phase = nil, m, fsDone
	return k.installTree(t, m, m.root, nil, "", m.ns, flags&1 != 0)
}

// read gives the oldest message.
func (c *fsContext) read(k *Kernel, t *Thread, buf, n uint64) int64 {
	if len(c.log) == 0 {
		return -ENODATA
	}
	s := c.log[0]
	if uint64(len(s)) > n {
		return -EMSGSIZE
	}
	c.log = c.log[1:]
	if k.copyOutLocked(t.p, buf, []byte(s)) != nil {
		return -EFAULT
	}
	return int64(len(s))
}

// ---------------------------------------------------------------------------
// file handles
// ---------------------------------------------------------------------------

func (k *Kernel) mountUniq(m *mount) uint64 {
	if m.uniq == 0 {
		k.lastMount++
		m.uniq = 1<<31 + k.lastMount
	}
	return m.uniq
}

// sysNameToHandleAt: only control groups have handles (EOPNOTSUPP says so
// for the others, and programs know what else to ask).
func (k *Kernel) sysNameToHandleAt(t *Thread, dirfd int, pathVA, va, mntVA uint64, flags uint32) int64 {
	const fid, uniq, follow = 0x200, 1, 0x400
	if flags&^(follow|atEmptyPath|fid|uniq) != 0 {
		return -EINVAL
	}
	path, e := k.pathArg(t, pathVA)
	if e != 0 {
		return e
	}
	if f := t.p.fds.fd[dirfd]; path == "" && flags&atEmptyPath != 0 && f != nil && f.f.kind != fileInode {
		return -EOPNOTSUPP
	}
	res, e := k.lookupLocked(t, lookupReq{dirfd: dirfd, path: path, follow: flags&follow != 0, emptyOK: flags&atEmptyPath != 0})
	if e != 0 {
		return e
	}
	if res.mnt == nil || res.ino.cg == nil {
		return -EOPNOTSUPP
	}
	var h [16]byte
	if k.copyInLocked(t.p, va, h[:4]) != nil {
		return -EFAULT
	}
	room := le32(h[:])
	if room > 128 {
		return -EINVAL
	}
	var r int64
	n := 16
	put32(h[:], 8)
	if put32(h[4:], 0xfe); room < 8 { // FILEID_KERNFS
		put32(h[4:], 0xff)
		r, n = -EOVERFLOW, 8
	}
	put64(h[8:], res.ino.ino)
	id := []byte{0, 0, 0, 0, 0, 0, 0, 0}
	put64(id, k.mountUniq(res.mnt))
	if flags&uniq == 0 {
		put32(id, uint32(k.mountID(res.mnt)))
		id = id[:4]
	}
	if k.copyOutLocked(t.p, mntVA, id) != nil || k.copyOutLocked(t.p, va, h[:n]) != nil {
		return -EFAULT
	}
	return r
}

func (k *Kernel) sysOpenByHandleAt(t *Thread, fd int, va uint64, flags int) int64 {
	if !t.cred.can(capDacReadSearch) {
		return -EPERM
	}
	var h [16]byte
	if k.copyInLocked(t.p, va, h[:8]) != nil {
		return -EFAULT
	}
	n := le32(h[:])
	if n == 0 || n > 128 {
		return -EINVAL
	}
	var m *mount
	if fd == atFDCWD {
		m = t.fsys().cwdM
	} else if f := t.p.fds.fd[fd]; f == nil {
		return -EBADF
	} else {
		m = f.f.mnt
	}
	if m == nil || m.root.cg == nil || n < 8 || le32(h[4:]) != 0xfe {
		return -ESTALE
	}
	if k.copyInLocked(t.p, va, h[:]) != nil {
		return -EFAULT
	}
	var found *inode
	var look func(d *inode)
	look = func(d *inode) {
		if d.ino == le64(h[8:]) {
			found = d
		}
		for _, c := range d.ents {
			if found == nil {
				look(c)
			}
		}
	}
	if look(m.root); found == nil {
		return -ESTALE
	}
	return k.openInode(t, m, found, flags)
}

// kcmpKey scrambles the order that kcmp tells: the addresses are nobody's
// business.
var kcmpKey = func() uint64 {
	var b [8]byte
	rand.Read(b[:])
	return le64(b[:]) | 1
}()

// sysKcmp: do two tasks share something? 0 yes; 1 and 2 order what is not
// the same, for programs that sort.
func (k *Kernel) sysKcmp(t *Thread, pid1, pid2, typ int, a, b uint64) int64 {
	x, y := k.threadByTID(t.pidArg(pid1)), k.threadByTID(t.pidArg(pid2))
	if x == nil || y == nil {
		return -ESRCH
	}
	if !t.mayTrace(x.p, false) || !t.mayTrace(y.p, false) {
		return -EPERM
	}
	at := func(o *Thread, fd uint64) (unsafe.Pointer, int64) {
		switch typ {
		case 0: // KCMP_FILE
			e := o.p.fds.fd[int(fd)]
			if fd > maxFDs || e == nil {
				return nil, -EBADF
			}
			return unsafe.Pointer(e.f), 0
		case 1:
			return unsafe.Pointer(o.p.mm), 0
		case 2:
			return unsafe.Pointer(o.p.fds), 0
		case 3:
			return unsafe.Pointer(o.fsys()), 0
		case 4:
			return unsafe.Pointer(o.p.sig), 0
		case 5, 6: // an I/O context, semaphores to undo: nobody has one
			return nil, 0
		}
		return nil, -EINVAL // (KCMP_EPOLL_TFD is not provided)
	}
	p, e := at(x, a)
	if e != 0 {
		return e
	}
	q, e := at(y, b)
	if e != 0 {
		return e
	}
	switch u, v := (uint64(uintptr(p))^kcmpKey)*kcmpKey, (uint64(uintptr(q))^kcmpKey)*kcmpKey; {
	case u == v:
		return 0
	case u < v:
		return 1
	}
	return 2
}
