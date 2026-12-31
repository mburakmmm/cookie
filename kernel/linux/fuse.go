package linux

import (
	"bytes"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

// FUSE: a file system that a program serves (linux/fuse.h, protocol 7.41).
// The program opens /dev/fuse, mounts with that file, reads requests from it
// and writes the answers.
//
// Looking at a name may mean asking the program, and everything here works
// with k.mu held. So a lookup never waits in the middle: ask unwinds the
// system call, which waits outside and then begins again, with the answers
// it has got so far (replay). What changes something is sent once, at a
// place where no other lookup follows, and waits there (call).
//
// Not there: writeback caching (each write goes to the program), extended
// attributes, POSIX locks and ioctls served by the program (locks are kept
// here, as Linux does without FUSE_POSIX_LOCKS), READDIRPLUS, splice,
// passthrough, writable shared mappings (ENODEV, as Linux with
// FOPEN_DIRECT_IO).

const (
	fuseMinor = 229 // of the misc devices

	fuseLookup, fuseForget, fuseGetattr, fuseSetattr, fuseReadlink = 1, 2, 3, 4, 5
	fuseSymlink, fuseMknod, fuseMkdir, fuseUnlink, fuseRmdir       = 6, 8, 9, 10, 11
	fuseRename, fuseLink, fuseOpen, fuseRead, fuseWrite            = 12, 13, 14, 15, 16
	fuseStatfs, fuseRelease, fuseFsync, fuseFlush, fuseInit        = 17, 18, 20, 25, 26
	fuseOpendir, fuseReaddir, fuseReleasedir, fuseFsyncdir         = 27, 28, 29, 30
	fuseAccess, fuseCreate, fuseInterrupt, fuseDestroy             = 34, 35, 36, 38
	fuseFallocate, fuseRename2                                     = 43, 45

	fattrMode, fattrUID, fattrGID, fattrSize, fattrAtime, fattrMtime = 1, 2, 4, 8, 16, 32
	fattrFh, fattrAtimeNow, fattrMtimeNow, fattrCtime                = 64, 128, 256, 1024

	fuseAtomicTrunc, fuseBigWrites, fuseDontMask = 1 << 3, 1 << 5, 1 << 6
	fuseNoOpen, fuseMaxPages, fuseNoOpendir      = 1 << 17, 1 << 22, 1 << 24
	fuseOffered                                  = 1<<0 | fuseAtomicTrunc | fuseBigWrites | fuseDontMask | 1<<12 | fuseNoOpen | 1<<18 | fuseMaxPages | fuseNoOpendir
	fuseMagic                                    = 0x65735546
	fuseMinRead                                  = 8192
	fuseNodesMax                                 = 4096 // known names before old ones are let go
	fuseMapMax                                   = 256 << 20
	ECONNABORTED                                 = 103
)

// fuseConn is one such file system and its line to the program.
type fuseConn struct {
	k          *Kernel
	typ        string // "fuse" or "fuse.NAME"
	dev        uint32
	devs       []*fuseDev
	uid, gid   uint32
	ns         *userNS // who mounted it: the program counts users so
	allowOther bool
	defPerm    bool
	showRead   bool
	maxRead    uint32
	blksize    uint32

	inited    bool
	dead      bool // the program or the mount is gone
	unmounted bool
	minor     uint32
	flags     uint32
	maxWrite  uint32
	noOpen, noOpendir, noAccess, noFlush, noFsync,
	noFsyncdir, noCreate, noRename2, noFallocate, noStatfs bool

	open  int // files and directories
	last  uint64
	queue []*fuseReq
	sent  map[uint64]*fuseReq
	hold  []*fuseReq // until the program has said hello
	nodes map[uint64]*inode
	root  *inode
}

// fuseReq is one request. Its fields are guarded by k.mu.
type fuseReq struct {
	c      *fuseConn
	unique uint64
	op     uint32
	node   uint64
	body   []byte
	cred   [3]uint32 // uid, gid, pid
	quiet  bool      // no answer comes
	want   bool      // somebody waits
	taken  bool      // the program has it
	told   bool      // that nobody is interested any more
	hurt   bool      // a signal came before the program had it: told when it has
	ans    []byte
	err    int64 // 0 or -errno
	done   chan struct{}
	used   bool // a lookup: its reference is counted
	after  func()
}

// fuseNode is the part of an inode that belongs to the program.
type fuseNode struct {
	c       *fuseConn
	id      uint64
	refs    uint64 // that the program has given (FORGET)
	size    int64
	blocks  uint64
	blksize uint32
	fresh   time.Time            // until then the attributes hold
	names   map[string]time.Time // of a directory: until when each name holds
	links   int                  // how many names it has here
	filled  bool                 // inode.data has the content, for mappings and to run it
	snapOf  time.Time
}

// fuseFile is an open file of the program.
type fuseFile struct {
	fh    uint64
	flags uint32
	open  bool
	isDir bool
	list  []byte // what a READDIR gave and has not been handed out
}

// fuseMiss unwinds a system call that has to wait for r (nil: that has to be
// done where waiting is allowed).
type fuseMiss struct{ r *fuseReq }

func (c *fuseConn) send(r *fuseReq) {
	c.last += 2
	r.unique = c.last
	if !c.inited && r.op != fuseInit {
		c.hold = append(c.hold, r)
		return
	}
	c.queue = append(c.queue, r)
	c.k.anyChangedLocked()
}

func (c *fuseConn) post(op uint32, node uint64, body []byte) {
	if c.dead {
		return
	}
	c.send(&fuseReq{c: c, op: op, node: node, body: body, quiet: op == fuseForget || op == fuseInterrupt, done: make(chan struct{})})
}

// tell says to the program that a signal came to who waits for r.
func (r *fuseReq) tell() {
	r.told = true
	b := make([]byte, 8)
	put64(b, r.unique)
	r.c.post(fuseInterrupt, 0, b)
}

func (r *fuseReq) finish(err int64, ans []byte) {
	r.err, r.ans = err, ans
	close(r.done)
	if r.after != nil {
		r.after()
	}
}

func (k *Kernel) fuseNew(t *Thread, c *fuseConn, op uint32, node uint64, body []byte) *fuseReq {
	r := &fuseReq{c: c, op: op, node: node, body: body, done: make(chan struct{})}
	r.cred = [3]uint32{t.cred.FSUID, t.cred.FSGID, uint32(t.p.pid)}
	return r
}

// ask is a question that changes nothing. The answer is there, or the system
// call begins again when it is.
func (k *Kernel) ask(t *Thread, c *fuseConn, op uint32, node uint64, body []byte) *fuseReq {
	if t.fz.sent { // too late to begin again
		return k.call(t, c, op, node, body)
	}
	for _, r := range t.fz.got {
		if r.c == c && r.op == op && r.node == node && bytes.Equal(r.body, body) {
			return r
		}
	}
	if t.fz.prompt {
		panic(fuseMiss{})
	}
	r := k.fuseNew(t, c, op, node, body)
	if c.dead {
		r.err = -ENOTCONN
		return r
	}
	c.send(r)
	panic(fuseMiss{r})
}

// call sends what may change something and waits here for the answer.
func (k *Kernel) call(t *Thread, c *fuseConn, op uint32, node uint64, body []byte) *fuseReq {
	if t.fz.prompt {
		panic(fuseMiss{})
	}
	r := k.fuseNew(t, c, op, node, body)
	if c.dead {
		r.err = -ENOTCONN
		return r
	}
	t.fz.sent, t.fz.got = true, nil // (what was heard before may be so no longer)
	c.send(r)
	k.fuseWait(t, r)
	k.fuseT = t // others have looked up names meanwhile
	return r
}

// fuseWait waits for the answer to r. At a signal the program is told
// (FUSE_INTERRUPT), as soon as it has the request; what it answers counts. A
// request that it has not taken yet is given up at a signal that ends the
// process; for one that it has only the end itself does not wait.
func (k *Kernel) fuseWait(t *Thread, r *fuseReq) {
	r.want = true
	t.asleep = true
	defer func() { t.asleep = false }()
	for {
		select {
		case <-r.done:
			return
		default:
		}
		if t.p.exiting || t.exit || !r.taken && k.deadlyPendingLocked(t) {
			if !r.taken {
				same := func(q *fuseReq) bool { return q == r }
				r.c.queue = slices.DeleteFunc(r.c.queue, same)
				r.c.hold = slices.DeleteFunc(r.c.hold, same)
			}
			r.err, r.want = -EINTR, false
			return
		}
		if !r.told && k.signalPendingLocked(t) {
			if r.hurt = true; r.taken {
				r.tell()
			}
		}
		intr := t.intr
		k.mu.Unlock()
		select {
		case <-r.done:
		case <-intr:
		}
		k.mu.Lock()
		k.awake(t)
	}
}

// fuseState is what a system call has asked so far.
type fuseState struct {
	got    []*fuseReq
	sent   bool // something was changed: not to be begun again
	prompt bool // the dispatcher does it: no waiting (serveNow)
	redo   bool // and it would have had to
	now    time.Time
	err    int64 // of the last look at a name
}

// replayed runs f, the work of a system call, as often as answers are
// missing.
func (k *Kernel) replayed(t *Thread, f func()) (v int64, done bool) {
	if k.fuses == 0 {
		f()
		return 0, true
	}
	t.fz = fuseState{prompt: t.fz.prompt, now: time.Now()}
	defer func() { t.fz = fuseState{redo: t.fz.redo} }()
	for range 4096 {
		m, missed := k.tryOnce(t, f)
		if !missed {
			return 0, true
		}
		if m.r == nil {
			t.fz.redo = true
			return 0, true
		}
		k.fuseWait(t, m.r)
		if m.r.err == -EINTR && !m.r.taken {
			return k.restartOrEINTR(t, true), false
		}
		t.fz.got = append(t.fz.got, m.r)
	}
	return -EIO, false
}

func (k *Kernel) tryOnce(t *Thread, f func()) (m fuseMiss, missed bool) {
	defer func() {
		if x := recover(); x != nil {
			var ok bool
			if m, ok = x.(fuseMiss); !ok {
				panic(x)
			}
			missed = true
		}
	}()
	k.fuseT = t
	f()
	return
}

// ---------------------------------------------------------------------------
// The device
// ---------------------------------------------------------------------------

type fuseDev struct {
	k *Kernel
	f *openFile
	c *fuseConn // once it is mounted
}

func (d *fuseDev) seekable() bool { return false }

func (d *fuseDev) ready() uint32 {
	switch {
	case d.c == nil || d.c.dead:
		return epollErr
	case len(d.c.queue) > 0:
		return epollIn | epollOut
	}
	return epollOut
}

func (d *fuseDev) read(k *Kernel, t *Thread, f *openFile, buf, n uint64) int64 {
	b, e := d.get(k, t, f, int(min(n, 2<<20)))
	if e != 0 {
		return e
	}
	if k.copyOutLocked(t.p, buf, b) != nil {
		return -EFAULT
	}
	return int64(len(b))
}

func (d *fuseDev) get(k *Kernel, t *Thread, f *openFile, n int) ([]byte, int64) {
	if d.c == nil {
		return nil, -EPERM
	}
	c := d.c
	if n < fuseMinRead {
		return nil, -EINVAL
	}
	for {
		if ok, e := k.waitDev(t, f, func() bool { return c.dead || len(c.queue) > 0 }); !ok {
			return nil, e
		}
		if len(c.queue) == 0 {
			return nil, -ENODEV
		}
		r := c.queue[0]
		c.queue = c.queue[1:]
		b := make([]byte, 40+len(r.body))
		put32(b, uint32(len(b)))
		put32(b[4:], r.op)
		put64(b[8:], r.unique)
		put64(b[16:], r.node)
		put32(b[24:], t.cred.ns.show(r.cred[0], false))
		put32(b[28:], t.cred.ns.show(r.cred[1], true))
		put32(b[32:], r.cred[2])
		copy(b[40:], r.body)
		if len(b) > n {
			if r.quiet {
				continue
			}
			r.finish(-EIO, nil)
			continue
		}
		if r.taken = true; !r.quiet {
			if c.sent[r.unique] = r; r.hurt && !r.told {
				r.tell()
			}
		}
		return b, 0
	}
}

func (d *fuseDev) write(k *Kernel, t *Thread, f *openFile, buf, n uint64) int64 {
	if n > 2<<20 {
		return -EINVAL
	}
	b := make([]byte, n)
	if k.copyInLocked(t.p, buf, b) != nil {
		return -EFAULT
	}
	return d.put(k, b)
}

func (d *fuseDev) put(k *Kernel, b []byte) int64 {
	c := d.c
	if c == nil {
		return -EPERM
	}
	if len(b) < 16 || int(le32(b)) != len(b) {
		return -EINVAL
	}
	code, unique := int32(le32(b[4:])), le64(b[8:])
	if unique == 0 {
		return c.notify(code, b)
	}
	if c.dead {
		return -ENOENT
	}
	if unique&1 != 0 { // about an interrupt: that it comes too early, or is not known
		return int64(len(b))
	}
	r := c.sent[unique]
	if r == nil {
		return -ENOENT
	}
	if code > 0 || code <= -512 || code != 0 && len(b) != 16 {
		return -EINVAL
	}
	delete(c.sent, unique)
	ans := b[16:]
	if code == 0 && len(ans) < fuseLeast(r.op) {
		r.finish(-EIO, nil)
		return -EINVAL
	}
	if r.op == fuseInit {
		c.hello(int64(code), ans)
	}
	r.finish(int64(code), ans)
	return int64(len(b))
}

// fuseLeast is how long an answer has to be.
func fuseLeast(op uint32) int {
	switch op {
	case fuseLookup, fuseSymlink, fuseMknod, fuseMkdir, fuseLink:
		return 128
	case fuseGetattr, fuseSetattr:
		return 104
	case fuseOpen, fuseOpendir:
		return 16
	case fuseCreate:
		return 144
	case fuseWrite:
		return 8
	case fuseStatfs:
		return 48
	case fuseInit:
		return 8
	}
	return 0
}

// notify: the program says by itself that something is not so any more.
func (c *fuseConn) notify(code int32, b []byte) int64 {
	n, a := int64(len(b)), b[16:]
	switch code {
	case 1: // a poll that nobody has asked for
		return n
	case 2: // INVAL_INODE: ino, offset, length
		if len(a) != 24 {
			return -EINVAL
		}
		i := c.nodes[le64(a)]
		if i == nil {
			return -ENOENT
		}
		i.fz.fresh = time.Time{}
		return n
	case 3, 6: // INVAL_ENTRY: parent, namelen; DELETE: parent, child, namelen
		o := 8
		if code == 6 {
			o = 16
		}
		if len(a) < o+8 {
			return -EINVAL
		}
		l := int(le32(a[o:]))
		if l > nameMax {
			return -ENAMETOOLONG
		}
		if len(a) != o+8+l+1 {
			return -EINVAL
		}
		d := c.nodes[le64(a)]
		if d == nil || !d.isDir() {
			return -ENOENT
		}
		name := string(a[o+8 : o+8+l])
		v := d.ents[name]
		if v == nil || code == 6 && v.fz.id != le64(a[8:]) {
			return -ENOENT
		}
		d.fz.names[name] = time.Time{}
		if code == 6 {
			c.k.fuseGone(d, name, v)
		}
		return n
	}
	return -EINVAL
}

func (d *fuseDev) ioctl(k *Kernel, t *Thread, f *openFile, cmd uint32, arg uint64) int64 {
	if cmd != 0x8004e500 { // FUSE_DEV_IOC_CLONE
		return -ENOTTY
	}
	var b [4]byte
	if k.copyInLocked(t.p, arg, b[:]) != nil {
		return -EFAULT
	}
	e := t.p.fds.fd[int(int32(le32(b[:])))]
	if e == nil {
		return -EINVAL
	}
	o, ok := e.f.dev.(*fuseDev)
	if !ok || o.c == nil || d.c != nil {
		return -EINVAL
	}
	d.c = o.c
	d.c.devs = append(d.c.devs, d)
	return 0
}

func (d *fuseDev) closeFile(k *Kernel) {
	if c := d.c; c != nil {
		c.devs = slices.DeleteFunc(c.devs, func(x *fuseDev) bool { return x == d })
		if len(c.devs) == 0 {
			c.abort()
		}
	}
}

// abort ends the connection: who waits hears that it broke off, and nobody
// is served any more.
func (c *fuseConn) abort() {
	if c.dead {
		return
	}
	c.dead = true
	all := append(c.queue, c.hold...)
	for _, r := range c.sent {
		all = append(all, r)
	}
	c.queue, c.hold, c.sent = nil, nil, map[uint64]*fuseReq{}
	for _, r := range all {
		if !r.quiet {
			r.finish(-ECONNABORTED, nil)
		}
	}
	c.k.anyChangedLocked()
}

// hello: the answer to FUSE_INIT.
func (c *fuseConn) hello(e int64, a []byte) {
	if e != 0 || le32(a) != 7 {
		c.abort()
		return
	}
	c.minor, c.maxWrite = le32(a[4:]), 4096
	if len(a) >= 24 {
		c.flags = le32(a[12:]) & fuseOffered
		c.maxWrite = max(4096, le32(a[20:]))
	}
	pages := uint32(32)
	if c.flags&fuseMaxPages != 0 && len(a) >= 30 {
		pages = min(max(1, uint32(le16(a[28:]))), 256)
	}
	c.maxWrite = min(c.maxWrite, pages*pageSize)
	c.maxRead = min(c.maxRead, pages*pageSize)
	c.inited = true
	c.queue = append(c.queue, c.hold...)
	c.hold = nil
	c.k.anyChangedLocked()
}

// ---------------------------------------------------------------------------
// Mounting
// ---------------------------------------------------------------------------

func fuseType(s string) bool { return s == "fuse" || strings.HasPrefix(s, "fuse.") && len(s) > 5 }

type fuseOpts struct {
	fd                  int
	mode                uint32
	uid, gid            uint32
	hasFD, hasMode      bool
	hasUID, hasGID      bool
	allowOther, defPerm bool
	maxRead             uint32
}

func parseFuse(s string) (o fuseOpts, ok bool) {
	o.maxRead = 1 << 20
	for _, w := range strings.Split(s, ",") {
		key, v, _ := strings.Cut(w, "=")
		base := 10
		if key == "rootmode" {
			base = 8
		}
		n, err := strconv.ParseUint(v, base, 32)
		switch key {
		case "":
			continue
		case "source", "subtype":
			continue
		case "fd":
			o.fd, o.hasFD = int(n), true
		case "rootmode":
			if o.mode, o.hasMode = uint32(n), true; o.mode&sIFMT == 0 || o.mode>>16 != 0 {
				return o, false
			}
		case "user_id":
			o.uid, o.hasUID = uint32(n), true
		case "group_id":
			o.gid, o.hasGID = uint32(n), true
		case "max_read":
			o.maxRead = max(4096, uint32(n))
		case "allow_other", "default_permissions":
			if v != "" {
				return o, false
			}
			o.allowOther, o.defPerm, err = o.allowOther || key == "allow_other", o.defPerm || key != "allow_other", nil
		default:
			return o, false
		}
		if err != nil {
			return o, false
		}
	}
	return o, true
}

func (k *Kernel) mountFuse(t *Thread, typ, opts string) (*inode, int64) {
	o, ok := parseFuse(opts)
	if !ok || !o.hasFD || !o.hasMode || !o.hasUID || !o.hasGID {
		return nil, -EINVAL
	}
	e := t.p.fds.fd[o.fd]
	if e == nil {
		return nil, -EINVAL
	}
	d, isDev := e.f.dev.(*fuseDev)
	uid, gid := t.cred.ns.out(o.uid, false), t.cred.ns.out(o.gid, true)
	if isDev && d.c != nil && !d.c.unmounted && d.c.ns == t.cred.ns {
		return d.c.root, 0 // the same file system in one more place
	}
	if !isDev || d.c != nil || uid == noID || gid == noID || o.mode&sIFMT != sIFDIR {
		return nil, -EINVAL
	}
	k.lastTmpfs++
	c := &fuseConn{k: k, typ: typ, dev: anonDev(k.lastTmpfs), devs: []*fuseDev{d}, uid: uid, gid: gid, ns: t.cred.ns,
		allowOther: o.allowOther, defPerm: o.defPerm, showRead: o.maxRead != ^uint32(0), maxRead: o.maxRead, sent: map[uint64]*fuseReq{}, nodes: map[uint64]*inode{}}
	i := k.fs.newInode(o.mode, uid, gid)
	i.ino, i.parent = 1, i
	i.atime, i.mtime, i.ctime = time.Unix(0, 0), time.Unix(0, 0), time.Unix(0, 0)
	i.fz = &fuseNode{c: c, id: 1, refs: 1, names: map[string]time.Time{}}
	c.root, c.nodes[1], d.c = i, i, c
	k.fuses++
	b := make([]byte, 64)
	put32(b, 7)
	put32(b[4:], 41)
	put32(b[8:], 128<<10)
	put32(b[12:], fuseOffered)
	c.post(fuseInit, 0, b)
	return i, 0
}

func (c *fuseConn) text() string {
	s := fmt.Sprintf(",user_id=%d,group_id=%d", c.ns.show(c.uid, false), c.ns.show(c.gid, true))
	if c.defPerm {
		s += ",default_permissions"
	}
	if c.allowOther {
		s += ",allow_other"
	}
	if c.showRead {
		s += fmt.Sprintf(",max_read=%d", c.maxRead)
	}
	return s
}

// fuseUnmounted: no mount shows the file system any more.
func (k *Kernel) fuseUnmounted(root *inode) {
	c := root.fz.c
	if c.unmounted || c.open > 0 || slices.ContainsFunc(k.mounts, func(m *mount) bool { return m.root.fz != nil && m.root.fz.c == c }) {
		return
	}
	c.unmounted = true
	k.fuses--
	c.abort()
}

// ---------------------------------------------------------------------------
// Names and attributes
// ---------------------------------------------------------------------------

func fuseUntil(now time.Time, sec uint64, nsec uint32) time.Time {
	if sec > 1<<31 {
		sec = 1 << 31
	}
	return now.Add(time.Duration(sec)*time.Second + time.Duration(min(nsec, 999999999)))
}

func fuseName(s string) []byte { return append([]byte(s), 0) }

// attrs takes over a struct fuse_attr.
func (i *inode) fuseAttrs(a []byte, until time.Time) bool {
	z := i.fz
	mode := le32(a[60:])
	if mode&sIFMT != i.mode&sIFMT {
		return false
	}
	i.ino, i.mode, i.nlink = le64(a), mode&(sIFMT|07777), le32(a[64:])
	z.size, z.blocks, z.blksize = int64(le64(a[8:])), le64(a[16:]), le32(a[80:])
	i.atime = time.Unix(int64(le64(a[24:])), int64(le32(a[48:])))
	i.mtime = time.Unix(int64(le64(a[32:])), int64(le32(a[52:])))
	i.ctime = time.Unix(int64(le64(a[40:])), int64(le32(a[56:])))
	i.uid, i.gid = z.c.owner(le32(a[68:]), false), z.c.owner(le32(a[72:]), true)
	d := le32(a[76:])
	i.rdev = (d>>8&0xfff)<<8 | d&0xff
	z.fresh = until
	return true
}

// owner: who the program means, as the users of its name space are numbered.
func (c *fuseConn) owner(id uint32, group bool) uint32 {
	return c.ns.out(id, group)
}

// entry takes over a struct fuse_entry_out: the inode of name in d.
func (k *Kernel) fuseEntry(d *inode, name string, r *fuseReq, now time.Time) (*inode, int64) {
	a, c := r.ans, d.fz.c
	id := le64(a)
	if id == 0 {
		k.fuseGone(d, name, d.ents[name])
		return nil, -ENOENT
	}
	mode := le32(a[40+60:])
	switch mode & sIFMT {
	case sIFREG, sIFDIR, sIFLNK, sIFCHR, sIFBLK, sIFIFO, sIFSOCK:
	default:
		return nil, -EIO
	}
	i := c.nodes[id]
	if id == 1 || i != nil && i.mode&sIFMT != mode&sIFMT {
		return nil, -EIO
	}
	if i == nil {
		i = k.fs.newInode(mode, 0, 0)
		i.fz = &fuseNode{c: c, id: id}
		if i.isDir() {
			i.fz.names = map[string]time.Time{}
		}
		c.nodes[id] = i
	}
	if !r.used {
		r.used = true
		i.fz.refs++
	}
	i.fuseAttrs(a[40:], fuseUntil(now, le64(a[24:]), le32(a[36:])))
	if old := d.ents[name]; old != i {
		if old != nil {
			k.fuseGone(d, name, old)
		}
		d.ents[name] = i
		i.fz.links++
		dirAppend(d, name)
	}
	if i.isDir() {
		i.parent = d
	}
	i.unlinked = false
	d.fz.names[name] = fuseUntil(now, le64(a[16:]), le32(a[32:]))
	return i, 0
}

// fuseGone takes name, which was v, out of d.
func (k *Kernel) fuseGone(d *inode, name string, v *inode) {
	delete(d.fz.names, name)
	if v == nil || d.ents[name] != v {
		return
	}
	delete(d.ents, name)
	v.fz.links--
	delete(d.seq, name)
	if n := slices.Index(d.order, name); n >= 0 {
		d.order = slices.Delete(d.order, n, n+1)
	}
	k.fuseLetGo(v)
}

// fuseLetGo tells the program that v is not known here any more, if it is so.
func (k *Kernel) fuseLetGo(v *inode) {
	z := v.fz
	if z.id == 1 || z.c.nodes[z.id] != v || k.fuseUsed(v) {
		return
	}
	delete(z.c.nodes, z.id)
	b := make([]byte, 8)
	put64(b, z.refs)
	z.c.post(fuseForget, z.id, b)
}

// fuseUsed: v has a name here, is open, mapped, or somebody's place.
func (k *Kernel) fuseUsed(v *inode) bool {
	if v.fz.links > 0 || v.openCount > 0 || len(v.ents) > 0 || v.watches != nil {
		return true
	}
	for _, m := range k.mounts {
		if m.root == v || m.point == v {
			return true
		}
	}
	for _, p := range k.procs {
		if p.exe == v || p.fsState != nil && (p.cwd == v || p.root == v) {
			return true
		}
		for _, t := range p.threads {
			if t.fs != nil && (t.fs.cwd == v || t.fs.root == v) {
				return true
			}
		}
		for _, e := range p.fds.fd {
			if e.f.ino == v {
				return true
			}
		}
	}
	return v.data != nil && k.inodeMapped(v)
}

// fuseSweep lets go of names that hold no longer when there are many.
func (k *Kernel) fuseSweep(c *fuseConn, now time.Time) {
	if len(c.nodes) < fuseNodesMax {
		return
	}
	for _, d := range slices.Collect(maps.Values(c.nodes)) {
		if !d.isDir() {
			continue
		}
		for _, name := range slices.Clone(d.order) {
			v := d.ents[name]
			if v == nil || now.Before(d.fz.names[name]) || v.openCount > 0 || len(v.ents) > 0 || k.mountedOn(v) {
				continue
			}
			k.fuseGone(d, name, v)
		}
	}
}

func (k *Kernel) mountedOn(v *inode) bool {
	return slices.ContainsFunc(k.mounts, func(m *mount) bool { return m.point == v })
}

// fuseChild is child for a directory of the program.
func (k *Kernel) fuseChild(d *inode, name string) *inode {
	if k.fuseT == nil {
		return nil
	}
	i, e := k.fuseLook(k.fuseT, d, name)
	k.fuseT.fz.err = e
	return i
}

func (k *Kernel) fuseLook(t *Thread, d *inode, name string) (*inode, int64) {
	z := d.fz
	if u, ok := z.names[name]; ok && t.fz.now.Before(u) && d.ents[name] != nil {
		return d.ents[name], 0
	}
	if len(t.fz.got) == 0 && !t.fz.sent {
		k.fuseSweep(z.c, t.fz.now)
	}
	r := k.ask(t, z.c, fuseLookup, z.id, fuseName(name))
	if r.err != 0 {
		if r.err == -ENOENT {
			k.fuseGone(d, name, d.ents[name])
		}
		return nil, r.err
	}
	return k.fuseEntry(d, name, r, t.fz.now)
}

// fuseFresh makes the attributes of i hold.
func (k *Kernel) fuseFresh(t *Thread, i *inode) int64 {
	if i.fz == nil {
		return 0
	}
	z := i.fz
	if !z.c.may(t.cred, false) {
		return -EACCES
	}
	now := t.fz.now
	if now.Before(z.fresh) {
		return 0
	}
	r := k.ask(t, z.c, fuseGetattr, z.id, make([]byte, 16))
	if r.err != 0 {
		return r.err
	}
	if !i.fuseAttrs(r.ans[16:], fuseUntil(now, le64(r.ans), le32(r.ans[8:]))) {
		return -EIO
	}
	return 0
}

// may: only who mounted it sees it, unless it is for all: a program could
// hold up others, or look at what they do.
func (c *fuseConn) may(q Cred, real bool) bool {
	if c.allowOther {
		return c.ns == nil || q.ns != nil && q.ns.under(c.ns)
	}
	return q.EUID == c.uid && q.SUID == c.uid && q.UID == c.uid && q.EGID == c.gid && q.SGID == c.gid && q.GID == c.gid
}

// lax: the program decides who may do what with i, not the modes.
func (i *inode) lax() bool { return i.fz != nil && !i.fz.c.defPerm }

// fuseAccessOK is access(2): the program decides, unless the modes do.
func (k *Kernel) fuseAccessOK(t *Thread, i *inode, mode int) int64 {
	c := i.fz.c
	if !c.may(t.cred, true) {
		return -EACCES
	}
	if c.defPerm || c.noAccess || mode == 0 {
		return 0
	}
	b := make([]byte, 8)
	put32(b, uint32(mode))
	r := k.ask(t, c, fuseAccess, i.fz.id, b)
	if r.err == -ENOSYS {
		c.noAccess = true
		return 0
	}
	return r.err
}

func (k *Kernel) fuseReadlink(l *inode) (string, int64) {
	t := k.fuseT
	if t == nil {
		return "", -EIO
	}
	r := k.ask(t, l.fz.c, fuseReadlink, l.fz.id, nil)
	return string(r.ans), r.err
}

// ---------------------------------------------------------------------------
// Changes
// ---------------------------------------------------------------------------

// fuseMake sends one of the requests that make something in d.
func (k *Kernel) fuseMake(t *Thread, d *inode, name string, op uint32, body []byte) (*inode, *fuseReq) {
	r := k.call(t, d.fz.c, op, d.fz.id, body)
	if r.err != 0 {
		return nil, r
	}
	i, e := k.fuseEntry(d, name, r, time.Now())
	r.err = e
	d.fz.fresh = time.Time{}
	return i, r
}

// fuseCreateNode is mknod and mkdir; mode has the umask taken off already.
func (k *Kernel) fuseCreateNode(t *Thread, d *inode, name string, mode, rdev uint32) (*inode, int64) {
	var b []byte
	op := uint32(fuseMknod)
	if mode&sIFMT == sIFDIR {
		op, b = fuseMkdir, make([]byte, 8)
		put32(b, mode&07777)
		put32(b[4:], uint32(t.fsys().umask))
	} else {
		b = make([]byte, 16)
		put32(b, mode)
		put32(b[4:], newEncodeDev(rdev))
		put32(b[8:], uint32(t.fsys().umask))
	}
	i, r := k.fuseMake(t, d, name, op, append(b, fuseName(name)...))
	return i, r.err
}

// fuseCreateOpen is open with O_CREAT of a name that is not there.
func (k *Kernel) fuseCreateOpen(t *Thread, d *inode, name string, mode uint32, flags int) (*inode, *fuseFile, int64) {
	c := d.fz.c
	if !c.noCreate {
		b := make([]byte, 16)
		put32(b, uint32(flags&^(oNoctty|oCloexec)))
		put32(b[4:], mode)
		put32(b[8:], uint32(t.fsys().umask))
		i, r := k.fuseMake(t, d, name, fuseCreate, append(b, fuseName(name)...))
		if r.err != -ENOSYS {
			if r.err != 0 {
				return nil, nil, r.err
			}
			if !i.isReg() {
				return nil, nil, -EIO
			}
			c.open++
			return i, &fuseFile{fh: le64(r.ans[128:]), flags: le32(r.ans[136:]), open: true}, 0
		}
		c.noCreate = true
	}
	i, e := k.fuseCreateNode(t, d, name, mode, 0)
	return i, nil, e
}

// fuseSetattr changes what valid names in b, a struct fuse_setattr_in.
func (k *Kernel) fuseSetattr(t *Thread, i *inode, valid uint32, b []byte) int64 {
	put32(b, valid)
	r := k.call(t, i.fz.c, fuseSetattr, i.fz.id, b)
	if r.err != 0 {
		return r.err
	}
	if !i.fuseAttrs(r.ans[16:], fuseUntil(time.Now(), le64(r.ans), le32(r.ans[8:]))) {
		return -EIO
	}
	if valid&fattrSize != 0 {
		i.fuseStale()
	}
	return 0
}

func (k *Kernel) fuseSetSize(t *Thread, i *inode, size int64) int64 {
	b := make([]byte, 88)
	put64(b[16:], uint64(size))
	return k.fuseSetattr(t, i, fattrSize, b)
}

func (k *Kernel) fuseUnlink(t *Thread, d *inode, name string, v *inode, rmdir bool) int64 {
	op := uint32(fuseUnlink)
	if rmdir {
		op = fuseRmdir
	}
	if r := k.call(t, d.fz.c, op, d.fz.id, fuseName(name)); r.err != 0 {
		return r.err
	}
	d.fz.fresh, v.fz.fresh = time.Time{}, time.Time{}
	if v.isDir() {
		v.unlinked, v.nlink = true, 0
	}
	dentsMoved(v, d, name, nil, "")
	k.fuseGone(d, name, v)
	k.dirEvent(d, v, name, inDelete)
	return 0
}

func (k *Kernel) fuseRename(t *Thread, od *inode, on string, nd *inode, nn string, src, dst *inode, flags int) int64 {
	c := od.fz.c
	b := make([]byte, 8)
	put64(b, nd.fz.id)
	op := uint32(fuseRename)
	if flags != 0 {
		if c.noRename2 {
			return -EINVAL
		}
		op, b = fuseRename2, append(b, byte(flags), 0, 0, 0, 0, 0, 0, 0)
	}
	b = append(append(b, fuseName(on)...), fuseName(nn)...)
	r := k.call(t, c, op, od.fz.id, b)
	if r.err == -ENOSYS && flags != 0 {
		c.noRename2 = true
		return -EINVAL
	}
	if r.err != 0 {
		return r.err
	}
	od.fz.fresh, nd.fz.fresh, src.fz.fresh = time.Time{}, time.Time{}, time.Time{}
	set := func(d *inode, name string, v *inode) {
		if o := d.ents[name]; o != nil {
			o.fz.links--
		} else {
			dirAppend(d, name)
		}
		d.ents[name] = v
		v.fz.links++
		d.fz.names[name] = time.Time{} // (asked for the next time)
		if v.isDir() {
			v.parent = d
		}
	}
	if flags&renameExchange != 0 && dst != nil {
		set(od, on, dst)
		set(nd, nn, src)
		dst.fz.fresh = time.Time{}
		dentsMoved(src, od, on, nd, nn)
		dentsMoved(dst, nd, nn, od, on)
		k.moved(od, on, nd, nn, src, nil)
		k.moved(nd, nn, od, on, dst, nil)
		return 0
	}
	set(nd, nn, src)
	k.fuseGone(od, on, src)
	if dst != nil && dst != src {
		dst.fz.fresh = time.Time{}
		if dst.isDir() {
			dst.unlinked, dst.nlink = true, 0
		}
		dentsMoved(dst, nd, nn, nil, "")
		k.fuseLetGo(dst)
	}
	dentsMoved(src, od, on, nd, nn)
	k.moved(od, on, nd, nn, src, dst)
	return 0
}

// ---------------------------------------------------------------------------
// Open files
// ---------------------------------------------------------------------------

func (k *Kernel) fuseOpenFile(t *Thread, f *openFile, flags int) int64 {
	i := f.ino
	c, dir := i.fz.c, i.isDir()
	op, skip := uint32(fuseOpen), &c.noOpen
	if dir {
		op, skip = fuseOpendir, &c.noOpendir
	}
	if t.fz.prompt && !*skip {
		panic(fuseMiss{})
	}
	f.fz = &fuseFile{isDir: dir}
	c.open++
	if *skip {
		return 0
	}
	b := make([]byte, 8)
	fl := flags &^ (oCreat | oExcl | oNoctty)
	if c.flags&fuseAtomicTrunc == 0 {
		fl &^= oTrunc
	}
	put32(b, uint32(fl))
	r := k.call(t, c, op, i.fz.id, b)
	if r.err != 0 {
		defer func() {
			if !*skip {
				f.fz = nil
				c.open--
			}
		}()
	}
	if r.err == -ENOSYS && (!dir && c.flags&fuseNoOpen != 0 || dir && c.flags&fuseNoOpendir != 0) {
		*skip = true
		return 0
	}
	if r.err != 0 {
		return r.err
	}
	f.fz.fh, f.fz.flags, f.fz.open = le64(r.ans), le32(r.ans[8:]), true
	return 0
}

// fuseStale: the copy of the content is not taken for a new mapping.
func (i *inode) fuseStale() { i.fz.filled = false }

// fuseFlush is what each close(2) sends.
func (k *Kernel) fuseFlush(t *Thread, f *openFile) int64 {
	c := f.ino.fz.c
	if f.fz.isDir || c.noFlush || f.pathOnly {
		return 0
	}
	b := make([]byte, 24)
	put64(b, f.fz.fh)
	r := k.call(t, c, fuseFlush, f.ino.fz.id, b)
	if r.err == -ENOSYS {
		c.noFlush = true
		return 0
	}
	return r.err
}

// fuseReleased: the last use of the open file is over. Nobody waits.
func (f *openFile) fuseReleased() {
	i, z := f.ino, f.fz
	c := i.fz.c
	f.fz = nil
	if z.open {
		op := uint32(fuseRelease)
		if z.isDir {
			op = fuseReleasedir
		}
		b := make([]byte, 24)
		put64(b, z.fh)
		put32(b[8:], uint32(f.flags))
		i.fz.c.post(op, i.fz.id, b)
	}
	if i.openCount == 0 && !f.k.inodeMapped(i) {
		i.fuseStale()
		i.data = nil
	}
	k := f.k
	if c.open--; c.open == 0 {
		k.fuseUnmounted(i)
	}
	k.fuseLetGo(i)
}

// fuseReadAt reads up to n bytes at off, in as many requests as it takes.
func (k *Kernel) fuseReadAt(t *Thread, i *inode, fh uint64, flags int, off, n int64) ([]byte, int64) {
	c := i.fz.c
	var out []byte
	for n > 0 {
		m := min(n, int64(c.maxRead))
		b := make([]byte, 40)
		put64(b, fh)
		put64(b[8:], uint64(off))
		put32(b[16:], uint32(m))
		put32(b[32:], uint32(flags))
		r := k.call(t, c, fuseRead, i.fz.id, b)
		if r.err != 0 {
			if len(out) > 0 {
				break
			}
			return nil, r.err
		}
		got := r.ans[:min(int64(len(r.ans)), m)]
		out, off, n = append(out, got...), off+int64(len(got)), n-int64(len(got))
		if int64(len(got)) < m {
			break
		}
	}
	return out, 0
}

func (k *Kernel) fuseFileRead(t *Thread, f *openFile, off int64, buf, n uint64) int64 {
	if f.ino.isDir() {
		return -EISDIR
	}
	if off < 0 {
		return -EINVAL
	}
	f.refs++
	defer f.release()
	b, e := k.fuseReadAt(t, f.ino, f.fz.fh, f.flags, off, int64(min(n, 1<<20)))
	if e != 0 {
		return e
	}
	f.ino.fz.fresh = time.Time{} // (its time of access)
	if k.copyOutLocked(t.p, buf, b) != nil {
		return -EFAULT
	}
	return int64(len(b))
}

func (k *Kernel) fuseFileWrite(t *Thread, f *openFile, off int64, n uint64, fill func(at uint64, b []byte) bool) int64 {
	i := f.ino
	c := i.fz.c
	if off < 0 || n > ioMax {
		return -EINVAL
	}
	if n == 0 {
		return 0
	}
	n, e := k.fsizeCheck(t, off, n)
	if e != 0 {
		return e
	}
	f.refs++
	defer f.release()
	done := int64(0)
	for uint64(done) < n {
		m := min(int64(n)-done, int64(c.maxWrite))
		b := make([]byte, 40+m)
		if !fill(uint64(done), b[40:]) {
			e = -EFAULT
			break
		}
		put64(b, f.fz.fh)
		put64(b[8:], uint64(off+done))
		put32(b[16:], uint32(m))
		put32(b[32:], uint32(f.flags))
		r := k.call(t, c, fuseWrite, i.fz.id, b)
		if e = r.err; e != 0 {
			break
		}
		w := int64(le32(r.ans))
		if w > m {
			e = -EIO
			break
		}
		if done += w; w < m {
			break
		}
	}
	if done == 0 {
		return e
	}
	i.fz.size = max(i.fz.size, off+done)
	i.fz.fresh = time.Time{}
	i.fuseStale()
	return done
}

// fuseFill gets the whole content of i, for a mapping or to run it: faults
// cannot wait for the program.
func (k *Kernel) fuseFill(t *Thread, i *inode, f *openFile) int64 {
	z := i.fz
	if e := k.fuseFresh(t, i); e != 0 {
		return e
	}
	if z.filled && z.snapOf.Equal(i.mtime) && int64(len(i.data)) == z.size {
		return 0
	}
	if z.size > fuseMapMax {
		return -ENOMEM
	}
	fz := &fuseFile{}
	if f != nil {
		fz = f.fz
	} else {
		o := &openFile{k: k, ino: i, flags: oRDONLY}
		if e := k.fuseOpenFile(t, o, oRDONLY); e != 0 {
			return e
		}
		fz = o.fz
		defer func() {
			i.openCount++ // (it keeps what was read)
			o.fuseReleased()
			i.openCount--
		}()
	}
	b, e := k.fuseReadAt(t, i, fz.fh, oRDONLY, 0, z.size)
	if e != 0 {
		return e
	}
	i.data, z.filled, z.snapOf, z.size = b, true, i.mtime, int64(len(b))
	return 0
}

// fuseList is getdents.
func (k *Kernel) fuseList(t *Thread, f *openFile, buf, n uint64, old bool) int64 {
	i := f.ino
	f.refs++
	defer f.release()
	b := make([]byte, 40)
	put64(b, f.fz.fh)
	put64(b[8:], uint64(f.dpos))
	put32(b[16:], uint32(max(min(n, uint64(i.fz.c.maxRead), 32<<10), pageSize)))
	r := k.call(t, i.fz.c, fuseReaddir, i.fz.id, b)
	if r.err != 0 {
		return r.err
	}
	var out []byte
	pos := f.dpos
	for a := r.ans; len(a) >= 24; {
		l := int(le32(a[16:]))
		size := (24 + l + 7) &^ 7
		if l == 0 || l > nameMax || len(a) < 24+l || bytes.IndexByte(a[24:24+l], '/') >= 0 {
			return -EIO
		}
		reclen := (19 + l + 1 + 7) &^ 7
		if uint64(len(out)+reclen) > n {
			if len(out) == 0 {
				return -EINVAL
			}
			break
		}
		rec := make([]byte, reclen)
		copy(rec, a[:16]) // ino, off
		rec[16], rec[17] = byte(reclen), byte(reclen>>8)
		if typ := byte(le32(a[20:])); old {
			rec[reclen-1] = typ
			copy(rec[18:], a[24:24+l])
		} else {
			rec[18] = typ
			copy(rec[19:], a[24:24+l])
		}
		pos = int(le64(a[8:]))
		out = append(out, rec...)
		a = a[min(size, len(a)):]
	}
	if len(out) > 0 && k.copyOutLocked(t.p, buf, out) != nil {
		return -EFAULT
	}
	f.dpos = pos
	return int64(len(out))
}

func (k *Kernel) fuseSync(t *Thread, f *openFile, data bool) int64 {
	c := f.ino.fz.c
	op, no := uint32(fuseFsync), &c.noFsync
	if f.fz.isDir {
		op, no = fuseFsyncdir, &c.noFsyncdir
	}
	if *no {
		return 0
	}
	b := make([]byte, 16)
	put64(b, f.fz.fh)
	if data {
		put32(b[8:], 1)
	}
	r := k.call(t, c, op, f.ino.fz.id, b)
	if r.err == -ENOSYS {
		*no = true
		return 0
	}
	return r.err
}

func (k *Kernel) fuseFallocate(t *Thread, f *openFile, mode int, off, n int64) int64 {
	c := f.ino.fz.c
	const keepSize, punchHole, zeroRange = 1, 2, 0x10
	if mode&^(keepSize|punchHole|zeroRange) != 0 || mode&punchHole != 0 && mode&keepSize == 0 || c.noFallocate {
		return -EOPNOTSUPP
	}
	b := make([]byte, 32)
	put64(b, f.fz.fh)
	put64(b[8:], uint64(off))
	put64(b[16:], uint64(n))
	put32(b[24:], uint32(mode))
	r := k.call(t, c, fuseFallocate, f.ino.fz.id, b)
	if r.err == -ENOSYS {
		c.noFallocate = true
		return -EOPNOTSUPP
	}
	f.ino.fz.fresh = time.Time{}
	f.ino.fuseStale()
	return r.err
}

func (k *Kernel) fuseStatfs(t *Thread, i *inode) ([]byte, int64) {
	if !i.fz.c.may(t.cred, false) {
		b := make([]byte, 120)
		put64(b, fuseMagic)
		return b, 0
	}
	r := k.ask(t, i.fz.c, fuseStatfs, i.fz.id, nil)
	if r.err != 0 {
		return nil, r.err
	}
	b, a := make([]byte, 120), append(r.ans, make([]byte, 80)...)
	put64(b, fuseMagic)
	bs, fr := uint64(le32(a[40:])), uint64(le32(a[48:]))
	if fr == 0 {
		fr = bs
	}
	put64(b[8:], bs)
	copy(b[16:56], a[:40]) // blocks, bfree, bavail, files, ffree
	put64(b[64:], uint64(le32(a[44:])))
	put64(b[72:], fr)
	return b, 0
}

// fuseWriteUser writes from the memory of the program: at off, or where the
// open file is (O_APPEND: at the end).
func (k *Kernel) fuseWriteUser(t *Thread, f *openFile, off int64, buf, n uint64, move bool) int64 {
	if f.flags&oAppend != 0 {
		if e := k.fuseFresh(t, f.ino); e != 0 {
			return e
		}
		off = f.ino.fz.size
	}
	w := k.fuseFileWrite(t, f, off, n, func(at uint64, b []byte) bool { return k.copyInLocked(t.p, buf+at, b) == nil })
	if w > 0 && move {
		f.off = off + w
	}
	return w
}

// fuseClose is close(2): the program hears of each (FUSE_FLUSH), and its
// error is the result, but the descriptor is gone.
func (k *Kernel) fuseClose(t *Thread, fd int) int64 {
	f := t.p.fds.fd[fd].f
	if t.fz.prompt {
		panic(fuseMiss{})
	}
	f.refs++
	t.p.fds.close(fd)
	e := k.fuseFlush(t, f)
	f.release()
	return e
}

// fuseSetTimes is utimensat; b as for setTimes.
func (k *Kernel) fuseSetTimes(t *Thread, i *inode, at, mt time.Time, b []byte, omit func(int) bool) int64 {
	a, v := make([]byte, 88), uint32(0)
	now := func(o int) bool { return b == nil || int64(le64(b[o+8:])) == utimeNow }
	if !omit(0) {
		v |= fattrAtime
		if now(0) {
			v |= fattrAtimeNow
		}
		put64(a[32:], uint64(at.Unix()))
		put32(a[56:], uint32(at.Nanosecond()))
	}
	if !omit(16) {
		v |= fattrMtime
		if now(16) {
			v |= fattrMtimeNow
		}
		put64(a[40:], uint64(mt.Unix()))
		put32(a[60:], uint32(mt.Nanosecond()))
	}
	if v == 0 {
		return 0
	}
	return k.fuseSetattr(t, i, v, a)
}
