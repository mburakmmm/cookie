package shim

import (
	"unsafe"

	"cookie/arch/arm64"
)

// ---------------------------------------------------------------------------
// Shim threads = Linux threads of the runtime domain (Go Ms). M00: one CPU,
// switching happens only at blocking syscalls / sched_yield / exit (no
// timer-driven M preemption yet; see docs/m00/REPORT.md "Known gaps").
// ---------------------------------------------------------------------------

const (
	maxThreads = 64

	tsFree     = 0
	tsRunnable = 1
	tsRunning  = 2
	tsFutex    = 3
	tsSleep    = 4
	tsRead     = 5

	runtimePID = 1
)

type thread struct {
	ctx      [ctxSize / 8]uint64 // must be first: TPIDR_EL1 points here
	tid      int32
	state    uint32
	futex    uintptr // futex word VA while tsFutex
	deadline uint64  // CNTVCT deadline, 0 = none
	sigmask  uint64
	altSP    uint64
	altSize  uint64
	altFlags uint64
	clearTID uintptr // CLONE_CHILD_CLEARTID address
	readBuf  uintptr // pending console read
	readLen  uintptr
	waitFD   int // eventfd / epoll fd while blocked on it
}

var (
	threads     [maxThreads]thread
	cur         int
	nextTID     int32 = 2
	liveThreads int
	ctxSwitches uint64
	maxLive     int
)

//go:nosplit
func th(i int) *thread { return &threads[i&(maxThreads-1)] }

//go:nosplit
func curCtx() uintptr { return uintptr(unsafe.Pointer(th(cur))) }

// switchTo makes thread i current; restoreCtx will resume it.
//
//go:nosplit
func switchTo(i int) {
	if i != cur {
		ctxSwitches++
	}
	cur = i
	th(i).state = tsRunning
	arm64.SetTPIDREL1(uint64(uintptr(unsafe.Pointer(th(i)))))
}

// ---------------------------------------------------------------------------
// Time (ARM generic timer virtual counter + PL031 RTC for the epoch).
// ---------------------------------------------------------------------------

var (
	cntFreq      uint64
	bootCount    uint64
	realtimeBase uint64 // ns since epoch at bootCount
)

//go:nosplit
func ticksToNs(t uint64) uint64 {
	s := arm64.UDiv(t, cntFreq)
	r := t - s*cntFreq
	return s*1000000000 + arm64.UDiv(r*1000000000, cntFreq)
}

//go:nosplit
func nsToTicks(ns uint64) uint64 {
	s := ns / 1000000000
	r := ns % 1000000000
	return s*cntFreq + arm64.UDiv(r*cntFreq, 1000000000)
}

//go:nosplit
func monoTicks() uint64 { return arm64.ReadCNTVCT() }

//go:nosplit
func monoNs() uint64 { return ticksToNs(arm64.ReadCNTVCT() - bootCount) }

// ---------------------------------------------------------------------------
// Scheduler
// ---------------------------------------------------------------------------

// block parks the current thread in state st. trapDispatch runs the
// scheduler once the handler has returned (keeping nosplit chains shallow).
//
//go:nosplit
func block(st uint32) {
	th(cur).state = st
}

// schedule picks the next runnable thread round-robin; if none is runnable it
// idles until the earliest deadline (or console input), waking timed-out
// waiters. With nothing that could ever wake, the runtime domain is deadlocked.
//
//go:nosplit
func schedule() {
	for {
		for k := 1; k <= maxThreads; k++ {
			i := (cur + k) & (maxThreads - 1)
			t := th(i)
			if t.state == tsRunnable || (i == cur && t.state == tsRunning) {
				switchTo(i)
				return
			}
		}
		idle()
	}
}

// idle waits (polling; interrupts are masked in M00) for the earliest event:
// a deadline of a sleeping/waiting thread or console input for a reader.
//
//go:nosplit
func idle() {
	var earliest uint64
	for i := 0; i < maxThreads; i++ {
		t := th(i)
		if (t.state == tsFutex || t.state == tsSleep || t.state == tsEpollWait) && t.deadline != 0 {
			if earliest == 0 || t.deadline < earliest {
				earliest = t.deadline
			}
		}
	}
	console := anyConsoleWaiter()
	if earliest == 0 && !console {
		fatalMsg("all runtime-domain threads blocked with no wakeup source (deadlock)", uint64(liveThreads))
	}
	idleEntries++
	start := monoTicks()
	for {
		if console && consoleRxReady() && wakeWaiters() {
			break
		}
		now := monoTicks()
		if earliest != 0 && now >= earliest {
			for i := 0; i < maxThreads; i++ {
				t := th(i)
				if (t.state == tsFutex || t.state == tsSleep || t.state == tsEpollWait) && t.deadline != 0 && now >= t.deadline {
					if t.state == tsFutex {
						futexTimeouts++
						ctxSetReg(uintptr(unsafe.Pointer(t)), 0, negErrno(ETIMEDOUT))
					}
					// nanosleep / epoll_pwait: x0 already holds 0.
					t.state = tsRunnable
					t.deadline = 0
				}
			}
			break
		}
	}
	idleTicks += monoTicks() - start
}

var idleEntries, idleTicks uint64

// ---------------------------------------------------------------------------
// futex (private and shared keys are identical: one address space)
// ---------------------------------------------------------------------------

const (
	futexWait          = 0
	futexWake          = 1
	futexPrivateFlag   = 128
	futexClockRealtime = 256
)

var futexWaits, futexWakes, futexTimeouts uint64

//go:nosplit
func sysFutex(ctx uintptr) {
	addr := uintptr(ctxReg(ctx, 0))
	op := uint32(ctxReg(ctx, 1))
	val := uint32(ctxReg(ctx, 2))
	tsp := uintptr(ctxReg(ctx, 3))
	cmd := op &^ (futexPrivateFlag | futexClockRealtime)
	if addr&3 != 0 {
		setRet(ctx, negErrno(EINVAL))
		return
	}
	switch cmd {
	case futexWait:
		if op&futexClockRealtime != 0 {
			setRet(ctx, negErrno(ENOSYS)) // Linux: only valid with *_BITSET / *_PI variants
			return
		}
		if !accessOK(addr, 4, false) {
			setRet(ctx, negErrno(EFAULT))
			return
		}
		var deadline uint64
		if tsp != 0 {
			sec, nsec, ok := readTimespec(tsp)
			if !ok {
				setRet(ctx, negErrno(EFAULT))
				return
			}
			if sec < 0 || nsec < 0 || nsec >= 1000000000 {
				setRet(ctx, negErrno(EINVAL))
				return
			}
			deadline = arm64.ReadCNTVCT() + nsToTicks(uint64(sec)*1000000000+uint64(nsec))
			if deadline == 0 {
				deadline = 1
			}
		}
		// Single CPU with exceptions masked: the compare-and-block is atomic
		// with respect to every other runtime-domain thread.
		if *(*uint32)(unsafe.Pointer(addr)) != val {
			setRet(ctx, negErrno(EAGAIN))
			return
		}
		futexWaits++
		t := th(cur)
		t.futex = addr
		t.deadline = deadline
		setRet(ctx, 0) // value seen on a normal wake
		block(tsFutex)
	case futexWake:
		n := int(int32(val))
		if !accessOK(addr, 4, false) {
			setRet(ctx, negErrno(EFAULT))
			return
		}
		woken := 0
		for k := 1; k <= maxThreads && woken < n; k++ {
			i := (cur + k) & (maxThreads - 1)
			t := th(i)
			if t.state == tsFutex && t.futex == addr {
				t.state = tsRunnable
				t.deadline = 0
				t.futex = 0
				woken++
			}
		}
		futexWakes += uint64(woken)
		setRet(ctx, uint64(woken))
	default:
		setRet(ctx, negErrno(ENOSYS))
		noteUnsupported(98, uint64(op))
	}
}

// ---------------------------------------------------------------------------
// clone / exit
// ---------------------------------------------------------------------------

const (
	cloneVM            = 0x00000100
	cloneFS            = 0x00000200
	cloneFiles         = 0x00000400
	cloneSighand       = 0x00000800
	cloneThread        = 0x00010000
	cloneSysvsem       = 0x00040000
	cloneSettls        = 0x00080000
	cloneParentSettid  = 0x00100000
	cloneChildCleartid = 0x00200000
	cloneChildSettid   = 0x01000000

	cloneSupported = cloneVM | cloneFS | cloneFiles | cloneSighand | cloneThread | cloneSysvsem |
		cloneSettls | cloneParentSettid | cloneChildCleartid | cloneChildSettid
	cloneRequired = cloneVM | cloneSighand | cloneThread
)

var clones uint64

// sysClone implements thread creation within the runtime domain:
// clone(flags, newsp, parent_tid, tls, child_tid) (arm64 argument order).
//
//go:nosplit
func sysClone(ctx uintptr) {
	flags := ctxReg(ctx, 0)
	newsp := ctxReg(ctx, 1)
	ptid := uintptr(ctxReg(ctx, 2))
	tls := ctxReg(ctx, 3)
	ctid := uintptr(ctxReg(ctx, 4))
	if flags&^cloneSupported != 0 || flags&cloneRequired != cloneRequired {
		// The runtime domain is one thread group; process creation is not a
		// shim service (Linux processes live in EL0 from M03 on).
		setRet(ctx, negErrno(EINVAL))
		noteUnsupported(220, flags)
		return
	}
	if newsp&15 != 0 {
		setRet(ctx, negErrno(EINVAL))
		return
	}
	if flags&cloneParentSettid != 0 && !accessOK(ptid, 4, true) {
		setRet(ctx, negErrno(EFAULT))
		return
	}
	if flags&cloneChildSettid != 0 && !accessOK(ctid, 4, true) {
		setRet(ctx, negErrno(EFAULT))
		return
	}
	slot := -1
	for i := 0; i < maxThreads; i++ {
		if th(i).state == tsFree {
			slot = i
			break
		}
	}
	if slot < 0 {
		setRet(ctx, negErrno(EAGAIN))
		return
	}
	parent := th(cur)
	child := th(slot)
	child.ctx = parent.ctx // full register/FP/TPIDR_EL0 state at the SVC
	childCtx := uintptr(unsafe.Pointer(child))
	ctxSetReg(childCtx, 0, 0)
	if newsp != 0 {
		ctxSetField(childCtx, ctxSP, newsp)
	}
	if flags&cloneSettls != 0 {
		ctxSetField(childCtx, ctxTPIDR0, tls)
	}
	tid := nextTID
	nextTID++
	child.tid = tid
	child.sigmask = parent.sigmask
	child.altSP, child.altSize, child.altFlags = 0, 0, 2 // SS_DISABLE: CLONE_VM clears the altstack
	child.futex, child.deadline = 0, 0
	child.clearTID = 0
	if flags&cloneChildCleartid != 0 {
		child.clearTID = ctid
	}
	if flags&cloneParentSettid != 0 {
		*(*int32)(unsafe.Pointer(ptid)) = tid
	}
	if flags&cloneChildSettid != 0 {
		*(*int32)(unsafe.Pointer(ctid)) = tid
	}
	child.state = tsRunnable
	liveThreads++
	if liveThreads > maxLive {
		maxLive = liveThreads
	}
	clones++
	setRet(ctx, uint64(tid))
}

// sysExitThread implements exit(2) for one thread.
//
//go:nosplit
func sysExitThread(ctx uintptr) {
	t := th(cur)
	if t.clearTID != 0 {
		if accessOK(t.clearTID, 4, true) {
			*(*int32)(unsafe.Pointer(t.clearTID)) = 0
			for k := 0; k < maxThreads; k++ {
				w := th(k)
				if w.state == tsFutex && w.futex == t.clearTID {
					w.state = tsRunnable
					w.deadline = 0
					break
				}
			}
		}
	}
	liveThreads--
	if liveThreads == 0 {
		shutdown(int(int32(ctxReg(ctx, 0))), "last thread exited")
	}
	t.state = tsFree
	t.tid = 0
	threadExits++
}

var threadExits uint64
