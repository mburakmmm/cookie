package linux

import (
	"strings"
	"time"
)

// VFS (M04, ADR-0005): one tmpfs tree filled from the initramfs at boot.
// Inodes carry Linux ownership, mode, link count, times and device
// numbers; path resolution follows fs/namei.c rules (dirfd, "..", symlinks
// with ELOOP after 40, trailing slashes, ENAMETOOLONG); permission checks
// follow generic_permission with root's DAC override.

const (
	sIFMT, sIFSOCK, sIFLNK, sIFREG = 0170000, 0140000, 0120000, 0100000
	sIFBLK, sIFDIR, sIFCHR, sIFIFO = 060000, 040000, 020000, 010000
	sISUID, sISGID, sISVTX         = 04000, 02000, 01000

	mayExec, mayWrite, mayRead = 1, 2, 4

	atFDCWD           = -100
	atSymlinkNofollow = 0x100
	atRemovedir       = 0x200
	atEaccess         = 0x200
	atSymlinkFollow   = 0x400
	atNoAutomount     = 0x800
	atEmptyPath       = 0x1000

	pathMax     = 4096
	nameMax     = 255
	symlinkMax  = 40
	tmpfsLimit  = 256 << 20 // bytes of file data the tmpfs may hold (ENOSPC beyond)
	tmpfsMagic  = 0x01021994
	tmpfsDevice = 0x16 // st_dev of the root tmpfs
)

type inode struct {
	ino                 uint64
	mode                uint32
	uid, gid            uint32
	nlink               uint32
	atime, mtime, ctime time.Time
	data                []byte            // regular file
	target              string            // symlink
	rdev                uint32            // major<<8 | minor (character devices)
	ents                map[string]*inode // directory entries (no "." / "..")
	order               []string          // creation order (getdents)
	parent              *inode            // directories
	fifo                *pipe             // FIFOs
	unlinked            bool              // removed from its directory
	// M05: synthetic file systems and mounts (procfs.go)
	dyn       *dynDir                                    // generated directory (procfs)
	gen       func(k *Kernel, p *Process) string         // generated file content (on open)
	genLink   func(k *Kernel, p *Process) string         // generated symlink target
	readErr   int64                                      // reading an opened generated file fails with this
	set       func(k *Kernel, t *Thread, b []byte) int64 // writable generated file (sysctl): one write = one value
	sysctl    bool                                       // its mode holds for everybody, whatever the capabilities
	synth     bool                                       // part of procfs/sysfs: no creation or removal
	x         *extInode                                  // ext2 backing (nil: tmpfs/proc/sys), M06
	mem       *shmObj                                    // tmpfs content in frames once mapped MAP_SHARED (shm.go)
	openCount int                                        // open file descriptions referring to it
	seq       map[string]int                             // stable getdents position of each entry
	nextSeq   int
	fdRef     *openFile      // /proc/<pid>/fd/N: a magic link to this open file (M07)
	proc      *procOpts      // the root of a proc: how it was mounted
	verOnce   bool           // that it changed is said once, not until it is read
	named     string         // of a generated directory, which its parent does not list
	barred    bool           // proc/PID: hidepid keeps the reader out
	setOnce   bool           // written in one go, at offset 0 (uid_map)
	nsKind    int            // the file of a namespace of this kind (ns.go)
	nsObj     any            // and the namespace (nil inside: the first)
	guard     *Process       // who follows it needs the rights over this process (/proc/<pid>/exe)
	efv       *efiVar        // efivarfs file or root (efivarfs.go, M08)
	tm        *tmpfs         // the tmpfs instance it belongs to (tmpfs.go)
	dev       uint32         // st_dev, on the root of a generated file system
	cg        *cgroup        // a directory or file of cgroup2
	ver       *uint64        // poll: moves when the content is another
	seen      uint64         // what it was when this was read
	again     func() string  // of an open generated file: its content now
	open      func(i *inode) // what else to do with the inode of an open generated file
	served    bool           // read from the start before
	grp       int            // tmpfs: the control group its pages are charged to
	released  bool           // tmpfs: no longer charged
	watches   []*inWatch     // inotify.go
	dents     []*dent        // the names it is open under
	mq        *msgQueue      // of the mqueue file system
	sealable  bool           // memfd (fileops.go)
	seals     uint32
	procMem   *procMem  // /proc/PID/mem (ptrace.go)
	fz        *fuseNode // of a program's file system (fuse.go)
}

// linkTarget is the target of symlink l as seen by p.
func (k *Kernel) linkTarget(p *Process, l *inode) string {
	if l.genLink != nil {
		return l.genLink(k, p)
	}
	if l.fz != nil {
		s, _ := k.fuseReadlink(l)
		return s
	}
	return l.target
}

// A place in the name space is a (mount, inode) pair, as Linux's struct
// path: the same directory can be reached through several mounts (bind
// mounts), and "..", getcwd, mount flags and mounts stacked on top of it
// depend on which one. Mounts are attached to a (parent mount, point)
// pair, so a mount made below one bind of a tree is not seen through the
// others (private propagation, the Linux default without systemd).
type mkey struct {
	m *mount
	i *inode
}

// cross returns the root of the topmost mount attached at (m, i), or
// (m, i) itself; covered reports whether a mount was crossed.
func (k *Kernel) cross(m *mount, i *inode) (*mount, *inode, bool) {
	covered := false
	for i != nil {
		top := k.mountAt[mkey{m, i}]
		if top == nil && m != nil {
			top = m.kids[i]
		}
		if top == nil {
			break
		}
		m, i, covered = top, top.root, true
	}
	return m, i, covered
}

func (i *inode) isDir() bool  { return i.mode&sIFMT == sIFDIR }
func (i *inode) isReg() bool  { return i.mode&sIFMT == sIFREG }
func (i *inode) isLink() bool { return i.mode&sIFMT == sIFLNK }

type vfs struct {
	root    *inode
	nextIno uint64
	used    int64 // bytes of regular-file data
}

func newVFS() *vfs {
	v := &vfs{nextIno: 1}
	v.root = v.newInode(sIFDIR|0755, 0, 0)
	v.root.parent = v.root
	v.root.nlink = 2
	return v
}

func (v *vfs) newInode(mode uint32, uid, gid uint32) *inode {
	v.nextIno++
	now := wallNow()
	i := &inode{ino: v.nextIno, mode: mode, uid: uid, gid: gid, nlink: 1, atime: now, mtime: now, ctime: now}
	if i.isDir() {
		i.ents = map[string]*inode{}
		i.nlink = 2
	}
	return i
}

// link adds name -> child in dir (the caller checked that name is free).
func (v *vfs) link(dir *inode, name string, child *inode) {
	dirChanged(dir)
	if child.isDir() && child.x != nil {
		dirChanged(child) // ".." may now point elsewhere
	}
	dir.ents[name] = child
	if dir.x != nil && dir.x.fs.fat != nil {
		dir.x.fs.fat.unreserve(dir, name) // linked: the entry itself keeps the slot
	}
	dirAppend(dir, name)
	child.parent = dir
	if child.isDir() {
		dir.nlink++
	}
	dir.mtime, dir.ctime = wallNow(), wallNow()
}

func (v *vfs) unlink(dir *inode, name string) *inode {
	dirChanged(dir)
	child := dir.ents[name]
	delete(dir.ents, name)
	delete(dir.seq, name)
	for i, n := range dir.order {
		if n == name {
			dir.order = append(dir.order[:i:i], dir.order[i+1:]...)
			break
		}
	}
	if child.isDir() {
		dir.nlink--
		child.nlink = 0
		child.unlinked = true
	} else {
		child.nlink--
		if child.nlink == 0 {
			child.unlinked = true
		}
	}
	child.ctime = wallNow()
	dir.mtime, dir.ctime = wallNow(), wallNow()
	return child
}

// permitted implements generic_permission for credentials c (fsuid = euid,
// unless real is set: faccessat without AT_EACCESS uses the real ids).
func permitted(c Cred, i *inode, mask int, real bool) bool {
	if i.fz != nil {
		if !i.fz.c.may(c, real) {
			return false
		}
		if i.lax() {
			return mask&mayExec == 0 || !i.isReg() || i.mode&0111 != 0
		}
	}
	uid, gid := c.FSUID, c.FSGID
	if real {
		uid, gid = c.UID, c.GID
	}
	bits := i.mode & 07
	switch {
	case uid == i.uid:
		bits = (i.mode >> 6) & 07
	case gid == i.gid || !real && c.inGroup(i.gid):
		bits = (i.mode >> 3) & 07
	}
	if uint32(mask)&bits == uint32(mask) {
		return true
	}
	if i.sysctl {
		return false // (proc_sys_permission: root is its owner, nobody is above the mode)
	}
	c = c.explicit()
	if real && c.sec&secNoSetuidFixup == 0 { // access(2): what the real user could
		if c.eff = 0; c.UID == c.ns.root(false) {
			c.eff = c.perm
		}
	}
	// CAP_DAC_OVERRIDE: everything, except executing a file without any
	// execute bit; CAP_DAC_READ_SEARCH: looking only.
	if (i.isDir() && mask&mayWrite == 0 || mask == mayRead) && c.canOn(i, capDacReadSearch) {
		return true
	}
	return (mask&mayExec == 0 || i.isDir() || i.mode&0111 != 0) && c.canOn(i, capDacOverride)
}

// mayDelete: write+search on the directory, and the sticky-bit rule.
func mayDelete(c Cred, dir, victim *inode) bool {
	if !permitted(c, dir, mayWrite|mayExec, false) {
		return false
	}
	if dir.mode&sISVTX != 0 && c.FSUID != victim.uid && c.FSUID != dir.uid && !c.canOn(victim, capFowner) {
		return false
	}
	return true
}

// lookup resolves path for t. It returns the target inode, or with
// wantParent the parent directory and the last component (the target may
// then be nil). follow: follow a final symlink.
type lookupReq struct {
	dirfd      int
	path       string
	follow     bool
	wantParent bool
	emptyOK    bool     // AT_EMPTY_PATH
	resolve    int      // openat2's
	from       *fsState // where "/" is, and with resolveBeneath the start
}

type lookupRes struct {
	ino     *inode
	parent  *inode
	mnt     *mount // the mount ino was reached through
	pmnt    *mount // and parent
	last    string
	slashed bool   // the path ended with '/'
	covered bool   // with wantParent: the last name is a mount point
	at      *inode // the directory where ino is
	name    string // called so (nil: a directory, or without a name)
	was     *inode // where an open file is, or was when it had a name
}

func (k *Kernel) lookupLocked(t *Thread, rq lookupReq) (lookupRes, int64) {
	p := t.p
	p.reader, k.fuseT = t, t
	if len(rq.path) >= pathMax {
		return lookupRes{}, -ENAMETOOLONG
	}
	var base *inode
	var bm *mount
	rq.from = t.fsys()
	if strings.HasPrefix(rq.path, "/") && rq.resolve&resolveInRoot == 0 {
		if rq.resolve&resolveBeneath != 0 {
			return lookupRes{}, -EXDEV
		}
		bm, base = t.fsys().rootM, t.fsys().root
	} else if rq.dirfd == atFDCWD {
		bm, base = t.fsys().cwdM, t.fsys().cwd
	} else {
		e := p.fds.fd[rq.dirfd]
		if e == nil {
			return lookupRes{}, -EBADF
		}
		if e.f.ino == nil {
			return lookupRes{}, -ENOTDIR
		}
		bm, base = e.f.mnt, e.f.ino
	}
	if rq.path == "" {
		if rq.emptyOK {
			r := lookupRes{ino: base, mnt: bm}
			if e := p.fds.fd[rq.dirfd]; e != nil && e.f.dent != nil {
				if r.was = e.f.dent.dir; !e.f.dent.gone {
					r.at, r.name = e.f.dent.dir, e.f.dent.name
				}
			}
			return r, 0
		}
		return lookupRes{}, -ENOENT
	}
	if (!strings.HasPrefix(rq.path, "/") || rq.resolve&resolveInRoot != 0) && !base.isDir() {
		return lookupRes{}, -ENOTDIR
	}
	if rq.resolve&(resolveBeneath|resolveInRoot) != 0 {
		rq.from = &fsState{root: base, rootM: bm}
	}
	return k.walkLocked(t, bm, base, rq.path, rq, 0)
}

func (k *Kernel) walkLocked(t *Thread, cm *mount, cur *inode, path string, rq lookupReq, depth int) (lookupRes, int64) {
	p := t.p
	if strings.HasPrefix(path, "/") {
		if rq.resolve&resolveBeneath != 0 || depth > 0 && rq.resolve&resolveNoXdev != 0 && cm != rq.from.rootM {
			return lookupRes{}, -EXDEV
		}
		cm, cur = rq.from.rootM, rq.from.root
	}
	slashed := strings.HasSuffix(path, "/")
	comps := strings.FieldsFunc(path, func(r rune) bool { return r == '/' })
	if len(comps) == 0 { // "/" or "///"
		if rq.wantParent {
			return lookupRes{parent: cur, ino: cur, mnt: cm, pmnt: cm, last: ".", slashed: true}, 0
		}
		return lookupRes{ino: cur, mnt: cm}, 0
	}
	var at *inode
	var name string
	for i, c := range comps {
		if len(c) > nameMax && (cur.fz == nil || len(c) > 1024) { // FUSE_NAME_MAX
			return lookupRes{}, -ENAMETOOLONG
		}
		last := i == len(comps)-1
		if !cur.isDir() {
			return lookupRes{}, -ENOTDIR
		}
		if cur.fz != nil && !cur.lax() {
			if e := k.fuseFresh(t, cur); e != 0 {
				return lookupRes{}, e
			}
		}
		if !permitted(t.cred, cur, mayExec, false) {
			return lookupRes{}, -EACCES
		}
		if cur.barred {
			return lookupRes{}, -EPERM
		}
		if c == ".." && rq.resolve&resolveBeneath != 0 && cur == rq.from.root && cm == rq.from.rootM {
			return lookupRes{}, -EXDEV
		}
		if last && rq.wantParent {
			res := lookupRes{parent: cur, pmnt: cm, mnt: cm, last: c, slashed: slashed}
			switch c {
			case ".":
				res.ino = cur
			case "..":
				res.mnt, res.ino = k.dotdot(rq.from, cm, cur)
			default:
				if ch := k.child(p, cur, c); ch != nil {
					res.mnt, res.ino, res.covered = k.cross(cm, ch)
				} else if cur.fz != nil && t.fz.err != -ENOENT {
					return lookupRes{}, t.fz.err
				}
				if rq.resolve&resolveNoXdev != 0 && res.ino != nil && res.mnt != cm {
					return lookupRes{}, -EXDEV
				}
				if cur.x != nil && cur.x.fs.fat != nil {
					res.last = cur.x.fs.fat.entryName(cur, c) // the name as stored
				}
			}
			if res.ino != nil && res.ino.isLink() && (rq.follow || slashed) {
				r, e := k.followLocked(t, cm, cur, res.ino, "", rq, depth)
				if e != 0 {
					return lookupRes{}, e
				}
				res.ino, res.mnt, res.at, res.name = r.ino, r.mnt, r.parent, r.last
				if r.at != nil {
					res.at, res.name = r.at, r.name
				}
			}
			if res.at == nil {
				res.at, res.name = cur, res.last
			}
			return res, 0
		}
		var next *inode
		nm := cm
		switch c {
		case ".":
			next = cur
		case "..":
			nm, next = k.dotdot(rq.from, cm, cur)
		default:
			if ch := k.child(p, cur, c); ch != nil {
				nm, next, _ = k.cross(cm, ch)
			} else if cur.fz != nil {
				return lookupRes{}, t.fz.err
			}
		}
		if next == nil {
			return lookupRes{}, -ENOENT
		}
		if nm != cm && rq.resolve&resolveNoXdev != 0 {
			return lookupRes{}, -EXDEV
		}
		if next.isLink() && (!last || rq.follow || slashed) {
			rest := strings.Join(comps[i+1:], "/")
			if slashed && rest != "" {
				rest += "/"
			}
			return k.followLocked(t, cm, cur, next, rest, rq, depth)
		}
		at, name = cur, c
		cm, cur = nm, next
	}
	if slashed && !cur.isDir() {
		return lookupRes{}, -ENOTDIR
	}
	return lookupRes{ino: cur, mnt: cm, slashed: slashed, at: at, name: name}, 0
}

// followLocked continues the walk through symlink l found in dir (reached
// through mount dm).
func (k *Kernel) followLocked(t *Thread, dm *mount, dir, l *inode, rest string, rq lookupReq, depth int) (lookupRes, int64) {
	if depth+1 > symlinkMax || rq.resolve&resolveNoSymlinks != 0 || dm != nil && dm.flags&msNosymfollow != 0 {
		return lookupRes{}, -ELOOP
	}
	l.atime = wallNow()
	if o := l.guard; o != nil && o != t.p && !t.mayTrace(o, true) { // proc_fd_access_allowed
		{
			return lookupRes{}, -EACCES
		}
	}
	if l.fdRef != nil { // magic link: the open file itself, not its name
		if e := rq.jump(dm, l.fdRef.mnt); e != 0 {
			return lookupRes{}, e
		}
		if tg := k.magicTarget(l.fdRef); tg != nil {
			if rest == "" {
				res := lookupRes{ino: tg, mnt: l.fdRef.mnt}
				if d := l.fdRef.dent; d != nil {
					if res.was = d.dir; !d.gone {
						res.at, res.name = d.dir, d.name
					}
				}
				return res, 0
			}
			if tg.isDir() {
				return k.walkLocked(t, l.fdRef.mnt, tg, rest, rq, depth+1)
			}
			return lookupRes{}, -ENOTDIR
		}
	}
	np := k.linkTarget(t.p, l)
	if rest != "" {
		np = strings.TrimSuffix(np, "/") + "/" + rest
	}
	if np == "" {
		return lookupRes{}, -ENOENT
	}
	return k.walkLocked(t, dm, dir, np, rq, depth+1)
}

// jump: a link of /proc/PID that is none in the tree (nd_jump_link).
func (rq *lookupReq) jump(from, to *mount) int64 {
	switch {
	case rq.resolve&resolveNoMagiclinks != 0:
		return -ELOOP
	case rq.resolve&resolveNoXdev != 0 && from != to, rq.resolve&(resolveBeneath|resolveInRoot) != 0:
		return -EXDEV
	}
	return 0
}

// dotdot is ".." of (m, cur): the (ch)root is its own parent; the root of
// a mount leaves it for its mount point first.
func (k *Kernel) dotdot(p *fsState, m *mount, cur *inode) (*mount, *inode) {
	for {
		if cur == p.root && m == p.rootM {
			return m, cur
		}
		if m != nil && cur == m.root && m.parent != nil {
			m, cur = m.parent, m.point
			continue
		}
		if m != nil && cur == m.root {
			return m, cur // of a tree that is attached nowhere
		}
		if cur.parent == nil || cur.parent == cur {
			return m, cur // the top of the name space (outside a chroot)
		}
		if m != nil && m.root.parent != nil && m.root.parent != m.root && !isAncestor(m.root, cur.parent) {
			return m, nil // moved out of what this mount shows (path_connected)
		}
		nm, ni, _ := k.cross(m, cur.parent)
		return nm, ni
	}
}

// pathOf rebuilds the absolute name of (m, d) as p sees it (getcwd,
// /proc/<pid>/cwd, /proc/mounts): false when it lies outside p's root or
// has been removed.
func (k *Kernel) pathOf(p *fsState, m *mount, d *inode) (string, bool) {
	if d.unlinked {
		return "", false
	}
	var parts []string
	for d != p.root || m != p.rootM {
		if m != nil && d == m.root {
			if m.parent == nil {
				return "", false // outside the (ch)root
			}
			m, d = m.parent, m.point
			if m.detached {
				return "", false
			}
			continue
		}
		par := d.parent
		if par == nil || par == d {
			return "", false // outside the (ch)root
		}
		name := ""
		for _, n := range par.order {
			if par.ents[n] == d {
				name = n
				break
			}
		}
		if name == "" && par.dyn != nil {
			name = d.named
		}
		if name == "" {
			return "", false
		}
		parts = append(parts, name)
		d = par
	}
	var b strings.Builder
	for i := len(parts) - 1; i >= 0; i-- {
		b.WriteString("/")
		b.WriteString(parts[i])
	}
	if b.Len() == 0 {
		return "/", true
	}
	return b.String(), true
}

// newChildLocked creates name in dir with the creating process's ids
// (BSD group semantics when the directory is setgid).
func (k *Kernel) newChildLocked(t *Thread, dm *mount, dir *inode, name string, mode uint32) (*inode, int64) {
	c := &t.cred
	if roAt(dm, dir) {
		return nil, -EROFS
	}
	if dm != nil && dm.by != nil && !(dm.by.knows(c.FSUID, false) && dm.by.knows(c.FSGID, true)) {
		return nil, -EOVERFLOW // the file system could not say whose it is
	}
	if dir.fz != nil {
		return k.fuseCreateNode(t, dir, name, mode, 0)
	}
	if e := k.dirLoad(dir); e != 0 {
		return nil, e
	}
	if dir.x != nil && dir.x.fs.fat != nil {
		if f := mode & sIFMT; f != sIFREG && f != sIFDIR {
			return nil, -EPERM // no such operation on vfat
		}
		if err := dir.x.fs.fat.reserve(dir, name); err != nil {
			return nil, ext2Errno(err)
		}
	}
	gid := c.FSGID
	if dir.mode&sISGID != 0 {
		gid = dir.gid
		if mode&sIFMT == sIFDIR {
			mode |= sISGID
		}
	}
	if !dir.tm.addInode() {
		return nil, -ENOSPC
	}
	i := k.fs.newInode(mode, c.FSUID, gid)
	i.tm = dir.tm
	if dir.x != nil {
		if err := dir.x.fs.adopt(dir, i); err != nil {
			if dir.x.fs.fat != nil {
				dir.x.fs.fat.unreserve(dir, name)
			}
			return nil, ext2Errno(err)
		}
	}
	k.fs.link(dir, name, i)
	return i, 0
}

// realpathLocked resolves path (all symlinks) to an absolute name, using the
// directory tree for the final directory (regular files have no parent
// link: hard links make the name ambiguous, so the name walked is used).
func (k *Kernel) realpathLocked(t *Thread, path string) (string, bool) {
	cur := path
	for i := 0; i < symlinkMax; i++ {
		res, e := k.lookupLocked(t, lookupReq{dirfd: atFDCWD, path: cur, wantParent: true})
		if e != 0 || res.ino == nil {
			return "", false
		}
		if res.ino.isLink() {
			tg := k.linkTarget(t.p, res.ino)
			if !strings.HasPrefix(tg, "/") {
				dir, ok := k.pathOf(t.fsys(), res.pmnt, res.parent)
				if !ok {
					return "", false
				}
				tg = strings.TrimSuffix(dir, "/") + "/" + tg
			}
			cur = tg
			continue
		}
		if res.ino.isDir() {
			return k.pathOf(t.fsys(), res.mnt, res.ino)
		}
		dir, ok := k.pathOf(t.fsys(), res.pmnt, res.parent)
		if !ok {
			return "", false
		}
		return strings.TrimSuffix(dir, "/") + "/" + res.last, true
	}
	return "", false
}

// dirAppend adds name at the end of d's listing with a fresh position.
func dirAppend(d *inode, name string) {
	d.order = append(d.order, name)
	if d.seq == nil {
		d.seq = map[string]int{}
		d.nextSeq = 3
	}
	d.seq[name] = d.nextSeq
	d.nextSeq++
}
