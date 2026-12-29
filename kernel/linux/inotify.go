package linux

import (
	"cmp"
	"fmt"
	"slices"
)

// inotify (fs/notify): a watch hangs on an inode; an event of a file goes to
// the watches of the directory it is reached through, with its name, and to
// its own. Not reported: the opening and reading of a program by execve and
// of mapped files; events under a file's other names (hard links), as on
// Linux.

const (
	inAccess, inModify, inAttrib, inCloseWrite, inCloseNowrite = 0x1, 0x2, 0x4, 0x8, 0x10
	inOpen, inMovedFrom, inMovedTo, inCreate                   = 0x20, 0x40, 0x80, 0x100
	inDelete, inDeleteSelf, inMoveSelf                         = 0x200, 0x400, 0x800
	inAll                                                      = 0xfff
	inUnmount, inOverflow, inIgnored                           = 0x2000, 0x4000, 0x8000
	inOnlydir, inDontFollow, inExclUnlink                      = 0x1000000, 0x2000000, 0x4000000
	inMaskCreate, inMaskAdd, inIsdir, inOneshot                = 0x10000000, 0x20000000, 0x40000000, 0x80000000
	inEvery                                                    = inAll | inUnmount | inOverflow | inIgnored | inOnlydir | inDontFollow | inExclUnlink | inMaskCreate | inMaskAdd | inIsdir | inOneshot

	fileInotify = 35 // openFile.kind
)

// The limits, as their files in /proc/sys/fs/inotify say.
var inMaxQueued, inMaxInstances, inMaxWatches = 16384, 128, 65536

type inEvent struct {
	wd           int
	mask, cookie uint32
	name         string
}

func (e *inEvent) size() int {
	if e.name == "" {
		return 16
	}
	return 16 + (len(e.name)+16)&^15
}

type inotify struct {
	f        *openFile
	user     uint32
	q        []inEvent
	watches  map[int]*inWatch
	last     int
	generate int // watches of what changes by itself (settle)
}

type inWatch struct {
	in   *inotify
	ino  *inode
	wd   int
	mask uint32
	seen map[*inode]uint64 // what the version of a generated file was
}

// dent is the name a file was opened by; it moves with the file.
type dent struct {
	ino, dir *inode
	name     string
	gone     bool
}

// dentOf is the dent of a file that is being opened (nil: it has no name).
func dentOf(i, dir *inode, name string) *dent {
	if dir == nil && !i.isDir() {
		return &dent{ino: i}
	}
	for _, d := range i.dents {
		if d.dir == dir && d.name == name {
			return d
		}
	}
	d := &dent{ino: i, dir: dir, name: name}
	if dir != nil {
		i.dents = append(i.dents, d)
	}
	return d
}

// dentsMoved: the name in from is now that in to (nil: it is gone).
func dentsMoved(i, from *inode, name string, to *inode, as string) {
	i.dents = slices.DeleteFunc(i.dents, func(d *dent) bool {
		if d.dir == from && d.name == name {
			if to == nil {
				d.gone = true
				return true
			}
			d.dir, d.name = to, as
		}
		return false
	})
}

// event tells the watches of dir, where i is called name, and those of i.
func (k *Kernel) event(i, dir *inode, name string, mask uint32) {
	if k.watching == 0 || i == nil {
		return
	}
	if i.isDir() {
		mask |= inIsdir
		dir, name = i.parent, ""
		if dir != nil && dir != i && len(dir.watches) > 0 {
			for n, c := range dir.ents {
				if c == i {
					name = n
				}
			}
		}
	}
	if dir != nil && name != "" && dir != i {
		k.tell(dir, mask, name, 0, false)
	}
	k.tell(i, mask, "", 0, false)
}

// fileEvent is event for what is done to an open file.
func (k *Kernel) fileEvent(f *openFile, mask uint32) {
	d := f.dent
	if k.watching == 0 || d == nil {
		return
	}
	if d.ino.isDir() {
		k.event(d.ino, nil, "", mask)
		return
	}
	if d.dir != nil && (d.ino.isReg() || mask&(inAccess|inModify) == 0) { // (of a device or FIFO only itself hears those)
		k.tell(d.dir, mask, d.name, 0, d.gone)
	}
	k.tell(d.ino, mask, "", 0, false)
}

// dirEvent is about the name of i in dir.
func (k *Kernel) dirEvent(dir, i *inode, name string, mask uint32) {
	if i.isDir() {
		mask |= inIsdir
	}
	k.tell(dir, mask, name, 0, false)
}

func (k *Kernel) tell(i *inode, mask uint32, name string, cookie uint32, gone bool) {
	if len(i.watches) == 0 {
		return
	}
	for _, w := range slices.Clone(i.watches) {
		if w.mask&mask&(inAll|inUnmount) == 0 || gone && w.mask&inExclUnlink != 0 {
			continue
		}
		m := mask
		if m&(inMoveSelf|inDeleteSelf) != 0 {
			m &^= inIsdir
		}
		w.in.put(inEvent{w.wd, m, cookie, name})
		if w.mask&inOneshot != 0 {
			w.drop()
		}
	}
}

func (n *inotify) put(e inEvent) {
	if l := len(n.q); l > 0 {
		if o := n.q[l-1]; o.mask == e.mask && o.wd == e.wd && o.name == e.name {
			return // the same again
		}
		if l > inMaxQueued {
			return
		}
		if l == inMaxQueued {
			e = inEvent{wd: -1, mask: inOverflow}
		}
	}
	n.q = append(n.q, e)
	n.f.k.fileChangedLocked(n.f)
	n.f.k.anyChangedLocked()
}

// drop takes a watch away and says so.
func (w *inWatch) drop() {
	w.in.put(inEvent{wd: w.wd, mask: inIgnored})
	w.forget()
}

func (w *inWatch) forget() {
	w.ino.watches = slices.DeleteFunc(w.ino.watches, func(x *inWatch) bool { return x == w })
	delete(w.in.watches, w.wd)
	w.in.f.k.watching--
	if w.seen != nil {
		w.in.generate--
	}
}

// inodeGone: i has no name any more and nobody has it open.
func (k *Kernel) inodeGone(i *inode) {
	if len(i.watches) == 0 {
		return
	}
	mask := uint32(inDeleteSelf)
	if i.isDir() {
		mask |= inIsdir
	}
	k.tell(i, mask, "", 0, false)
	for _, w := range slices.Clone(i.watches) {
		w.drop()
	}
}

// fsGone: the file system that ours tells the inodes of is no longer mounted.
func (k *Kernel) fsGone(ours func(*inode) bool) {
	for _, n := range k.inotifies {
		var l []*inWatch
		for _, w := range n.watches {
			if ours(w.ino) {
				l = append(l, w)
			}
		}
		slices.SortFunc(l, func(a, b *inWatch) int { return cmp.Compare(b.ino.ino, a.ino.ino) }) // the newest first
		for _, w := range l {
			n.put(inEvent{wd: w.wd, mask: inUnmount | uint32(b2i(w.ino.isDir()))*inIsdir})
			w.drop()
		}
	}
}

// settle queues the changes of the files that change without anybody writing
// them (those of control groups, kernfs_notify).
func (n *inotify) settle() {
	if n.generate == 0 {
		return
	}
	for wd := 1; wd <= n.last; wd++ {
		w := n.watches[wd]
		if w == nil || w.seen == nil {
			continue
		}
		w.versions(func(i *inode, name string, v uint64) {
			if old, ok := w.seen[i]; ok && old != v && w.mask&inModify != 0 {
				n.put(inEvent{wd: wd, mask: inModify, name: name})
			}
			w.seen[i] = v
		})
	}
}

func (w *inWatch) versions(f func(i *inode, name string, v uint64)) {
	if w.ino.ver != nil {
		f(w.ino, "", *w.ino.ver)
	}
	if w.ino.cg != nil {
		for name, i := range w.ino.ents {
			if i.ver != nil {
				f(i, name, *i.ver)
			}
		}
	}
}

func (n *inotify) bytes() (b int) {
	n.settle()
	for i := range n.q {
		b += n.q[i].size()
	}
	return b
}

func (n *inotify) ready() uint32 {
	if n.settle(); len(n.q) > 0 {
		return epollIn
	}
	return 0
}

func (n *inotify) closed(k *Kernel) {
	for _, w := range n.watches {
		w.forget()
	}
	k.inotifies = slices.DeleteFunc(k.inotifies, func(x *inotify) bool { return x == n })
}

func (n *inotify) text() (s string) {
	for wd := n.last; wd > 0; wd-- {
		if w := n.watches[wd]; w != nil {
			s = fmt.Sprintf("inotify wd:%x ino:%x sdev:%x mask:%x ignored_mask:0\n", wd, w.ino.ino, newEncodeDev(fsKey(w.ino)), w.mask&(inAll|inExclUnlink|inOneshot)) + s
		}
	}
	return s
}

func (k *Kernel) sysInotifyInit(t *Thread, flags int) int64 {
	if flags&^(oCloexec|oNonblock) != 0 {
		return -EINVAL
	}
	mine := 0
	for _, n := range k.inotifies {
		if n.user == t.cred.UID {
			mine++
		}
	}
	if mine >= inMaxInstances {
		return -EMFILE
	}
	n := &inotify{user: t.cred.UID, watches: map[int]*inWatch{}}
	n.f = &openFile{k: k, kind: fileInotify, flags: oRDONLY | flags&oNonblock, in: n}
	fd := t.p.fds.install(n.f, flags&oCloexec != 0)
	if fd >= 0 {
		k.inotifies = append(k.inotifies, n)
	}
	return fd
}

func (k *Kernel) sysInotifyAddWatch(t *Thread, fd int, pathVA uint64, mask uint32) int64 {
	if mask&inEvery == 0 {
		return -EINVAL
	}
	e := t.p.fds.fd[fd]
	if e == nil {
		return -EBADF
	}
	if mask&inMaskAdd != 0 && mask&inMaskCreate != 0 || e.f.kind != fileInotify {
		return -EINVAL
	}
	n := e.f.in
	path, er := k.pathArg(t, pathVA)
	if er != 0 {
		return er
	}
	res, er := k.lookupLocked(t, lookupReq{dirfd: atFDCWD, path: path, follow: mask&inDontFollow == 0})
	if er != 0 {
		return er
	}
	i := res.ino
	if mask&inOnlydir != 0 && !i.isDir() {
		return -ENOTDIR
	}
	if !permitted(t.cred, i, mayRead, false) {
		return -EACCES
	}
	keep := mask & (inAll | inUnmount | inExclUnlink | inOneshot)
	for _, w := range i.watches {
		if w.in != n {
			continue
		}
		if mask&inMaskCreate != 0 {
			return -EEXIST
		}
		if mask&inMaskAdd != 0 {
			keep |= w.mask
		}
		w.mask = keep
		return int64(w.wd)
	}
	mine := 0
	for _, o := range k.inotifies {
		if o.user == n.user {
			mine += len(o.watches)
		}
	}
	if mine >= inMaxWatches {
		return -ENOSPC
	}
	n.last++
	w := &inWatch{in: n, ino: i, wd: n.last, mask: keep}
	if i.ver != nil || i.cg != nil {
		w.seen = map[*inode]uint64{}
		w.versions(func(i *inode, _ string, v uint64) { w.seen[i] = v })
		n.generate++
	}
	n.watches[w.wd] = w
	i.watches = append(i.watches, w)
	k.watching++
	return int64(w.wd)
}

func (k *Kernel) sysInotifyRmWatch(t *Thread, fd, wd int) int64 {
	e := t.p.fds.fd[fd]
	if e == nil {
		return -EBADF
	}
	if e.f.kind != fileInotify {
		return -EINVAL
	}
	w := e.f.in.watches[wd]
	if w == nil {
		return -EINVAL
	}
	w.drop()
	return 0
}

func (k *Kernel) inotifyRead(t *Thread, f *openFile, buf, n uint64) int64 {
	in := f.in
	for in.settle(); len(in.q) == 0; in.settle() {
		if f.flags&oNonblock != 0 {
			return -EAGAIN
		}
		if woken, _ := k.blockLocked(t, k.fdChange, -1); !woken {
			return k.restartOrEINTR(t, true)
		}
	}
	var b []byte
	got := 0
	for ; got < len(in.q) && uint64(len(b)+in.q[got].size()) <= n; got++ {
		e := &in.q[got]
		at := len(b)
		b = append(b, make([]byte, e.size())...)
		put32(b[at:], uint32(int32(e.wd)))
		put32(b[at+4:], e.mask)
		put32(b[at+8:], e.cookie)
		put32(b[at+12:], uint32(e.size()-16))
		copy(b[at+16:], e.name)
	}
	if got == 0 {
		return -EINVAL
	}
	if k.copyOutLocked(t.p, buf, b) != nil {
		return -EFAULT
	}
	in.q = in.q[got:]
	return int64(len(b))
}

// moved: src is called name in dir now; dst, which was called so, is not.
func (k *Kernel) moved(from *inode, was string, dir *inode, name string, src, dst *inode) {
	if k.watching == 0 {
		return
	}
	k.inCookie++
	mask := uint32(0)
	if src.isDir() {
		mask = inIsdir
	}
	k.tell(from, inMovedFrom|mask, was, k.inCookie, false)
	k.tell(dir, inMovedTo|mask, name, k.inCookie, false)
	if dst != nil {
		k.tell(dst, inAttrib|uint32(b2i(dst.isDir()))*inIsdir, "", 0, false)
	}
	k.tell(src, inMoveSelf|mask, "", 0, false)
}
