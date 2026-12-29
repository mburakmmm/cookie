package linux

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
)

// POSIX message queues (mq_open and the rest) and their file system: every IPC
// namespace has one of each, whether it is mounted or not.

const (
	mqPrioMax            = 32768
	mqHardMsgs, mqHardSz = 65536, 16777216
	mqMsgSize            = 48 // what Linux counts for a message, and for a priority, beside the text
	mqFileSize           = 80
	mqMagic              = 0x19800202
	sigevThread          = 2
	siMesgq              = -3
	mqWokenUp, mqRemoved = 1, 2
)

// mqFS is the message queues of an IPC namespace.
type mqFS struct {
	tm                             *tmpfs
	of                             *ipcNS
	mnt                            *mount // the kernel's own
	queues                         []*msgQueue
	most, msgs, size, msgs0, size0 int // sysctls: the limits, and what mq_open without attributes gives
}

type mqMsg struct {
	prio uint32
	b    []byte
}

type msgQueue struct {
	fs         *mqFS
	uid        uint32 // whose limit it counts against
	bytes      int64
	most, size int
	q          []mqMsg // the next to receive first
	rx, tx     []*mqWaiter
	owner      *Process // who asked to be told of a message
	fds        *fdTable // of the owner
	how, sig   int
	val        uint64
	sock       *netlinkSock // SIGEV_THREAD: the C library reads it
	cookie     [32]byte
}

type mqWaiter struct {
	wake chan struct{}
	prio int
	m    mqMsg
	done bool
}

func (k *Kernel) ipcOf(n *ipcNS) *ipcNS {
	if n == nil {
		return &k.firstIPC
	}
	return n
}

// queuesOf is the file system of namespace n, made at the first use.
func (k *Kernel) queuesOf(n *ipcNS) *mqFS {
	n = k.ipcOf(n)
	if n.mq == nil {
		f := &mqFS{of: n, tm: k.mountTmpfs(tmpfsOpts{}), most: 256, msgs: 10, size: 8192, msgs0: 10, size0: 8192}
		f.tm.mq = f
		f.mnt = &mount{fstype: "mqueue", source: "mqueue", root: f.tm.root, sb: &super{}, by: k.nsBaseOf(kindIPC, n).owner}
		if n != &k.firstIPC {
			f.mnt.by = n.owner
		}
		n.mq = f
	}
	return n.mq
}

// busy: is one of its queues, or its directory, open?
func (f *mqFS) busy() bool {
	if f.tm.root.openCount > 0 {
		return true
	}
	for _, i := range f.tm.root.ents {
		if i.openCount > 0 {
			return true
		}
	}
	return false
}

// mqOf is the file system that directory i is of.
func (i *inode) mqOf() *mqFS {
	if i.tm == nil {
		return nil
	}
	return i.tm.mq
}

// newQueue makes a queue: attr nil for the usual size.
func (k *Kernel) newQueue(t *Thread, f *mqFS, attr *[2]int64) (*msgQueue, int64) {
	strong := t.cred.can(capSysResource)
	if len(f.queues) >= f.most && !strong {
		return nil, -ENOSPC
	}
	msgs, size := int64(min(f.msgs, f.msgs0)), int64(min(f.size, f.size0))
	if attr != nil {
		msgs, size = attr[0], attr[1]
		if msgs <= 0 || size <= 0 {
			return nil, -EINVAL
		}
		if strong && (msgs > mqHardMsgs || size > mqHardSz) || !strong && (msgs > int64(f.msgs) || size > int64(f.size)) {
			return nil, -EINVAL
		}
	}
	bytes := msgs*size + msgs*mqMsgSize + min(msgs, mqPrioMax)*mqMsgSize
	if k.mqBytes[t.cred.UID]+bytes > 0 && uint64(k.mqBytes[t.cred.UID]+bytes) > t.p.rlim[rlimMSGQUEUE].cur {
		return nil, -EMFILE
	}
	if k.mqBytes == nil {
		k.mqBytes = map[uint32]int64{}
	}
	q := &msgQueue{fs: f, uid: t.cred.UID, bytes: bytes, most: int(msgs), size: int(size)}
	k.mqBytes[q.uid] += bytes
	f.queues = append(f.queues, q)
	return q, 0
}

// queueGone: neither a name nor a descriptor is left.
func (k *Kernel) queueGone(q *msgQueue) {
	i := slices.Index(q.fs.queues, q)
	if i < 0 {
		return
	}
	q.fs.queues = slices.Delete(q.fs.queues, i, i+1)
	if k.mqBytes[q.uid] -= q.bytes; k.mqBytes[q.uid] <= 0 {
		delete(k.mqBytes, q.uid)
	}
	q.q = nil
}

// text is what reading the file says: to the one who opened it.
func (q *msgQueue) text(t *Thread) string {
	how, sig, pid := 0, 0, 0
	if q.owner != nil {
		if how, pid = q.how, t.showPid(q.owner.pid); how == sigevSignal {
			sig = q.sig
		}
	}
	n := 0
	for _, m := range q.q {
		n += len(m.b)
	}
	return fmt.Sprintf("QSIZE:%-10d NOTIFY:%-5d SIGNO:%-5d NOTIFY_PID:%-6d\n", n, how, sig, pid)
}

func (q *msgQueue) ready() uint32 {
	r := uint32(0)
	if len(q.q) > 0 {
		r = epollIn
	}
	if len(q.q) < q.most {
		r |= epollOut
	}
	return r
}

func (k *Kernel) sysMqOpen(t *Thread, nameVA uint64, flags int, mode uint32, attrVA uint64) int64 {
	var attr *[2]int64
	if attrVA != 0 {
		var b [64]byte
		if k.copyInLocked(t.p, attrVA, b[:]) != nil {
			return -EFAULT
		}
		attr = &[2]int64{int64(le64(b[8:])), int64(le64(b[16:]))}
	}
	name, e := k.pathArg(t, nameVA)
	if e != 0 {
		return e
	}
	if t.p.fds.full() {
		return -EMFILE
	}
	f := k.queuesOf(t.nss().ipc)
	if e := mqName(name); e != 0 {
		return e
	}
	root := f.tm.root
	i := root.ents[name]
	switch {
	case i == nil && flags&oCreat == 0:
		return -ENOENT
	case i == nil:
		if f.mnt.superRO() {
			return -EROFS
		}
		if !permitted(t.cred, root, mayWrite|mayExec, false) {
			return -EACCES
		}
		q, e := k.newQueue(t, f, attr)
		if e != 0 {
			return e
		}
		if i, e = k.newChildLocked(t, f.mnt, root, name, sIFREG|mode&07777&^uint32(t.fsys().umask)); e != 0 {
			k.queueGone(q)
			return e
		}
		i.mq = q
		k.dirEvent(root, i, name, inCreate)
	case flags&(oCreat|oExcl) == oCreat|oExcl:
		return -EEXIST
	case flags&oAccmode == 3:
		return -EINVAL
	default:
		if !permitted(t.cred, i, []int{mayRead, mayWrite, mayRead | mayWrite}[flags&oAccmode], false) {
			return -EACCES
		}
	}
	file := &openFile{k: k, kind: fileInode, ino: i, mnt: f.mnt, dent: dentOf(i, root, name), flags: flags & (oAccmode | oNonblock)}
	fd := t.p.fds.install(file, true)
	i.openCount++
	file.counted = true
	k.fileEvent(file, inOpen)
	return fd
}

// mqName: one name, without a slash (the C library takes the first one off).
func mqName(s string) int64 {
	switch {
	case len(s) > nameMax:
		return -ENAMETOOLONG
	case s == "":
		return -ENOENT
	case s == "." || s == ".." || strings.Contains(s, "/"):
		return -EACCES
	}
	return 0
}

func (k *Kernel) sysMqUnlink(t *Thread, nameVA uint64) int64 {
	name, e := k.pathArg(t, nameVA)
	if e != 0 {
		return e
	}
	f := k.queuesOf(t.nss().ipc)
	if f.mnt.superRO() {
		return -EROFS
	}
	if e := mqName(name); e != 0 {
		return e
	}
	i := f.tm.root.ents[name]
	if i == nil {
		return -ENOENT
	}
	if !mayDelete(t.cred, f.tm.root, i) {
		if !permitted(t.cred, f.tm.root, mayWrite|mayExec, false) {
			return -EACCES
		}
		return -EPERM
	}
	return k.nameGone(f.tm.root, name, i)
}

// mqFile is the queue of a descriptor that may do acc.
func (k *Kernel) mqFile(t *Thread, fd int, acc int) (*openFile, *msgQueue) {
	e := t.p.fds.fd[fd]
	if e == nil || e.f.pathOnly || e.f.ino == nil || e.f.ino.mq == nil || acc&mayRead != 0 && !e.f.readable() || acc&mayWrite != 0 && !e.f.writable() {
		return nil, nil
	}
	return e.f, e.f.ino.mq
}

// mqUntil reads the time at which to stop waiting; the zero time: never.
func (k *Kernel) mqUntil(t *Thread, va uint64) (time.Time, int64) {
	if va == 0 {
		return time.Time{}, 0
	}
	var b [16]byte
	if k.copyInLocked(t.p, va, b[:]) != nil {
		return time.Time{}, -EFAULT
	}
	s, n := int64(le64(b[:])), int64(le64(b[8:]))
	if s < 0 || n < 0 || n >= 1e9 {
		return time.Time{}, -EINVAL
	}
	return time.Unix(min(s, 1<<40), n), 0
}

// mqWait waits in the list l, the most urgent first, until done.
func (k *Kernel) mqWait(t *Thread, l *[]*mqWaiter, w *mqWaiter, until time.Time) int64 {
	w.wake, w.prio = make(chan struct{}), t.nice
	at := len(*l)
	for at > 0 && (*l)[at-1].prio > w.prio {
		at--
	}
	*l = slices.Insert(*l, at, w)
	for {
		left := time.Duration(-1)
		if !until.IsZero() {
			// (a second at most: somebody can set the clock)
			left = min(max(until.Sub(wallNow()), 0), time.Second)
		}
		_, timedOut := k.blockLocked(t, w.wake, left)
		if w.done {
			return 0
		}
		if timedOut && until.Sub(wallNow()) > 0 {
			continue
		}
		if i := slices.Index(*l, w); i >= 0 {
			*l = slices.Delete(*l, i, i+1)
		}
		if timedOut {
			return -ETIMEDOUT
		}
		return k.restartOrEINTR(t, true)
	}
}

func (w *mqWaiter) finish() { w.done = true; close(w.wake) }

func (q *msgQueue) insert(m mqMsg) {
	at := len(q.q)
	for at > 0 && q.q[at-1].prio < m.prio {
		at--
	}
	q.q = slices.Insert(q.q, at, m)
}

func (k *Kernel) sysMqSend(t *Thread, fd int, va, n uint64, prio uint32, untilVA uint64) int64 {
	until, e := k.mqUntil(t, untilVA)
	if e != 0 {
		return e
	}
	if prio >= mqPrioMax {
		return -EINVAL
	}
	f, q := k.mqFile(t, fd, mayWrite)
	if q == nil {
		return -EBADF
	}
	if n > uint64(q.size) {
		return -EMSGSIZE
	}
	m := mqMsg{prio, make([]byte, n)}
	if k.copyInLocked(t.p, va, m.b) != nil {
		return -EFAULT
	}
	if len(q.q) >= q.most {
		if f.flags&oNonblock != 0 {
			return -EAGAIN
		}
		f.refs++
		defer f.release()
		return k.mqWait(t, &q.tx, &mqWaiter{m: m}, until) // (who takes one puts it in)
	}
	f.ino.mtime, f.ino.ctime = wallNow(), wallNow()
	if len(q.rx) > 0 {
		w := q.rx[0]
		q.rx = q.rx[1:]
		w.m = m
		w.finish()
		return 0
	}
	q.insert(m)
	if len(q.q) == 1 && q.owner != nil {
		k.mqTell(t, q)
	}
	k.anyChangedLocked()
	return 0
}

// mqTell: the first message is in an empty queue.
func (k *Kernel) mqTell(t *Thread, q *msgQueue) {
	switch q.how {
	case sigevSignal:
		if q.sig != 0 {
			k.sendProcessSignalLocked(q.owner, q.sig, sigInfo{code: siMesgq, pid: t.p.pid, uid: t.cred.UID, val: q.val})
		}
	case sigevThread:
		q.say(mqWokenUp)
	}
	q.owner, q.fds, q.sock = nil, nil, nil
}

func (q *msgQueue) say(what byte) {
	b := q.cookie
	b[31] = what
	q.sock.put(b[:])
}

// forget ends the registration of the process whose descriptors t are.
func (q *msgQueue) forget(t *fdTable) {
	if q.owner == nil || q.fds != t {
		return
	}
	if q.how == sigevThread {
		q.say(mqRemoved)
	}
	q.owner, q.fds, q.sock = nil, nil, nil
}

func (k *Kernel) sysMqReceive(t *Thread, fd int, va, n, prioVA, untilVA uint64) int64 {
	until, e := k.mqUntil(t, untilVA)
	if e != 0 {
		return e
	}
	f, q := k.mqFile(t, fd, mayRead)
	if q == nil {
		return -EBADF
	}
	if n < uint64(q.size) {
		return -EMSGSIZE
	}
	var m mqMsg
	if len(q.q) == 0 {
		if f.flags&oNonblock != 0 {
			return -EAGAIN
		}
		f.refs++
		defer f.release()
		w := &mqWaiter{}
		if e := k.mqWait(t, &q.rx, w, until); e != 0 {
			return e
		}
		m = w.m
	} else {
		m = q.q[0]
		q.q = slices.Delete(q.q, 0, 1)
		f.ino.atime, f.ino.ctime = wallNow(), wallNow()
		if len(q.tx) > 0 {
			w := q.tx[0]
			q.tx = q.tx[1:]
			q.insert(w.m)
			w.finish()
		}
		k.anyChangedLocked()
	}
	if prioVA != 0 {
		var b [4]byte
		put32(b[:], m.prio)
		if k.copyOutLocked(t.p, prioVA, b[:]) != nil {
			return -EFAULT
		}
	}
	if k.copyOutLocked(t.p, va, m.b) != nil {
		return -EFAULT
	}
	return int64(len(m.b))
}

func (k *Kernel) sysMqNotify(t *Thread, fd int, va uint64) int64 {
	var b [64]byte
	var sock *netlinkSock
	var cookie [32]byte
	val, sig, how := uint64(0), 0, 0
	if va != 0 {
		if k.copyInLocked(t.p, va, b[:]) != nil {
			return -EFAULT
		}
		val, sig, how = le64(b[:]), int(int32(le32(b[8:]))), int(int32(le32(b[12:])))
		switch how {
		case sigevSignal:
			if sig < 0 || sig > nsig {
				return -EINVAL
			}
		case sigevNone:
		case sigevThread:
			if k.copyInLocked(t.p, val, cookie[:]) != nil {
				return -EFAULT
			}
			e := t.p.fds.fd[sig]
			if e == nil || e.f.pathOnly {
				return -EBADF
			}
			if e.f.sock == nil {
				return -ENOTSOCK
			}
			if sock, _ = e.f.sock.ops.(*netlinkSock); sock == nil {
				return -EINVAL
			}
		default:
			return -EINVAL
		}
	}
	f, q := k.mqFile(t, fd, 0)
	if q == nil {
		return -EBADF
	}
	switch {
	case va == 0:
		if q.owner == t.p {
			q.forget(t.p.fds)
			f.ino.atime, f.ino.ctime = wallNow(), wallNow()
		}
	case q.owner != nil:
		return -EBUSY
	default:
		q.owner, q.fds, q.how, q.sig, q.val, q.sock, q.cookie = t.p, t.p.fds, how, sig, val, sock, cookie
		f.ino.atime, f.ino.ctime = wallNow(), wallNow()
	}
	return 0
}

func (k *Kernel) sysMqGetsetattr(t *Thread, fd int, newVA, oldVA uint64) int64 {
	var b [64]byte
	if newVA != 0 {
		if k.copyInLocked(t.p, newVA, b[:]) != nil {
			return -EFAULT
		}
		if le64(b[:])&^oNonblock != 0 {
			return -EINVAL
		}
	}
	f, q := k.mqFile(t, fd, 0)
	if q == nil {
		return -EBADF
	}
	var o [64]byte
	put64(o[:], uint64(f.flags&oNonblock))
	put64(o[8:], uint64(q.most))
	put64(o[16:], uint64(q.size))
	put64(o[24:], uint64(len(q.q)))
	if newVA != 0 {
		f.flags = f.flags&^oNonblock | int(le64(b[:]))
		f.ino.atime, f.ino.ctime = wallNow(), wallNow()
	}
	if oldVA != 0 && k.copyOutLocked(t.p, oldVA, o[:]) != nil {
		return -EFAULT
	}
	return 0
}

// mqSysctls is /proc/sys/fs/mqueue: of the namespace of who looks.
func (k *Kernel) mqSysctls() *inode {
	num := func(at func(f *mqFS) *int, low, high int64) *inode {
		return k.sysctl(func(k *Kernel, _ *Process) string { return fmt.Sprintln(*at(k.queuesOf(k.reader.ipc))) }, func(k *Kernel, t *Thread, b []byte) int64 {
			n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 0, 32)
			if err != nil || n < low || n > high {
				return -EINVAL
			}
			*at(k.queuesOf(t.nss().ipc)) = int(n)
			return int64(len(b))
		})
	}
	return k.staticDir(map[string]*inode{
		"queues_max":      num(func(f *mqFS) *int { return &f.most }, -1<<31, 1<<31-1),
		"msg_max":         num(func(f *mqFS) *int { return &f.msgs }, 1, mqHardMsgs),
		"msgsize_max":     num(func(f *mqFS) *int { return &f.size }, 128, mqHardSz),
		"msg_default":     num(func(f *mqFS) *int { return &f.msgs0 }, 1, mqHardMsgs),
		"msgsize_default": num(func(f *mqFS) *int { return &f.size0 }, 128, mqHardSz),
	})
}
