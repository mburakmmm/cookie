package linux

// Advisory file locks (fs/locks.c semantics), M07:
//
//   - flock(2): whole-file shared/exclusive locks owned by the open file
//     description; released when its last reference closes. A conversion
//     drops the old lock before waiting for the new one, as on Linux.
//   - POSIX record locks (fcntl F_GETLK/F_SETLK/F_SETLKW): byte ranges owned
//     by the fd table (the "files_struct"); a lock never conflicts with its
//     owner's own locks, which are merged and split. Every close of an fd
//     referring to the file drops the owner's locks on it (the POSIX rule),
//     so does process exit. F_SETLKW detects a wait-for cycle (EDEADLK).
//   - OFD locks (F_OFD_*): POSIX ranges owned by the open file description.
//
// flock and POSIX locks are independent of each other, as on Linux.
// Locks are advisory only: read and write never check them (no mandatory
// locking, which Linux 6.12 removed too). Waiters sleep on the readiness
// broadcast and re-check.

const (
	lockSH, lockEX, lockNB, lockUN = 1, 2, 4, 8

	fRdlck, fWrlck, fUnlck           = 0, 1, 2
	fGetlk, fSetlk, fSetlkw          = 5, 6, 7
	fOFDGetlk, fOFDSetlk, fOFDSetlkw = 36, 37, 38

	EDEADLK, ENOLCK, EOVERFLOW = 35, 37, 75

	offMax = int64(^uint64(0) >> 1)
)

// rangeLock is one POSIX/OFD byte-range lock [start, end] (end inclusive;
// offMax means to the end of the file, however it grows).
type rangeLock struct {
	owner      any // *fdTable (POSIX) or *openFile (OFD)
	pid        int // reported by F_GETLK (-1 for OFD locks)
	write      bool
	start, end int64
}

type fileLocks struct {
	flocks map[*openFile]bool // open file description -> exclusive
	ranges []rangeLock
}

func (k *Kernel) locksOf(i *inode) *fileLocks {
	if k.locks == nil {
		k.locks = map[*inode]*fileLocks{}
	}
	l := k.locks[i]
	if l == nil {
		l = &fileLocks{flocks: map[*openFile]bool{}}
		k.locks[i] = l
	}
	return l
}

// lockNode is what locks on f are locks on: its inode; a socket gets one.
func (f *openFile) lockNode() *inode {
	if f.ino == nil && f.kind == fileSocket {
		if f.sock.node == nil {
			f.sock.node = &inode{mode: sIFSOCK | 0777}
		}
		return f.sock.node
	}
	return f.ino
}

func (k *Kernel) dropLocksIfEmpty(i *inode) {
	if l := k.locks[i]; l != nil && len(l.flocks) == 0 && len(l.ranges) == 0 {
		delete(k.locks, i)
	}
}

// ---------------------------------------------------------------------------
// flock(2)
// ---------------------------------------------------------------------------

func (k *Kernel) sysFlock(t *Thread, fd int, op int) int64 {
	e := t.p.fds.fd[fd]
	if e == nil || e.f.pathOnly {
		return -EBADF
	}
	f := e.f
	if f.lockNode() == nil || f.kind != fileInode && f.kind != fileDevice && f.kind != filePipe && f.kind != fileSocket {
		return -EINVAL
	}
	nb := op&lockNB != 0
	switch op &^ lockNB {
	case lockUN:
		k.flockRelease(f)
		return 0
	case lockSH, lockEX:
	default:
		return -EINVAL
	}
	ex := op&^lockNB == lockEX
	l := k.locksOf(f.lockNode())
	if cur, ok := l.flocks[f]; ok {
		if cur == ex {
			return 0
		}
		delete(l.flocks, f) // conversion: not atomic (Linux drops it first)
		k.anyChangedLocked()
	}
	for {
		busy := false
		for o, oex := range l.flocks {
			if o != f && (ex || oex) {
				busy = true
				break
			}
		}
		if !busy {
			l.flocks[f] = ex
			return 0
		}
		if nb {
			k.dropLocksIfEmpty(f.lockNode())
			return -EAGAIN
		}
		if woken, _ := k.blockLocked(t, k.fdChange, -1); !woken {
			k.dropLocksIfEmpty(f.lockNode())
			return k.restartOrEINTR(t, true)
		}
		l = k.locksOf(f.lockNode())
	}
}

// flockRelease drops f's flock (LOCK_UN, or the description's last close).
func (k *Kernel) flockRelease(f *openFile) {
	if f.lockNode() == nil {
		return
	}
	l := k.locks[f.lockNode()]
	if l == nil {
		return
	}
	if _, ok := l.flocks[f]; ok {
		delete(l.flocks, f)
		k.anyChangedLocked()
	}
	k.dropLocksIfEmpty(f.lockNode())
}

// ---------------------------------------------------------------------------
// fcntl record locks
// ---------------------------------------------------------------------------

func isLockCmd(cmd int) bool {
	switch cmd {
	case fGetlk, fSetlk, fSetlkw, fOFDGetlk, fOFDSetlk, fOFDSetlkw:
		return true
	}
	return false
}

// struct flock (arm64): l_type, l_whence int16; l_start, l_len int64; l_pid int32.
const flockSize = 32

func (k *Kernel) sysFcntlLock(t *Thread, fd, cmd int, arg uint64) int64 {
	e := t.p.fds.fd[fd]
	if e == nil || e.f.pathOnly {
		return -EBADF
	}
	f := e.f
	var b [flockSize]byte
	if k.copyInLocked(t.p, arg, b[:]) != nil {
		return -EFAULT
	}
	typ, whence := int(int16(le16(b[0:]))), int(int16(le16(b[2:])))
	start, length := int64(le64(b[8:])), int64(le64(b[16:]))
	pid := int32(le32(b[24:]))
	ofd := cmd >= fOFDGetlk
	if ofd && pid != 0 {
		return -EINVAL
	}
	if f.lockNode() == nil {
		return -EINVAL
	}
	var base int64
	switch whence {
	case 0:
	case 1:
		base = f.off
	case 2:
		base = k.isize(f.lockNode())
	default:
		return -EINVAL
	}
	if start > offMax-base && base > 0 {
		return -EOVERFLOW
	}
	start += base
	if start < 0 {
		return -EINVAL
	}
	end := offMax
	switch {
	case length > 0:
		if length-1 > offMax-start {
			return -EOVERFLOW
		}
		end = start + length - 1
	case length < 0:
		end = start - 1
		start += length
		if start < 0 {
			return -EINVAL
		}
	}
	var owner any = t.p.fds
	lpid := t.p.pid
	if ofd {
		owner, lpid = f, -1
	}
	want := rangeLock{owner: owner, pid: lpid, write: typ == fWrlck, start: start, end: end}

	switch cmd {
	case fGetlk, fOFDGetlk:
		if typ != fRdlck && typ != fWrlck {
			return -EINVAL
		}
		var c *rangeLock
		if l := k.locks[f.lockNode()]; l != nil {
			c = l.conflict(want)
		}
		if c == nil {
			put16(b[0:], fUnlck)
		} else {
			put16(b[0:], uint16(fRdlck))
			if c.write {
				put16(b[0:], fWrlck)
			}
			put16(b[2:], 0)
			put64(b[8:], uint64(c.start))
			n := int64(0)
			if c.end != offMax {
				n = c.end - c.start + 1
			}
			put64(b[16:], uint64(n))
			put32(b[24:], uint32(int32(lockPid(t, c.pid))))
		}
		if k.copyOutLocked(t.p, arg, b[:]) != nil {
			return -EFAULT
		}
		return 0
	}
	switch typ {
	case fRdlck:
		if !f.readable() {
			return -EBADF
		}
	case fWrlck:
		if !f.writable() {
			return -EBADF
		}
	case fUnlck:
		if l := k.locks[f.lockNode()]; l != nil {
			l.set(owner, rangeLock{owner: owner, start: start, end: end}, true)
			k.anyChangedLocked()
			k.dropLocksIfEmpty(f.lockNode())
		}
		return 0
	default:
		return -EINVAL
	}
	for {
		l := k.locksOf(f.lockNode())
		c := l.conflict(want)
		if c == nil {
			l.set(owner, want, false)
			if t.lockWait != nil {
				t.lockWait = nil
			}
			k.anyChangedLocked() // a downgrade may admit readers
			return 0
		}
		if cmd == fSetlk || cmd == fOFDSetlk {
			k.dropLocksIfEmpty(f.lockNode())
			return -EAGAIN
		}
		if !ofd && k.lockCycle(owner, c.owner) {
			k.dropLocksIfEmpty(f.lockNode())
			return -EDEADLK
		}
		t.lockWait = c.owner
		woken, _ := k.blockLocked(t, k.fdChange, -1)
		t.lockWait = nil
		if !woken {
			k.dropLocksIfEmpty(f.lockNode())
			return k.restartOrEINTR(t, true)
		}
	}
}

// lockCycle reports whether owner waiting for holder would close a cycle:
// holder (transitively) waits for a lock owner holds.
func (k *Kernel) lockCycle(owner, holder any) bool {
	seen := map[any]bool{}
	for holder != nil && !seen[holder] {
		if holder == owner {
			return true
		}
		seen[holder] = true
		var next any
		for _, p := range k.procs {
			for _, th := range p.threads {
				if th.lockWait != nil && p.fds == holder {
					next = th.lockWait
				}
			}
		}
		holder = next
	}
	return false
}

// conflict returns a lock held by another owner that overlaps want and is
// incompatible with it (either side writes), or nil.
func (l *fileLocks) conflict(want rangeLock) *rangeLock {
	for i := range l.ranges {
		r := &l.ranges[i]
		if r.owner != want.owner && r.start <= want.end && want.start <= r.end && (r.write || want.write) {
			return r
		}
	}
	return nil
}

// set replaces owner's locks over [n.start, n.end] with n (or removes them
// when unlock), splitting partly covered locks and merging adjacent ones of
// the same type, as Linux does.
func (l *fileLocks) set(owner any, n rangeLock, unlock bool) {
	var out []rangeLock
	for _, r := range l.ranges {
		if r.owner != owner || r.end < n.start || r.start > n.end {
			out = append(out, r)
			continue
		}
		if r.start < n.start {
			left := r
			left.end = n.start - 1
			out = append(out, left)
		}
		if r.end > n.end {
			right := r
			right.start = n.end + 1
			out = append(out, right)
		}
	}
	if !unlock {
		// merge with owner's touching locks of the same type
		var keep []rangeLock
		for _, r := range out {
			if r.owner == owner && r.write == n.write &&
				(r.end != offMax && r.end+1 == n.start || n.end != offMax && n.end+1 == r.start) {
				n.start, n.end = min(n.start, r.start), max(n.end, r.end)
				continue
			}
			keep = append(keep, r)
		}
		out = append(keep, n)
	}
	l.ranges = out
}

// posixRelease drops the POSIX locks of fd table owner on i (any close of
// an fd for i, and process exit).
func (k *Kernel) posixRelease(owner any, i *inode) {
	l := k.locks[i]
	if l == nil {
		return
	}
	n := 0
	for _, r := range l.ranges {
		if r.owner != owner {
			l.ranges[n] = r
			n++
		}
	}
	if n != len(l.ranges) {
		l.ranges = l.ranges[:n]
		k.anyChangedLocked()
	}
	k.dropLocksIfEmpty(i)
}

// ofdRelease drops the locks owned by the open file description f.
func (k *Kernel) ofdRelease(f *openFile) {
	if f.lockNode() != nil {
		k.posixRelease(f, f.lockNode())
		k.flockRelease(f)
	}
}

func put16(b []byte, v uint16) { b[0], b[1] = byte(v), byte(v>>8) }

// lockPid: -1 is an open file description's.
func lockPid(t *Thread, pid int) int {
	if pid < 0 {
		return pid
	}
	return t.showPid(pid)
}
