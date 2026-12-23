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
	dyn       *dynDir                            // generated directory (procfs)
	gen       func(k *Kernel, p *Process) string // generated file content (on open)
	genLink   func(k *Kernel, p *Process) string // generated symlink target
	mounted   *mount                             // the mount covering this directory
	mntOf     *mount                             // set on the root of a mounted fs
	synth     bool                               // part of procfs/sysfs: no creation or removal
	x         *extInode                          // ext2 backing (nil: tmpfs/proc/sys), M06
	mem       *shmObj                            // tmpfs content in frames once mapped MAP_SHARED (shm.go)
	openCount int                                // open file descriptions referring to it
	seq       map[string]int                     // stable getdents position of each entry
	nextSeq   int
	fdRef     *openFile // /proc/<pid>/fd/N: a magic link to this open file (M07)
}

// linkTarget is the target of symlink l as seen by p.
func (k *Kernel) linkTarget(p *Process, l *inode) string {
	if l.genLink != nil {
		return l.genLink(k, p)
	}
	return l.target
}

// crossMounts returns the root of the topmost mount covering i (or i).
func crossMounts(i *inode) *inode {
	for i != nil && i.mounted != nil {
		i = i.mounted.root
	}
	return i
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
	now := time.Now()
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
	dirAppend(dir, name)
	if child.isDir() {
		child.parent = dir
		dir.nlink++
	}
	dir.mtime, dir.ctime = time.Now(), time.Now()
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
	child.ctime = time.Now()
	dir.mtime, dir.ctime = time.Now(), time.Now()
	return child
}

// permitted implements generic_permission for credentials c (fsuid = euid,
// unless real is set: faccessat without AT_EACCESS uses the real ids).
func permitted(c Cred, i *inode, mask int, real bool) bool {
	uid, gid := c.FSUID, c.FSGID
	if real {
		uid, gid = c.UID, c.GID
	}
	if uid == 0 {
		// CAP_DAC_OVERRIDE: everything, except executing a file without
		// any execute bit.
		return mask&mayExec == 0 || i.isDir() || i.mode&0111 != 0
	}
	bits := i.mode & 07
	switch {
	case uid == i.uid:
		bits = (i.mode >> 6) & 07
	case gid == i.gid || !real && c.inGroup(i.gid):
		bits = (i.mode >> 3) & 07
	}
	return uint32(mask)&bits == uint32(mask)
}

// mayDelete: write+search on the directory, and the sticky-bit rule.
func mayDelete(c Cred, dir, victim *inode) bool {
	if !permitted(c, dir, mayWrite|mayExec, false) {
		return false
	}
	if dir.mode&sISVTX != 0 && c.FSUID != 0 && c.FSUID != victim.uid && c.FSUID != dir.uid {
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
	emptyOK    bool // AT_EMPTY_PATH
}

type lookupRes struct {
	ino     *inode
	parent  *inode
	last    string
	slashed bool // the path ended with '/'
}

func (k *Kernel) lookupLocked(t *Thread, rq lookupReq) (lookupRes, int64) {
	p := t.p
	if len(rq.path) >= pathMax {
		return lookupRes{}, -ENAMETOOLONG
	}
	var base *inode
	if strings.HasPrefix(rq.path, "/") {
		base = p.root
	} else if rq.dirfd == atFDCWD {
		base = p.cwd
	} else {
		e := p.fds.fd[rq.dirfd]
		if e == nil {
			return lookupRes{}, -EBADF
		}
		if e.f.ino == nil {
			return lookupRes{}, -ENOTDIR
		}
		base = e.f.ino
	}
	if rq.path == "" {
		if rq.emptyOK {
			return lookupRes{ino: base}, 0
		}
		return lookupRes{}, -ENOENT
	}
	if !strings.HasPrefix(rq.path, "/") && !base.isDir() {
		return lookupRes{}, -ENOTDIR
	}
	return k.walkLocked(t, base, rq.path, rq, 0)
}

func (k *Kernel) walkLocked(t *Thread, cur *inode, path string, rq lookupReq, depth int) (lookupRes, int64) {
	p := t.p
	if strings.HasPrefix(path, "/") {
		cur = p.root
	}
	slashed := strings.HasSuffix(path, "/")
	comps := strings.FieldsFunc(path, func(r rune) bool { return r == '/' })
	if len(comps) == 0 { // "/" or "///"
		if rq.wantParent {
			return lookupRes{parent: cur, ino: cur, last: ".", slashed: true}, 0
		}
		return lookupRes{ino: cur}, 0
	}
	for i, c := range comps {
		if len(c) > nameMax {
			return lookupRes{}, -ENAMETOOLONG
		}
		last := i == len(comps)-1
		if !cur.isDir() {
			return lookupRes{}, -ENOTDIR
		}
		if !permitted(p.cred, cur, mayExec, false) {
			return lookupRes{}, -EACCES
		}
		if last && rq.wantParent {
			res := lookupRes{parent: cur, last: c, slashed: slashed}
			switch c {
			case ".":
				res.ino = cur
			case "..":
				res.ino = k.dotdot(p, cur)
			default:
				res.ino = crossMounts(k.child(p, cur, c))
			}
			if res.ino != nil && res.ino.isLink() && (rq.follow || slashed) {
				r, e := k.followLocked(t, cur, res.ino, "", rq, depth)
				if e != 0 {
					return lookupRes{}, e
				}
				res.ino = r.ino
			}
			return res, 0
		}
		var next *inode
		switch c {
		case ".":
			next = cur
		case "..":
			next = k.dotdot(p, cur)
		default:
			next = crossMounts(k.child(p, cur, c))
		}
		if next == nil {
			return lookupRes{}, -ENOENT
		}
		if next.isLink() && (!last || rq.follow || slashed) {
			rest := strings.Join(comps[i+1:], "/")
			if slashed && rest != "" {
				rest += "/"
			}
			return k.followLocked(t, cur, next, rest, rq, depth)
		}
		cur = next
	}
	if slashed && !cur.isDir() {
		return lookupRes{}, -ENOTDIR
	}
	return lookupRes{ino: cur, slashed: slashed}, 0
}

// followLocked continues the walk through symlink l found in dir.
func (k *Kernel) followLocked(t *Thread, dir, l *inode, rest string, rq lookupReq, depth int) (lookupRes, int64) {
	if depth+1 > symlinkMax {
		return lookupRes{}, -ELOOP
	}
	l.atime = time.Now()
	if l.fdRef != nil { // magic link: the open file itself, not its name
		if tg := k.magicTarget(l.fdRef); tg != nil {
			if rest == "" {
				return lookupRes{ino: tg}, 0
			}
			if tg.isDir() {
				return k.walkLocked(t, tg, rest, rq, depth+1)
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
	return k.walkLocked(t, dir, np, rq, depth+1)
}

func (k *Kernel) dotdot(p *Process, cur *inode) *inode {
	for {
		if cur == p.root {
			return cur // ".." of the (ch)root is itself
		}
		if cur.mntOf != nil && cur == cur.mntOf.root {
			cur = cur.mntOf.point // leave the mount, then go up from its point
			continue
		}
		return crossMounts(cur.parent)
	}
}

// pathOf rebuilds the absolute path of directory d (getcwd).
func (k *Kernel) pathOf(p *Process, d *inode) (string, bool) {
	if d.unlinked {
		return "", false
	}
	var parts []string
	for d != p.root {
		if d.mntOf != nil && d == d.mntOf.root {
			d = d.mntOf.point
			continue
		}
		par := d.parent
		if par == nil || par == d {
			return "", false // outside the (ch)root
		}
		name := ""
		for _, n := range par.order {
			if par.ents[n] == d || crossMounts(par.ents[n]) == d {
				name = n
				break
			}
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
func (k *Kernel) newChildLocked(p *Process, dir *inode, name string, mode uint32) (*inode, int64) {
	if roFS(dir) {
		return nil, -EROFS
	}
	gid := p.cred.FSGID
	if dir.mode&sISGID != 0 {
		gid = dir.gid
		if mode&sIFMT == sIFDIR {
			mode |= sISGID
		}
	}
	i := k.fs.newInode(mode, p.cred.FSUID, gid)
	if dir.x != nil {
		if err := dir.x.fs.adopt(dir, i); err != nil {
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
				dir, ok := k.pathOf(t.p, res.parent)
				if !ok {
					return "", false
				}
				tg = strings.TrimSuffix(dir, "/") + "/" + tg
			}
			cur = tg
			continue
		}
		if res.ino.isDir() {
			return k.pathOf(t.p, res.ino)
		}
		dir, ok := k.pathOf(t.p, res.parent)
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
