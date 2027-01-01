package shim

import (
	"math/bits"
	"unsafe"

	"cookie/arch"
)

// ---------------------------------------------------------------------------
// Shim threads = Linux threads of the runtime domain (Go Ms). One CPU:
// switching happens at blocking syscalls / sched_yield / exit and, since M01,
// when the virtual-timer time slice of the running thread expires while
// another thread is runnable (irq.go). This is OS-level M preemption; Go's
// own async goroutine preemption uses signal delivery (signal.go, M02).
// ---------------------------------------------------------------------------

const (
	maxThreads = 512 // power of two (index masks); shared by runtime Ms and EL0 tasks (M07H: was 64)

	tsFree     = 0
	tsRunnable = 1
	tsRunning  = 2
	tsFutex    = 3
	tsSleep    = 4
	tsRead     = 5
	// 6-7: fd.go, 8-9: user.go, 10: group.go
	tsStates = 16 // power of two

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
	waitFD   int    // eventfd / epoll fd while blocked on it
	cpuTicks uint64 // CNTVCT ticks spent running (CLOCK_THREAD_CPUTIME_ID)
	cpu      int    // CPU index while tsRunning
	// Signals (signal.go)
	sigPending   uint64 // thread-directed pending set, bit sig-1
	sysArg0      uint64 // x0 at syscall entry (restart after a handler)
	savedMask    uint64 // mask to restore after epoll_pwait's temporary one
	hasSavedMask bool
	// EL0 tasks (user.go)
	user   bool   // runs at EL0 in process address space mm
	mm     int    // address space of a user task
	copyMM int    // runtime thread copying to/from this process (CopyIn/Out)
	upKind uint32 // why the task waits for the kernel
	upAt   uint64 // CNTVCT at the upcall / at Resume (latency counters)
	upGot  bool
	kick   bool // trap to the kernel before running EL0 code again
	step   bool // a debugger wants a trap after each instruction (SetStep)

	grp     int    // its group (group.go)
	allowed uint64 // CPUs it may run on (0: all), SetTaskSched
	slice   uint64 // its time slice in ticks (0: sliceTicks)

	// getrandom that waits for the source: its buffer and how much is filled.
	rngBuf, rngLen, rngDone uintptr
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

// slotHi bounds the thread table scans: every slot at or above it is free.
// Slots are taken lowest-first (sysClone, NewTask), so the used slots stay
// dense and a scan costs the live threads, not maxThreads. Shim lock.
var slotHi int

//go:nosplit
func slotTaken(i int) {
	if i+1 > slotHi {
		slotHi = i + 1
	}
}

// wrapStart / wrapSlot: round-robin over [0, hi) from c (no division in
// nosplit code). Slots at or above slotHi are free, so a cur there starts at 0.
//
//go:nosplit
func wrapStart(c, hi int) int {
	if c >= hi {
		return 0
	}
	return c
}

//go:nosplit
func wrapSlot(i, hi int) int { // i < 2*hi
	if i >= hi {
		i -= hi
	}
	return i
}

//go:nosplit
func slotFreed() {
	for slotHi > 0 && th(slotHi-1).state == tsFree {
		slotHi--
	}
}

// inState has a bit per thread slot for every state but tsFree, so that a scan
// touches the threads it is about and not the table: several run at every
// trap, with the shim lock held (M13). setState alone changes a state. Shim
// lock.
var inState [tsStates][maxThreads / 64]uint64

//go:nosplit
func setState(t *thread, st uint32) {
	i := threadIndex(t)
	w, b := (i>>6)&(maxThreads/64-1), uint64(1)<<uint(i&63)
	inState[t.state&(tsStates-1)][w] &^= b
	if t.state = st; st != tsFree {
		inState[st&(tsStates-1)][w] |= b
	}
}

// nextIn returns the first thread in state st at slot from or above, -1 if
// there is none.
//
//go:nosplit
func nextIn(st uint32, from int) int {
	set := &inState[st&(tsStates-1)]
	for w := from >> 6; w < maxThreads/64 && w<<6 < slotHi; w++ {
		v := set[w&(maxThreads/64-1)]
		if w == from>>6 {
			v &= ^uint64(0) << uint(from&63)
		}
		if v != 0 {
			return w<<6 + bits.TrailingZeros64(v)
		}
	}
	return -1
}

// runnableFrom returns the first runnable thread at slot from or above that
// this CPU may run, -1 if there is none.
//
//go:nosplit
func runnableFrom(from int) int {
	i := nextIn(tsRunnable, from)
	for i >= 0 {
		t := th(i)
		if mayRunOn(t, thisCPU) {
			until := throttled(t.grp)
			if until == 0 || t.kick {
				break
			}
			t.deadline = until
			setState(t, tsThrottled)
		}
		i = nextIn(tsRunnable, i+1)
	}
	return i
}

//go:nosplit
func curCtx() uintptr { return uintptr(unsafe.Pointer(th(cur))) }

// switchTo makes thread i current; restoreCtx will resume it.
//
//go:nosplit
func switchTo(i int) {
	if i != cur {
		ctxSwitches++
	}
	accountCur(monoTicks())
	cur = i
	if t := th(i); t.upAt != 0 {
		if t.user {
			upRunTicks += monoTicks() - t.upAt // Resume -> running at EL0 again
		} else {
			upWakeTicks += monoTicks() - t.upAt // upcall -> dispatcher thread runs
			upWakes++
		}
		t.upAt = 0
	}
	setState(th(i), tsRunning)
	th(i).cpu = thisCPU
	curAcct = true
	sliceEnd = runStart + sliceTicks
	if s := th(i).slice; s != 0 {
		sliceEnd = runStart + s
	}
	if nQuotas != 0 && th(i).user {
		sliceEnd = min(sliceEnd, runStart+min(quotaLeft(th(i).grp), sliceTicks))
	}
	arch.SetThread(uint64(uintptr(unsafe.Pointer(th(i)))))
	arch.SetRoot(threadRoot(th(i))) // process address space or the runtime root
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
	s := arch.UDiv(t, cntFreq)
	r := t - s*cntFreq
	return s*1000000000 + arch.UDiv(r*1000000000, cntFreq)
}

//go:nosplit
func nsToTicks(ns uint64) uint64 {
	s := ns / 1000000000
	r := ns % 1000000000
	return s*cntFreq + arch.UDiv(r*cntFreq, 1000000000)
}

//go:nosplit
func monoTicks() uint64 { return arch.Counter() }

//go:nosplit
func monoNs() uint64 { return ticksToNs(arch.Counter() - bootCount) }

// ---------------------------------------------------------------------------
// Scheduler
// ---------------------------------------------------------------------------

// block parks the current thread in state st. trapDispatch runs the
// scheduler once the handler has returned (keeping nosplit chains shallow).
//
// A thread never sleeps with a deliverable signal pending (Linux checks
// signal_pending in every interruptible wait): the syscall is interrupted at
// once and the signal is delivered on the way out.
//
//go:nosplit
func block(st uint32) {
	t := th(cur)
	setState(t, st)
	if avail := (t.sigPending | procPending) &^ t.sigmask; avail != 0 {
		sig := int64(1)
		for avail&1 == 0 {
			avail >>= 1
			sig++
		}
		interruptSyscall(t, sig)
	}
}

// schedule picks the next runnable thread round-robin; if none is runnable it
// idles until the earliest deadline (or console input), waking timed-out
// waiters. With nothing that could ever wake, the runtime domain is deadlocked.
//
//go:nosplit
func schedule() {
	for {
		var i int
		if nGroups != 0 {
			i = pickGrouped()
		} else if i = runnableFrom(cur + 1); i < 0 {
			i = runnableFrom(0) // up to cur
		}
		if t := th(cur); (i < 0 || i == cur) && t.state == tsRunning && t.cpu == thisCPU && mayRunOn(t, thisCPU) {
			i = cur
		}
		if i >= 0 {
			switchTo(i)
			return
		}
		idle()
	}
}

// earliestDeadline returns the earliest CNTVCT deadline of a timed waiter.
//
//go:nosplit
func earliestDeadline() uint64 {
	var earliest uint64
	for _, st := range timedStates {
		for i := nextIn(st, 0); i >= 0; i = nextIn(st, i+1) {
			if d := th(i).deadline; d != 0 && (earliest == 0 || d < earliest) {
				earliest = d
			}
		}
	}
	return earliest
}

// timedStates are the states a deadline ends.
var timedStates = [...]uint32{tsFutex, tsSleep, tsEpollWait, tsThrottled}

// expireDeadlines makes every timed waiter whose deadline has passed runnable.
//
//go:nosplit
func expireDeadlines(now uint64) {
	for _, st := range timedStates {
		for i := nextIn(st, 0); i >= 0; i = nextIn(st, i+1) {
			t := th(i)
			if t.deadline == 0 || now < t.deadline {
				continue
			}
			if st == tsFutex {
				futexTimeouts++
				setRet(uintptr(unsafe.Pointer(t)), negErrno(ETIMEDOUT))
			}
			// nanosleep / epoll_pwait: x0 already holds 0.
			setState(t, tsRunnable)
			t.deadline = 0
		}
	}
}

//go:nosplit
func mayRunOn(t *thread, cpu int) bool {
	return t.allowed == 0 || t.allowed>>uint(cpu&63)&1 != 0
}

// runnableHere reports whether some thread waits that this CPU may run.
//
//go:nosplit
func runnableHere() bool { return runnableFrom(0) >= 0 }

// otherRunnable reports whether a thread other than cur could run here.
//
//go:nosplit
func otherRunnable() bool {
	i := runnableFrom(0)
	if i == cur {
		i = runnableFrom(cur + 1)
	}
	return i >= 0
}

// accountCur charges the CPU time since runStart to the current thread.
//
//go:nosplit
func accountCur(now uint64) {
	if curAcct && now > runStart {
		th(cur).cpuTicks += now - runStart
		cpuBusy[thisCPU&(maxCPUs-1)] += now - runStart
		if th(cur).user {
			cpuUser[thisCPU&(maxCPUs-1)] += now - runStart
		}
		if nGroups != 0 {
			chargeCPU(th(cur), now-runStart)
		}
	}
	runStart = now
}

// running is what CPU i runs, for how long, and has not been charged for
// yet: its last trap may be long ago. -1: nothing.
//
//go:nosplit
func running(i int, now uint64) (thread int, ticks uint64) {
	c := cpuAt(i)
	on, t, start := c.curAcct, c.cur, c.runStart
	if i == thisCPU {
		on, t, start = curAcct, cur, runStart
	}
	if !on || now <= start {
		return -1, 0
	}
	return t, now - start
}

// anyState reports whether some thread is in state st.
//
//go:nosplit
func anyState(st uint32) bool { return nextIn(st, 0) >= 0 }

const consolePollNs = 10e6

// idle sleeps this CPU until a thread becomes runnable. It releases the shim
// lock around WFI; it is woken by its virtual timer (earliest deadline), the
// console RX interrupt or a wake-up SGI from another CPU. Without a console
// interrupt it looks every consolePollNs while a console reader waits, if
// there is a port at all; the lock is free in between.
//
//go:nosplit
func idle() {
	start := monoTicks()
	accountCur(start)
	curAcct = false
	// Leave the last task's address space: once that task exits, its root
	// table is freed and reused, and every IRQ taken while idle would walk
	// kernel VAs through it (M05 finding: HVF stage-2 aborts on kernel text).
	arch.SetRoot(rootValue(0))
	idleEntries++
	for {
		earliest := earliestDeadline()
		console := anyConsoleWaiter()
		if earliest == 0 && !console && !anyState(tsRunning) && !anyState(tsRunnable) {
			fatalMsg("all runtime-domain threads blocked with no wakeup source (deadlock)", uint64(liveThreads))
		}
		consoleIRQ(console)
		rx := console && consoleRxReady()
		wake := earliest
		if console && !uartHasIRQ() && uartPresent() {
			if at := monoTicks() + nsToTicks(consolePollNs); wake == 0 || at < wake {
				wake = at
			}
		}
		if !rx && (earliest == 0 || monoTicks() < earliest) {
			if !pollIdle(earliest) {
				cpuAt(thisCPU).idle = true
				unlockShim()
				setTimer(wake)
				arch.WFI()
				ackEarly()
				lockShim()
				cpuAt(thisCPU).idle, cpuAt(thisCPU).kicked = false, false
				idleWFIs++
			}
		}
		ackIRQs()
		if wakePending {
			wakePending = false
			wakeWaiters()
		}
		if console && consoleRxReady() {
			wakeWaiters()
		}
		if now := monoTicks(); earliest != 0 && now >= earliest {
			expireDeadlines(now)
		}
		if runnableHere() {
			break
		}
	}
	end := monoTicks()
	pollAdapt(cpuAt(thisCPU), end-start)
	idleTicks += end - start
	runStart = end
}

var idleEntries, idleTicks, idleWFIs uint64

var (
	runStart     uint64 // CNTVCT when cur started its current run
	deadCPUTicks uint64 // CPU time of exited threads (process CPU clock)
)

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
	addr := uintptr(arg(ctx, 0))
	op := uint32(arg(ctx, 1))
	val := uint32(arg(ctx, 2))
	tsp := uintptr(arg(ctx, 3))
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
			deadline = arch.Counter() + nsToTicks(uint64(sec)*1000000000+uint64(nsec))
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
		// Round-robin from cur's slot, as schedule.
		for pass, i := 0, nextIn(tsFutex, cur+1); woken < n; {
			if i < 0 {
				if pass++; pass == 2 {
					break
				}
				i = nextIn(tsFutex, 0)
				continue
			}
			if t := th(i); t.futex == addr {
				setState(t, tsRunnable)
				t.deadline = 0
				t.futex = 0
				woken++
			}
			i = nextIn(tsFutex, i+1)
		}
		futexWakes += uint64(woken)
		setRet(ctx, uint64(woken))
	default:
		setRet(ctx, negErrno(ENOSYS))
		noteUnsupported(sysFutexNR, uint64(op))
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
// clone(flags, newsp, parent_tid, ...); the order of child_tid and tls is
// the architecture's.
//
//go:nosplit
func sysClone(ctx uintptr) {
	flags, newsp := arg(ctx, 0), arg(ctx, 1)
	ptid, ctid, tls := uintptr(arg(ctx, 2)), uintptr(arg(ctx, cloneArgCTID)), arg(ctx, cloneArgTLS)
	if flags&^cloneSupported != 0 || flags&cloneRequired != cloneRequired {
		// The runtime domain is one thread group; process creation is not a
		// shim service (Linux processes live in EL0 from M03 on).
		setRet(ctx, negErrno(EINVAL))
		noteUnsupported(sysCloneNR, flags)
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
	if flags&cloneChildSettid != 0 && !accessOK(ctid, 4, true) || flags&cloneSettls != 0 && !tlsReady(tls) {
		setRet(ctx, negErrno(EFAULT))
		return
	}
	slot := -1
	for i := 0; i < maxThreads; i++ { // full range: a free slot may be above slotHi
		if th(i).state == tsFree {
			slot = i
			break
		}
	}
	if slot < 0 {
		setRet(ctx, negErrno(EAGAIN))
		return
	}
	slotTaken(slot)
	parent := th(cur)
	child := th(slot)
	ctxCopy(child, parent) // the full register, FP and TLS state at the syscall
	childCtx := uintptr(unsafe.Pointer(child))
	setRet(childCtx, 0)
	if newsp != 0 {
		ctxSetField(childCtx, ctxSP, newsp)
	}
	if flags&cloneSettls != 0 {
		ctxSetField(childCtx, ctxTLS, tls)
	}
	tid := nextTID
	nextTID++
	child.tid = tid
	child.sigmask = parent.sigmask
	child.altSP, child.altSize, child.altFlags = 0, 0, 2 // SS_DISABLE: CLONE_VM clears the altstack
	child.futex, child.deadline = 0, 0
	child.cpuTicks = 0
	child.sigPending, child.hasSavedMask = 0, false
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
	setState(child, tsRunnable)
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
			for k := nextIn(tsFutex, 0); k >= 0; k = nextIn(tsFutex, k+1) {
				if w := th(k); w.futex == t.clearTID {
					setState(w, tsRunnable)
					w.deadline = 0
					break
				}
			}
		}
	}
	accountCur(monoTicks())
	curAcct = false
	deadCPUTicks += t.cpuTicks
	liveThreads--
	if liveThreads == 0 {
		shutdown(int(int32(arg(ctx, 0))), "last thread exited")
	}
	setState(t, tsFree)
	t.tid = 0
	slotFreed()
	threadExits++
}

var threadExits uint64
