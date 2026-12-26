package linux

import (
	"time"

	"cookie/shim"
)

// Robust futexes (set_robust_list) and priority-inheritance futexes
// (FUTEX_LOCK_PI, LOCK_PI2, TRYLOCK_PI, UNLOCK_PI), as Linux 6.12
// (kernel/futex/{core,pi}.c).
//
// The lock word belongs to user space: a thread takes a free lock and
// gives it back without the kernel. The kernel changes it only by
// compare-and-swap, since the other threads keep running meanwhile. While
// somebody waits, k.pi holds the owner and the queue, and unlocking hands
// the lock over: the next owner's TID is in the word before it runs.
//
// Every thread here has the same (SCHED_OTHER) priority, so there is
// nothing to inherit: waiters are served in order and the owner is not
// boosted. FUTEX_WAIT_REQUEUE_PI and CMP_REQUEUE_PI are not provided
// (ENOSYS); neither glibc nor musl uses them.

const (
	nrSetRobustList, nrGetRobustList = 99, 100

	futexWaiters, futexOwnerDied, futexTIDMask = 0x80000000, 0x40000000, 0x3fffffff
	robustHeadSize, robustLimit                = 24, 2048

	futexUnlockPI, futexTrylockPI = 7, 8
)

type piState struct {
	owner *Thread
	ws    []*piWaiter // never empty while the state is in k.pi
}

type piWaiter struct {
	t     *Thread
	uaddr uint64 // where t's address space has the word
	wake  chan struct{}
	got   bool // the lock is t's
}

// userCAS replaces old by new in the user word at uaddr; cur is what it
// held (old: replaced).
func (k *Kernel) userCAS(p *Process, uaddr uint64, old, new uint32) (cur uint32, e int64) {
	for tries := 0; ; tries++ {
		if was, ok := shim.UserCompareAndSwap(p.mm.id, uintptr(uaddr), old, new); ok {
			return was, 0
		}
		if sig, _ := k.faultInLocked(p.mm, uintptr(uaddr), true, false); sig != 0 || tries == 3 {
			return 0, -EFAULT
		}
	}
}

func (k *Kernel) readU32(p *Process, va uint64) (uint32, int64) {
	var b [4]byte
	if k.copyInLocked(p, va, b[:]) != nil {
		return 0, -EFAULT
	}
	return le32(b[:]), 0
}

func (k *Kernel) sysGetRobustList(t *Thread, pid int, headVA, lenVA uint64) int64 {
	o := t
	if pid != 0 {
		if o = k.threadByTID(pid); o == nil {
			return -ESRCH
		}
		if !rlimitPeer(t.p.cred, o.p.cred) {
			return -EPERM
		}
	}
	var b [8]byte
	put64(b[:], robustHeadSize)
	if k.copyOutLocked(t.p, lenVA, b[:]) != nil {
		return -EFAULT
	}
	put64(b[:], o.robust)
	if k.copyOutLocked(t.p, headVA, b[:]) != nil {
		return -EFAULT
	}
	return 0
}

// futexExitLocked: t ends or leaves its address space (exit, exec). Its
// robust locks are marked and one waiter of each is woken; the locks it
// owns that others queue for in the kernel are handed over. The user
// space of a damaged list only ends the walk.
func (k *Kernel) futexExitLocked(t *Thread) {
	if t.robust != 0 {
		k.robustExit(t)
		t.robust = 0
	}
	for key, st := range k.pi {
		if st.owner == t {
			k.piHandOver(key, st, futexOwnerDied)
		}
	}
}

func (k *Kernel) robustExit(t *Thread) {
	p, head := t.p, t.robust
	var h [robustHeadSize]byte
	if k.copyInLocked(p, head, h[:]) != nil {
		return
	}
	next, off, pend := le64(h[:]), le64(h[8:]), le64(h[16:])
	pending := pend &^ 1
	for n := 0; next&^1 != head && n < robustLimit; n++ {
		entry, pi := next&^1, next&1 != 0
		nx, err := k.readU64(p, entry) // before the word: its waiter may reuse the memory
		if entry != pending && !k.robustDead(t, entry+off, pi, false) {
			return
		}
		if err != nil {
			return
		}
		next = nx
	}
	if pending != 0 {
		k.robustDead(t, pending+off, pend&1 != 0, true)
	}
}

// robustDead is handle_futex_death.
func (k *Kernel) robustDead(t *Thread, uaddr uint64, pi, pending bool) bool {
	if uaddr&3 != 0 {
		return false
	}
	v, e := k.readU32(t.p, uaddr)
	for {
		if e != 0 {
			return false
		}
		if pending && !pi && v == 0 {
			// Unlocked, but t may have ended before its wake.
			k.futexWakeLocked(t.p, uaddr, 1)
			return true
		}
		if v&futexTIDMask != uint32(t.tid) {
			return true
		}
		var was uint32
		if was, e = k.userCAS(t.p, uaddr, v, v&futexWaiters|futexOwnerDied); e == 0 && was == v {
			break
		}
		v = was
	}
	if !pi && v&futexWaiters != 0 {
		k.futexWakeLocked(t.p, uaddr, 1)
	}
	return true
}

// piHandOver makes the first waiter the owner and wakes it.
func (k *Kernel) piHandOver(key futexKey, st *piState, flags uint32) int64 {
	w := st.ws[0]
	v, e := k.readU32(w.t.p, w.uaddr)
	for e == 0 {
		var was uint32
		nv := futexWaiters | uint32(w.t.tid) | flags
		if flags != 0 {
			nv |= v & futexOwnerDied
		}
		if was, e = k.userCAS(w.t.p, w.uaddr, v, nv); was == v {
			break
		}
		v = was
	}
	if e != 0 && flags == 0 {
		return e // the unlocker is told; nothing changed
	}
	st.owner, st.ws = w.t, st.ws[1:]
	if len(st.ws) == 0 {
		delete(k.pi, key)
	}
	w.got = true
	close(w.wake)
	return 0
}

// futexLockPI: deadline is absolute; negative means none.
func (k *Kernel) futexLockPI(t *Thread, uaddr uint64, shared, try bool, deadline time.Duration, realtime bool) int64 {
	key, e := k.futexKeyChecked(t.p, uaddr, shared, true)
	if e != 0 {
		return e
	}
	me := uint32(t.tid)
	v, e := k.readU32(t.p, uaddr)
	if e != 0 {
		return e
	}
	var st *piState
	for {
		owner := v & futexTIDMask
		if owner == me {
			return -EDEADLK
		}
		st = k.pi[key]
		if st != nil {
			if uint32(st.owner.tid) != owner {
				return -EINVAL // user space changed the word behind the queue
			}
			if try {
				return -EAGAIN
			}
			break
		}
		want := v | futexWaiters
		if owner == 0 {
			want = v&futexOwnerDied | me
		}
		was, e := k.userCAS(t.p, uaddr, v, want)
		if e != 0 {
			return e
		}
		if was != v {
			v = was
			continue
		}
		if owner == 0 {
			return 0
		}
		o := k.threadByTID(int(owner))
		if o == nil {
			return -ESRCH
		}
		if try {
			return -EAGAIN
		}
		st = &piState{owner: o}
		k.pi[key] = st
		break
	}
	w := &piWaiter{t: t, uaddr: uaddr, wake: make(chan struct{})}
	st.ws = append(st.ws, w)
	orig := t.regs.X[0]
	for {
		left := time.Duration(-1)
		wake := (<-chan struct{})(w.wake)
		if deadline >= 0 {
			if realtime {
				left = deadline - time.Duration(wallNow().UnixNano())
			} else {
				left = deadline - time.Since(bootTime)
			}
			left = max(left, 0)
		}
		_, timedOut := k.blockLocked(t, wake, left)
		if w.got {
			return 0
		}
		if timedOut && realtime && deadline > time.Duration(wallNow().UnixNano()) {
			continue // the clock was set back meanwhile
		}
		for i, x := range st.ws {
			if x == w {
				st.ws = append(st.ws[:i:i], st.ws[i+1:]...)
				break
			}
		}
		if len(st.ws) == 0 {
			delete(k.pi, key)
		}
		if timedOut {
			return -ETIMEDOUT
		}
		t.regs.PC -= 4 // ERESTARTNOINTR: tried again after the handler
		return int64(orig)
	}
}

func (k *Kernel) futexUnlockPI(t *Thread, uaddr uint64, shared bool) int64 {
	key, e := k.futexKeyChecked(t.p, uaddr, shared, true)
	if e != 0 {
		return e
	}
	v, e := k.readU32(t.p, uaddr)
	for {
		if e != 0 {
			return e
		}
		if v&futexTIDMask != uint32(t.tid) {
			return -EPERM
		}
		if st := k.pi[key]; st != nil {
			if st.owner != t {
				return -EINVAL
			}
			return k.piHandOver(key, st, 0)
		}
		var was uint32
		if was, e = k.userCAS(t.p, uaddr, v, 0); e == 0 && was == v {
			return 0
		}
		v = was
	}
}
