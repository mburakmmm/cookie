// Command m00 is the M00 feasibility kernel: an ordinary Go program built by
// the stock toolchain for linux/arm64 (CGO_ENABLED=0), hosted by the Cookie
// Shim at EL1 on QEMU virt. It exercises the runtime start-up contract and
// reports results on the serial console.
//
// Modes (first non-option kernel argument, see scripts/run.sh):
//
//	smoke (default)  runtime smoke suite, then clean exit_group(0)
//	panic            deliberate Go panic -> runtime traceback + exit(2)
//	fault            deliberate nil write -> SIGSEGV -> Go runtime panic, exit(2)
//	m01, console, oom  M01 suites (m01.go)
//	m02, stress, fault-dfl, sigill, sigterm  M02 suites (m02.go)
package main

import (
	"cookie/kernel/linux"
	"fmt"
	"os"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
	"unsafe"

	"cookie/shim"
)

var failures int

var t0Main = time.Now()

// anchors keeps the shim's assembly entry points linked into the ELF.
var anchors [2]func()

func check(name string, ok bool, detail string) {
	status := "PASS"
	if !ok {
		status = "FAIL"
		failures++
	}
	fmt.Printf("M00 TEST %-22s %s %s [t=%.1fs]\n", name, status, detail, time.Since(t0Main).Seconds())
}

type node struct {
	id    int
	name  string
	left  *node
	right *node
	data  [16]uint64
}

func buildTree(depth, id int) *node {
	if depth == 0 {
		return nil
	}
	n := &node{id: id, name: fmt.Sprintf("n%d", id)}
	for i := range n.data {
		n.data[i] = uint64(id*31 + i)
	}
	n.left = buildTree(depth-1, 2*id)
	n.right = buildTree(depth-1, 2*id+1)
	return n
}

func (n *node) sum() uint64 {
	if n == nil {
		return 0
	}
	s := uint64(n.id) + n.data[15]
	return s + n.left.sum() + n.right.sum()
}

func fib(n int) int {
	if n < 2 {
		return n
	}
	return fib(n-1) + fib(n-2)
}

// deep recursion with a large frame forces goroutine stack growth (copystack).
func deep(n int) int {
	var pad [256]byte
	pad[n%256] = byte(n)
	if n == 0 {
		return int(pad[0])
	}
	return deep(n-1) + int(pad[n%256]&1)
}

func testAlloc() {
	t := buildTree(12, 1)
	var want uint64
	for id := 1; id < 1<<12; id++ {
		want += uint64(id) + uint64(id*31+15)
	}
	check("typed-alloc-tree", t.sum() == want, fmt.Sprintf("nodes=%d", 1<<12-1))

	big := make([]uint64, 4<<20/8) // 4 MiB
	for i := range big {
		big[i] = uint64(i) * 0x9e3779b97f4a7c15
	}
	ok := true
	for i := range big {
		if big[i] != uint64(i)*0x9e3779b97f4a7c15 {
			ok = false
			break
		}
	}
	check("large-slice", ok, "4MiB")

	m := make(map[string]int)
	for i := 0; i < 20000; i++ {
		m[fmt.Sprintf("key-%d", i)] = i
	}
	ok = len(m) == 20000
	for i := 0; i < 20000; i += 997 {
		if m[fmt.Sprintf("key-%d", i)] != i {
			ok = false
		}
	}
	check("map", ok, fmt.Sprintf("entries=%d", len(m)))

	var sb strings.Builder
	for i := 0; i < 1000; i++ {
		sb.WriteString("cookie")
	}
	words := strings.Split(strings.Repeat("go arm64 shim ", 100), " ")
	sort.Strings(words)
	check("strings-sort", sb.Len() == 6000 && words[len(words)-1] == "shim", "")
}

func testCalls() {
	check("sync-calls-fib", fib(24) == 46368, "fib(24)")
	check("stack-growth", deep(20000) >= 0, "depth=20000 frames>=256B")
	var iface fmt.Stringer = time.Duration(1500) * time.Millisecond
	check("interface-call", iface.String() == "1.5s", iface.String())
}

func testGoroutines() {
	const workers, jobs = 8, 400
	in := make(chan int)
	out := make(chan int, jobs)
	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := range in {
				out <- j * j
			}
		}()
	}
	for j := 0; j < jobs; j++ {
		in <- j
	}
	close(in)
	wg.Wait()
	close(out)
	sum := 0
	for v := range out {
		sum += v
	}
	want := 0
	for j := 0; j < jobs; j++ {
		want += j * j
	}
	check("goroutines-channels", sum == want, fmt.Sprintf("workers=%d jobs=%d", workers, jobs))

	var mu sync.Mutex
	counter := 0
	var wg2 sync.WaitGroup
	for g := 0; g < 16; g++ {
		wg2.Add(1)
		go func() {
			defer wg2.Done()
			for i := 0; i < 1000; i++ {
				mu.Lock()
				counter++
				mu.Unlock()
				if i%100 == 0 {
					runtime.Gosched()
				}
			}
		}()
	}
	wg2.Wait()
	check("mutex", counter == 16000, fmt.Sprintf("counter=%d", counter))

	ping, pong := make(chan int), make(chan int)
	go func() {
		for v := range ping {
			pong <- v + 1
		}
		close(pong)
	}()
	v := 0
	for i := 0; i < 2000; i++ {
		ping <- v
		v = <-pong
	}
	close(ping)
	check("ping-pong", v == 2000, "round-trips=2000")
}

func testTime() {
	t0 := time.Now()
	m0 := time.Since(t0)
	start := time.Now()
	time.Sleep(20 * time.Millisecond)
	el := time.Since(start)
	check("sleep", el >= 20*time.Millisecond && el < 2*time.Second, el.String())

	timer := time.NewTimer(15 * time.Millisecond)
	select {
	case <-timer.C:
		check("timer-select", true, "")
	case <-time.After(5 * time.Second):
		check("timer-select", false, "timeout")
	}

	// A goroutine blocked on a channel is woken by a timer-driven sender.
	done := make(chan time.Duration)
	go func() {
		s := time.Now()
		<-time.After(10 * time.Millisecond)
		done <- time.Since(s)
	}()
	d := <-done
	check("blocking-wakeup", d >= 10*time.Millisecond, d.String())

	wall := time.Now()
	check("walltime", wall.Year() >= 2024, wall.UTC().Format(time.RFC3339)+" mono0="+m0.String())
}

func testGC() {
	var ms0, ms1 runtime.MemStats
	runtime.ReadMemStats(&ms0)
	var keep [][]byte
	for i := 0; i < 2000; i++ {
		b := make([]byte, 16<<10)
		b[0] = byte(i)
		if i%50 == 0 {
			keep = append(keep, b)
		}
	}
	for i := 0; i < 3; i++ {
		runtime.GC()
	}
	runtime.ReadMemStats(&ms1)
	ok := ms1.NumGC >= ms0.NumGC+3 && len(keep) == 40 && keep[39][0] == byte(1950%256)
	check("gc-forced-cycles", ok, fmt.Sprintf("numgc=%d heap_inuse=%dKiB sys=%dKiB (smoke only, not M02 acceptance)",
		ms1.NumGC, ms1.HeapInuse>>10, ms1.Sys>>10))
}

func testThreads() {
	// LockOSThread + blocking forces the runtime to run Go code on more than
	// one M (OS thread); exercised through shim clone/futex.
	res := make(chan int)
	for i := 0; i < 3; i++ {
		go func(i int) {
			runtime.LockOSThread()
			defer runtime.UnlockOSThread()
			time.Sleep(time.Millisecond)
			res <- i
		}(i)
	}
	s := 0
	for i := 0; i < 3; i++ {
		s += <-res
	}
	st := shim.Snapshot()
	check("os-threads", s == 3 && st.Clones >= 2, fmt.Sprintf("clones=%d peak_threads=%d", st.Clones, st.PeakThreads))
}

var mode = "smoke" // the first boot argument: a test, or "boot"

func main() {
	anchors = shim.Anchors()
	if shim.EFIBooted() && shim.Bootargs() == "" {
		mode = "boot" // started by the firmware on its own
	}
	if len(os.Args) > 1 {
		mode = os.Args[1]
	}
	st := shim.Snapshot()
	fmt.Printf("Cookie Kernel %s (commit %.12s)\n", linux.Version, linux.Commit)
	if mode != "boot" { // the test programs' own; a system's console needs none of it
		fmt.Printf("COOKIE-M00 kernel main: go=%s GOOS=%s GOARCH=%s GOMAXPROCS=%d NumCPU=%d mode=%s\n",
			runtime.Version(), runtime.GOOS, runtime.GOARCH, runtime.GOMAXPROCS(0), runtime.NumCPU(), mode)
		fmt.Printf("COOKIE-M00 shim: syscalls=%d clones=%d frames_used=%d/%d hwcap=%#x cntfrq=%d\n",
			st.Syscalls, st.Clones, st.FramesUsed, st.FramesTotal, st.HWCAP, st.CNTFreq)
	}

	switch mode {
	case "m03", "m04", "m05", "m06", "m07":
		if !hasPayload {
			check("payload", false, "this kernel was built without the test programs that mode "+mode+" needs")
			finish()
		}
	}
	switch mode {
	case "panic":
		fmt.Println("COOKIE-M00 deliberately panicking")
		panic("cookie m00 deliberate panic")
	case "fault":
		fmt.Println("COOKIE-M00 deliberately faulting")
		p := (*uint64)(unsafe.Pointer(uintptr(0x10)))
		*p = 1
		fmt.Println("unreachable")
	case "console":
		runConsole()
		finish()
	case "oom":
		runOOM()
	case "m01":
		runM01()
		finish()
	case "m02":
		runM02()
		finish()
	case "stress":
		runStress(stressSecs())
		finish()
	case "m03":
		runM03()
		finish()
	case "m04":
		runM04()
		finish()
	case "m05":
		runM05()
		finish()
	case "m06":
		runM06()
		finish()
	case "m07":
		runM07()
		finish()
	case "m14":
		runM14()
		finish()
	case "boot":
		runBoot()
		finish()
	case "m06blk":
		runM06Blk()
		finish()
	case "m03diff":
		runM03Diff()
		finish()
	case "fault-dfl":
		runFaultDFL()
	case "sigill":
		runSigill()
	case "sigterm":
		runSigterm()
		finish()
	}

	testAlloc()
	testCalls()
	testGoroutines()
	testTime()
	testGC()
	testThreads()

	finish()
}

func finish() {
	if mode == "boot" {
		os.Exit(min(failures, 1))
	}
	st := shim.Snapshot()
	fmt.Printf("COOKIE-M00 shim after tests: syscalls=%d ctxsw=%d clones=%d faults=%d frames_peak=%d signals_requested=%d irqs=%d preemptions=%d\n",
		st.Syscalls, st.ContextSwitches, st.Clones, st.Faults, st.FramesPeak, st.SignalsSent, st.IRQs, st.Preemptions)
	if failures == 0 {
		fmt.Println("COOKIE-M00 RESULT: PASS")
		os.Exit(0)
	}
	fmt.Printf("COOKIE-M00 RESULT: FAIL (%d)\n", failures)
	os.Exit(1)
}
