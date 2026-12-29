package linux

import (
	"maps"
	"slices"
)

// Landlock (M11): a thread gives up rights for itself and for all that come
// from it, by rules about directories and TCP ports, without being root.
// The interface is that of Linux 6.12 (landlock(7), ABI 6). Every
// landlock_restrict_self adds a layer; each layer has to grant what a file
// needs, by a rule on it or on a directory above it. All under k.mu.

const (
	fileLandlock = 36 // openFile.kind: a set of rules

	llExecute = 1 << iota >> 1
	llWriteFile
	llReadFile
	llReadDir
	llRemoveDir
	llRemoveFile
	llMakeChar
	llMakeDir
	llMakeReg
	llMakeSock
	llMakeFifo
	llMakeBlock
	llMakeSym
	llRefer
	llTruncate
	llIoctlDev
	llFsEnd

	llFsAll  = llFsEnd - 1
	llOnFile = llExecute | llWriteFile | llReadFile | llTruncate | llIoctlDev // what a rule on a file may give

	llBindTCP, llConnectTCP = 1, 2
	llAbstract, llSignal    = 1, 2 // scopes

	llABI       = 6
	llMaxLayers = 16
)

// llRules is what landlock_create_ruleset makes and, copied, a layer.
type llRules struct {
	fs, net, scoped uint32 // what they are about
	files           map[*inode]uint32
	ports           map[uint16]uint32
}

type llDomain struct {
	parent *llDomain
	depth  int // layers, with this one
	*llRules
	anyFS bool // this one or one before is about files
}

func (k *Kernel) sysLandlockCreateRuleset(t *Thread, va, size uint64, flags uint32) int64 {
	if flags != 0 {
		if flags == 1 && va == 0 && size == 0 {
			return llABI
		}
		if flags == 2 && va == 0 && size == 0 {
			return 7 // corrected: what a TCP socket is, signals within a process, directories moved out of a mount
		}
		return -EINVAL
	}
	if va == 0 {
		return -EFAULT
	}
	if size < 8 {
		return -EINVAL
	}
	if size > pageSize {
		return -E2BIG
	}
	b := make([]byte, max(size, 24))
	if k.copyInLocked(t.p, va, b[:size]) != nil {
		return -EFAULT
	}
	if slices.ContainsFunc(b[24:], func(c byte) bool { return c != 0 }) {
		return -E2BIG
	}
	fs, net, scoped := le64(b), le64(b[8:]), le64(b[16:])
	if fs&^uint64(llFsAll) != 0 || net&^(llBindTCP|llConnectTCP) != 0 || scoped&^(llAbstract|llSignal) != 0 {
		return -EINVAL
	}
	if fs|net|scoped == 0 {
		return -ENOMSG
	}
	r := &llRules{fs: uint32(fs), net: uint32(net), scoped: uint32(scoped), files: map[*inode]uint32{}, ports: map[uint16]uint32{}}
	return t.p.fds.install(&openFile{k: k, kind: fileLandlock, flags: oRDWR, rules: r}, true)
}

func rulesOf(t *Thread, fd int) (*llRules, int64) {
	e := t.p.fds.fd[fd]
	if e == nil || e.f.pathOnly {
		return nil, -EBADF
	}
	if e.f.kind != fileLandlock {
		return nil, -EBADFD
	}
	return e.f.rules, 0
}

func (k *Kernel) sysLandlockAddRule(t *Thread, fd, kind int, va uint64, flags uint32) int64 {
	if flags != 0 {
		return -EINVAL
	}
	r, e := rulesOf(t, fd)
	if e != 0 {
		return e
	}
	switch kind {
	case 1: // LANDLOCK_RULE_PATH_BENEATH
		var b [12]byte
		if k.copyInLocked(t.p, va, b[:]) != nil {
			return -EFAULT
		}
		allow := le64(b[:])
		if allow == 0 {
			return -ENOMSG
		}
		if allow&^uint64(r.fs) != 0 {
			return -EINVAL
		}
		f := t.p.fds.fd[int(int32(le32(b[8:])))]
		if f == nil {
			return -EBADF
		}
		i := f.f.ino
		if d := f.f.dent; d != nil && d.ino != nil {
			i = d.ino // (a generated file: not what was made for this one)
		}
		if i == nil || f.f.mnt == nil || i.nsKind != 0 {
			return -EBADFD // of no file system that has a place in the tree
		}
		if !i.isDir() && allow&^llOnFile != 0 {
			return -EINVAL
		}
		r.files[i] |= uint32(allow)
	case 2: // LANDLOCK_RULE_NET_PORT
		var b [16]byte
		if k.copyInLocked(t.p, va, b[:]) != nil {
			return -EFAULT
		}
		allow, port := le64(b[:]), le64(b[8:])
		if allow == 0 {
			return -ENOMSG
		}
		if allow&^uint64(r.net) != 0 || port > 65535 {
			return -EINVAL
		}
		r.ports[uint16(port)] |= uint32(allow)
	default:
		return -EINVAL
	}
	return 0
}

func (k *Kernel) sysLandlockRestrictSelf(t *Thread, fd int, flags uint32) int64 {
	if !t.noNewPrivs && !t.cred.can(capSysAdmin) {
		return -EPERM
	}
	if flags != 0 {
		return -EINVAL
	}
	r, e := rulesOf(t, fd)
	if e != 0 {
		return e
	}
	d := &llDomain{parent: t.ll, depth: 1, anyFS: r.fs != 0}
	if t.ll != nil {
		d.depth, d.anyFS = t.ll.depth+1, d.anyFS || t.ll.anyFS
	}
	if d.depth > llMaxLayers {
		return -E2BIG
	}
	c := *r
	c.files, c.ports = maps.Clone(r.files), maps.Clone(r.ports)
	d.llRules, t.ll = &c, d
	return 0
}

// ---------------------------------------------------------------------------
// files
// ---------------------------------------------------------------------------

// llMask says for every right which layers have not granted it yet.
type llMask [16]uint32

// asks are the rights of want that some layer is about; each of those has
// to grant them.
func (d *llDomain) asks(want uint32, m *llMask) uint32 {
	var some uint32
	for l := d; l != nil; l = l.parent {
		for b := range m {
			if want&(l.fs|llRefer)>>b&1 != 0 { // (to refer is denied by all that do not grant it)
				m[b] |= 1 << l.depth
				some |= 1 << b
			}
		}
	}
	return some
}

// grant takes away what the rules on i give; true: nothing of want is left.
func (d *llDomain) grant(i *inode, want uint32, m *llMask) bool {
	if i != nil {
		for l := d; l != nil; l = l.parent {
			for r, b := l.files[i], 0; r != 0; r, b = r>>1, b+1 {
				if r&1 != 0 {
					m[b] &^= 1 << l.depth
				}
			}
		}
	}
	return m.left(want) == 0
}

func (m *llMask) left(want uint32) uint32 {
	var r uint32
	for b, v := range m {
		if v != 0 {
			r |= 1 << b & want
		}
	}
	return r
}

// llUp calls f with i (a file reached in dir) and with every directory above
// it, through the mounts, until f is content.
func llUp(m *mount, i, dir *inode, f func(*inode) bool) {
	if i != nil && f(i) {
		return
	}
	if i == nil || !i.isDir() {
		if dir == nil {
			return
		}
		if i = dir; f(i) {
			return
		}
	}
	for {
		for m != nil && i == m.root { // (the directory it is mounted on is not seen)
			if m.parent == nil {
				return
			}
			m, i = m.parent, m.point
		}
		if i.parent == nil || i.parent == i {
			if m == nil || m.root == i {
				return
			}
			if i = m.root; f(i) { // moved away from below what is mounted: on from the mount all the same
				return
			}
			continue
		}
		if i = i.parent; f(i) {
			return
		}
	}
}

// llDenied are the rights of want that t does not have on i, reached in dir
// (nil i: on something new in dir).
func (t *Thread) llDenied(m *mount, i, dir *inode, want uint32) uint32 {
	d := t.ll
	if d == nil || !d.anyFS || m == nil || want == 0 || i != nil && i.nsKind != 0 {
		return 0
	}
	var left llMask
	want = d.asks(want, &left)
	if want == 0 {
		return 0
	}
	llUp(m, i, dir, func(i *inode) bool { return d.grant(i, want, &left) })
	return left.left(want)
}

func (t *Thread) llCheck(m *mount, i, dir *inode, want uint32) int64 {
	if t.llDenied(m, i, dir, want) != 0 {
		return -EACCES
	}
	return 0
}

// llOpen is asked when a file is opened: what it was opened for, and what
// the open file may be used for later.
func (t *Thread) llOpen(f *openFile, m *mount, i, dir *inode, acc int, exec bool) int64 {
	if t.ll == nil {
		return 0
	}
	var want, later uint32 = 0, llTruncate
	if acc != oWRONLY {
		want = llReadFile
		if i.isDir() {
			want = llReadDir
		}
	}
	if acc != oRDONLY {
		want |= llWriteFile
	}
	if exec {
		want |= llExecute
	}
	if i.isDevice() {
		later |= llIoctlDev
	}
	no := t.llDenied(m, i, dir, want|later)
	if no&want != 0 {
		return -EACCES
	}
	if f != nil {
		f.denied = no
	}
	return 0
}

func (i *inode) isDevice() bool { return i.mode&sIFMT == sIFCHR || i.mode&sIFMT == sIFBLK }

// llMake is the right to make a file of this type.
func llMake(mode uint32) uint32 {
	switch mode & sIFMT {
	case sIFLNK:
		return llMakeSym
	case sIFDIR:
		return llMakeDir
	case sIFCHR:
		return llMakeChar
	case sIFBLK:
		return llMakeBlock
	case sIFIFO:
		return llMakeFifo
	case sIFSOCK:
		return llMakeSock
	}
	return llMakeReg
}

func llRemove(i *inode) uint32 {
	if i.isDir() {
		return llRemoveDir
	}
	return llRemoveFile
}

// llMove is asked when src gets a name in to: by a link (from still has it),
// by a rename over dst (nil: nothing) or in exchange for it. Another
// directory needs the right to refer in both, and may not give the file
// rights that it did not have where it was.
func (t *Thread) llMove(m *mount, src, from, dst, to *inode, removes, exchange bool) int64 {
	d := t.ll
	if d == nil || !d.anyFS || m == nil {
		return 0
	}
	var want1 uint32
	want2 := llMake(src.mode)
	if exchange {
		want1 = llMake(dst.mode)
	}
	if removes {
		want1 |= llRemove(src)
		if dst != nil {
			want2 |= llRemove(dst)
		}
	}
	if from == to {
		return t.llCheck(m, nil, to, want1|want2)
	}
	want1, want2 = want1|llRefer, want2|llRefer
	// What the way from each directory to the top of the mount gives.
	var left1, left2 llMask
	all := d.asks(llFsAll, &left1)
	d.asks(llFsAll, &left2)
	below := func(i *inode, left *llMask) bool {
		for {
			if d.grant(i, all, left) {
				return true
			}
			if i == m.root || i.parent == nil || i.parent == i {
				return false
			}
			i = i.parent
		}
	}
	free1 := below(from, &left1)
	if below(to, &left2) && free1 {
		return 0
	}
	// What the files give themselves.
	var own1, own2 llMask
	d.asks(llFsAll, &own1)
	d.grant(src, all, &own1)
	if exchange {
		d.asks(llFsAll, &own2)
		d.grant(dst, all, &own2)
	}
	more := func() bool { // would one of them get more rights by it?
		for b := range left1 {
			onFile := 1<<b&llOnFile != 0
			if (src.isDir() || onFile) && left1[b]&own1[b]&^left2[b] != 0 {
				return true
			}
			if exchange && (dst.isDir() || onFile) && left2[b]&own2[b]&^left1[b] != 0 {
				return true
			}
		}
		return false
	}
	ok, checked := false, false
	llUp(m, m.root, nil, func(i *inode) bool {
		if !checked && !more() {
			checked = true
			if left1.left(want1) == 0 && left2.left(want2) == 0 {
				ok = true
				return true
			}
		}
		a, b := all, all
		if checked {
			a, b = want1, want2
		}
		a1 := d.grant(i, a, &left1)
		ok = d.grant(i, b, &left2) && a1
		return ok
	})
	if ok {
		return 0
	}
	if left1.left(want1&^llRefer) != 0 || left2.left(want2&^llRefer) != 0 {
		return -EACCES
	}
	return -EXDEV
}

// llIoctl: a device takes only what every file does, unless it was opened
// with the right to more.
func (f *openFile) llIoctl(cmd uint32) int64 {
	if f.denied&llIoctlDev == 0 {
		return 0
	}
	switch cmd {
	case fioclex, fionclex, fionbio, fioasync, 0x5460, 0xc0045877, 0xc0045878, // FIOQSIZE, FIFREEZE, FITHAW
		0xc020660b, 2, 0x40049409, 0x4020940d, 0xc0189436, 0x80111500, 0x80811501: // FS_IOC_FIEMAP, FIGETBSZ, FICLONE(RANGE), FIDEDUPERANGE, FS_IOC_GETFSUUID, _GETFSSYSFSPATH
		return 0
	}
	return -EACCES
}

// ---------------------------------------------------------------------------
// ports, and others outside
// ---------------------------------------------------------------------------

func (t *Thread) llPort(port uint16, want uint32) int64 {
	for l := t.ll; l != nil; l = l.parent {
		if l.net&want != 0 && l.ports[port]&want == 0 {
			return -EACCES
		}
	}
	return 0
}

// scopedFrom reports whether one of d's layers keeps it from acting on what
// is in o by scope: o does not come from that layer.
func (d *llDomain) scopedFrom(o *llDomain, scope uint32) bool {
	for l := d; l != nil; l = l.parent {
		if l.scoped&scope != 0 {
			return !o.within(l)
		}
	}
	return false
}

// within reports whether d is a or comes from it.
func (d *llDomain) within(a *llDomain) bool {
	for ; d != nil; d = d.parent {
		if d == a {
			return true
		}
	}
	return a == nil
}

// domain is that of the thread that others see as the process.
func (p *Process) domain() *llDomain {
	if t := p.threads[p.pid]; t != nil {
		return t.ll
	}
	return nil
}
