package main

// M02 guest suites: Go runtime maturity on the Cookie Shim.
//
//	m02          signal delivery / async preemption / fault-to-panic suite
//	stress SECS  concurrent runtime stress for SECS seconds (default 600)
//	fault-dfl    SIGSEGV reset to SIG_DFL, then a fault: the domain is killed
//	sigill       undefined instruction: Go's SIGILL crash path
//	sigterm      SIGTERM without os/signal: runtime dieFromSignal as PID 1
//
// Every check states a correctness invariant; times, rates and pauses are
// printed as measurements (M02 baseline), not pass thresholds, except for
// liveness bounds that only a hang or a lost event can exceed.

import (
	"context"
	"errors"
	"fmt"
	"math"
	"math/rand"
	"os"
	"os/signal"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"cookie/kernel/event"
	"cookie/shim"
)

const (
	sysRtSigprocmask = syscall.SYS_RT_SIGPROCMASK
	sysRtSigaction   = syscall.SYS_RT_SIGACTION
	sysSigaltstack   = syscall.SYS_SIGALTSTACK
	sysNanosleep     = syscall.SYS_NANOSLEEP
	sysTgkill        = syscall.SYS_TGKILL
	sigBlock         = 0
	sigUnblock       = 1
	sigRT40          = syscall.Signal(40)
)

func regSpin(seed uint64, rounds int) uint64
func udf()

func regSpinWant(seed uint64) uint64 {
	var x uint64
	for k := uint64(2); k <= regSpinLast; k++ {
		if k != 18 {
			x ^= seed + k
		}
	}
	return x
}

func sigset(s ...syscall.Signal) uint64 {
	var m uint64
	for _, x := range s {
		m |= 1 << (uint(x) - 1)
	}
	return m
}

func procmask(how int, set uint64) (old uint64, e syscall.Errno) {
	_, e = raw(sysRtSigprocmask, uintptr(how), uintptr(unsafe.Pointer(&set)), uintptr(unsafe.Pointer(&old)), 8)
	return
}

// onThread runs f on a fresh goroutine locked to its own OS thread and passes
// it the thread's TID through tidc before f starts its work.
func onThread(f func(tid int)) chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		f(syscall.Gettid())
	}()
	return done
}

func waitSig(c chan os.Signal, d time.Duration) bool {
	select {
	case <-c:
		return true
	case <-time.After(d):
		return false
	}
}

func drain(c chan os.Signal) {
	for {
		select {
		case <-c:
		default:
			return
		}
	}
}

// ---------------------------------------------------------------------------
// Async preemption
// ---------------------------------------------------------------------------

// spinners starts n goroutines in call-free loops (no cooperative preemption
// point) and returns a stop function and their progress counters.
func spinners(n int) (stop func(), cnt []atomic.Uint64) {
	var halt atomic.Int32
	var wg sync.WaitGroup
	cnt = make([]atomic.Uint64, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for halt.Load() == 0 {
				for k := 0; k < 1<<16; k++ { // no calls: only async preemption stops it
				}
				cnt[i].Add(1)
			}
		}(i)
	}
	return func() { halt.Store(1); wg.Wait() }, cnt
}

// lockAt takes the shim's lock n times, each time with the stack a page and
// 16 bytes further down: whatever the lock's code pushes comes to lie on the
// far side of a page nobody has touched once, and faults there. (M13: on
// x86-64 such a fault between taking the lock and noting its owner waited for
// that lock for ever.)
//
//go:noinline
func lockAt(n int) byte {
	var b [4096 - 32]byte
	b[n&1023] = byte(n)
	shim.Snapshot()
	if n > 0 {
		b[n&511] += lockAt(n - 1)
	}
	return b[n&1023]
}

func testLockOnNewStack() {
	const each, rounds = 300, 6
	hold := make(chan struct{})
	done := make(chan struct{}, rounds)
	for i := 0; i < rounds; i++ { // one after the other, all kept: no stack is used again
		go func() { lockAt(each); done <- struct{}{}; <-hold }()
		<-done
	}
	close(hold)
	check("lock-on-new-stack", true, fmt.Sprintf("%d lock acquisitions at %d stack depths", rounds*(each+1), each+1))
}

// testWaitGivesUpP: a goroutine that waits for the shim's events for long is
// parked, not in a system call: there it would keep its P for 10 to 20 ms,
// and with as many waits as Ps a timer that ends has none to run on (sleeping
// programs woke up to 20 ms late). A plain futex wait shows that the count
// sees the difference.
func testWaitGivesUpP() {
	n := runtime.GOMAXPROCS(0)
	inSyscall := func() int {
		m := []metrics.Sample{{Name: "/sched/goroutines/not-in-go:goroutines"}}
		metrics.Read(m)
		return int(m[0].Value.Uint64())
	}
	// (looked at until it is as wanted: a slow host may not have started the
	// waits yet; one that keeps its P does so for the whole second)
	count := func(wait func(word *uint32), good func(c int) bool) int {
		words := make([]uint32, n)
		before := inSyscall()
		var wg sync.WaitGroup
		for i := range n {
			wg.Add(1)
			go func() { defer wg.Done(); wait(&words[i]) }()
		}
		time.Sleep(50 * time.Millisecond)
		c := inSyscall() - before
		for at := time.Now(); !good(c) && time.Since(at) < 700*time.Millisecond; c = inSyscall() - before {
			time.Sleep(20 * time.Millisecond)
		}
		wg.Wait()
		return c
	}
	var res [2]atomic.Int32
	parked := count(func(w *uint32) {
		if event.New(w).Wait(0, time.Second) == event.TimedOut {
			res[0].Add(1)
		}
		if event.New(w).Wait(1, 0) == event.Moved { // (a word that is not what was seen)
			res[1].Add(1)
		}
	}, func(c int) bool { return c <= 0 })
	futex := count(func(w *uint32) {
		ts := syscall.NsecToTimespec(int64(time.Second))
		syscall.Syscall6(syscall.SYS_FUTEX, uintptr(unsafe.Pointer(w)), 0|128, 0, uintptr(unsafe.Pointer(&ts)), 0, 0)
	}, func(c int) bool { return c >= n })
	check("wait-gives-up-p", parked <= 0 && futex >= n && int(res[0].Load()) == n && int(res[1].Load()) == n,
		fmt.Sprintf("%d waits: %d in a system call (futex waits: %d), timed out %d, moved %d", n, parked, futex, res[0].Load(), res[1].Load()))
}

func testAsyncPreempt() {
	n := runtime.GOMAXPROCS(0)
	s0 := shim.Snapshot()
	stop, cnt := spinners(n) // every P busy with a call-free loop
	time.Sleep(time.Millisecond)
	t0 := time.Now()
	for i := 0; i < 20; i++ {
		time.Sleep(time.Millisecond) // main needs a P back each time
	}
	wake := time.Since(t0)
	gc0 := time.Now()
	runtime.GC() // stop-the-world must preempt every spinner
	gcd := time.Since(gc0)
	stop()
	s1 := shim.Snapshot()
	check("async-preempt", wake < 10*time.Second && s1.SignalsDelivered > s0.SignalsDelivered,
		fmt.Sprintf("procs=%d 20x1ms_sleeps=%v preempt_signals=%d", n, wake.Round(time.Millisecond), s1.SignalsDelivered-s0.SignalsDelivered))
	check("gc-stw-preempts-loops", gcd < 10*time.Second, fmt.Sprintf("runtime.GC with %d call-free loops took %v (measurement)", n, gcd.Round(time.Microsecond)))

	// The shim's functions take its lock with interrupts masked: nothing in
	// them may let the scheduler in, however often it asks.
	calls, ended := make([]atomic.Int64, n), make(chan struct{})
	var wg sync.WaitGroup
	for i := range calls {
		wg.Go(func() {
			for {
				select {
				case <-ended:
					return
				default:
				}
				for _, f := range lockedCalls {
					f()
				}
				calls[i].Add(1)
			}
		})
	}
	l0, gcs := time.Now(), 0
	for ; time.Since(l0) < 400*time.Millisecond; gcs++ {
		runtime.GC() // asks every goroutine that runs to stop
	}
	close(ended)
	wg.Wait()
	total := int64(0)
	for i := range calls {
		total += calls[i].Load()
	}
	check("lock-under-preemption", total > 0 && gcs > 0, fmt.Sprintf("%d rounds of %d functions during %d collections", total, len(lockedCalls), gcs))

	// Fairness among goroutines: 4 per P, all call-free. Without async
	// preemption the goroutines queued behind the first n never run; with it
	// every one progresses. Liveness bound 30 s (serialised vCPUs on a loaded
	// host are slow); the time until all have progressed is a measurement.
	stop, cnt = spinners(4 * n)
	f0 := time.Now()
	all := false
	for !all && time.Since(f0) < 30*time.Second {
		time.Sleep(10 * time.Millisecond)
		all = true
		for i := range cnt {
			all = all && cnt[i].Load() > 0
		}
	}
	tAll := time.Since(f0)
	stop()
	lo, hi := cnt[0].Load(), cnt[0].Load()
	for i := range cnt {
		lo, hi = min(lo, cnt[i].Load()), max(hi, cnt[i].Load())
	}
	check("goroutine-fairness", all, fmt.Sprintf("goroutines=%d all_progressed_after=%v bursts min=%d max=%d (measurement)", 4*n, tAll.Round(time.Millisecond), lo, hi))
}

// ---------------------------------------------------------------------------
// Faults become Go panics
// ---------------------------------------------------------------------------

func catch(f func()) (err error) {
	defer func() {
		if r := recover(); r != nil {
			if e, ok := r.(error); ok {
				err = e
			} else {
				err = fmt.Errorf("%v", r)
			}
		}
	}()
	f()
	return nil
}

type addrErr interface{ Addr() uintptr }

func testFaultSignals() {
	s0 := shim.Snapshot()
	err := catch(func() {
		var p *int
		*p = 1
	})
	check("sigsegv-nil-panic", err != nil && strings.Contains(err.Error(), "nil pointer dereference"), fmt.Sprintf("recovered: %v", err))

	old := debug.SetPanicOnFault(true)
	const hole = uintptr(0x00007e0000000000) // inside the 47-bit window, never mapped
	err = catch(func() { _ = *(*uint64)(unsafe.Pointer(hole)) })
	var ae addrErr
	ok := errors.As(err, &ae) && ae.Addr() == hole
	check("sigsegv-maperr-addr", ok, fmt.Sprintf("recovered: %v", err))

	ro, e := syscall.Mmap(-1, 0, 4096, syscall.PROT_READ, syscall.MAP_ANON|syscall.MAP_PRIVATE)
	if e == nil {
		_ = ro[0] // fault the page in read-only
		target := uintptr(unsafe.Pointer(&ro[8]))
		err = catch(func() { *(*uint64)(unsafe.Pointer(target)) = 1 })
		ok = errors.As(err, &ae) && ae.Addr() == target
		syscall.Munmap(ro)
	}
	check("sigsegv-accerr-addr", e == nil && ok, fmt.Sprintf("write to PROT_READ: %v (mmap %v)", err, e))

	testArchFault(func(f func()) (uintptr, error) { // (one fault signal)
		err := catch(f)
		if !errors.As(err, &ae) {
			return ^uintptr(0), err
		}
		return ae.Addr(), err
	})
	debug.SetPanicOnFault(old)

	s1 := shim.Snapshot()
	check("fault-signal-count", s1.FaultSignals-s0.FaultSignals == 4, fmt.Sprintf("fault_signals=%d", s1.FaultSignals-s0.FaultSignals))
}

// ---------------------------------------------------------------------------
// Generation, masks, altstack, interrupted syscalls
// ---------------------------------------------------------------------------

func testSignalSemantics() {
	pid := os.Getpid()
	c1 := make(chan os.Signal, 64)
	c2 := make(chan os.Signal, 64)
	cr := make(chan os.Signal, 64)
	signal.Notify(c1, syscall.SIGUSR1)
	signal.Notify(c2, syscall.SIGUSR2)
	signal.Notify(cr, sigRT40)
	defer signal.Stop(c1)
	defer signal.Stop(c2)
	defer signal.Stop(cr)

	// Process- and thread-directed generation.
	e1 := syscall.Kill(pid, syscall.SIGUSR1)
	got1 := waitSig(c1, 2*time.Second)
	e2 := syscall.Tgkill(pid, syscall.Gettid(), syscall.SIGUSR2)
	got2 := waitSig(c2, 2*time.Second)
	check("kill-tgkill-notify", e1 == nil && got1 && e2 == nil && got2, fmt.Sprintf("kill=%v recv=%v tgkill=%v recv=%v", e1, got1, e2, got2))

	// Error paths (Linux 6.12 semantics).
	eAll := syscall.Kill(-1, syscall.SIGUSR1) // no process other than init/caller
	eSig := syscall.Kill(pid, syscall.Signal(65))
	eTid := syscall.Tgkill(pid, 999999, 0)
	eProbe := syscall.Kill(pid, 0)
	check("kill-errors", eAll == syscall.ESRCH && eSig == syscall.EINVAL && eTid == syscall.ESRCH && eProbe == nil,
		fmt.Sprintf("kill(-1)=%v sig65=%v tgkill(bad tid)=%v probe=%v", eAll, eSig, eTid, eProbe))

	// Blocked signal stays pending until unblocked; RT signal queues once.
	var maskOK, rtOK bool
	var detail string
	<-onThread(func(tid int) {
		old, e := procmask(sigBlock, sigset(syscall.SIGUSR1, sigRT40))
		if e != 0 {
			detail = "sigprocmask: " + e.Error()
			return
		}
		drain(c1)
		syscall.Tgkill(pid, tid, syscall.SIGUSR1)
		eR1 := syscall.Tgkill(pid, tid, sigRT40)
		eR2 := syscall.Tgkill(pid, tid, sigRT40)
		early := waitSig(c1, 100*time.Millisecond)
		var cur uint64
		raw(sysRtSigprocmask, sigBlock, 0, uintptr(unsafe.Pointer(&cur)), 8)
		procmask(2, old) // SIG_SETMASK: delivered on return from this syscall
		late := waitSig(c1, 2*time.Second)
		rt := waitSig(cr, 2*time.Second)
		rtTwice := waitSig(cr, 100*time.Millisecond)
		maskOK = !early && late && cur&sigset(syscall.SIGUSR1) != 0
		rtOK = eR1 == nil && eR2 == syscall.EAGAIN && rt && !rtTwice
		detail = fmt.Sprintf("early=%v after_unblock=%v rt_first=%v rt_second=%v rt_recv=%v rt_dup=%v", early, late, eR1, eR2, rt, rtTwice)
	})
	check("sigmask-pending", maskOK, detail)
	check("rt-signal-queue", rtOK, detail)

	// The runtime's per-M alternate signal stack is reported by sigaltstack.
	var ss [3]uint64
	var eAlt syscall.Errno
	<-onThread(func(int) { _, eAlt = raw(sysSigaltstack, 0, uintptr(unsafe.Pointer(&ss))) })
	check("sigaltstack-query", eAlt == 0 && ss[0] != 0 && ss[1]&2 == 0 && ss[2] >= 5120,
		fmt.Sprintf("sp=%#x flags=%d size=%d", ss[0], uint32(ss[1]), ss[2]))

	// nanosleep is interrupted (EINTR, remaining time written) even under SA_RESTART.
	var nsErr syscall.Errno
	var rem syscall.Timespec
	tidc := make(chan int, 1)
	done := onThread(func(tid int) {
		tidc <- tid
		req := syscall.Timespec{Sec: 3}
		_, nsErr = raw(sysNanosleep, uintptr(unsafe.Pointer(&req)), uintptr(unsafe.Pointer(&rem)))
	})
	poke(pid, <-tidc, syscall.SIGUSR1, done)
	check("nanosleep-eintr", nsErr == syscall.EINTR && rem.Nano() > 0 && rem.Nano() < 3e9, fmt.Sprintf("err=%v rem=%v", nsErr, time.Duration(rem.Nano())))

	// futex without timeout restarts after an SA_RESTART handler; with a
	// timeout it fails with EINTR.
	s0 := shim.Snapshot()
	var word uint32
	var fr uintptr
	var fe syscall.Errno
	done = onThread(func(tid int) {
		tidc <- tid
		fr, fe = raw(sysFutex, uintptr(unsafe.Pointer(&word)), futexWaitPriv, 0, 0)
	})
	tid := <-tidc
	deadline := time.Now().Add(10 * time.Second)
	for shim.Snapshot().SigRestarts == s0.SigRestarts && time.Now().Before(deadline) {
		syscall.Tgkill(pid, tid, syscall.SIGUSR1)
		time.Sleep(20 * time.Millisecond)
	}
	restarted := shim.Snapshot().SigRestarts > s0.SigRestarts
	stillBlocked := true
	select {
	case <-done:
		stillBlocked = false
	case <-time.After(50 * time.Millisecond):
	}
	atomic.StoreUint32(&word, 1)
	for wakeLoop := true; wakeLoop; {
		raw(sysFutex, uintptr(unsafe.Pointer(&word)), futexWakePriv, 1)
		select {
		case <-done:
			wakeLoop = false
		case <-time.After(10 * time.Millisecond):
		}
	}
	check("futex-sa-restart", restarted && stillBlocked && (fe == 0 && fr == 0 || fe == syscall.EAGAIN),
		fmt.Sprintf("restarts=%d blocked_after_handler=%v result=%d/%v", shim.Snapshot().SigRestarts-s0.SigRestarts, stillBlocked, fr, fe))

	var te syscall.Errno
	done = onThread(func(tid int) {
		tidc <- tid
		var w uint32
		ts := syscall.Timespec{Sec: 3}
		_, te = raw(sysFutex, uintptr(unsafe.Pointer(&w)), futexWaitPriv, 0, uintptr(unsafe.Pointer(&ts)))
	})
	poke(pid, <-tidc, syscall.SIGUSR1, done)
	check("futex-timed-eintr", te == syscall.EINTR, fmt.Sprintf("err=%v", te))

	// epoll_pwait's temporary mask lets SIGUSR2 through; the original mask
	// (SIGUSR2 blocked) is in force again afterwards.
	epfd, _ := syscall.EpollCreate1(0)
	var pe syscall.Errno
	var after uint64
	done = onThread(func(tid int) {
		old, _ := procmask(sigBlock, sigset(syscall.SIGUSR2))
		drain(c2)
		tidc <- tid
		var ev [16]byte
		tmp := old &^ sigset(syscall.SIGUSR2)
		_, pe = raw(sysEpollPwait, uintptr(epfd), uintptr(unsafe.Pointer(&ev)), 1, 3000, uintptr(unsafe.Pointer(&tmp)), 8)
		raw(sysRtSigprocmask, sigBlock, 0, uintptr(unsafe.Pointer(&after)), 8)
		procmask(2, old)
	})
	poke(pid, <-tidc, syscall.SIGUSR2, done)
	got := waitSig(c2, 2*time.Second)
	syscall.Close(epfd)
	check("epoll-pwait-sigmask", pe == syscall.EINTR && got && after&sigset(syscall.SIGUSR2) != 0,
		fmt.Sprintf("err=%v delivered=%v mask_restored=%v", pe, got, after&sigset(syscall.SIGUSR2) != 0))
}

// poke signals tid until done closes (bounded).
func poke(pid, tid int, sig syscall.Signal, done chan struct{}) {
	time.Sleep(20 * time.Millisecond)
	for i := 0; i < 500; i++ {
		syscall.Tgkill(pid, tid, sig)
		select {
		case <-done:
			return
		case <-time.After(20 * time.Millisecond):
		}
	}
	<-done
}

// ---------------------------------------------------------------------------
// Register, FP/SIMD and TLS state across signal frames
// ---------------------------------------------------------------------------

func testStateAcrossSignals() {
	pid := os.Getpid()
	c := make(chan os.Signal, 256)
	signal.Notify(c, syscall.SIGUSR1)
	defer signal.Stop(c)
	const workers = 4
	var bad [workers][3]int
	tids := make(chan int, workers)
	var stop atomic.Int32
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			tids <- syscall.Gettid()
			tp := uint64(0x5a5a000000000000) | uint64(w)<<8
			orig := readTPIDR()
			writeTPIDR(tp)
			seed := uint64(w+1) * 0x1000
			fpWant := fpSpin(seed, 200_000)
			for stop.Load() == 0 {
				if regSpin(seed, 200_000) != regSpinWant(seed) {
					bad[w][0]++
				}
				if fpSpin(seed, 200_000) != fpWant {
					bad[w][1]++
				}
				if readTPIDR() != tp {
					bad[w][2]++
				}
				runtime.Gosched() // asm loops are not async-preemptible (Go rule): yield the P
			}
			writeTPIDR(orig)
		}(w)
	}
	var ts []int
	for i := 0; i < workers; i++ {
		ts = append(ts, <-tids)
	}
	s0 := shim.Snapshot()
	sent := 0
	for t0 := time.Now(); time.Since(t0) < 2*time.Second; sent++ {
		syscall.Tgkill(pid, ts[sent%workers], syscall.SIGUSR1)
		time.Sleep(2 * time.Millisecond)
	}
	stop.Store(1)
	wg.Wait()
	s1 := shim.Snapshot()
	var r, f, t int
	for w := range bad {
		r, f, t = r+bad[w][0], f+bad[w][1], t+bad[w][2]
	}
	deliv := s1.SignalsDelivered - s0.SignalsDelivered
	check("gpr-across-signals", r == 0 && deliv > 0, fmt.Sprintf("mismatches=%d tgkills=%d delivered=%d", r, sent, deliv))
	check("fpsimd-across-signals", f == 0, fmt.Sprintf("mismatches=%d", f))
	check("tls-across-signals", t == 0, fmt.Sprintf("mismatches=%d sigreturns=%d", t, s1.Sigreturns-s0.Sigreturns))
}

// testMemoryHighWater: memory returned by the runtime scavenger (madvise
// DONTNEED) goes back to the PMM.
func testMemoryHighWater() {
	runtime.GC()
	debug.FreeOSMemory()
	f0 := shim.Snapshot().FramesUsed
	big := make([][]byte, 16)
	for i := range big {
		big[i] = make([]byte, 4<<20)
		for j := 0; j < len(big[i]); j += 4096 {
			big[i][j] = byte(j)
		}
	}
	f1 := shim.Snapshot().FramesUsed
	big = nil
	runtime.GC()
	debug.FreeOSMemory()
	f2 := shim.Snapshot().FramesUsed
	grew, back := int64(f1)-int64(f0), int64(f1)-int64(f2)
	check("memory-returned", grew >= 16*1024 && back >= grew*3/4,
		fmt.Sprintf("frames before=%d touched=%d after_free=%d (64 MiB = 16384 frames)", f0, f1, f2))
	runtime.KeepAlive(big)
}

// testFrameAtStackTop: a signal frame written at the top of an alternate
// stack whose next page is unmapped must still return (rt_sigreturn reads
// only the records the frame holds).
func testFrameAtStackTop() {
	pid := os.Getpid()
	c := make(chan os.Signal, 8)
	signal.Notify(c, syscall.SIGUSR1)
	defer signal.Stop(c)
	mem, err := syscall.Mmap(-1, 0, 3*4096, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_ANON|syscall.MAP_PRIVATE)
	if err != nil {
		check("sigframe-at-stack-top", false, err.Error())
		return
	}
	base := uintptr(unsafe.Pointer(&mem[0]))
	// The page above the alt stack becomes a hole (raw munmap: the syscall
	// package only unmaps whole slices it mapped itself).
	if _, e := raw(syscall.SYS_MUNMAP, base+2*4096, 4096); e != 0 {
		check("sigframe-at-stack-top", false, "munmap: "+e.Error())
		return
	}
	var e syscall.Errno
	var got bool
	<-onThread(func(tid int) {
		var old [3]uint64
		ss := [3]uint64{uint64(base), 0, 2 * 4096}
		raw(sysSigaltstack, uintptr(unsafe.Pointer(&ss)), uintptr(unsafe.Pointer(&old)))
		_, e = raw(sysTgkill, uintptr(pid), uintptr(tid), uintptr(syscall.SIGUSR1))
		got = waitSig(c, 2*time.Second)
		raw(sysSigaltstack, uintptr(unsafe.Pointer(&old)), 0) // restore the runtime's gsignal stack
	})
	raw(syscall.SYS_MUNMAP, base, 2*4096)
	check("sigframe-at-stack-top", e == 0 && got, fmt.Sprintf("tgkill=%v delivered_and_returned=%v", e, got))
}

func runM02() {
	testLockOnNewStack()
	testWaitGivesUpP()
	testAsyncPreempt()
	testFaultSignals()
	testSignalSemantics()
	testStateAcrossSignals()
	testFrameAtStackTop()
	testMemoryHighWater()
	st := shim.Snapshot()
	fmt.Printf("COOKIE-M02 signals sent=%d delivered=%d sigreturns=%d restarts=%d eintr=%d fault=%d lock acquires=%d contended=%d wait=%v\n",
		st.SignalsSent, st.SignalsDelivered, st.Sigreturns, st.SigRestarts, st.SigEINTR, st.FaultSignals,
		st.LockAcquires, st.LockContended, time.Duration(st.LockWaitNs))
}

// ---------------------------------------------------------------------------
// Fatal-path profiles
// ---------------------------------------------------------------------------

func runFaultDFL() {
	var act [4]uint64 // SIG_DFL
	_, e := raw(sysRtSigaction, 11, uintptr(unsafe.Pointer(&act)), 0, 8)
	fmt.Printf("COOKIE-M02 fault-dfl: SIGSEGV -> SIG_DFL (%v), faulting at 0x18\n", e)
	*(*uint64)(unsafe.Pointer(uintptr(0x18))) = 1
	fmt.Println("unreachable")
}

func runSigill() {
	fmt.Println("COOKIE-M02 sigill: executing an undefined instruction")
	udf()
	fmt.Println("unreachable")
}

func runSigterm() {
	fmt.Println("COOKIE-M02 sigterm: raising SIGTERM without os/signal (runtime dieFromSignal, PID 1)")
	syscall.Kill(os.Getpid(), syscall.SIGTERM)
	time.Sleep(5 * time.Second)
	fmt.Println("COOKIE-M02 sigterm: still running after 5 s (unexpected)")
}

// ---------------------------------------------------------------------------
// Stress
// ---------------------------------------------------------------------------

type worker struct {
	name string
	ops  atomic.Uint64
	bad  atomic.Uint64
}

func runStress(secs int) {
	dur := time.Duration(secs) * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), dur)
	defer cancel()
	pid := os.Getpid()
	n := runtime.GOMAXPROCS(0)
	fmt.Printf("COOKIE-M02 stress: %v, GOMAXPROCS=%d, GOGC=default, async preemption on\n", dur, n)

	var ws []*worker
	add := func(name string) *worker { w := &worker{name: name}; ws = append(ws, w); return w }
	var wg sync.WaitGroup
	run := func(w *worker, f func(*worker)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for ctx.Err() == nil {
				f(w)
			}
		}()
	}

	// Allocation churn: trees, maps, slices; results verified.
	for i := 0; i < 2; i++ {
		run(add(fmt.Sprintf("alloc%d", i)), func(w *worker) {
			t := buildTree(10, 1)
			if t.sum() != buildTree(10, 1).sum() {
				w.bad.Add(1)
			}
			m := make(map[string][]int)
			for k := 0; k < 2000; k++ {
				m[strconv.Itoa(k)] = make([]int, k%64)
			}
			if len(m) != 2000 || len(m["63"]) != 63 {
				w.bad.Add(1)
			}
			w.ops.Add(1)
		})
	}
	// Channel pipeline with select and timers.
	run(add("chan"), func(w *worker) {
		a, b := make(chan int), make(chan int, 8)
		go func() {
			for i := 0; i < 1000; i++ {
				a <- i
			}
			close(a)
		}()
		go func() {
			for v := range a {
				b <- v * 2
			}
			close(b)
		}()
		sum, want := 0, 999*1000
		for open := true; open; {
			select {
			case v, ok := <-b:
				if !ok {
					open = false
				}
				sum += v
			case <-time.After(10 * time.Second):
				w.bad.Add(1) // lost wakeup
				return
			}
		}
		if sum != want {
			w.bad.Add(1)
		}
		w.ops.Add(1)
	})
	// Mutex / RWMutex / atomic consistency.
	run(add("sync"), func(w *worker) {
		var mu sync.Mutex
		var rw sync.RWMutex
		var a atomic.Int64
		shared, rshared := 0, 0
		var g sync.WaitGroup
		for k := 0; k < 8; k++ {
			g.Add(1)
			go func() {
				defer g.Done()
				for j := 0; j < 500; j++ {
					mu.Lock()
					shared++
					mu.Unlock()
					a.Add(1)
					if j%10 == 0 {
						rw.Lock()
						rshared++
						rw.Unlock()
					} else {
						rw.RLock()
						_ = rshared
						rw.RUnlock()
					}
				}
			}()
		}
		g.Wait()
		if shared != 4000 || a.Load() != 4000 || rshared != 400 {
			w.bad.Add(1)
		}
		w.ops.Add(1)
	})
	// Spawn / join and context cancellation.
	run(add("spawn"), func(w *worker) {
		c2, cc := context.WithTimeout(ctx, 50*time.Millisecond)
		var g sync.WaitGroup
		var exited atomic.Int32
		for k := 0; k < 64; k++ {
			g.Add(1)
			go func() {
				defer g.Done()
				<-c2.Done()
				exited.Add(1)
			}()
		}
		g.Wait()
		cc()
		if exited.Load() != 64 {
			w.bad.Add(1)
		}
		w.ops.Add(1)
	})
	// Stack growth and shrink.
	run(add("stack"), func(w *worker) {
		if deep(2000) != deep(2000) {
			w.bad.Add(1)
		}
		w.ops.Add(1)
	})
	// Call-free loops: only async preemption lets the others share their P.
	for i := 0; i < max(1, n/2); i++ {
		run(add(fmt.Sprintf("spin%d", i)), func(w *worker) {
			for k := 0; k < 1<<22; k++ {
			}
			w.ops.Add(1)
		})
	}
	// Timer latency probe (measurement).
	var lat []time.Duration
	var latMu sync.Mutex
	run(add("timer"), func(w *worker) {
		t0 := time.Now()
		time.Sleep(time.Millisecond)
		d := time.Since(t0) - time.Millisecond
		if d < 0 {
			w.bad.Add(1) // early wake-up
		}
		latMu.Lock()
		if len(lat) < 1<<20 {
			lat = append(lat, d)
		}
		latMu.Unlock()
		w.ops.Add(1)
	})
	// Locked threads: GPR / FP / TLS integrity while being signalled.
	sigc := make(chan os.Signal, 1024)
	signal.Notify(sigc, syscall.SIGUSR1)
	var lockedTIDs sync.Map
	for i := 0; i < 2; i++ {
		w := add(fmt.Sprintf("regs%d", i))
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			lockedTIDs.Store(i, syscall.Gettid())
			tp := uint64(0x7777000000000000) | uint64(i)
			orig := readTPIDR()
			writeTPIDR(tp)
			seed := uint64(i+7) * 0x10001
			fw := fpSpin(seed, 100_000)
			for ctx.Err() == nil {
				if regSpin(seed, 100_000) != regSpinWant(seed) || fpSpin(seed, 100_000) != fw || readTPIDR() != tp {
					w.bad.Add(1)
				}
				w.ops.Add(1)
				runtime.Gosched() // asm loops are not async-preemptible (Go rule): yield the P
			}
			writeTPIDR(orig)
		}(i)
	}
	// Signal storm: process-directed and thread-directed SIGUSR1.
	var sent, recv atomic.Uint64
	go func() {
		for range sigc {
			recv.Add(1)
		}
	}()
	run(add("signal"), func(w *worker) {
		if rand.Intn(2) == 0 {
			syscall.Kill(pid, syscall.SIGUSR1)
		} else {
			if v, ok := lockedTIDs.Load(rand.Intn(2)); ok {
				syscall.Tgkill(pid, v.(int), syscall.SIGUSR1)
			}
		}
		sent.Add(1)
		time.Sleep(5 * time.Millisecond)
		w.ops.Add(1)
	})
	// Explicit GC cycles on top of the pacer.
	run(add("gc"), func(w *worker) {
		time.Sleep(2 * time.Second)
		runtime.GC()
		w.ops.Add(1)
	})

	// Monitor: liveness of every worker per window, memory samples.
	const window = 10 * time.Second
	last := make([]uint64, len(ws))
	starved := 0
	var heapPeak uint64
	start := time.Now()
	// Frames in use, ten times a second. Garbage waiting for a collection
	// makes high peaks at random moments; what a leak raises is the floor.
	// (The first sixth is the start-up.)
	var floor, peak [2]uint64
	floor = [2]uint64{math.MaxUint64, math.MaxUint64}
	sampled := make(chan struct{})
	go func() {
		defer close(sampled)
		for ctx.Err() == nil {
			time.Sleep(100 * time.Millisecond)
			el := time.Since(start)
			if el < dur/6 {
				continue
			}
			h, n := 0, shim.Snapshot().FramesUsed
			if el >= dur/2 {
				h = 1
			}
			floor[h], peak[h] = min(floor[h], n), max(peak[h], n)
		}
	}()
	tick := time.NewTicker(window)
	for loop := true; loop; {
		select {
		case <-ctx.Done():
			loop = false
		case <-tick.C:
			var ms runtime.MemStats
			runtime.ReadMemStats(&ms)
			st := shim.Snapshot()
			el := time.Since(start)
			heapPeak = max(heapPeak, ms.HeapSys)
			stalled := ""
			for i, w := range ws {
				o := w.ops.Load()
				if o == last[i] {
					stalled += " " + w.name
					starved++
				}
				last[i] = o
			}
			fmt.Printf("M02 STRESS t=%3.0fs gc=%d heap_alloc=%dMiB heap_sys=%dMiB frames=%d threads=%d sigs=%d/%d preempt_sig=%d lock_wait=%v stalled=[%s]\n",
				el.Seconds(), ms.NumGC, ms.HeapAlloc>>20, ms.HeapSys>>20, st.FramesUsed, st.LiveThreads,
				recv.Load(), sent.Load(), st.SignalsDelivered, time.Duration(st.LockWaitNs).Round(time.Millisecond), strings.TrimSpace(stalled))
		}
	}
	tick.Stop()
	wg.Wait()
	<-sampled
	signal.Stop(sigc)
	elapsed := time.Since(start)

	// Results.
	bad := 0
	var opsLine []string
	for _, w := range ws {
		bad += int(w.bad.Load())
		opsLine = append(opsLine, fmt.Sprintf("%s=%.1f/s", w.name, float64(w.ops.Load())/elapsed.Seconds()))
		if w.bad.Load() != 0 {
			fmt.Printf("M02 STRESS integrity failure: %s bad=%d\n", w.name, w.bad.Load())
		}
	}
	check("stress-integrity", bad == 0, fmt.Sprintf("workers=%d violations=%d", len(ws), bad))
	check("stress-liveness", starved == 0, fmt.Sprintf("windows=%v stalled_worker_windows=%d", window, starved))
	check("stress-signals", sent.Load() > 0 && recv.Load() > 0 && recv.Load() <= sent.Load(),
		fmt.Sprintf("sent=%d received=%d (standard signals coalesce)", sent.Load(), recv.Load()))
	// Bounded: what is in use between two peaks does not grow (a leak grows
	// linearly with time), and no peak passes 256 MiB.
	check("stress-memory-bounded", peak[0] > 0 && peak[1] > 0 && floor[1] <= floor[0]+floor[0]/8+256 && max(peak[0], peak[1]) <= 256<<20/4096,
		fmt.Sprintf("frames floor %d then %d, peak %d then %d, heap_sys_peak=%dMiB", floor[0], floor[1], peak[0], peak[1], heapPeak>>20))

	// Baseline measurements.
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	st := shim.Snapshot()
	fmt.Printf("M02 BASELINE duration=%v cpus=%d gc_cycles=%d %s\n", elapsed.Round(time.Second), st.CPUs, ms.NumGC, gcPauses())
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	if len(lat) > 0 {
		q := func(p float64) time.Duration { return lat[int(p*float64(len(lat)-1))].Round(time.Microsecond) }
		fmt.Printf("M02 BASELINE timer_overshoot_1ms n=%d p50=%v p99=%v max=%v\n", len(lat), q(0.5), q(0.99), lat[len(lat)-1].Round(time.Microsecond))
	}
	fmt.Printf("M02 BASELINE throughput %s\n", strings.Join(opsLine, " "))
	fmt.Printf("M02 BASELINE memory heap_sys_peak=%dMiB frames_peak=%d frames_end=%d total_alloc=%dMiB\n",
		heapPeak>>20, st.FramesPeak, st.FramesUsed, ms.TotalAlloc>>20)
	fmt.Printf("M02 BASELINE shim signals_delivered=%d sigreturns=%d preemptions=%d lock_acquires=%d lock_contended=%d (%.2f%%) lock_wait=%v\n",
		st.SignalsDelivered, st.Sigreturns, st.Preemptions, st.LockAcquires, st.LockContended,
		100*float64(st.LockContended)/float64(max(1, st.LockAcquires)), time.Duration(st.LockWaitNs).Round(time.Millisecond))
}

// gcPauses summarises the runtime's stop-the-world pause histogram.
func gcPauses() string {
	s := []metrics.Sample{{Name: "/sched/pauses/total/gc:seconds"}}
	metrics.Read(s)
	if s[0].Value.Kind() != metrics.KindFloat64Histogram {
		return "gc_pauses=unavailable"
	}
	h := s[0].Value.Float64Histogram()
	var total uint64
	for _, c := range h.Counts {
		total += c
	}
	bound := func(i int) string {
		if math.IsInf(h.Buckets[i+1], 1) {
			return ">" + time.Duration(h.Buckets[i]*1e9).Round(time.Microsecond).String()
		}
		return time.Duration(h.Buckets[i+1] * 1e9).Round(time.Microsecond).String()
	}
	q := func(p float64) string {
		target := uint64(p * float64(total))
		var acc uint64
		for i, c := range h.Counts {
			acc += c
			if c > 0 && acc > target {
				return bound(i)
			}
		}
		return "-"
	}
	maxb := "-"
	for i := len(h.Counts) - 1; i >= 0; i-- {
		if h.Counts[i] > 0 {
			maxb = bound(i)
			break
		}
	}
	return fmt.Sprintf("gc_pauses n=%d p50<=%s p99<=%s max<=%s", total, q(0.5), q(0.99), maxb)
}

func stressSecs() int {
	if len(os.Args) > 2 {
		if v, err := strconv.Atoi(os.Args[2]); err == nil && v > 0 {
			return v
		}
	}
	return 600
}
