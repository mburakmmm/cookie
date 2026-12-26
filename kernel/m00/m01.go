package main

// M01 guest suites: runtime-contract syscall semantics (raw SVCs, checked
// against Linux 6.12 behaviour) and shim scheduling/interrupt behaviour.
//
//	m01      contract semantics + scheduling suite
//	console  read one line from the serial console (RX interrupt wakeup)
//	oom      exhaust physical memory -> controlled shim stop (test profile)

import (
	"bufio"
	"fmt"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"

	"cookie/shim"
)

const (
	sysEventfd2    = syscall.SYS_EVENTFD2
	sysEpollCreate = syscall.SYS_EPOLL_CREATE1
	sysEpollCtl    = syscall.SYS_EPOLL_CTL
	sysEpollPwait  = syscall.SYS_EPOLL_PWAIT
	sysFutex       = syscall.SYS_FUTEX

	futexWaitPriv = 0 | 128
	futexWakePriv = 1 | 128

	epollIn = 0x1
)

func raw(nr uintptr, a ...uintptr) (uintptr, syscall.Errno) {
	var v [6]uintptr
	copy(v[:], a)
	r, _, e := syscall.Syscall6(nr, v[0], v[1], v[2], v[3], v[4], v[5])
	return r, e
}

func errIs(e syscall.Errno, want syscall.Errno) (bool, string) {
	return e == want, fmt.Sprintf("errno=%d(%v) want %d(%v)", int(e), e, int(want), want)
}

func testMemorySemantics() {
	const n = 3 * 4096
	p, e := raw(syscall.SYS_MMAP, 0, n, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_PRIVATE|syscall.MAP_ANONYMOUS, ^uintptr(0), 0)
	if e != 0 {
		check("mmap-anon", false, e.Error())
		return
	}
	b := unsafe.Slice((*byte)(unsafe.Pointer(p)), n)
	zero := true
	for _, c := range b {
		zero = zero && c == 0
	}
	check("mmap-anon-zero-aligned", zero && p%4096 == 0, fmt.Sprintf("addr=%#x", p))
	for i := range b {
		b[i] = 0xa5
	}
	_, e = raw(syscall.SYS_MADVISE, p, n, syscall.MADV_DONTNEED)
	zero = true
	for _, c := range b {
		zero = zero && c == 0
	}
	check("madvise-dontneed-zero", e == 0 && zero, "private anon pages read back as zero")
	_, e = raw(syscall.SYS_MUNMAP, p+1, 4096)
	ok, d := errIs(e, syscall.EINVAL)
	check("munmap-unaligned", ok, d)
	// Unmap the middle page only and probe the hole: another M (GC, heap
	// growth on another CPU) may mmap a freed range at once, but the runtime
	// allocates 64 KiB or more, so a one-page hole between our own pages
	// stays unmapped.
	_, e = raw(syscall.SYS_MUNMAP, p+4096, 4096)
	check("munmap", e == 0, fmt.Sprint(e))
	_, e = raw(syscall.SYS_MADVISE, p+4096, 4096, syscall.MADV_DONTNEED)
	ok, d = errIs(e, syscall.ENOMEM)
	check("madvise-unmapped", ok, d)
	raw(syscall.SYS_MUNMAP, p, n) // the rest (the hole is ignored, as on Linux)
	_, e = raw(syscall.SYS_MMAP, 0, 0, syscall.PROT_READ, syscall.MAP_PRIVATE|syscall.MAP_ANONYMOUS, ^uintptr(0), 0)
	ok, d = errIs(e, syscall.EINVAL)
	check("mmap-len0", ok, d)
	_, e = raw(syscall.SYS_MMAP, 0, 4096, syscall.PROT_READ|syscall.PROT_EXEC, syscall.MAP_PRIVATE|syscall.MAP_ANONYMOUS, ^uintptr(0), 0)
	ok, d = errIs(e, syscall.EPERM)
	check("mmap-exec-policy", ok, d+" (Cookie W^X policy for the runtime domain, not Linux default)")

	// Page-table reclamation: touch one page per 2 MiB of a 64 MiB mapping
	// (32 last-level tables), unmap it, and the table frames must come back.
	before := shim.Snapshot()
	const big = 64 << 20
	q, e := raw(syscall.SYS_MMAP, 0, big, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_PRIVATE|syscall.MAP_ANONYMOUS, ^uintptr(0), 0)
	if e == 0 {
		for off := uintptr(0); off < big; off += 2 << 20 {
			*(*byte)(unsafe.Pointer(q + off)) = 1
		}
		mid := shim.Snapshot()
		_, e = raw(syscall.SYS_MUNMAP, q, big)
		after := shim.Snapshot()
		check("pt-reclaim", e == 0 && mid.PTFrames >= before.PTFrames+32 && after.PTFrames <= before.PTFrames+1,
			fmt.Sprintf("pt_frames before=%d touched=%d after=%d freed_total=%d", before.PTFrames, mid.PTFrames, after.PTFrames, after.TablesFreed))
	} else {
		check("pt-reclaim", false, e.Error())
	}
}

func testFutexSemantics() {
	var word uint32 = 7
	a := uintptr(unsafe.Pointer(&word))
	_, e := raw(sysFutex, a, futexWaitPriv, 8, 0)
	ok, d := errIs(e, syscall.EAGAIN)
	check("futex-wait-mismatch", ok, d)
	// Since M02 a timed wait can be interrupted by the runtime's own
	// preemption signal (EINTR, as on Linux): retry with the time left.
	t0 := time.Now()
	eintr := 0
	for {
		left := 2*time.Millisecond - time.Since(t0)
		if left <= 0 {
			left = 1
		}
		ts := syscall.Timespec{Nsec: int64(left)}
		_, e = raw(sysFutex, a, futexWaitPriv, 7, uintptr(unsafe.Pointer(&ts)))
		if e != syscall.EINTR {
			break
		}
		eintr++
	}
	el := time.Since(t0)
	ok, d = errIs(e, syscall.ETIMEDOUT)
	check("futex-wait-timeout", ok && el >= 2*time.Millisecond, fmt.Sprintf("%s elapsed=%v eintr_retries=%d", d, el, eintr))
	r, e := raw(sysFutex, a, futexWakePriv, 1)
	check("futex-wake-none", e == 0 && r == 0, fmt.Sprintf("woken=%d", r))
	_, e = raw(sysFutex, a+1, futexWaitPriv, 7, 0)
	ok, d = errIs(e, syscall.EINVAL)
	check("futex-unaligned", ok, d)
	_, e = raw(sysFutex, 0x8, futexWaitPriv, 0, 0)
	ok, d = errIs(e, syscall.EFAULT)
	check("futex-efault", ok, d)

	// Cross-thread wait/wake on two locked OS threads.
	var ready, done atomic.Int32
	var werr syscall.Errno
	word = 0
	go func() {
		runtime.LockOSThread()
		ready.Store(1)
		_, werr = raw(sysFutex, a, futexWaitPriv, 0, 0)
		done.Store(1)
	}()
	for ready.Load() == 0 {
		runtime.Gosched()
	}
	var woken uintptr
	deadline := time.Now().Add(5 * time.Second)
	for done.Load() == 0 && time.Now().Before(deadline) {
		if r, _ := raw(sysFutex, a, futexWakePriv, 1); r > 0 {
			woken += r
		}
		time.Sleep(time.Millisecond)
	}
	check("futex-cross-thread", done.Load() == 1 && woken == 1 && werr == 0, fmt.Sprintf("woken=%d waiter_errno=%d", woken, werr))
}

func testClockSemantics() {
	var ts syscall.Timespec
	prev := int64(0)
	mono := true
	for i := 0; i < 1000; i++ {
		raw(syscall.SYS_CLOCK_GETTIME, 1, uintptr(unsafe.Pointer(&ts)))
		n := ts.Nano()
		mono = mono && n >= prev
		prev = n
	}
	check("clock-monotonic", mono, "1000 samples non-decreasing")
	_, e := raw(syscall.SYS_CLOCK_GETTIME, 99, uintptr(unsafe.Pointer(&ts)))
	ok, d := errIs(e, syscall.EINVAL)
	check("clock-invalid-id", ok, d)
	_, e = raw(syscall.SYS_CLOCK_GETTIME, 1, 0x8)
	ok, d = errIs(e, syscall.EFAULT)
	check("clock-efault", ok, d)
	bad := syscall.Timespec{Nsec: 1_000_000_000}
	_, e = raw(syscall.SYS_NANOSLEEP, uintptr(unsafe.Pointer(&bad)), 0)
	ok, d = errIs(e, syscall.EINVAL)
	check("nanosleep-einval", ok, d)

	// CPU-time clocks: thread CPU time over an interval can never exceed the
	// monotonic time of an interval that encloses it.
	runtime.LockOSThread()
	var m0, m1, t0, t1, p1 syscall.Timespec
	raw(syscall.SYS_CLOCK_GETTIME, 1, uintptr(unsafe.Pointer(&m0)))
	raw(syscall.SYS_CLOCK_GETTIME, 3, uintptr(unsafe.Pointer(&t0)))
	w0 := time.Now()
	for time.Since(w0) < 30*time.Millisecond {
	}
	raw(syscall.SYS_CLOCK_GETTIME, 3, uintptr(unsafe.Pointer(&t1)))
	raw(syscall.SYS_CLOCK_GETTIME, 1, uintptr(unsafe.Pointer(&m1)))
	_, e = raw(syscall.SYS_CLOCK_GETTIME, 2, uintptr(unsafe.Pointer(&p1)))
	runtime.UnlockOSThread()
	cpu := time.Duration(t1.Nano() - t0.Nano())
	wall := time.Duration(m1.Nano() - m0.Nano())
	// Invariants only: the busy share itself depends on contention (other
	// runnable threads preempt this one; on serialised vCPUs it can be ~1%).
	check("thread-cputime", e == 0 && cpu > 0 && cpu <= wall && p1.Nano() >= t1.Nano(),
		fmt.Sprintf("thread_cpu=%v enclosing_mono=%v process_cpu=%v", cpu, wall, time.Duration(p1.Nano())))
}

func testFDSemantics() {
	efd, e := raw(sysEventfd2, 0, syscall.O_NONBLOCK)
	if e != 0 {
		check("eventfd2", false, e.Error())
		return
	}
	var v uint64 = 3
	raw(syscall.SYS_WRITE, efd, uintptr(unsafe.Pointer(&v)), 8)
	v = 0
	n, e := raw(syscall.SYS_READ, efd, uintptr(unsafe.Pointer(&v)), 8)
	check("eventfd-counter", e == 0 && n == 8 && v == 3, fmt.Sprintf("read=%d", v))
	_, e = raw(syscall.SYS_READ, efd, uintptr(unsafe.Pointer(&v)), 8)
	ok, d := errIs(e, syscall.EAGAIN)
	check("eventfd-empty-nonblock", ok, d)
	v = ^uint64(0)
	_, e = raw(syscall.SYS_WRITE, efd, uintptr(unsafe.Pointer(&v)), 8)
	ok, d = errIs(e, syscall.EINVAL)
	check("eventfd-write-max", ok, d)

	ep, e := raw(sysEpollCreate, syscall.EPOLL_CLOEXEC)
	if e != 0 {
		check("epoll-create1", false, e.Error())
		return
	}
	ev := syscall.EpollEvent{Events: epollIn, Fd: int32(efd)}
	_, e = raw(sysEpollCtl, ep, syscall.EPOLL_CTL_ADD, efd, uintptr(unsafe.Pointer(&ev)))
	_, e2 := raw(sysEpollCtl, ep, syscall.EPOLL_CTL_ADD, efd, uintptr(unsafe.Pointer(&ev)))
	ok, d = errIs(e2, syscall.EEXIST)
	check("epoll-ctl-eexist", e == 0 && ok, d)
	_, e = raw(sysEpollCtl, ep, syscall.EPOLL_CTL_DEL, 1000, 0)
	ok, d = errIs(e, syscall.EBADF)
	check("epoll-ctl-ebadf", ok, d)
	var evs [4]syscall.EpollEvent
	n, e = raw(sysEpollPwait, ep, uintptr(unsafe.Pointer(&evs[0])), 4, 0, 0, 8)
	check("epoll-wait-empty", e == 0 && n == 0, fmt.Sprintf("n=%d", n))
	v = 1
	raw(syscall.SYS_WRITE, efd, uintptr(unsafe.Pointer(&v)), 8)
	n, e = raw(sysEpollPwait, ep, uintptr(unsafe.Pointer(&evs[0])), 4, 100, 0, 8)
	check("epoll-wait-ready", e == 0 && n == 1 && evs[0].Events&epollIn != 0 && evs[0].Fd == int32(efd),
		fmt.Sprintf("n=%d events=%#x", n, evs[0].Events))
	raw(syscall.SYS_CLOSE, ep)
	raw(syscall.SYS_CLOSE, efd)
	_, e = raw(syscall.SYS_CLOSE, efd)
	ok, d = errIs(e, syscall.EBADF)
	check("close-twice", ok, d)

	var mask [16]byte
	n, e = raw(syscall.SYS_SCHED_GETAFFINITY, 0, 16, uintptr(unsafe.Pointer(&mask[0])))
	check("sched-getaffinity", e == 0 && n == 8 && mask[0]&1 == 1, fmt.Sprintf("ret=%d mask0=%#x", n, mask[0]))
	var r1, r2 [32]byte
	n1, e1 := raw(sysGetrandom, uintptr(unsafe.Pointer(&r1[0])), 32, 0)
	n2, e2 := raw(sysGetrandom, uintptr(unsafe.Pointer(&r2[0])), 32, 0)
	check("getrandom", e1 == 0 && e2 == 0 && n1 == 32 && n2 == 32 && r1 != r2 && r1 != [32]byte{}, "two draws differ (active shim entropy source)")
}

// testMPreemption: one goroutine spins without syscalls or function calls
// while another needs its own M to run. Before M01 this deadlocked (Ms were
// switched only at blocking syscalls); it now relies on timer preemption.
func testMPreemption() {
	old := runtime.GOMAXPROCS(2)
	defer runtime.GOMAXPROCS(old)
	var flag atomic.Int32
	var spins uint64
	done := make(chan struct{})
	go func() {
		runtime.LockOSThread()
		for flag.Load() == 0 {
			spins++
		}
		close(done)
	}()
	t0 := time.Now()
	go func() {
		time.Sleep(20 * time.Millisecond)
		flag.Store(1)
	}()
	select {
	case <-done:
		check("m-preemption", true, fmt.Sprintf("spinner released after %v spins=%d", time.Since(t0).Round(time.Millisecond), spins))
	case <-time.After(10 * time.Second):
		check("m-preemption", false, "spinner never released")
	}

	// Fairness: two CPU-bound locked threads share the CPU(s). Judged by the
	// shim's per-thread CPU-time accounting (iteration counts also depend on
	// how much host time the emulator gives each vCPU; reported only).
	var c [2]atomic.Uint64
	var cpuNs [2]int64
	var stop atomic.Int32
	var wg sync.WaitGroup
	runtime.GOMAXPROCS(3)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			runtime.LockOSThread()
			var t0, t1 syscall.Timespec
			raw(syscall.SYS_CLOCK_GETTIME, 3, uintptr(unsafe.Pointer(&t0)))
			for stop.Load() == 0 {
				c[i].Add(1)
			}
			raw(syscall.SYS_CLOCK_GETTIME, 3, uintptr(unsafe.Pointer(&t1)))
			cpuNs[i] = t1.Nano() - t0.Nano()
		}(i)
	}
	time.Sleep(300 * time.Millisecond)
	stop.Store(1)
	wg.Wait()
	lo, hi := min(cpuNs[0], cpuNs[1]), max(cpuNs[0], cpuNs[1])
	check("m-fairness", lo > 0 && (serialised || hi < 4*lo), fmt.Sprintf("thread_cpu=%v/%v counts=%d/%d (measurement) preemptions=%d",
		time.Duration(cpuNs[0]).Round(time.Millisecond), time.Duration(cpuNs[1]).Round(time.Millisecond), c[0].Load(), c[1].Load(), shim.Snapshot().Preemptions))
}

func testTimerLatency() {
	var worst, total time.Duration
	const n = 50
	early := false
	for i := 0; i < n; i++ {
		t0 := time.Now()
		time.Sleep(time.Millisecond)
		el := time.Since(t0)
		early = early || el < time.Millisecond
		over := el - time.Millisecond
		total += over
		worst = max(worst, over)
	}
	// Correctness: never early, never lost (a lost timer shows up as a
	// multi-second stall). The overshoot is an emulator-dependent
	// measurement (serialised vCPUs on a loaded host reach ~1 s), not a
	// pass criterion; M02 records the latency baseline.
	check("timer-latency", !early && worst < 5*time.Second,
		fmt.Sprintf("1ms x%d never early; overshoot mean=%v max=%v (measurement)", n, (total/n).Round(time.Microsecond), worst.Round(time.Microsecond)))
}

// testSMP runs only with more than one CPU online.
func testSMP() {
	n := runtime.NumCPU()
	if n < 2 {
		fmt.Println("M00 TEST smp-*                 SKIP single CPU")
		return
	}
	// Parallel speedup: the same CPU-bound work on 1 vs n workers.
	// n workers, each locked to its own OS thread (Go M), start together
	// after all are parked and record their own thread CPU clock and the
	// monotonic clock at the start and end of their work (the syscalls settle
	// the shim's accounting). Invariants checked, independent of host speed:
	//   own share  cpu_i / wall_i > 0.02: every worker made progress. The
	//              split between the locked workers is the stock runtime's
	//              P scheduling (CI on serialised vCPUs saw 0.14), so it is
	//              a measurement, not a shim invariant. (Until M01 this
	//              was > 0.6, "a CPU of its own"; since M02 the stock
	//              runtime async-preempts the locked workers and hands their
	//              P to another M while the locked M waits (stoplockedm), so
	//              a worker can legitimately share a CPU for a while.)
	//   overlap    sum(cpu_i) / union(wall_i) > 1.2: one CPU supplies at most
	//              the union length of CPU time, so more proves concurrency.
	// Wall-clock speedup depends on host cores and is a measurement only.
	type span struct{ cpu, m0, m1 int64 }
	work := func(workers int) (time.Duration, []span) {
		var wg, ready sync.WaitGroup
		start := make(chan struct{})
		sp := make([]span, workers)
		for w := 0; w < workers; w++ {
			wg.Add(1)
			ready.Add(1)
			go func(w int) {
				defer wg.Done()
				runtime.LockOSThread()
				defer runtime.UnlockOSThread()
				ready.Done()
				<-start
				var c0, c1, m0, m1 syscall.Timespec
				raw(syscall.SYS_CLOCK_GETTIME, 1, uintptr(unsafe.Pointer(&m0)))
				raw(syscall.SYS_CLOCK_GETTIME, 3, uintptr(unsafe.Pointer(&c0)))
				x := uint64(1)
				for i := 0; i < 80_000_000/workers; i++ {
					x = x*6364136223846793005 + 1442695040888963407
				}
				raw(syscall.SYS_CLOCK_GETTIME, 3, uintptr(unsafe.Pointer(&c1)))
				raw(syscall.SYS_CLOCK_GETTIME, 1, uintptr(unsafe.Pointer(&m1)))
				sp[w] = span{c1.Nano() - c0.Nano(), m0.Nano(), m1.Nano()}
				if x == 0 {
					fmt.Print("")
				}
			}(w)
		}
		ready.Wait()
		time.Sleep(5 * time.Millisecond) // let every worker park on <-start
		t0 := time.Now()
		close(start)
		wg.Wait()
		return time.Since(t0), sp
	}
	t1, _ := work(1)
	// On a loaded host the vCPUs may not get their own host CPUs for the
	// quarter of a second this takes: one of five measurements has to show
	// them running at the same time.
	var tn time.Duration
	var minOwn, overlap, speed float64
	var shares string
	tries := 0
	for good := false; !good && tries < 5; tries++ {
		var sp []span
		tn, sp = work(n)
		speed = float64(t1) / float64(tn)
		sum := 0.0
		minOwn = 1
		lo, hi := sp[0].m0, sp[0].m1
		shares = ""
		for _, x := range sp {
			own := float64(x.cpu) / float64(x.m1-x.m0)
			minOwn = min(minOwn, own)
			sum += float64(x.cpu)
			lo, hi = min(lo, x.m0), max(hi, x.m1)
			shares += fmt.Sprintf("%.2f ", own)
		}
		overlap = sum / float64(hi-lo)
		good = minOwn > 0.02 && (serialised || overlap > 1.2)
	}
	check("smp-parallel", minOwn > 0.02 && (serialised || overlap > 1.2),
		fmt.Sprintf("cpus=%d own_cpu_shares=[%s] overlap=%.2f t1=%v tn=%v speedup=%.2fx tries=%d (measurement)",
			n, shares[:len(shares)-1], overlap, t1.Round(time.Millisecond), tn.Round(time.Millisecond), speed, tries))

	// Cross-CPU mutex + atomic stress.
	var mu sync.Mutex
	var plain, atom uint64
	var wg sync.WaitGroup
	const per = 20000
	for g := 0; g < 4*n; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < per; i++ {
				mu.Lock()
				plain++
				mu.Unlock()
				atomic.AddUint64(&atom, 1)
			}
		}()
	}
	wg.Wait()
	want := uint64(4 * n * per)
	check("smp-mutex-atomic", plain == want && atom == want, fmt.Sprintf("plain=%d atomic=%d want=%d", plain, atom, want))

	// TLB shootdown: workers on other CPUs cache translations of a buffer;
	// MADV_DONTNEED on this CPU frees the frames; workers must then read
	// zero-filled pages, never the old data through a stale TLB entry.
	const pages = 16
	p, e := raw(syscall.SYS_MMAP, 0, pages*4096, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_PRIVATE|syscall.MAP_ANONYMOUS, ^uintptr(0), 0)
	if e != 0 {
		check("smp-tlb-shootdown", false, e.Error())
		return
	}
	buf := unsafe.Slice((*uint64)(unsafe.Pointer(p)), pages*512)
	for i := range buf {
		buf[i] = 0xa5a5a5a5a5a5a5a5
	}
	var phase atomic.Int32
	stale := make([]uint64, n)
	var wg2 sync.WaitGroup
	for w := 0; w < n-1; w++ {
		wg2.Add(1)
		go func(w int) {
			defer wg2.Done()
			runtime.LockOSThread()
			var s uint64
			for phase.Load() == 0 {
				for pg := 0; pg < pages; pg++ {
					s += buf[pg*512]
				}
			}
			for phase.Load() == 1 {
			}
			for pg := 0; pg < pages; pg++ {
				if buf[pg*512] != 0 {
					stale[w]++
				}
			}
			_ = s
		}(w)
	}
	time.Sleep(20 * time.Millisecond)
	phase.Store(1)
	_, e = raw(syscall.SYS_MADVISE, p, pages*4096, syscall.MADV_DONTNEED)
	phase.Store(2)
	wg2.Wait()
	var bad uint64
	for _, v := range stale {
		bad += v
	}
	raw(syscall.SYS_MUNMAP, p, pages*4096)
	check("smp-tlb-shootdown", e == 0 && bad == 0, fmt.Sprintf("workers=%d stale_reads=%d", n-1, bad))
}

func readTPIDR() uint64
func writeTPIDR(v uint64)
func fpSpin(seed uint64, rounds int) uint64

// testThreadState: the per-thread TLS register (what it leads to, on amd64) and FP/SIMD registers survive time
// slicing, blocking and (on SMP) migration between CPUs.
func testThreadState() {
	const workers = 6
	const rounds = 3_000_000
	want := make([]uint64, workers)
	for w := range want {
		want[w] = fpSpin(uint64(w+1)*0x1234567, rounds) // reference, uncontended
	}
	var wg sync.WaitGroup
	tlsBad, fpBad := make([]int, workers), make([]int, workers)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			old := readTPIDR()
			tag := 0xc0c0_0000_0000_0000 | uint64(w)<<32 | 0xbeef
			writeTPIDR(tag)
			for i := 0; i < 8; i++ {
				if fpSpin(uint64(w+1)*0x1234567, rounds) != want[w] {
					fpBad[w]++
				}
				time.Sleep(time.Millisecond) // block, get rescheduled anywhere
				if readTPIDR() != tag {
					tlsBad[w]++
				}
			}
			writeTPIDR(old)
		}(w)
	}
	wg.Wait()
	var tb, fb int
	for w := 0; w < workers; w++ {
		tb += tlsBad[w]
		fb += fpBad[w]
	}
	st := shim.Snapshot()
	check("tls-isolation", tb == 0, fmt.Sprintf("workers=%d mismatches=%d", workers, tb))
	check("fpsimd-preserved", fb == 0, fmt.Sprintf("workers=%d mismatches=%d preemptions=%d", workers, fb, st.Preemptions))
}

// serialised is set by the "serial" boot argument (single-threaded TCG
// profile): the vCPUs then never run in parallel and their shares follow
// the host scheduler, so parallelism and fairness ratios are reported as
// measurements only; progress of every worker is still required. The
// parallel profiles (1/2/4 vCPUs, MTTCG, HVF) keep the full criteria.
var serialised = len(os.Args) > 2 && os.Args[2] == "serial"

func runM01() {
	testMemorySemantics()
	testFutexSemantics()
	testClockSemantics()
	testFDSemantics()
	testMPreemption()
	testTimerLatency()
	testThreadState()
	testSMP()
}

func runConsole() {
	fmt.Println("COOKIE-M01 console: waiting for one line on the serial console")
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	check("console-rx", err == nil && len(line) > 0, fmt.Sprintf("got %q err=%v", line, err))
}

var sink [][]byte

func runOOM() {
	fmt.Println("COOKIE-M01 oom: allocating until physical memory is exhausted")
	for i := 0; ; i++ {
		b := make([]byte, 8<<20)
		for j := 0; j < len(b); j += 4096 {
			b[j] = 1
		}
		sink = append(sink, b)
		if i%8 == 0 {
			fmt.Printf("COOKIE-M01 oom: %d MiB touched\n", (i+1)*8)
		}
	}
}
