package linux

import "fmt"

// seccomp (M11): a thread gives up system calls for itself and for all that
// come from it. Strict mode leaves read, write, exit and rt_sigreturn. A
// filter is a program (bpf.go) that is asked before every call; there can be
// several, and the harshest answer counts. With SECCOMP_RET_USER_NOTIF
// another process answers in the kernel's place.
//
// What the vDSO does (reading the clock) never comes here, as on Linux.

const (
	seccompDataSize = 64    // struct seccomp_data
	seccompPathMax  = 32768 // instructions of all filters of a thread, with 4 for each

	scStrict, scFilterOp, scActionAvail, scNotifSizes = 0, 1, 2, 3

	scTsync, scLog, scSpecAllow, scNewListener, scTsyncEsrch, scWaitKillable = 1, 2, 4, 8, 16, 32
	scFlags                                                                  = 63

	retKillProcess, retKillThread, retTrap, retErrno        = 0x80000000, 0, 0x30000, 0x50000
	retNotify, retTrace, retLog, retAllow                   = 0x7fc00000, 0x7ff00000, 0x7ffc0000, 0x7fff0000
	retAction, retData                               uint32 = 0xffff0000, 0xffff

	notifRecv, notifSend, notifValid, notifValidOld = 0xc0502100, 0xc0182101, 0x40082102, 0x80082102
	notifAddFD, notifSetFlags                       = 0x40182103, 0x40082104

	fileNotify = 34 // openFile.kind: the listener's descriptor
	sysSeccomp = 1  // si_code: SYS_SECCOMP
)

type scFilter struct {
	prog  []bpfInsn
	prev  *scFilter
	n     int // filters up to here
	insns int
	log   bool
	notif *scNotif
}

// scNotif is what waits for the process that answers.
type scNotif struct {
	f        *openFile // nil: closed
	filter   *scFilter
	reqs     []*scReq
	lastID   uint64
	killable bool
	wake     chan struct{} // closed when there is something new
}

type scReq struct {
	id    uint64
	t     *Thread
	data  [seccompDataSize]byte
	sent  bool // the listener has read it
	reply bool
	val   int64
	err   int64
	goOn  bool // SECCOMP_USER_NOTIF_FLAG_CONTINUE
	done  chan struct{}
}

func (n *scNotif) changed(k *Kernel) {
	close(n.wake)
	n.wake = make(chan struct{})
	if n.f != nil {
		k.fileChangedLocked(n.f)
	}
}

// used: is there a thread left that n's filter is asked for?
func (n *scNotif) used(k *Kernel) bool {
	for _, p := range k.procs {
		for _, t := range p.threads {
			if !t.exit && !p.exiting && n.filter.above(t.sc) {
				return true
			}
		}
	}
	return false
}

// above: f is s or one of those before it.
func (f *scFilter) above(s *scFilter) bool {
	if f == nil {
		return true
	}
	for ; s != nil; s = s.prev {
		if s == f {
			return true
		}
	}
	return false
}

// seccompCheck: what of BPF there is for a filter (seccomp_check_filter).
func seccompCheck(p []bpfInsn) bool {
	for i := range p {
		in := &p[i]
		switch in.code & 7 {
		case bpfLD:
			switch in.code {
			case bpfLD | bpfW | bpfABS:
				if in.k >= seccompDataSize || in.k&3 != 0 {
					return false
				}
			case bpfLD | bpfIMM, bpfLD | bpfMEM, bpfLD | bpfLEN:
			default:
				return false
			}
		case bpfLDX:
			if in.code == bpfLDX|bpfB|bpfMSH {
				return false
			}
		case bpfALU:
			if in.code&0xf0 == bpfMOD {
				return false
			}
		}
	}
	return true
}

func (k *Kernel) sysSeccomp(t *Thread, op, flags uint32, args uint64) int64 {
	switch op {
	case scStrict:
		if flags != 0 || args != 0 {
			return -EINVAL
		}
		return k.seccompStrict(t)
	case scFilterOp:
		return k.seccompFilter(t, flags, args)
	case scActionAvail:
		if flags != 0 {
			return -EINVAL
		}
		var b [4]byte
		if k.copyInLocked(t.p, args, b[:]) != nil {
			return -EFAULT
		}
		switch le32(b[:]) {
		case retKillProcess, retKillThread, retTrap, retErrno, retNotify, retTrace, retLog, retAllow:
			return 0
		}
		return -EOPNOTSUPP
	case scNotifSizes:
		if flags != 0 {
			return -EINVAL
		}
		if k.copyOutLocked(t.p, args, []byte{80, 0, 24, 0, seccompDataSize, 0}) != nil {
			return -EFAULT
		}
		return 0
	}
	return -EINVAL
}

func (t *Thread) seccompMode() int {
	switch {
	case t.scStrict:
		return 1
	case t.sc != nil:
		return 2
	}
	return 0
}

func (k *Kernel) seccompStrict(t *Thread) int64 {
	if t.sc != nil {
		return -EINVAL
	}
	t.scStrict = true
	return 0
}

func (k *Kernel) seccompFilter(t *Thread, flags uint32, args uint64) int64 {
	switch {
	case flags&^scFlags != 0,
		flags&(scTsync|scNewListener|scTsyncEsrch) == scTsync|scNewListener,
		flags&scWaitKillable != 0 && flags&scNewListener == 0:
		return -EINVAL
	}
	var h [16]byte // struct sock_fprog
	if k.copyInLocked(t.p, args, h[:]) != nil {
		return -EFAULT
	}
	n := int(le16(h[0:]))
	if n == 0 || n > bpfMaxInsns {
		return -EINVAL
	}
	if !t.noNewPrivs && !t.cred.can(capSysAdmin) {
		return -EACCES
	}
	b := make([]byte, 8*n)
	if k.copyInLocked(t.p, le64(h[8:]), b) != nil {
		return -EFAULT
	}
	prog := make([]bpfInsn, n)
	for i := range prog {
		prog[i] = bpfInsn{le16(b[8*i:]), b[8*i+2], b[8*i+3], le32(b[8*i+4:])}
	}
	if !bpfCheck(prog) || !seccompCheck(prog) {
		return -EINVAL
	}
	if flags&scNewListener != 0 && t.p.fds.full() {
		return -EMFILE
	}
	if t.scStrict {
		return -EINVAL
	}
	f := &scFilter{prog: prog, prev: t.sc, n: 1, insns: n, log: flags&scLog != 0}
	if p := t.sc; p != nil {
		f.n, f.insns = p.n+1, n+p.insns+4
	}
	if flags&scNewListener != 0 {
		for p := t.sc; p != nil; p = p.prev {
			if p.notif != nil && p.notif.f != nil {
				return -EBUSY
			}
		}
	}
	if f.insns > seccompPathMax {
		return -ENOMEM
	}
	if flags&scTsync != 0 {
		for _, o := range t.p.threads {
			if o != t && !o.exit && (o.scStrict || !o.sc.above(t.sc)) {
				if flags&scTsyncEsrch != 0 {
					return -ESRCH
				}
				return int64(t.showPid(o.tid))
			}
		}
		for _, o := range t.p.threads {
			o.sc, o.noNewPrivs = f, o.noNewPrivs || t.noNewPrivs
		}
	}
	t.sc = f
	if flags&scNewListener == 0 {
		return 0
	}
	l := &scNotif{filter: f, killable: flags&scWaitKillable != 0, wake: make(chan struct{})}
	l.f = &openFile{k: k, kind: fileNotify, flags: oRDWR, notif: l}
	f.notif = l
	k.listeners++
	return t.p.fds.install(l.f, true)
}

// seccompLocked asks t's filters about the system call it is making. False:
// the call is not to be made; what t gets instead is done.
func (k *Kernel) seccompLocked(t *Thread, call *uint64, args *[6]uint64) bool {
	return k.seccompAsk(t, call, args, false)
}

// seccompAsk: told says that the tracer has seen the call already.
func (k *Kernel) seccompAsk(t *Thread, call *uint64, args *[6]uint64, told bool) bool {
	nr, a := *call, *args
	if t.scStrict {
		switch nr {
		case nrRead, nrWrite, nrExit, nrRtSigreturn:
			return true
		}
		k.seccompDie(t, sigKILL, false)
		return false
	}
	var b [seccompDataSize]byte
	put32(b[0:], uint32(nr))
	put32(b[4:], auditArch)
	put64(b[8:], t.regs.PC)
	for i, v := range a {
		put64(b[16+8*i:], v)
	}
	var d [seccompDataSize / 4]uint32
	for i := range d {
		d[i] = le32(b[4*i:])
	}
	ret, by := uint32(retAllow), (*scFilter)(nil)
	for f := t.sc; f != nil; f = f.prev {
		if r := bpfRun(f.prog, &d); int32(r&retAction) < int32(ret&retAction) {
			ret, by = r, f
		}
	}
	switch data := ret & retData; ret & retAction {
	case retAllow:
		return true
	case retLog:
		k.seccompLog(t, nr, "log")
		return true
	case retErrno:
		t.regs.SetResult(uint64(-int64(min(data, 4095))))
	case retTrap:
		rollback(&t.regs)
		k.forceInfoLocked(t, sigSYS, sigInfo{code: sysSeccomp, sys: &sigSys{int(data), uint32(nr)}}, t.regs.PC, "seccomp")
	case retTrace:
		if told && t.pt.tr != nil {
			return true
		}
		t.pt.nr, t.pt.scData, t.pt.at = nr, data, 3
		back := callMark(t, true)
		stopped := k.eventStop(t, evSeccomp, uint64(data))
		back()
		t.pt.at = 0
		if !stopped { // nobody traces it
			t.regs.SetResult(^uint64(ENOSYS - 1))
			return false
		}
		if t.exit || t.p.exiting || (t.pending|t.p.pending)&bit(sigKILL) != 0 || !t.pt.changed(t, call, args) {
			return false
		}
		return k.seccompAsk(t, call, args, true) // it may be another call now
	case retNotify:
		return k.seccompNotify(t, by, b)
	case retKillThread:
		k.seccompLog(t, nr, "kill_thread")
		k.seccompDie(t, sigSYS, false)
	default:
		k.seccompLog(t, nr, "kill_process")
		k.seccompDie(t, sigSYS, true)
	}
	return false
}

func (k *Kernel) seccompLog(t *Thread, nr uint64, what string) {
	if k.scLogged++; k.scLogged <= 100 {
		fmt.Fprintf(recorder{k.klog}, "[linux] seccomp: %s, system call %d of pid %d (%s)\n", what, nr, t.p.pid, t.comm())
	}
}

// seccompDie ends t, or its process: if it is asked for, or t is the last.
func (k *Kernel) seccompDie(t *Thread, sig int, all bool) {
	if all || len(t.p.threads) == 1 {
		k.terminateLocked(t.p, sig, "seccomp")
		return
	}
	t.exit, t.endWS = true, int32(sig)
}

// ---------------------------------------------------------------------------
// The listener
// ---------------------------------------------------------------------------

// seccompNotify has the listener of f answer. True: make the call after all.
func (k *Kernel) seccompNotify(t *Thread, f *scFilter, data [seccompDataSize]byte) bool {
	n := f.notif
	if n == nil || n.f == nil {
		t.regs.SetResult(^uint64(ENOSYS - 1))
		return false
	}
	n.lastID++
	q := &scReq{id: n.lastID, t: t, data: data, done: make(chan struct{})}
	n.reqs = append(n.reqs, q)
	n.changed(k)
	mask := t.mask
	for !q.reply {
		woken, _ := k.blockLocked(t, q.done, -1)
		if woken || t.p.exiting {
			break
		}
		if n.killable && q.sent && (t.pending|t.p.pending)&bit(sigKILL) == 0 {
			t.mask = ^bit(sigKILL) // from here on only the end of the process counts
			continue
		}
		break
	}
	t.mask = mask
	n.drop(q)
	switch {
	case q.goOn:
		return true
	case q.reply:
		if q.err != 0 {
			q.val = q.err
		}
		t.regs.SetResult(uint64(q.val))
	default:
		t.regs.Restart()
	}
	return false
}

func (n *scNotif) drop(q *scReq) {
	for i, o := range n.reqs {
		if o == q {
			n.reqs = append(n.reqs[:i:i], n.reqs[i+1:]...)
			return
		}
	}
}

// answer ends q's wait.
func (q *scReq) answer(val, err int64, goOn bool) {
	q.val, q.err, q.goOn, q.reply = val, err, goOn, true
	close(q.done)
}

// closed: nobody answers any more.
func (n *scNotif) closed(k *Kernel) {
	n.f = nil
	k.listeners--
	for _, q := range n.reqs {
		if !q.reply {
			q.answer(0, -ENOSYS, false)
		}
	}
	n.changed(k)
}

func (n *scNotif) ready(k *Kernel) (r uint32) {
	for _, q := range n.reqs {
		switch {
		case q.reply:
		case q.sent:
			r |= epollOut
		default:
			r |= epollIn
		}
	}
	if !n.used(k) {
		r |= epollHup
	}
	return r
}

func (n *scNotif) find(id uint64) *scReq {
	for _, q := range n.reqs {
		if q.id == id {
			return q
		}
	}
	return nil
}

func (k *Kernel) notifIoctl(t *Thread, f *openFile, cmd uint32, arg uint64) int64 {
	n := f.notif
	switch cmd {
	case notifRecv:
		return k.notifRecv(t, n, arg)
	case notifSend:
		var b [24]byte // struct seccomp_notif_resp
		if k.copyInLocked(t.p, arg, b[:]) != nil {
			return -EFAULT
		}
		val, err, flags := int64(le64(b[8:])), int64(int32(le32(b[16:]))), le32(b[20:])
		if flags&^1 != 0 || flags != 0 && (val != 0 || err != 0) {
			return -EINVAL
		}
		q := n.find(le64(b[0:]))
		switch {
		case q == nil:
			return -ENOENT
		case !q.sent || q.reply:
			return -EINPROGRESS
		}
		q.answer(val, err, flags != 0)
		return 0
	case notifValid, notifValidOld:
		id, err := k.readU64(t.p, arg)
		if err != nil {
			return -EFAULT
		}
		if q := n.find(id); q == nil || !q.sent || q.reply {
			return -ENOENT
		}
		return 0
	case notifAddFD:
		var b [24]byte // struct seccomp_notif_addfd
		if k.copyInLocked(t.p, arg, b[:]) != nil {
			return -EFAULT
		}
		return k.notifAddFD(t, n, le64(b[0:]), le32(b[8:]), int(int32(le32(b[12:]))), le32(b[16:]), le32(b[20:]))
	case notifSetFlags:
		if arg&^1 != 0 { // SECCOMP_USER_NOTIF_FD_SYNC_WAKE_UP: only about where to run
			return -EINVAL
		}
		return 0
	}
	return -EINVAL
}

func (k *Kernel) notifRecv(t *Thread, n *scNotif, arg uint64) int64 {
	var b [80]byte // struct seccomp_notif
	if k.copyInLocked(t.p, arg, b[:]) != nil {
		return -EFAULT
	}
	if b != [80]byte{} {
		return -EINVAL
	}
	for {
		for _, q := range n.reqs {
			if q.sent || q.reply {
				continue
			}
			put64(b[0:], q.id)
			put32(b[8:], uint32(t.p.pidNS.local(q.t.tid)))
			copy(b[16:], q.data[:])
			if k.copyOutLocked(t.p, arg, b[:]) != nil {
				return -EFAULT
			}
			q.sent = true
			n.changed(k)
			return 0
		}
		if !n.used(k) {
			return -ENOENT
		}
		if woken, _ := k.blockLocked(t, n.wake, -1); !woken {
			return -EINTR
		}
	}
}

func (k *Kernel) notifAddFD(t *Thread, n *scNotif, id uint64, flags uint32, src int, nfd, fdFlags uint32) int64 {
	const setFD, send = 1, 2
	if fdFlags&^oCloexec != 0 || flags&^(setFD|send) != 0 || nfd != 0 && flags&setFD == 0 {
		return -EINVAL
	}
	e := t.p.fds.fd[src]
	if e == nil || e.f.pathOnly {
		return -EBADF
	}
	q := n.find(id)
	switch {
	case q == nil:
		return -ENOENT
	case !q.sent || q.reply:
		return -EINPROGRESS
	}
	fds := q.t.p.fds
	r := int64(nfd)
	if flags&setFD != 0 {
		if int(nfd) >= fds.limit {
			return -EBADF
		}
		e.f.refs++
		if fds.fd[int(nfd)] != nil {
			fds.close(int(nfd))
		}
		fds.fd[int(nfd)] = &fdEntry{f: e.f, cloexec: fdFlags != 0}
	} else if r = fds.install(e.f, fdFlags != 0); r < 0 {
		return r
	}
	if flags&send != 0 {
		q.answer(r, 0, false)
	}
	return r
}

// seccompGone: threads have ended. Listeners may have nobody left.
func (k *Kernel) seccompGone(t *Thread) {
	if k.listeners == 0 {
		return
	}
	for f := t.sc; f != nil; f = f.prev {
		if f.notif != nil && f.notif.f != nil {
			f.notif.changed(k)
		}
	}
}
