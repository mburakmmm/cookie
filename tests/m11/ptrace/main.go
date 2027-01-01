// ptrace (M20.1): stops, registers, memory, single steps, system calls,
// signals, events, groups and who may trace whom. PID 1; the same program
// runs on Linux 6.12 (scripts/m11.py).
package main

import (
	"encoding/binary"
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

var (
	got   [3]uint64 // handler
	word  uint64    = 0x1122334455667788
	pipes [2]int32
	noAct [4]uint64
	h     [4]uint64 // the handler as rt_sigaction takes it
	le    = binary.LittleEndian
	names = map[int]string{}

	nowhere *int
)

func walk()
func trapme()
func callWalk()
func handler()
func threadOf(flags, stack uintptr)
func addrs() (h, r, w, t uintptr)

func say(a ...any) { fmt.Println(a...) }

//go:nosplit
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

func bytesOf[T any](p *T, n int) []byte { return unsafe.Slice((*byte)(unsafe.Pointer(p)), n) }

const (
	traceme, peek, poke, cont, step, attach, detach, sysc = 0, 1, 4, 7, 9, 16, 17, 24
	setopts, getmsg, getsi, setsi, getset, setset         = 0x4200, 0x4201, 0x4202, 0x4203, 0x4204, 0x4205
	seize, interrupt, listen, getmask, setmask, info      = 0x4206, 0x4207, 0x4208, 0x420a, 0x420b, 0x420e
	oGood, oFork, oVfork, oClone, oExec, oVdone, oExit    = 1, 2, 4, 8, 16, 32, 64
	oSeccomp, oKill                                       = 128, 1 << 20
	all                                                   = 0x40000000
	chld, usr1, usr2, stop, contSig, trap                 = 17, 10, 12, 19, 18, 5
)

func pt(req, pid int, addr, data uintptr) string {
	return res(raw(syscall.SYS_PTRACE, uintptr(req), uintptr(pid), addr, data))
}

func must(s string) {
	if s != "0" {
		say("FAILED", s)
	}
}

func cry(a ...any) { say(append([]any{"BROKEN"}, a...)...) }

func regset(pid int, set bool, kind uintptr, b []byte) string {
	iov := [2]uintptr{uintptr(unsafe.Pointer(&b[0])), uintptr(len(b))}
	req := getset
	if set {
		req = setset
	}
	r := pt(req, pid, kind, uintptr(unsafe.Pointer(&iov)))
	if r == "0" && int(iov[1]) != len(b) {
		return fmt.Sprint("len ", iov[1])
	}
	if r == "0" {
		return ""
	}
	return r
}

type regs [words]uint64

func (r *regs) get(pid int) string { return regset(pid, false, 1, bytesOf(r, 8*words)) }
func (r *regs) set(pid int) string { return regset(pid, true, 1, bytesOf(r, 8*words)) }

func name(pid int) string {
	if n, ok := names[pid]; ok {
		return n
	}
	return fmt.Sprintf("pid?")
}

// wait says what wait4 has to tell about pid (-1: anyone).
func wait(pid, opts int) (string, int, int) {
	var ws uint32
	for {
		r, e := raw(syscall.SYS_WAIT4, uintptr(pid), uintptr(unsafe.Pointer(&ws)), uintptr(opts))
		if e == 4 {
			continue
		}
		if e != 0 {
			return fmt.Sprint("errno ", e), -1, 0
		}
		if r == 0 {
			return "nothing", 0, 0
		}
		s := name(r)
		switch {
		case ws&0xff == 0x7f:
			s += fmt.Sprintf(" stop %#x", ws>>8)
		case ws&0x7f == 0:
			s += fmt.Sprintf(" exit %d", ws>>8)
		default:
			s += fmt.Sprintf(" signal %d", ws&0x7f)
		}
		return s, r, int(ws)
	}
}

func w(pid int) string { s, _, _ := wait(pid, all); return s }

// fork runs f in a child with one thread, which makes only raw system calls.
func fork(f func() int) int {
	runtime.Gosched()
	pid, e := raw(syscall.SYS_CLONE, uintptr(syscall.SIGCHLD))
	if e != 0 {
		cry("fork", e)
	}
	if pid == 0 {
		for _, s := range []uintptr{trap, usr1, usr2, 11, 23} {
			raw(syscall.SYS_RT_SIGACTION, s, uintptr(unsafe.Pointer(&noAct)), 0, 8)
		}
		raw(syscall.SYS_EXIT_GROUP, uintptr(f()))
	}
	names[pid] = "child"
	return pid
}

func me() uintptr { r, _ := raw(syscall.SYS_GETPID); return uintptr(r) }

func kill(sig uintptr) { raw(syscall.SYS_KILL, me(), sig) }

func catch(sig uintptr, flags uint64) {
	h[1] = flags | 4 | restorerFlag
	raw(syscall.SYS_RT_SIGACTION, sig, uintptr(unsafe.Pointer(&h)), 0, 8)
}

// traced is a child that is traced and has stopped once.
func traced(opts uintptr, f func() int) int {
	pid := fork(func() int {
		raw(syscall.SYS_PTRACE, traceme)
		kill(stop)
		return f()
	})
	if s := w(pid); s != "child stop 0x13" {
		cry("traced:", s)
	}
	must(pt(setopts, pid, 0, opts))
	return pid
}

func siginfo(pid int) string {
	var b [128]byte
	if r := pt(getsi, pid, 0, uintptr(unsafe.Pointer(&b))); r != "0" {
		return r
	}
	from := int(le.Uint32(b[16:]))
	who := fmt.Sprintf("%#x", from)
	if n, ok := names[from]; ok {
		who = n
	} else if from == os.Getpid() {
		who = "tracer"
	} else if from > 1<<12 {
		who = "addr"
	}
	return fmt.Sprintf("si %d code %#x from %s", le.Uint32(b[:]), le.Uint32(b[8:]), who)
}

func msg(pid int) string {
	var v uint64
	if r := pt(getmsg, pid, 0, uintptr(unsafe.Pointer(&v))); r != "0" {
		return r
	}
	if n, ok := names[int(v)]; ok {
		return n
	}
	return fmt.Sprint(v)
}

func sleep(ms int) { time.Sleep(time.Duration(ms) * time.Millisecond) }

func nap(ms uintptr) (int, int) {
	ts := [2]uintptr{ms / 1000, ms % 1000 * 1000000}
	return raw(syscall.SYS_NANOSLEEP, uintptr(unsafe.Pointer(&ts)), 0)
}

func now() int64 {
	var ts [2]int64
	raw(syscall.SYS_CLOCK_GETTIME, 1, uintptr(unsafe.Pointer(&ts)))
	return ts[0]*1000 + ts[1]/1000000
}

func about(ms int64, want int64) string {
	if ms >= want-5 && ms < want+250 {
		return fmt.Sprint("about ", want, " ms")
	}
	return fmt.Sprint("not about ", want, " ms: ", ms)
}

func finish(pid int) string { must(pt(cont, pid, 0, 0)); return w(pid) }

// --- the parts ------------------------------------------------------------

func memory() {
	_, _, wp, _ := addrs()
	pid := traced(0, func() int {
		if word != 5 {
			return 1
		}
		callWalk()
		return 7
	})
	var v uint64
	at := uintptr(unsafe.Pointer(&word))
	say("peek", pt(peek, pid, at, uintptr(unsafe.Pointer(&v))), fmt.Sprintf("%#x", v))
	say("peek nowhere", pt(peek, pid, 16, uintptr(unsafe.Pointer(&v))), "to nowhere", pt(peek, pid, at, 16))
	say("poke", pt(poke, pid, at, 5), "nowhere", pt(poke, pid, 16, 5), "mine is", fmt.Sprintf("%#x", word))
	// A breakpoint in text that other processes run too.
	pt(peek, pid, wp, uintptr(unsafe.Pointer(&v)))
	say("breakpoint", pt(poke, pid, wp, uintptr(v&^brkMask|brkInsn)))
	callWalk() // (not mine)
	say(finish(pid), siginfo(pid))
	var r regs
	say("regs", r.get(pid), r[rPC] == uint64(wp+brkBack))
	say("restored", pt(poke, pid, wp, uintptr(v)))
	r[rPC] = uint64(wp)
	say("regs", r.set(pid), finish(pid))

	pid = traced(0, func() int { return int(word & 0xff) })
	f, err := os.OpenFile(fmt.Sprintf("/proc/%d/mem", pid), os.O_RDWR, 0)
	if err != nil {
		say("mem", err)
		return
	}
	b := make([]byte, 8)
	n, err := f.ReadAt(b, int64(at))
	say("mem", n, err, fmt.Sprintf("%#x", le.Uint64(b)))
	n, err = f.WriteAt([]byte{9}, int64(at))
	say("mem write", n, err)
	n, err = f.WriteAt([]byte{brkInsn & 0xff}, int64(wp)+1)
	say("mem write text", n, err)
	_, err = f.ReadAt(b, 16)
	say("mem nowhere", err != nil)
	iov := [2]uintptr{uintptr(unsafe.Pointer(&v)), 8}
	far := [2]uintptr{at, 8}
	vm := func(nr uintptr) string {
		return res(raw(nr, uintptr(pid), uintptr(unsafe.Pointer(&iov)), 1, uintptr(unsafe.Pointer(&far)), 1, 0))
	}
	say("process_vm_readv", vm(sysVMRead), fmt.Sprintf("%#x", v))
	v = 33
	say("process_vm_writev", vm(sysVMWrite))
	far[0] = wp
	say("into text", vm(sysVMWrite))
	say(finish(pid))
	n, err = f.ReadAt(b, int64(at))
	say("mem of one who has gone", n, err)
	f.Close()
}

func steps() {
	_, _, wp, tp := addrs()
	pid := traced(0, func() int { trapme(); callWalk(); kill(usr1); return int(got[1]) })
	s := finish(pid)
	var r regs
	r.get(pid)
	say(s, siginfo(pid), r[rPC] == uint64(tp+brkBack))
	if brkBack == 0 {
		r[rPC] += brkLen
		r.set(pid)
	}
	n, in := 0, 0
	for ; n < 2000; n++ {
		must(pt(step, pid, 0, 0))
		if s = w(pid); s != "child stop 0x5" {
			break
		}
		if n == 0 {
			say("step", siginfo(pid))
		}
		r.get(pid)
		if r[rPC] >= uint64(wp) && r[rPC] < uint64(wp)+32 {
			in++
			if in == 6 {
				say("walked to", r[rAcc])
			}
		} else if in > 0 {
			break
		}
	}
	say("instructions", in, s)
	say(finish(pid), siginfo(pid), pt(cont, pid, 0, 0), w(pid))

	// Over a system call, and into a handler.
	pid = traced(oGood, func() int { catch(usr1, 0); raw(syscall.SYS_GETPPID); kill(usr1); return int(got[1]) })
	calls := 0
	for n = 0; n < 5000; n++ {
		var a, b regs
		a.get(pid)
		must(pt(step, pid, 0, 0))
		if s = w(pid); s != "child stop 0x5" {
			break
		}
		b.get(pid)
		if b[rPC] == a[rPC]+4 && b[rRes] == uint64(os.Getpid()) {
			calls++
		}
	}
	say("until", s, siginfo(pid))
	must(pt(step, pid, 0, usr1))
	s = w(pid)
	hp, _, _, _ := addrs()
	r.get(pid)
	say("into the handler", s, siginfo(pid), r[rPC] == uint64(hp))
	say(finish(pid))
}

func calls() {
	pid := traced(oGood, func() int {
		a, _ := raw(syscall.SYS_GETPPID)
		b, e := raw(syscall.SYS_GETPPID)
		c, _ := raw(syscall.SYS_GETUID)
		if a == 4242 && b == -1 && e == 77 && c == 1 {
			return 3
		}
		return 1
	})
	var r regs
	call := func(what string) {
		must(pt(sysc, pid, 0, 0))
		s := w(pid)
		r.get(pid)
		var b [100]byte
		n := pt(info, pid, 100, uintptr(unsafe.Pointer(&b)))
		o := fmt.Sprintf("%s: %s info %s op %d", what, s, n, b[0])
		switch b[0] {
		case 1:
			o += fmt.Sprintf(" nr ok %v", le.Uint64(b[24:]) == syscall.SYS_GETPPID)
		case 2:
			o += fmt.Sprintf(" is %v err %d", int64(le.Uint64(b[24:])) == int64(r[rRes]), b[32])
		}
		say(o, "ip ok", le.Uint64(b[8:]) == r[rPC], "sp ok", le.Uint64(b[16:]) == r[rSP])
	}
	call("enter")
	call("leave")
	say("ppid is mine", r[rRes] == uint64(os.Getpid()))
	r[rRes] = 4242
	say("another result", r.set(pid))
	call("enter")
	say("none", setNr(pid, -1))
	call("leave")
	r.get(pid)
	r[rRes] = ^uint64(76)
	say("an error", r.set(pid))
	call("enter")
	say("another call", setNr(pid, syscall.SYS_GETPPID))
	call("leave")
	say("it is", r[rRes] == uint64(os.Getpid()))
	r[rRes] = 1
	r.set(pid)
	must(pt(sysc, pid, 0, 0))
	s := w(pid)
	r.get(pid)
	say(s, "exit_group", r[rNr] == syscall.SYS_EXIT_GROUP, r[rArg0])
	must(pt(sysc, pid, 0, 0))
	say(w(pid))
}

func signals() {
	pid := traced(0, func() int { catch(usr1, 0); kill(usr1); return int(got[0]*10 + got[1]) })
	say(finish(pid), siginfo(pid))
	must(pt(cont, pid, 0, usr1))
	say("given", w(pid))
	pid = traced(0, func() int { catch(usr1, 0); kill(usr1); return int(got[0]*10 + got[1]) })
	say(finish(pid))
	must(pt(cont, pid, 0, 0))
	say("taken away", w(pid))
	pid = traced(0, func() int { catch(usr2, 0); kill(usr1); return int(got[0]*10+got[1]) + int(got[2]) })
	say(finish(pid))
	must(pt(cont, pid, 0, usr2))
	say("another", w(pid))
	pid = traced(0, func() int { catch(usr1, 0); kill(usr1); return int(got[2]) })
	say(finish(pid))
	var b [128]byte
	pt(getsi, pid, 0, uintptr(unsafe.Pointer(&b)))
	le.PutUint32(b[8:], 99)
	say("setsiginfo", pt(setsi, pid, 0, uintptr(unsafe.Pointer(&b))))
	must(pt(cont, pid, 0, usr1))
	say("code", w(pid))
	// One that is ignored, or that nothing would come of, is told too.
	pid = traced(0, func() int { kill(chld); kill(28); return 0 })
	say(finish(pid), finish(pid), finish(pid))
	pid = traced(0, func() int { kill(15); return 0 })
	say(finish(pid))
	must(pt(cont, pid, 0, 15))
	say(w(pid))
	// A fault.
	pid = traced(0, func() int { *nowhere = 1; return 0 })
	say(finish(pid), strings.Split(siginfo(pid), " from")[0])
	must(pt(cont, pid, 0, 11))
	say(w(pid))
	// The mask.
	pid = traced(0, func() int {
		m := uint64(1 << (usr1 - 1))
		raw(syscall.SYS_RT_SIGPROCMASK, 0, uintptr(unsafe.Pointer(&m)), 0, 8)
		kill(usr1)
		kill(stop)
		return 5
	})
	say(finish(pid))
	var m uint64
	say("mask", pt(getmask, pid, 8, uintptr(unsafe.Pointer(&m))), m, pt(getmask, pid, 4, uintptr(unsafe.Pointer(&m))))
	m = 0
	say("setmask", pt(setmask, pid, 8, uintptr(unsafe.Pointer(&m))), finish(pid), finish(pid))
}

func events() {
	pid := traced(oFork|oVfork|oClone|oVdone|oExit, func() int {
		c, _ := raw(syscall.SYS_CLONE, uintptr(syscall.SIGCHLD))
		if c == 0 {
			raw(syscall.SYS_EXIT_GROUP, 4)
		}
		var ws uint32
		raw(syscall.SYS_WAIT4, uintptr(c), uintptr(unsafe.Pointer(&ws)), 0)
		d, _ := raw(syscall.SYS_CLONE, usr2) // (not SIGCHLD)
		if d == 0 {
			raw(syscall.SYS_EXIT_GROUP, 5)
		}
		raw(syscall.SYS_WAIT4, uintptr(d), uintptr(unsafe.Pointer(&ws)), all)
		return int(ws >> 8)
	})
	must(pt(cont, pid, 0, 0))
	early := map[int]string{}
	for range 30 {
		s, who, ws := wait(-1, all)
		if who <= 0 {
			break
		}
		if name(who) == "pid?" { // a child may stop before its parent tells of it: it waits for that
			early[who] = "grandchild" + strings.TrimPrefix(s, "pid?")
			continue
		}
		if ws&0xff != 0x7f {
			if who == pid {
				say(s)
				break
			}
			continue // (one that its parent left behind: before or after that one's end)
		}
		sig := ws >> 8 & 0xff
		if ws>>16 != 0 {
			var v uint64
			pt(getmsg, who, 0, uintptr(unsafe.Pointer(&v)))
			if e := ws >> 16; e < 4 {
				names[int(v)] = "grandchild"
				s2, n := early[int(v)], int(v)
				if s2 == "" {
					s2, n, _ = wait(int(v), all)
				}
				say(s, "and", s2)
				say(finish(n), msg(n)) // its end, before the parent's news
				say(finish(n))
				must(pt(cont, who, 0, 0))
				continue
			}
			say(s, msg(who))
			sig = 0
		} else {
			say(s, siginfo(who))
		}
		must(pt(cont, who, 0, uintptr(sig)))
	}

	// vfork: the parent waits, and says when it is over.
	pid = traced(oVfork|oVdone, func() int {
		c, _ := raw(syscall.SYS_CLONE, uintptr(0x4000|syscall.SIGCHLD))
		if c == 0 {
			raw(syscall.SYS_EXIT_GROUP, 6)
		}
		return 1
	})
	s := finish(pid)
	var v uint64
	pt(getmsg, pid, 0, uintptr(unsafe.Pointer(&v)))
	names[int(v)] = "grandchild"
	say(s, "and", w(int(v)))
	must(pt(cont, pid, 0, 0))
	sleep(30)
	s, _, _ = wait(pid, all|1)
	say("meanwhile", s)
	say(finish(int(v)))
	say(w(pid), msg(pid), finish(pid))

	// exec: with an event, and without.
	path := [...]byte{'/', 'p', 'r', 'o', 'c', '/', 's', 'e', 'l', 'f', '/', 'e', 'x', 'e', 0}
	run := func() int {
		argv := [2]uintptr{uintptr(unsafe.Pointer(&path))}
		raw(syscall.SYS_EXECVE, uintptr(unsafe.Pointer(&path)), uintptr(unsafe.Pointer(&argv)), uintptr(unsafe.Pointer(&argv[1])))
		return 1
	}
	for _, o := range []uintptr{oExec, 0} {
		pid = traced(o, run)
		say("exec", finish(pid), siginfo(pid), msg(pid))
		syscall.Kill(pid, 9)
		say(w(pid))
	}
}

// threads: a program of Go's with its own threads, all of them traced.
func threads() {
	runtime.Gosched()
	pid := traced(oClone|oExit, func() int {
		var stack [512]uint64
		fl := uintptr(syscall.CLONE_VM | syscall.CLONE_FS | syscall.CLONE_FILES | syscall.CLONE_SIGHAND | syscall.CLONE_THREAD | syscall.CLONE_SYSVSEM)
		threadOf(fl, uintptr(unsafe.Pointer(&stack[500])))
		nap(100)
		return 8
	})
	s := finish(pid)
	var v uint64
	pt(getmsg, pid, 0, uintptr(unsafe.Pointer(&v)))
	tid := int(v)
	names[tid] = "thread"
	say(s, "and", w(tid), siginfo(tid))
	must(pt(cont, pid, 0, 0))
	say(finish(tid), msg(tid))
	say(finish(tid))
	say(w(pid), msg(pid), finish(pid))
}

func seizing() {
	idle := func() int {
		for {
			nap(1000)
		}
	}
	pid := fork(idle)
	sleep(20)
	say("seize", pt(seize, pid, 0, 1<<30), pt(seize, pid, 0, oExit), "twice", pt(seize, pid, 0, 0))
	s, _, _ := wait(pid, all|1)
	say("runs on", s, "not stopped:", pt(cont, pid, 0, 0))
	say("interrupt", pt(interrupt, pid, 0, 0), w(pid), siginfo(pid))
	syscall.Kill(pid, stop)
	say(finish(pid), siginfo(pid))
	must(pt(cont, pid, 0, stop))
	say("group stop", w(pid), siginfo(pid))
	say("listen", pt(listen, pid, 0, 0))
	s, _, _ = wait(pid, all|1)
	say("listening", s, pt(getmsg, pid, 0, uintptr(unsafe.Pointer(&word))))
	say(state(pid))
	say("interrupt", pt(interrupt, pid, 0, 0), w(pid))
	say("listen", pt(listen, pid, 0, 0))
	syscall.Kill(pid, contSig)
	say("continued", w(pid))
	say(finish(pid))
	must(pt(cont, pid, 0, contSig))
	s, _, _ = wait(pid, all|1)
	say("runs", s)
	say("interrupt", pt(interrupt, pid, 0, 0), w(pid))
	// Continued between the stop and the listening.
	syscall.Kill(pid, stop)
	say(finish(pid))
	must(pt(cont, pid, 0, stop))
	say("group stop", w(pid))
	syscall.Kill(pid, contSig)
	say("listen", pt(listen, pid, 0, 0), w(pid))
	say(finish(pid))
	say("detach", pt(detach, pid, 0, 0), state(pid))
	syscall.Kill(pid, 9)
	say(w(pid))

	// The old way: attach stops it.
	pid = fork(idle)
	sleep(20)
	say("attach", pt(attach, pid, 0, 0), w(pid), siginfo(pid))
	say("interrupt", pt(interrupt, pid, 0, 0), "listen", pt(listen, pid, 0, 0))
	say(state(pid))
	say("detach with a signal", pt(detach, pid, 0, 15), w(pid))

	// One that has stopped already.
	pid = fork(idle)
	sleep(20)
	syscall.Kill(pid, stop)
	s, _, _ = wait(pid, 2)
	say(s, state(pid), "attach", pt(attach, pid, 0, 0), w(pid))
	say(finish(pid))
	syscall.Kill(pid, 9)
	say(w(pid))
}

func state(pid int) string {
	sleep(20)
	b, _ := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	o := ""
	for _, l := range strings.Split(string(b), "\n") {
		if k, v, _ := strings.Cut(l, ":\t"); k == "State" {
			o += v + ", "
		} else if k == "TracerPid" {
			o += "traced: " + fmt.Sprint(v != "0")
		}
	}
	return o
}

// letgo: as Delve does it with a program of many threads that was stopped
// before, is continued while it has it, stopped again thread by thread, and
// let go in the end.
func letgo() {
	for _, before := range []bool{false, true} {
		c := command("idles")
		c.Start()
		pid := c.Process.Pid
		names[pid] = "child"
		sleep(200)
		if before {
			syscall.Kill(pid, stop)
			s, _, _ := wait(pid, 2)
			say("stopped before", s)
		}
		tids := []int{}
		l, _ := os.ReadDir(fmt.Sprintf("/proc/%d/task", pid))
		how := map[string]bool{} // (how many threads the runtime has is not always the same)
		for _, e := range l {
			tid := 0
			fmt.Sscan(e.Name(), &tid)
			tids = append(tids, tid)
			names[tid] = "a thread"
			must(pt(attach, tid, 0, 0))
			how[w(tid)] = true
		}
		say("attached", len(tids) >= 4, how, state(pid))
		for _, t := range tids {
			must(pt(cont, t, 0, 0))
		}
		sleep(50)
		if before {
			say("runs", state(pid))
			syscall.Kill(pid, contSig)
			sleep(50)
		}
		say("runs", state(pid))
		for {
			s, t, _ := wait(-1, all|1)
			if t <= 0 {
				break
			}
			if slices.Contains(tids, t) { // (not what earlier parts left behind)
				how["then "+s] = true
				must(pt(cont, t, 0, 0))
				sleep(20)
			}
		}
		say("meanwhile", how)
		syscall.Kill(pid, 5)
		s, first, _ := wait(-1, all)
		for !slices.Contains(tids, first) {
			s, first, _ = wait(-1, all)
		}
		say("asked to stop", s)
		clear(how)
		for _, t := range tids {
			if t != first {
				raw(syscall.SYS_TGKILL, uintptr(pid), uintptr(t), stop)
				how[w(t)] = true
			}
		}
		say("all stopped", how, state(pid))
		for _, t := range tids {
			must(pt(detach, t, 0, 0))
		}
		sleep(100)
		say("let go", state(pid))
		syscall.Kill(pid, 2)
		sleep(100)
		say("interrupted", state(pid))
		syscall.Kill(pid, contSig)
		sleep(50)
		say("continued", state(pid))
		syscall.Kill(pid, 9)
		c.Wait()
	}
}

// waits: what interrupts a wait for a while does not make it longer, or end it.
func waits() {
	for _, flags := range []uint64{0, 0x10000000} {
		for what, f := range []func() (int, int){
			func() (int, int) { return nap(300) },
			func() (int, int) {
				ts := [2]uintptr{0, 300000000}
				return raw(sysPoll, 0, 0, uintptr(unsafe.Pointer(&ts)), 0, 8)
			},
			func() (int, int) {
				var b [1]byte
				return raw(syscall.SYS_READ, uintptr(pipes[0]), uintptr(unsafe.Pointer(&b)), 1)
			},
			func() (int, int) {
				ts, v := [2]uintptr{0, 300000000}, uint32(0)
				return raw(syscall.SYS_FUTEX, uintptr(unsafe.Pointer(&v)), 128, 0, uintptr(unsafe.Pointer(&ts)))
			},
		} {
			raw(syscall.SYS_PIPE2, uintptr(unsafe.Pointer(&pipes)), 0)
			for _, give := range []uintptr{0, usr1} {
				pid := traced(0, func() int {
					catch(usr1, flags)
					t := now()
					r, e := f()
					word = uint64(now() - t)
					got[0], got[2] = uint64(int64(r)), uint64(e)
					kill(stop)
					return 0
				})
				must(pt(cont, pid, 0, 0))
				sleep(100)
				syscall.Kill(pid, usr1)
				s := w(pid)
				sleep(50)
				must(pt(cont, pid, 0, give))
				if what == 2 {
					sleep(150)
					raw(syscall.SYS_WRITE, uintptr(pipes[1]), uintptr(unsafe.Pointer(&word)), 1)
				}
				s2 := w(pid)
				var v [4]uint64
				pt(peek, pid, uintptr(unsafe.Pointer(&got[0])), uintptr(unsafe.Pointer(&v[0])))
				pt(peek, pid, uintptr(unsafe.Pointer(&got[1])), uintptr(unsafe.Pointer(&v[1])))
				pt(peek, pid, uintptr(unsafe.Pointer(&got[2])), uintptr(unsafe.Pointer(&v[2])))
				pt(peek, pid, uintptr(unsafe.Pointer(&word)), uintptr(unsafe.Pointer(&v[3])))
				want := int64(300)
				if give != 0 && v[2] == 4 {
					want = 150
				}
				say("wait", what, "flags", flags, "signal", give, s, s2, "returns", int64(v[0]), "errno", v[2], "handled", v[1], about(int64(v[3]), want))
				finish(pid)
			}
			syscall.Close(int(pipes[0]))
			syscall.Close(int(pipes[1]))
		}
	}
}

// ends: what becomes of the traced when the tracer goes.
func ends() {
	for _, o := range []string{"0", "kill"} {
		pid := fork(func() int { nap(400); return 9 })
		sleep(20)
		self("holds", fmt.Sprint(pid), o)
		say("its tracer has gone", o, w(pid))
	}
	// Its parent hears of its end after its tracer.
	pid := fork(func() int { nap(1500); return 11 }) // (the tracer is a program that starts first, which takes long on a busy host)
	c := command("keeps", fmt.Sprint(pid))
	c.Start()
	sleep(2000)
	s, _, _ := wait(pid, all|1)
	say("its parent first hears", s)
	c.Wait()
	say("and then", w(pid))
}

func who() {
	var v uint64
	self1 := os.Getpid()
	say("myself", pt(attach, self1, 0, 0), "nobody", pt(attach, 99999, 0, 0), "not mine", pt(cont, self1, 0, 0), pt(cont, 99999, 0, 0))
	pid := traced(0, func() int { return 0 })
	say("twice", pt(attach, pid, 0, 0))
	say("options", pt(setopts, pid, 0, 1<<25), "request", pt(77, pid, 0, 0), "signal", pt(cont, pid, 0, 100), "regset", regset(pid, false, 0x999, make([]byte, 8)))
	say("event", pt(getmsg, pid, 0, uintptr(unsafe.Pointer(&v))), v)
	say("part of the registers", regset(pid, false, 1, make([]byte, 16)), regset(pid, false, 1, make([]byte, 13)), regset(pid, false, 1, make([]byte, 800)))
	say("of the vector registers", regset(pid, false, 2, make([]byte, 16)), len(regset(pid, false, 2, make([]byte, 4096))) > 0)
	fx := make([]byte, 512) // (the first registers' bytes, and back)
	regset(pid, false, 2, fx)
	fx[200] = 77
	o := regset(pid, true, 2, fx)
	clear(fx)
	say("another", o, regset(pid, false, 2, fx), fx[200])
	say(state(pid), finish(pid))
	c := command("user")
	c.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 1000, Gid: 1000}}
	c.Run()

	// A program with set-user-ID: none while somebody who may not traces it.
	os.MkdirAll("/t", 0755)
	syscall.Mount("t", "/t", "tmpfs", 0, "mode=755")
	b, _ := os.ReadFile("/proc/self/exe")
	os.WriteFile("/t/suid", b, 0755)
	os.Chmod("/t/suid", 0755|os.ModeSetuid)
	for _, how := range []string{"alone", "traced"} {
		c := command("suid", how)
		c.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 1000, Gid: 1000}}
		c.Run()
	}
	syscall.Unmount("/t", 0)
}

type insn struct {
	code   uint16
	jt, jf uint8
	k      uint32
}

func filters() {
	p := []insn{{0x20, 0, 0, 0}, {0x15, 0, 1, syscall.SYS_GETPPID}, {6, 0, 0, 0x7ff00000 | 21}, {6, 0, 0, 0x7fff0000}}
	type prog struct {
		n uint16
		p *insn
	}
	f := &prog{4, &p[0]}
	body := func() int {
		raw(syscall.SYS_PRCTL, 38, 1, 0, 0, 0)
		raw(sysSeccomp, 1, 0, uintptr(unsafe.Pointer(f)))
		r, e := raw(syscall.SYS_GETPPID)
		if r < 0 {
			return e
		}
		return r + 1
	}
	pid := traced(oSeccomp, body)
	say(finish(pid), msg(pid))
	var b [100]byte
	say("info", pt(info, pid, 100, uintptr(unsafe.Pointer(&b))), b[0], le.Uint64(b[24:]) == syscall.SYS_GETPPID, le.Uint32(b[80:]))
	say("let through", finish(pid))
	pid = traced(oSeccomp, body)
	say(finish(pid), setNr(pid, syscall.SYS_GETUID))
	say("as another", finish(pid))
	pid = traced(0, body)
	say("nobody asked", finish(pid))
}

func command(a ...string) *exec.Cmd {
	c := exec.Command("/proc/self/exe", a...)
	c.Stdout, c.Stderr = os.Stdout, os.Stderr
	c.Env = []string{"GODEBUG=asyncpreemptoff=1"}
	return c
}

func self(a ...string) {
	if e := command(a...).Run(); e != nil {
		say(e)
	}
}

//go:noinline
func deep(b []byte) {
	var x [100 << 10]byte
	copy(x[:], b)
	b[0] = x[len(b)*7]
}

func main() {
	runtime.LockOSThread()
	debug.SetGCPercent(-1)
	deep(make([]byte, 1)) // (so that no child has to ask the runtime for stack)
	hp, rp, _, _ := addrs()
	h = [4]uint64{uint64(hp), 0, uint64(rp), 0}
	num := func(s string) (n int) { fmt.Sscan(s, &n); return }
	if len(os.Args) > 1 && os.Getpid() != 1 {
		switch os.Args[1] {
		case "idles":
			for range 3 {
				go func() {
					runtime.LockOSThread()
					for {
						nap(1000)
					}
				}()
			}
			for {
				nap(1000)
			}
		case "holds":
			pid, o := num(os.Args[2]), uintptr(0)
			names[pid] = "child"
			if os.Args[3] == "kill" {
				o = oKill
			}
			say("seize", pt(seize, pid, 0, o))
		case "keeps":
			pid := num(os.Args[2])
			names[pid] = "child"
			must(pt(seize, pid, 0, 0))
			sleep(3000)
			say("the tracer hears", w(pid))
		case "user":
			say("init", pt(attach, 1, 0, 0), pt(seize, 1, 0, 0))
			_, err := os.Open("/proc/1/mem")
			say("its memory", err)
			iov, v := [2]uintptr{}, uint64(0)
			iov[0], iov[1] = uintptr(unsafe.Pointer(&v)), 8
			say(res(raw(sysVMRead, 1, uintptr(unsafe.Pointer(&iov)), 1, uintptr(unsafe.Pointer(&iov)), 1, 0)))
		case "suid":
			path, arg := append([]byte("/t/suid"), 0), append([]byte("ids"), 0)
			env := append([]byte("GODEBUG=asyncpreemptoff=1"), 0)
			argv := [3]uintptr{uintptr(unsafe.Pointer(&path[0])), uintptr(unsafe.Pointer(&arg[0]))}
			envp := [2]uintptr{uintptr(unsafe.Pointer(&env[0]))}
			run := func() int {
				raw(syscall.SYS_EXECVE, uintptr(unsafe.Pointer(&path[0])), uintptr(unsafe.Pointer(&argv)), uintptr(unsafe.Pointer(&envp)))
				return 1
			}
			if os.Args[2] == "alone" {
				say(w(fork(run)))
				return
			}
			pid := traced(oExec, run)
			must(pt(cont, pid, 0, 0))
			for {
				s, _, ws := wait(pid, all)
				if ws&0xff != 0x7f {
					say(s)
					return
				}
				sig := ws >> 8
				if sig > 64 {
					sig = 0
				}
				must(pt(cont, pid, 0, uintptr(sig)))
			}
		case "ids":
			say("ids", os.Getuid(), os.Geteuid())
		}
		return
	}
	for _, m := range [][3]string{{"proc", "/proc", "proc"}, {"devtmpfs", "/dev", "devtmpfs"}} {
		os.MkdirAll(m[1], 0755)
		syscall.Mount(m[0], m[1], m[2], 0, "")
	}
	say("== START")
	for _, p := range []struct {
		n string
		f func()
	}{{"who", who}, {"memory", memory}, {"steps", steps}, {"calls", calls}, {"signals", signals}, {"events", events}, {"threads", threads},
		{"seizing", seizing}, {"letgo", letgo}, {"waits", waits}, {"ends", ends}, {"filters", filters}} {
		if len(os.Args) > 1 && !strings.Contains(strings.Join(os.Args[1:], " "), p.n) {
			continue
		}
		say("---", p.n)
		p.f()
	}
	say("== END")
	syscall.Sync()
	syscall.Reboot(syscall.LINUX_REBOOT_CMD_POWER_OFF)
}
