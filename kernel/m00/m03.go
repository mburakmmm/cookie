package main

// M03 guest suite: EL0 Linux processes (kernel/linux on shim/user.go).
//
//	m03  spawn the user test programs (user/*.c, embedded static ELFs),
//	     check their output, exit status and isolation outcomes

import (
	"bytes"
	"embed"
	"fmt"
	"os"
	"runtime"
	"runtime/debug"
	"strings"
	"sync"
	"time"

	"cookie/kernel/linux"
	"cookie/shim"
)

//go:embed userbin/*.elf
var userbin embed.FS

// lockedBuf collects console output (and forwards it to the serial port).
type lockedBuf struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuf) Write(p []byte) (int, error) {
	b.mu.Lock()
	b.buf.Write(p)
	b.mu.Unlock()
	return os.Stdout.Write(p)
}

func (b *lockedBuf) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func userImage(name string) []byte {
	b, err := userbin.ReadFile("userbin/" + name + ".elf")
	if err != nil {
		panic(err)
	}
	return b
}

func runM03() {
	out := &lockedBuf{}
	k := linux.New(out, os.Stdout)
	us := shim.ReadUserStats()
	fmt.Printf("COOKIE-M03 EL0 processes: PAN=%v\n", us.PAN)
	testHello(k, out)
	testProgram(k, out, "l1", "L1 DONE fails=0", linux.Status{Exited: true, Code: 0})
	testProgram(k, out, "sig", "SIG DONE fails=0", linux.Status{Exited: true, Code: 0})
	testProgram(k, out, "proc", "PROC DONE fails=0", linux.Status{Exited: true, Code: 0})
	testProgram(k, out, "evil", "EVIL PTRS checked=91 fails=0", linux.Status{Exited: true, Code: 0}, "ptrs")
	testProgram(k, out, "gohello", "gohello: sums=", linux.Status{Exited: true, Code: 3}, "x", "y")
	testIsolation(k, out)
	testResourceLimits(k, out)
	testKernelIntact(k)
}

// kernelCanary is kernel data a hostile process tries to reach.
var kernelCanary = [64]uint64{0: 0xc00c1e5afe, 63: 0x5afec00c1e}

const victimHash = "VICTIM hash=0xb41551d7eb360383"

type expect struct {
	argv   []string
	signal int // 0: exit code 0
}

// testIsolation runs hostile processes concurrently with a well-behaved one.
func testIsolation(k *linux.Kernel, out *lockedBuf) {
	start := len(out.String())
	cases := []expect{
		{[]string{"victim"}, 0},
		{[]string{"evil", "rdkern"}, 11},
		{[]string{"evil", "wrkern"}, 11},
		{[]string{"evil", "physmap"}, 11},
		{[]string{"evil", "jmpkern"}, 11},
		{[]string{"evil", "stack"}, 11},
		{[]string{"evil", "daif"}, 4},
		{[]string{"evil", "ttbr"}, 4},
		{[]string{"evil", "psci"}, 4},
		{[]string{"evil", "sigreturn"}, 11},
	}
	var procs []*linux.Process
	for _, c := range cases {
		p, err := k.Spawn(c.argv[0], userImage(c.argv[0]), c.argv, nil, linux.Cred{UID: 1000, EUID: 1000, SUID: 1000, GID: 1000, EGID: 1000, SGID: 1000})
		if err != nil {
			check("isolation-spawn", false, err.Error())
			return
		}
		procs = append(procs, p)
	}
	spin, _ := k.Spawn("evil", userImage("evil"), []string{"evil", "spin"}, nil, linux.Cred{UID: 1000, EUID: 1000, SUID: 1000})
	killer, _ := k.Spawn("evil", userImage("evil"), []string{"evil", "killer", fmt.Sprint(spin.PID())}, nil, linux.Cred{UID: 1000, EUID: 1000, SUID: 1000})
	bad := 0
	var detail []string
	for i, p := range procs {
		st := waitTimeout(k, p, 10*time.Minute)
		ok := cases[i].signal == 0 && st.Exited && st.Code == 0 || cases[i].signal != 0 && !st.Exited && st.Signal == cases[i].signal
		if !ok {
			bad++
		}
		detail = append(detail, fmt.Sprintf("%s:%v", strings.Join(cases[i].argv, "/"), st))
	}
	sst := waitTimeout(k, spin, 10*time.Minute)
	kst := waitTimeout(k, killer, 10*time.Minute)
	o := out.String()[start:]
	victimOK := strings.Contains(o, victimHash)
	check("isolation-hostile-processes", bad == 0, strings.Join(detail, " "))
	check("isolation-victim-correct", victimOK, "victim output and exit status unaffected")
	check("isolation-spinner-preempted-killed", !sst.Exited && sst.Signal == 9 && kst.Exited && kst.Code == 0,
		fmt.Sprintf("spin=%v killer=%v", sst, kst))
}

func waitTimeout(k *linux.Kernel, p *linux.Process, d time.Duration) linux.Status {
	done := make(chan linux.Status, 1)
	go func() { done <- k.Wait(p) }()
	select {
	case st := <-done:
		return st
	case <-time.After(d):
		return linux.Status{Detail: "TIMEOUT"}
	}
}

// testResourceLimits: a memory hog is killed by its quota, and by the
// kernel's reserve when memory is short, without starving the kernel; a
// fork bomb meets EAGAIN; every frame comes back afterwards.
func testResourceLimits(k *linux.Kernel, out *lockedBuf) {
	before := shim.Snapshot().FramesUsed
	quota := k.MaxProcessPages
	k.MaxProcessPages = 4096 // 16 MiB for this test
	st, err := spawnWait(k, "evil", []string{"evil", "oom"}, nil, linux.Cred{})
	k.MaxProcessPages = quota
	check("oom-quota-killed", err == nil && !st.Exited && st.Signal == 9, fmt.Sprintf("status=%v quota=16MiB", st))

	// Leave the kernel only a little above the reserve, then let a process
	// without a quota run into it.
	k.MaxProcessPages = 0
	s := shim.Snapshot()
	spare := int(s.FramesTotal-s.FramesUsed) - (16384 + 4096) // reserve + 16 MiB
	var ballast []byte
	if spare > 0 {
		ballast = make([]byte, spare*4096)
		for i := 0; i < len(ballast); i += 4096 {
			ballast[i] = 1
		}
	}
	oom0 := shim.ReadUserStats().OOM
	st, err = spawnWait(k, "evil", []string{"evil", "oom"}, nil, linux.Cred{})
	k.MaxProcessPages = quota
	oom1 := shim.ReadUserStats().OOM
	alive := make([]byte, 1<<20) // the kernel can still allocate
	alive[len(alive)-1] = 1
	ballast = nil
	runtime.GC()
	debug.FreeOSMemory()
	check("oom-reserve-protects-kernel", err == nil && !st.Exited && st.Signal == 9 && oom1 > oom0 && alive[len(alive)-1] == 1,
		fmt.Sprintf("status=%v user_oom=%d->%d ballast_pages=%d", st, oom0, oom1, spare))

	start := len(out.String())
	st, err = spawnWait(k, "evil", []string{"evil", "forkbomb"}, nil, linux.Cred{})
	o := out.String()[start:]
	check("forkbomb-eagain", err == nil && st.Exited && st.Code == 0 && strings.Contains(o, "err=-11"), strings.TrimSpace(lastLine(o, "EVIL FORKBOMB")))
	runtime.GC()
	debug.FreeOSMemory()
	after := shim.Snapshot().FramesUsed
	us := shim.ReadUserStats()
	check("process-memory-released", us.Pages == 0 && after <= before+1024,
		fmt.Sprintf("user_pages=%d frames before=%d after=%d", us.Pages, before, after))
}

func lastLine(o, prefix string) string {
	for _, l := range strings.Split(o, "\n") {
		if strings.HasPrefix(l, prefix) {
			return l
		}
	}
	return ""
}

// testKernelIntact: after every hostile run the kernel's own state is fine.
func testKernelIntact(k *linux.Kernel) {
	ok := kernelCanary[0] == 0xc00c1e5afe && kernelCanary[63] == 0x5afec00c1e
	x := make([]int, 1<<16)
	for i := range x {
		x[i] = i
	}
	runtime.GC()
	sum := 0
	for _, v := range x {
		sum += v
	}
	up, sc, fl := k.Stats()
	us := shim.ReadUserStats()
	check("kernel-intact", ok && sum == (1<<16)*((1<<16)-1)/2,
		fmt.Sprintf("canary ok, heap+GC ok; upcalls=%d syscalls=%d faults=%d tasks=%d copy_faults=%d", up, sc, fl, us.Tasks, us.CopyFaults))
}

// testProgram runs one user test program alone and checks its own T lines,
// its completion marker and its exit status.
func testProgram(k *linux.Kernel, out *lockedBuf, name, marker string, want linux.Status, argv ...string) string {
	start := len(out.String())
	st, err := spawnWait(k, name, append([]string{name}, argv...), nil, linux.Cred{})
	o := out.String()[start:]
	fails := strings.Count(o, " FAIL")
	ok := err == nil && fails == 0 && strings.Contains(o, marker) &&
		st.Exited == want.Exited && st.Code == want.Code && st.Signal == want.Signal
	check("el0-"+name, ok, fmt.Sprintf("status=%v err=%v t_lines=%d fails=%d syscalls=%d", st, err, strings.Count(o, "\nT "), fails, st.Syscalls))
	return o
}

func spawnWait(k *linux.Kernel, name string, argv, env []string, cred linux.Cred) (linux.Status, error) {
	p, err := k.Spawn(name, userImage(name), argv, env, cred)
	if err != nil {
		return linux.Status{}, err
	}
	done := make(chan linux.Status, 1)
	go func() { done <- k.Wait(p) }()
	select {
	case st := <-done:
		return st, nil
	case <-time.After(10 * time.Minute): // serialised TCG is slow; a hang still fails
		return linux.Status{}, fmt.Errorf("pid %d did not finish within 10 min", p.PID())
	}
}

func testHello(k *linux.Kernel, out *lockedBuf) {
	st, err := spawnWait(k, "hello", []string{"hello", "arg1"}, []string{"COOKIE=m03"}, linux.Cred{})
	o := out.String()
	ok := err == nil && st.Exited && st.Code == 7 &&
		strings.Contains(o, "hello from EL0: argc=2 argv[0]=hello argv[1]=arg1 env0=COOKIE=m03 pagesz=4096 pid=1")
	check("el0-hello", ok, fmt.Sprintf("status=%v err=%v syscalls=%d", st, err, st.Syscalls))
}

// diffList is the differential list (same order and framing as
// user/refinit.c on Linux 6.12; compared by scripts/diff-linux.py).
var diffList = [][]string{
	{"hello", "arg1"}, {"l1"}, {"sig"}, {"proc"}, {"evil", "ptrs"}, {"victim"}, {"evil", "rdkern"},
	{"evil", "wrkern"}, {"evil", "physmap"}, {"evil", "jmpkern"}, {"evil", "stack"}, {"evil", "daif"},
	{"evil", "ttbr"}, {"evil", "psci"}, {"evil", "sigreturn"}, {"gohello", "x"},
}

// rawStatus encodes a status like the wait4 status word Linux reports.
func rawStatus(s linux.Status) int {
	if s.Exited {
		return (s.Code & 0xff) << 8
	}
	return s.Signal & 0x7f
}

func runM03Diff() {
	out := &lockedBuf{}
	k := linux.New(out, os.Stderr)
	for _, av := range diffList {
		fmt.Fprintf(out, "== RUN %s\n", strings.Join(av, " "))
		st, err := spawnWait(k, av[0], av, []string{"COOKIE=m03"}, linux.Cred{})
		if err != nil {
			fmt.Fprintf(out, "== ERROR %v\n", err)
		}
		fmt.Fprintf(out, "== STATUS %s status=%d\n", strings.Join(av, " "), rawStatus(st))
	}
	fmt.Fprintln(out, "== END")
}
