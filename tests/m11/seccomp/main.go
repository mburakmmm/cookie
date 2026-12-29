// seccomp (M11): strict mode, filters and what they answer, threads,
// inheritance, and the listener. PID 1; the same program runs on Linux 6.12
// (scripts/m11.py).
package main

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"runtime/debug"
	"slices"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

func say(a ...any) { fmt.Println(a...) }

type insn struct {
	code   uint16
	jt, jf uint8
	k      uint32
}

const (
	nrProbe  = 1000 // no such system call
	ldAbs    = 0x20
	jeq      = 0x15
	ret      = 0x06
	allow    = 0x7fff0000
	errno    = 0x50000
	trap     = 0x30000
	kill     = 0x80000000
	notify   = 0x7fc00000
	trace    = 0x7ff00000
	log      = 0x7ffc0000
	eNOTHING = 0
)

var got [5]uint64 // trap_*.s

func handler()
func quiet()
func addrs() (h, r, q uintptr)

func raw(nr uintptr, a ...uintptr) (int, int) {
	var x [6]uintptr
	copy(x[:], a)
	r, _, e := syscall.RawSyscall6(nr, x[0], x[1], x[2], x[3], x[4], x[5])
	return int(r), int(e)
}

func res(r, e int) string {
	if e != 0 {
		return fmt.Sprint("errno ", e)
	}
	return fmt.Sprint(r)
}

type fprog struct {
	n uint16
	p *insn
}

func fp(p []insn) *fprog {
	if len(p) == 0 {
		return &fprog{0, &insn{}}
	}
	return &fprog{uint16(len(p)), &p[0]}
}

func filter(flags uintptr, p []insn) string {
	f := fp(p)
	return res(raw(sysSeccomp, 1, flags, uintptr(unsafe.Pointer(f))))
}

// only answers r to system call nr, and lets the rest through.
func only(nr, r uint32) []insn {
	return []insn{{ldAbs, 0, 0, 0}, {jeq, 0, 1, nr}, {ret, 0, 0, r}, {ret, 0, 0, allow}}
}

func nnp() { raw(syscall.SYS_PRCTL, 38, 1, 0, 0, 0) }

var noAct [4]uint64

// fork runs f in a child with one thread, which makes only raw system calls.
func fork(f func() int) string {
	runtime.Gosched() // so that Go does not want to change goroutines in the child: there is nobody left to do it
	pid, e := raw(syscall.SYS_CLONE, uintptr(syscall.SIGCHLD))
	if e != 0 {
		return "BROKEN fork"
	}
	if pid == 0 {
		raw(syscall.SYS_RT_SIGACTION, 31, uintptr(unsafe.Pointer(&noAct)), 0, 8) // (Go would print where it was)
		raw(syscall.SYS_EXIT_GROUP, uintptr(f()))
	}
	return wait(pid)
}

func wait(pid int) string {
	var ws syscall.WaitStatus
	syscall.Wait4(pid, &ws, 0, nil)
	if ws.Signaled() {
		return fmt.Sprint("signal ", int(ws.Signal()), " ", ws.CoreDump())
	}
	return fmt.Sprint("exit ", ws.ExitStatus())
}

// put writes a small number, from a child.
func put(n int) {
	b := [12]byte{11: ' '}
	i, neg := 11, n < 0
	if neg {
		n = -n
	}
	for {
		i--
		b[i] = byte('0' + n%10)
		if n /= 10; n == 0 {
			break
		}
	}
	if neg {
		i--
		b[i] = '-'
	}
	raw(syscall.SYS_WRITE, 1, uintptr(unsafe.Pointer(&b[i])), uintptr(12-i))
}

func status(tid int) string {
	b, _ := os.ReadFile(fmt.Sprintf("/proc/self/task/%d/status", tid))
	o := ""
	for _, l := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(l, "Seccomp") || strings.HasPrefix(l, "NoNewPrivs") {
			o += strings.ReplaceAll(l, "\t", "") + " "
		}
	}
	return o
}

func self(args ...string) string {
	c := exec.Command("/proc/self/exe", args...)
	c.Stdout, c.Stderr = os.Stdout, os.Stderr
	c.Env = append(os.Environ(), "GODEBUG=asyncpreemptoff=1") // (its signals end waits)
	c.Run()
	ws := c.ProcessState.Sys().(syscall.WaitStatus)
	if ws.Signaled() {
		return fmt.Sprint("signal ", int(ws.Signal()))
	}
	return fmt.Sprint("exit ", ws.ExitStatus())
}

var steps = []struct {
	name string
	f    func()
}{
	{"arguments", func() {
		var act uint32 = trap
		var sizes [3]uint16
		avail := func(a uint32, flags uintptr) string {
			act = a
			return res(raw(sysSeccomp, 2, flags, uintptr(unsafe.Pointer(&act))))
		}
		say(res(raw(syscall.SYS_PRCTL, 21)), res(raw(syscall.SYS_PRCTL, 22, 0)), res(raw(syscall.SYS_PRCTL, 22, 3)), res(raw(sysSeccomp, 0, 1)), res(raw(sysSeccomp, 0, 0, 1)), res(raw(sysSeccomp, 9)))
		for _, a := range []uint32{kill, eNOTHING, trap, errno, notify, trace, log, allow, 0x7fff0001, 0x10000, 0xffffffff} {
			fmt.Print(avail(a, 0), " ")
		}
		say(avail(allow, 1), res(raw(sysSeccomp, 2, 0, 8)))
		say(res(raw(sysSeccomp, 3, 0, uintptr(unsafe.Pointer(&sizes)))), sizes, res(raw(sysSeccomp, 3, 1, uintptr(unsafe.Pointer(&sizes)))), res(raw(sysSeccomp, 3, 0, 8)))
		ok := only(nrProbe, errno)
		say(filter(64, ok), filter(1|8, ok), filter(32, ok), filter(16|64, ok), res(raw(sysSeccomp, 1, 0, 8)), filter(0, nil), filter(0, make([]insn, 4097)))
		f := &fprog{3, (*insn)(unsafe.Pointer(uintptr(8)))}
		say(res(raw(sysSeccomp, 1, 0, uintptr(unsafe.Pointer(f)))), res(raw(syscall.SYS_PRCTL, 22, 2, 8)))
		b, e := os.ReadFile("/proc/sys/kernel/seccomp/actions_avail")
		say(string(b), e)
		say(fork(func() int {
			raw(syscall.SYS_SETUID, 1000)
			_, e := raw(sysSeccomp, 1, 0, uintptr(unsafe.Pointer(fp(ok))))
			put(e)
			_, e = raw(sysSeccomp, 1, 0, uintptr(unsafe.Pointer(fp(nil))))
			put(e)
			_, e = raw(sysSeccomp, 1, 0, 8)
			put(e)
			nnp()
			r, e := raw(sysSeccomp, 1, 0, uintptr(unsafe.Pointer(fp(ok))))
			put(r)
			put(e)
			r, _ = raw(syscall.SYS_PRCTL, 21)
			return r
		}))
	}},
	{"programs", func() {
		end := insn{ret, 0, 0, allow}
		// Each is tried in a child; what is let in is not run on.
		try := func(name string, p ...insn) {
			f := fp(p)
			say(name, fork(func() int {
				_, e := raw(sysSeccomp, 1, 0, uintptr(unsafe.Pointer(f)))
				return e
			}))
		}
		// (One child tries until one is let in, and leaves its code behind.)
		p := []insn{{0x02, 0, 0, 1}, {0, 0, 0, 1}, end, end}
		f := fp(p)
		m, _ := syscall.Mmap(-1, 0, 4096, 3, syscall.MAP_SHARED|syscall.MAP_ANON)
		for from := 0; from < 0x100; from++ {
			m[0], m[1] = 0, 1
			r := fork(func() int {
				for c := from; c < 0x100; c++ {
					p[1].code, m[0] = uint16(c), byte(c)
					if _, e := raw(sysSeccomp, 1, 0, uintptr(unsafe.Pointer(f))); e == 0 {
						return 0
					} else if e != 22 {
						put(-e)
					}
				}
				m[1] = 0
				return 0
			})
			if m[1] == 0 {
				break
			}
			from = int(m[0])
			fmt.Printf("%#x:%s ", from, r)
		}
		say()
		try("code 0x100", insn{0x106, 0, 0, 0}, end)
		try("no return", insn{0, 0, 0, 1})
		try("jump last", insn{0x05, 0, 0, 0}, end)
		try("jump past", insn{0x05, 0, 0, 1}, end)
		try("jump huge", insn{0x05, 0, 0, 0xffffffff}, end)
		try("jt last", insn{jeq, 0, 0, 0}, end)
		try("jt past", insn{jeq, 1, 0, 0}, end)
		try("jf past", insn{jeq, 0, 1, 0}, end)
		for _, k := range []uint32{0, 2, 4, 60, 61, 64, 0xfffff000} {
			try(fmt.Sprint("load at ", k), insn{ldAbs, 0, 0, k}, end)
		}
		try("division by 0", insn{0x34, 0, 0, 0}, end)
		try("shift 31", insn{0x64, 0, 0, 31}, end)
		try("shift 32", insn{0x64, 0, 0, 32}, end)
		try("store 15", insn{0x02, 0, 0, 15}, end)
		try("store 16", insn{0x02, 0, 0, 16}, end)
		try("read unwritten", insn{0x60, 0, 0, 3}, end)
		try("read written", insn{0x02, 0, 0, 3}, insn{0x60, 0, 0, 3}, end)
		try("written on one way", insn{jeq, 1, 0, 0}, insn{0x02, 0, 0, 3}, insn{0x60, 0, 0, 3}, end)
		try("written on both", insn{jeq, 0, 2, 0}, insn{0x02, 0, 0, 3}, insn{0x05, 0, 0, 1}, insn{0x03, 0, 0, 3}, insn{0x60, 0, 0, 3}, end)
		// As many as there may be: 32768, with 4 for each filter.
		big := make([]insn, 4096)
		for i := range big {
			big[i] = insn{0, 0, 0, 0}
		}
		big[4095] = end
		f = fp(big)
		say(fork(func() int {
			for i := 0; ; i++ {
				if _, e := raw(sysSeccomp, 1, 0, uintptr(unsafe.Pointer(f))); e != 0 {
					put(e)
					return i
				}
			}
		}))
	}},
	{"arithmetic", func() {
		// Programs made by chance; each answers for one first argument.
		seed := uint32(1)
		rnd := func(n uint32) uint32 { seed = seed*1664525 + 1013904223; return (seed >> 8) % n }
		var fs []*fprog
		const count = 150
		for i := uint32(0); i < count; i++ {
			p := []insn{{ldAbs, 0, 0, 0}, {jeq, 1, 0, nrProbe}, {ret, 0, 0, allow}, {ldAbs, 0, 0, 16}, {jeq, 1, 0, i}, {ret, 0, 0, allow},
				{ldAbs, 0, 0, 24}, {0x02, 0, 0, 0}, {0x02, 0, 0, 1}, {0x07, 0, 0, 0}}
			vals := []uint32{0, 1, 2, 31, 32, 33, 0x7fffffff, 0x80000000, 0xffffffff, 0x12345678}
			val := func() uint32 { return vals[rnd(uint32(len(vals)))] }
			for range 12 {
				op := []uint16{0x00, 0x10, 0x20, 0x40, 0x50, 0xa0}[rnd(6)]
				switch rnd(12) {
				case 0, 1, 2:
					p = append(p, insn{0x04 | op, 0, 0, val()})
				case 3, 4:
					p = append(p, insn{0x0c | op, 0, 0, 0})
				case 5:
					p = append(p, insn{0x64 + uint16(rnd(2))*0x10, 0, 0, rnd(32)})
				case 6:
					p = append(p, insn{0x6c + uint16(rnd(2))*0x10, 0, 0, 0})
				case 7:
					p = append(p, insn{0x34, 0, 0, val() | 1}, insn{0x07, 0, 0, 0})
				case 8:
					p = append(p, insn{0x84, 0, 0, 0}, insn{0x02, 0, 0, rnd(2)})
				case 9:
					p = append(p, insn{0x61, 0, 0, rnd(2)}, insn{0x01 * uint16(rnd(2)), 0, 0, val()})
				case 10:
					p = append(p, insn{0x15 + uint16(rnd(4))*0x10 + uint16(rnd(2))*8, uint8(rnd(2)), uint8(rnd(2)), val()}, insn{0x04, 0, 0, 7}, insn{0x87, 0, 0, 0})
				case 11:
					p = append(p, insn{0x80, 0, 0, 0}, insn{0x0c, 0, 0, 0}, insn{0x81, 0, 0, 0}, insn{0x03, 0, 0, 1})
				}
			}
			// The upper half goes into the lower one, to be seen as well.
			p = append(p, insn{0x07, 0, 0, 0}, insn{0x74, 0, 0, 16}, insn{0xac, 0, 0, 0}, insn{0x54, 0, 0, 0x7ff}, insn{0x44, 0, 0, errno}, insn{0x16, 0, 0, 0})
			fs = append(fs, fp(p))
		}
		say(fork(func() int {
			for _, f := range fs {
				if _, e := raw(sysSeccomp, 1, 0, uintptr(unsafe.Pointer(f))); e != 0 {
					put(-e)
				}
			}
			for i := range fs {
				_, e := raw(nrProbe, uintptr(i), uintptr(uint32(i)*0x9e3779b1))
				put(e)
			}
			return 0
		}))
		// Division by X = 0 ends the program with 0: kill.
		f := fp([]insn{{ldAbs, 0, 0, 0}, {jeq, 1, 0, nrProbe}, {ret, 0, 0, allow}, {0x01, 0, 0, 0}, {0x3c, 0, 0, 0}, {ret, 0, 0, allow}})
		say(fork(func() int { raw(sysSeccomp, 1, 0, uintptr(unsafe.Pointer(f))); raw(nrProbe); return 5 }))
	}},
	{"answers", func() {
		for _, r := range []uint32{allow, log, errno, errno | 13, errno | 4095, errno | 5000, trace, notify, trap, 0, kill, 0x10000, 0xa0000000, 0x40000} {
			f := fp(only(syscall.SYS_GETPPID, r))
			fmt.Printf("%#x: ", r)
			say(fork(func() int {
				raw(sysSeccomp, 1, 0, uintptr(unsafe.Pointer(f)))
				n, e := raw(syscall.SYS_GETPPID)
				if e == 0 && n == 1 {
					return 1
				}
				put(n)
				put(e)
				return 0
			}))
		}
		// What the program is told.
		for _, at := range []uint32{0, 4, 16, 20, 24, 56, 60} {
			f := fp([]insn{{ldAbs, 0, 0, 0}, {jeq, 1, 0, nrProbe}, {ret, 0, 0, allow}, {ldAbs, 0, 0, at}, {0x54, 0, 0, 0xfff}, {0x44, 0, 0, errno}, {0x16, 0, 0, 0}})
			fork(func() int {
				raw(sysSeccomp, 1, 0, uintptr(unsafe.Pointer(f)))
				_, e := raw(nrProbe, 0x700000123, 0x456, 3, 4, 5, 0x3200000789)
				put(e)
				return 0
			})
		}
		say()
		// Several: the harshest, and of equals the newest.
		for _, l := range [][]uint32{{errno | 1, errno | 2}, {errno | 2, errno | 1}, {errno | 1, allow}, {allow, errno | 1}, {errno | 1, trace}, {errno, 0}, {0, kill}, {trap, errno | 3}, {log, errno | 9}} {
			var fs []*fprog
			for _, r := range l {
				fs = append(fs, fp(only(nrProbe, r)))
			}
			fmt.Printf("%#x: ", l)
			say(fork(func() int {
				for _, f := range fs {
					raw(sysSeccomp, 1, 0, uintptr(unsafe.Pointer(f)))
				}
				_, e := raw(nrProbe)
				return e
			}))
		}
	}},
	{"strict", func() {
		for _, nr := range []uintptr{syscall.SYS_GETPID, syscall.SYS_EXIT_GROUP, syscall.SYS_EXIT, syscall.SYS_PRCTL, nrProbe} {
			say(nr == syscall.SYS_EXIT, fork(func() int {
				r, e := raw(syscall.SYS_PRCTL, 22, 1, 5, 6, 7)
				put(r)
				put(e)
				raw(nr, 3)
				return 9
			}))
		}
		f := fp(only(nrProbe, allow))
		say(fork(func() int {
			raw(sysSeccomp, 1, 0, uintptr(unsafe.Pointer(f)))
			_, e := raw(sysSeccomp, 0)
			return e
		}))
		// A thread alone: the others stay.
		say(self("strict-thread"))
	}},
	{"trap", func() {
		h, r, _ := addrs()
		act := [4]uint64{uint64(h), 0x4 | 0x08000000 | 0x04000000, uint64(r), 0} // SA_SIGINFO, ONSTACK, RESTORER
		if runtime.GOARCH == "arm64" {
			act[1], act[2] = 0x4|0x08000000, 0
		}
		block := uint64(1) << 30
		f := fp(only(nrProbe, trap|0x1234))
		for i := 0; i < 2; i++ {
			say(fork(func() int {
				raw(syscall.SYS_RT_SIGACTION, 31, uintptr(unsafe.Pointer(&act)), 0, 8)
				raw(sysSeccomp, 1, 0, uintptr(unsafe.Pointer(f)))
				if i == 1 {
					raw(syscall.SYS_RT_SIGPROCMASK, 0, uintptr(unsafe.Pointer(&block)), 0, 8)
				}
				n, e := raw(nrProbe, 5, 6)
				put(n)
				put(e)
				put(int(uint32(got[0])))
				put(int(got[0] >> 32))
				put(int(uint32(got[1])))
				put(int(uint32(got[3])))
				put(b2i(got[3]>>32 == auditArch))
				put(b2i(got[2] != 0))
				put(b2i(got[4] == oldResult))
				return 0
			}))
		}
	}},
	{"threads", func() { say(self("threads")) }},
	{"exec", func() { say(self("exec")) }},
	{"notify", func() { say(self("notify")) }},
	{"notify more", func() { say(self("notify-more")) }},
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// thread runs f on a thread of its own and returns that and how to end it.
func thread(f func()) (tid int, end func()) {
	ch, stop := make(chan int), make(chan bool)
	go func() {
		runtime.LockOSThread()
		f()
		ch <- syscall.Gettid()
		<-stop
	}()
	return <-ch, func() { stop <- true }
}

func ioctl(fd int, cmd uintptr, p unsafe.Pointer) string {
	_, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), cmd, uintptr(p))
	return fmt.Sprint("errno ", int(e))
}

type notif struct {
	id         uint64
	pid, flags uint32
	nr         uint32
	arch       uint32
	ip         uint64
	args       [6]uint64
}

type resp struct {
	id    uint64
	val   int64
	err   int32
	flags uint32
}

type addfd struct {
	id                          uint64
	flags, src, newfd, newflags uint32
}

const (
	cRecv, cSend, cValid, cAdd = 0xc0502100, 0xc0182101, 0x40082102, 0x40182103
)

func listen(flags uintptr) (fd int) {
	nnp()
	fd, e := raw(sysSeccomp, 1, 8|flags, uintptr(unsafe.Pointer(fp(only(nrProbe, notify)))))
	if e != 0 {
		say("BROKEN listener", e)
	}
	return fd
}

type pollFd struct {
	fd      int32
	ev, rev int16
}

func poll(fd int, ms int) string {
	p := pollFd{int32(fd), 5, 0}
	ts := syscall.NsecToTimespec(int64(ms) * 1e6)
	n, _, _ := syscall.Syscall6(syscall.SYS_PPOLL, uintptr(unsafe.Pointer(&p)), 1, uintptr(unsafe.Pointer(&ts)), 0, 0, 0)
	return fmt.Sprintf("%d:%#x", n, p.rev)
}

func work(a string) {
	runtime.GOMAXPROCS(8) // (a thread that is killed takes its place in Go's scheduler with it)
	runtime.LockOSThread()
	me := syscall.Gettid()
	switch a {
	case "strict-thread":
		tid, _ := thread(func() {})
		go func() {
			runtime.LockOSThread()
			raw(syscall.SYS_PRCTL, 22, 1)
			raw(syscall.SYS_GETPID)
			say("BROKEN still here")
		}()
		time.Sleep(100 * time.Millisecond)
		say(status(tid), status(me))
		os.Exit(4)
	case "threads":
		other, _ := thread(func() {})
		nnp()
		say(filter(0, only(nrProbe, errno|7)), "|", status(me), "|", status(other))
		say(filter(1, only(nrProbe, errno|6)), "|", status(me), "|", status(other))
		say(filter(1, only(nrProbe, errno|8)), "|", status(me), "|", status(other))
		born, _ := thread(func() { say(raw(nrProbe)) })
		say(status(born))
		// One with a filter of its own stands in the way.
		odd, _ := thread(func() { filter(0, only(nrProbe, errno|9)) })
		r, e := raw(sysSeccomp, 1, 1, uintptr(unsafe.Pointer(fp(only(nrProbe, errno|1)))))
		say(r == odd, e, filter(1|16, only(nrProbe, errno|1)), "|", status(me))
		say(filter(1|8|16, only(nrProbe, allow)))
		// Kill one thread, then the process.
		go func() {
			runtime.LockOSThread()
			filter(0, only(syscall.SYS_GETPPID, 0))
			raw(syscall.SYS_GETPPID)
			say("BROKEN still here")
		}()
		time.Sleep(100 * time.Millisecond)
		say("lives")
		go func() {
			runtime.LockOSThread()
			filter(0, only(syscall.SYS_GETPPID, kill))
			raw(syscall.SYS_GETPPID)
		}()
		time.Sleep(2 * time.Second)
		say("BROKEN still here")
	case "exec":
		filter(0, only(nrProbe, errno|21))
		nnp()
		filter(4|2, only(nrProbe+1, errno|22))
		e := syscall.Exec("/proc/self/exe", []string{"x", "after"}, nil)
		say("BROKEN", e)
	case "after":
		_, e := raw(nrProbe)
		_, f := raw(nrProbe + 1)
		say(e, f, status(me))
	case "notify":
		fd := listen(0)
		cl, _, _ := syscall.RawSyscall(syscall.SYS_FCNTL, uintptr(fd), 1, 0)
		l, _ := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", fd))
		say(cl, l, poll(fd, 0))
		var b [8]byte
		_, e := syscall.Read(fd, b[:])
		say(e, filter(8, only(nrProbe, allow)))
		say(ioctl(fd, 0x2150, nil), ioctl(fd, cValid, unsafe.Pointer(&b)))
		answer := func(f func(n *notif)) {
			ch := make(chan bool)
			go func() {
				runtime.LockOSThread() // (no filter here: made before? it has none of its own)
				var n notif
				p := poll(fd, 2000)
				bad := notif{flags: 1}
				s := ioctl(fd, cRecv, unsafe.Pointer(&bad))
				r := ioctl(fd, cRecv, unsafe.Pointer(&n))
				say(p, s, r, n.pid == uint32(me), n.flags, n.nr, n.arch == auditArch, n.ip != 0, n.args, poll(fd, 0), ioctl(fd, cValid, unsafe.Pointer(&n.id)))
				f(&n)
				ch <- true
			}()
			r, e := raw(nrProbe, 1, 2, 3, 4, 5, 6)
			<-ch
			say("->", r, e)
		}
		send := func(r resp) string { return ioctl(fd, cSend, unsafe.Pointer(&r)) }
		answer(func(n *notif) {
			say(send(resp{n.id, 42, 0, 0}), strings.Replace(send(resp{n.id, 42, 0, 0}), " 115", " 2", 1), send(resp{n.id + 9, 0, 0, 0}))
		})
		answer(func(n *notif) { say(send(resp{n.id, 7, -13, 0})) })
		answer(func(n *notif) { say(send(resp{n.id, 1, 0, 1}), send(resp{n.id, 0, 0, 2}), send(resp{n.id, 0, 0, 1})) })
		pr, pw, _ := os.Pipe()
		answer(func(n *notif) {
			add := func(a addfd) string {
				r, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), cAdd, uintptr(unsafe.Pointer(&a)))
				return fmt.Sprint(int(r), "/", int(e))
			}
			src := uint32(pw.Fd())
			say(add(addfd{n.id, 4, src, 0, 0}), add(addfd{n.id, 0, src, 50, 0}), add(addfd{n.id, 0, src, 0, 1}), add(addfd{n.id, 0, 999, 0, 0}), add(addfd{n.id + 5, 0, src, 0, 0}), add(addfd{n.id, 1, src, 1 << 30, 0}))
			say(add(addfd{n.id, 1, src, 60, 0x80000}), add(addfd{n.id, 1, src, 61, 0}), add(addfd{n.id, 3, src, 62, 0}))
		})
		syscall.Write(62, []byte("hi"))
		n, _ := pr.Read(b[:])
		f60, _, _ := syscall.RawSyscall(syscall.SYS_FCNTL, 60, 1, 0)
		f61, _, _ := syscall.RawSyscall(syscall.SYS_FCNTL, 61, 1, 0)
		say(string(b[:n]), f60, f61)
		// Closed while somebody waits, and before.
		go func() { poll(fd, 2000); syscall.Close(fd) }()
		say(raw(nrProbe))
		say(raw(nrProbe))
		say(filter(8, only(nrProbe, allow)))
	case "notify-more":
		// A child asks; its end, and signals.
		fd := listen(0)
		runtime.Gosched()
		pid, _ := raw(syscall.SYS_CLONE, uintptr(syscall.SIGCHLD))
		if pid == 0 {
			_, e := raw(nrProbe)
			raw(syscall.SYS_EXIT_GROUP, uintptr(e))
		}
		var n notif
		recv := func() string { n = notif{}; return ioctl(fd, cRecv, unsafe.Pointer(&n)) }
		say(recv(), n.pid == uint32(pid), syscall.Kill(pid, 9), wait(pid))
		say(ioctl(fd, cValid, unsafe.Pointer(&n.id)), ioctl(fd, cSend, unsafe.Pointer(&resp{id: n.id})), poll(fd, 0))
		// A signal with a handler: the call is made again, a new question.
		_, r, h := addrs()
		act := [4]uint64{uint64(h), 0x4 | 0x08000000 | 0x04000000 | 0x10000000, uint64(r), 0}
		if runtime.GOARCH == "arm64" {
			act[1], act[2] = 0x4|0x08000000|0x10000000, 0
		}
		fdc, _ := raw(syscall.SYS_DUP, uintptr(fd))
		runtime.Gosched()
		pid, _ = raw(syscall.SYS_CLONE, uintptr(syscall.SIGCHLD))
		if pid == 0 {
			raw(syscall.SYS_CLOSE, uintptr(fd))
			raw(syscall.SYS_CLOSE, uintptr(fdc))
			raw(syscall.SYS_RT_SIGACTION, 10, uintptr(unsafe.Pointer(&act)), 0, 8)
			r, _ := raw(nrProbe)
			raw(syscall.SYS_EXIT_GROUP, uintptr(r))
		}
		syscall.Close(fdc)
		say(recv())
		first := n.id
		syscall.Kill(pid, 10)
		say(poll(fd, 2000) != "0:0x0", recv(), n.id > first, ioctl(fd, cValid, unsafe.Pointer(&first)), ioctl(fd, cSend, unsafe.Pointer(&resp{id: n.id, val: 3})), wait(pid))
		say(poll(fd, 0))
		// Its users gone.
		done := make(chan int)
		go func() {
			runtime.LockOSThread()
			lf := listen(0)
			done <- lf
			// this thread ends: it stays locked
		}()
		lf := <-done
		time.Sleep(50 * time.Millisecond)
		fd = lf
		say(poll(lf, 0), recv())
	}
	os.Exit(0)
}

func main() {
	if os.Getpid() != 1 {
		work(os.Args[1])
	}
	runtime.LockOSThread()
	debug.SetGCPercent(-1)
	for _, m := range [][3]string{{"proc", "/proc", "proc"}, {"devtmpfs", "/dev", "devtmpfs"}} {
		os.MkdirAll(m[1], 0755)
		syscall.Mount(m[0], m[1], m[2], 0, "")
	}
	say("== START")
	for _, s := range steps {
		if only := os.Args[1:]; len(only) > 0 && !slices.Contains(only, strings.ReplaceAll(s.name, " ", "-")) {
			continue
		}
		say("-- " + s.name)
		s.f()
	}
	say("== END")
	syscall.Sync()
	syscall.Reboot(syscall.LINUX_REBOOT_CMD_POWER_OFF)
}
