package linux

import (
	"slices"
	"time"

	"cookie/shim"
)

// futex: WAIT, WAKE, their BITSET forms, REQUEUE, CMP_REQUEUE and WAKE_OP,
// as Linux 6.12 (kernel/futex); the priority-inheritance operations are in
// robust.go. futex_waitv is not provided (ENOSYS).
//
// The key is the address space and address, except for a shared (not
// FUTEX_PRIVATE_FLAG) futex in a MAP_SHARED mapping, which is keyed by the
// shared object and offset so that processes mapping it at different
// addresses meet (get_futex_key: inode/page offset).

type futexKey struct {
	mm   int
	obj  any // shared futex: the *shmObj or page-cache *inode (mm is then 0)
	addr uint64
}

// futexKeyOf: the key for uaddr in p (shared: not FUTEX_PRIVATE_FLAG).
func futexKeyOf(p *Process, uaddr uint64, shared bool) futexKey {
	if shared {
		if i := p.mm.find(uintptr(uaddr)); i >= 0 {
			v := p.mm.vmas[i]
			off := v.off + uint64(uintptr(uaddr)-v.start)
			if v.shm != nil {
				return futexKey{obj: v.shm, addr: off}
			}
			if v.shared && v.file != nil {
				return futexKey{obj: v.file, addr: off}
			}
		}
	}
	return futexKey{mm: p.mm.id, addr: uaddr}
}

// futexKeyChecked is futexKeyOf with get_futex_key's errors. A shared key
// needs the page itself, a private one only an address in user space.
func (k *Kernel) futexKeyChecked(p *Process, uaddr uint64, shared, write bool) (futexKey, int64) {
	if uaddr&3 != 0 {
		return futexKey{}, -EINVAL
	}
	if uaddr >= userLimit {
		return futexKey{}, -EFAULT
	}
	if shared {
		var b [4]byte
		if k.copyInLocked(p, uaddr, b[:]) != nil {
			return futexKey{}, -EFAULT
		}
		// A read-only page will do for a wait or a wake, unless it is
		// anonymous: such a word could never change.
		i := p.mm.find(uintptr(uaddr))
		if i < 0 || p.mm.vmas[i].prot&shim.ProtWrite == 0 && (write || p.mm.vmas[i].file == nil) {
			return futexKey{}, -EFAULT
		}
	}
	return futexKeyOf(p, uaddr, shared), 0
}

type futexWaiter struct {
	wake     chan struct{}
	key      futexKey // where it is queued now (REQUEUE moves it)
	bitset   uint32
	queued   bool // false once a wake has taken it off its queue
	realtime bool // the deadline is a CLOCK_REALTIME time
	clockSet bool // woken only to look at the clock again
}

const (
	futexWaitOp, futexWakeOp, futexRequeueOp, futexCmpRequeueOp = 0, 1, 3, 4
	futexWakeOpOp, futexWaitBitsetOp, futexWakeBitsetOp         = 5, 9, 10
	futexLockPI, futexWaitRequeuePI, futexLockPI2               = 6, 11, 13

	futexPrivate       = 128
	futexClockRealtime = 256
	futexMatchAny      = 0xffffffff
)

func (k *Kernel) sysFutex(t *Thread, uaddr uint64, op int, val uint32, ts, uaddr2 uint64, val3 uint32) int64 {
	cmd := op &^ (futexPrivate | futexClockRealtime)
	shared, realtime := op&futexPrivate == 0, op&futexClockRealtime != 0
	timeout := time.Duration(-1)
	switch cmd {
	case futexWaitOp, futexWaitBitsetOp, futexLockPI, futexLockPI2, futexWaitRequeuePI:
		if ts != 0 { // read before anything else is looked at, as Linux does
			d, e := readTimespec(k, t.p, ts)
			if e != 0 {
				return e
			}
			timeout = d
		}
	}
	if realtime && cmd != futexWaitBitsetOp && cmd != futexLockPI2 && cmd != futexWaitRequeuePI {
		return -ENOSYS
	}
	switch cmd {
	case futexLockPI: // always CLOCK_REALTIME
		return k.futexLockPI(t, uaddr, shared, false, timeout, true)
	case futexLockPI2:
		return k.futexLockPI(t, uaddr, shared, false, timeout, realtime)
	case futexTrylockPI:
		return k.futexLockPI(t, uaddr, shared, true, -1, false)
	case futexUnlockPI:
		return k.futexUnlockPI(t, uaddr, shared)
	case futexWaitOp:
		return k.futexWait(t, uaddr, shared, val, futexMatchAny, timeout, false, false)
	case futexWaitBitsetOp:
		return k.futexWait(t, uaddr, shared, val, val3, timeout, true, realtime)
	case futexWakeOp:
		val3 = futexMatchAny
		fallthrough
	case futexWakeBitsetOp:
		if val3 == 0 {
			return -EINVAL
		}
		key, e := k.futexKeyChecked(t.p, uaddr, shared, false)
		if e != 0 {
			return e
		}
		if k.pi[key] != nil {
			return -EINVAL // waiters of FUTEX_LOCK_PI are released by an unlock only
		}
		return int64(k.futexWakeKeyLocked(key, int(int32(val)), val3))
	case futexRequeueOp, futexCmpRequeueOp:
		return k.futexRequeue(t, uaddr, uaddr2, shared, int(int32(val)), int(int32(ts)), cmd == futexCmpRequeueOp, val3)
	case futexWakeOpOp:
		return k.futexWakeOp(t, uaddr, uaddr2, shared, int(int32(val)), int(int32(ts)), val3)
	}
	return -ENOSYS
}

// futexWait: timeout is relative, or (abs) a time on CLOCK_MONOTONIC or
// CLOCK_REALTIME; negative means none.
func (k *Kernel) futexWait(t *Thread, uaddr uint64, shared bool, val, bitset uint32, timeout time.Duration, abs, realtime bool) int64 {
	if bitset == 0 {
		return -EINVAL
	}
	key, e := k.futexKeyChecked(t.p, uaddr, shared, false)
	if e != 0 {
		return e
	}
	var b [4]byte
	if k.copyInLocked(t.p, uaddr, b[:]) != nil {
		return -EFAULT
	}
	if le32(b[:]) != val {
		return -EAGAIN
	}
	w := &futexWaiter{wake: make(chan struct{}), key: key, bitset: bitset, queued: true, realtime: realtime && timeout >= 0}
	k.futex[key] = append(k.futex[key], w)
	orig := t.regs.X[0]
	for {
		left := timeout
		if abs && timeout >= 0 {
			if realtime {
				left -= time.Duration(wallNow().UnixNano())
			} else {
				left -= time.Since(bootTime)
			}
			left = max(left, 0)
		}
		_, timedOut := k.blockLocked(t, w.wake, left)
		if !w.queued {
			// A wake that raced with the deadline or a signal wins: its
			// sender has counted this thread as woken.
			return 0
		}
		if w.clockSet {
			w.clockSet = false
			w.wake = make(chan struct{})
			if !k.signalPendingLocked(t) && !t.p.exiting && !t.exit {
				continue
			}
		}
		k.futexRemoveLocked(w)
		if timedOut {
			return -ETIMEDOUT
		}
		// ERESTARTSYS without a timeout, ERESTART_RESTARTBLOCK with one.
		return k.restartOrEINTR(t, timeout < 0, orig)
	}
}

// futexClockSetLocked: CLOCK_REALTIME was set; waits until a time on it
// compute what is left again.
func (k *Kernel) futexClockSetLocked() {
	for _, ws := range k.futex {
		for _, w := range ws {
			if w.realtime && !w.clockSet {
				w.clockSet = true
				close(w.wake)
			}
		}
	}
}

// wakeUp releases w, which the caller takes off its queue.
func (w *futexWaiter) wakeUp() {
	w.queued = false
	if !w.clockSet { // else its channel is closed already
		close(w.wake)
	}
}

// futexWakeLocked: a shared wake (clear_child_tid, as mm_release).
func (k *Kernel) futexWakeLocked(p *Process, uaddr uint64, n int) int {
	return k.futexWakeKeyLocked(futexKeyOf(p, uaddr, true), n, futexMatchAny)
}

// futexWakeKeyLocked wakes up to n waiters whose bitset meets the given
// one, the longest waiting first. As on Linux, n below 1 still wakes one.
func (k *Kernel) futexWakeKeyLocked(key futexKey, n int, bitset uint32) int {
	var keep []*futexWaiter
	woken := 0
	ws := k.futex[key]
	for i, w := range ws {
		if w.bitset&bitset == 0 {
			keep = append(keep, w)
			continue
		}
		w.wakeUp()
		if woken++; woken >= n {
			keep = append(keep, ws[i+1:]...)
			break
		}
	}
	k.futexSetQueue(key, keep)
	return woken
}

func (k *Kernel) futexSetQueue(key futexKey, ws []*futexWaiter) {
	if len(ws) == 0 {
		delete(k.futex, key)
	} else {
		k.futex[key] = ws
	}
}

func (k *Kernel) futexRemoveLocked(w *futexWaiter) {
	ws := k.futex[w.key]
	if i := slices.Index(ws, w); i >= 0 {
		k.futexSetQueue(w.key, append(ws[:i:i], ws[i+1:]...))
	}
	w.queued = false
}

// futexRequeue wakes nwake waiters of uaddr and moves up to nmove of the
// others to uaddr2, where a later wake finds them. Both are counted.
func (k *Kernel) futexRequeue(t *Thread, uaddr, uaddr2 uint64, shared bool, nwake, nmove int, cmp bool, val3 uint32) int64 {
	if nwake < 0 || nmove < 0 {
		return -EINVAL
	}
	from, e := k.futexKeyChecked(t.p, uaddr, shared, false)
	if e != 0 {
		return e
	}
	to, e := k.futexKeyChecked(t.p, uaddr2, shared, false)
	if e != 0 {
		return e
	}
	if cmp {
		var b [4]byte
		if k.copyInLocked(t.p, uaddr, b[:]) != nil {
			return -EFAULT
		}
		if le32(b[:]) != val3 {
			return -EAGAIN
		}
	}
	return int64(k.futexRequeueLocked(from, to, nwake, nmove))
}

func (k *Kernel) futexRequeueLocked(from, to futexKey, nwake, nmove int) int {
	ws := k.futex[from]
	wake := min(nwake, len(ws))
	move := min(nmove, len(ws)-wake)
	for _, w := range ws[:wake] {
		w.wakeUp()
	}
	if from == to { // the moved ones stay where they are
		k.futexSetQueue(from, slices.Clone(ws[wake:]))
		return wake + move
	}
	for _, w := range ws[wake : wake+move] {
		w.key = to
	}
	if move > 0 {
		k.futex[to] = append(k.futex[to], ws[wake:wake+move]...)
	}
	k.futexSetQueue(from, slices.Clone(ws[wake+move:]))
	return wake + move
}

// futexWakeOp changes the word at uaddr2 atomically, wakes waiters of
// uaddr and, if the old value meets the condition in enc, of uaddr2.
func (k *Kernel) futexWakeOp(t *Thread, uaddr, uaddr2 uint64, shared bool, n, n2 int, enc uint32) int64 {
	k1, e := k.futexKeyChecked(t.p, uaddr, shared, false)
	if e != 0 {
		return e
	}
	k2, e := k.futexKeyChecked(t.p, uaddr2, shared, true)
	if e != 0 {
		return e
	}
	op, arg := int(enc>>28&7), uint32(int32(enc<<8)>>20)
	if enc>>31 != 0 { // FUTEX_OP_OPARG_SHIFT
		arg = 1 << (arg & 31)
	}
	if op > shim.UserXor {
		return -ENOSYS
	}
	old, ok := shim.UserAtomic(t.p.mm.id, uintptr(uaddr2), op, arg)
	for tries := 0; !ok; tries++ {
		if sig, _ := k.faultInLocked(t.p.mm, uintptr(uaddr2), true, false); sig != 0 || tries == 3 {
			return -EFAULT
		}
		old, ok = shim.UserAtomic(t.p.mm.id, uintptr(uaddr2), op, arg)
	}
	hit, ok := futexCompare(enc>>24&15, int32(old), int32(enc<<20)>>20)
	if !ok {
		return -ENOSYS
	}
	r := k.futexWakeKeyLocked(k1, n, futexMatchAny)
	if hit {
		r += k.futexWakeKeyLocked(k2, n2, futexMatchAny)
	}
	return int64(r)
}

func futexCompare(cmp uint32, old, arg int32) (hit, ok bool) {
	switch cmp {
	case 0:
		return old == arg, true
	case 1:
		return old != arg, true
	case 2:
		return old < arg, true
	case 3:
		return old <= arg, true
	case 4:
		return old > arg, true
	case 5:
		return old >= arg, true
	}
	return false, false
}

// futexDropMMLocked forgets waiters of an address space that is gone.
func (k *Kernel) futexDropMMLocked(mm int) {
	for key := range k.futex {
		if key.mm == mm {
			delete(k.futex, key)
		}
	}
}
