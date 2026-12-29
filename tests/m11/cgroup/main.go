// Control groups v2 (M11): what a program meets that makes groups, moves
// processes, sets limits and watches events. PID 1; the same program runs on
// Linux 6.12 (scripts/m11.py). Numbers that depend on the machine are shown
// as whether they lie where they must.
package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const G = "/g/"

func say(a ...any) { fmt.Println(a...) }

func errText(e error) string {
	var n syscall.Errno
	if errors.As(e, &n) {
		return fmt.Sprint("errno ", int(n))
	}
	if e != nil {
		return e.Error()
	}
	return "ok"
}

func errText0(n syscall.Errno) string { return fmt.Sprint("errno ", int(n)) }

func read(f string) string {
	b, e := os.ReadFile(G + f)
	if e != nil {
		return errText(e)
	}
	s := strings.TrimSpace(string(b))
	if strings.HasSuffix(f, "cgroup.stat") { // (Linux has numbers for each controller as well)
		s, _, _ = strings.Cut(s, "\n")
	}
	return strings.ReplaceAll(s, "\n", " | ")
}

func write(f, s string) string {
	fd, e := syscall.Open(G+f, syscall.O_WRONLY, 0)
	if e != nil {
		return "open: " + errText(e)
	}
	defer syscall.Close(fd)
	n, e := syscall.Write(fd, []byte(s))
	if e == nil && n != len(s) {
		return fmt.Sprint("wrote ", n)
	}
	return errText(e)
}

func mk(d string) string { return errText(syscall.Mkdir(G+d, 0755)) }
func rm(d string) string { return errText(syscall.Rmdir(G + d)) }

// set writes and shows what is there then.
func set(f string, vals ...string) {
	for _, v := range vals {
		w := write(f, v)
		say(f, strconv.Quote(v), w, "->", read(f))
	}
}

func child(cg string, args ...string) *exec.Cmd {
	c := exec.Command("/proc/self/exe", args...)
	c.Stdout, c.Stderr = os.Stdout, os.Stderr
	if cg != "" {
		fd, e := syscall.Open(G+cg, syscall.O_RDONLY|syscall.O_DIRECTORY, 0)
		if e != nil {
			say("BROKEN open", cg, e)
		}
		defer syscall.Close(fd)
		c.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: fd}
	}
	if e := c.Start(); e != nil {
		say("start in", cg, errText(e))
		return nil
	}
	return c
}

func end(c *exec.Cmd) string {
	if c == nil {
		return "none"
	}
	c.Wait()
	ws := c.ProcessState.Sys().(syscall.WaitStatus)
	if ws.Signaled() {
		return fmt.Sprint("signal ", int(ws.Signal()))
	}
	return fmt.Sprint("exit ", ws.ExitStatus())
}

func kill(c *exec.Cmd) { c.Process.Kill(); c.Wait() }

func num(f string) int {
	n, _ := strconv.Atoi(strings.Fields(read(f) + " 0")[0])
	return n
}

// field is a value of a file with "name value" lines.
func field(f, name string) int {
	for _, l := range strings.Split(read(f), " | ") {
		if n, v, _ := strings.Cut(l, " "); n == name {
			i, _ := strconv.Atoi(v)
			return i
		}
	}
	return -1
}

func until(f func() bool) bool {
	for i := 0; i < 300; i++ {
		if f() {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

type pollFd struct {
	fd      int32
	ev, rev int16
}

func poll(fd int, ms int) string {
	p := pollFd{int32(fd), 0x2 | 1, 0}
	ts := syscall.NsecToTimespec(int64(ms) * 1e6)
	n, _, e := syscall.Syscall6(syscall.SYS_PPOLL, uintptr(unsafe.Pointer(&p)), 1, uintptr(unsafe.Pointer(&ts)), 0, 0, 0)
	if e != 0 {
		return e.Error()
	}
	return fmt.Sprintf("%d %#x", n, p.rev)
}

// known are the files whose presence is compared.
func files(d string) {
	es, e := os.ReadDir(G + d)
	if e != nil {
		say("files", d, errText(e))
		return
	}
	var l []string
	for _, x := range es {
		n := x.Name()
		if x.IsDir() || strings.HasPrefix(n, "cgroup.") && n != "cgroup.pressure" || strings.HasPrefix(n, "pids.") ||
			strings.HasPrefix(n, "cpu.") && n != "cpu.pressure" && !strings.Contains(n, "burst") && !strings.Contains(n, "uclamp") ||
			d != "" && strings.HasPrefix(n, "memory.") && !strings.Contains(n, "swap") && !strings.Contains(n, "numa") && n != "memory.pressure" {
			i, _ := x.Info()
			l = append(l, fmt.Sprintf("%s:%o", n, i.Mode().Perm()))
		}
	}
	sort.Strings(l)
	say("files", strconv.Quote(d), strings.Join(l, " "))
}

var steps = []struct {
	name string
	f    func()
}{
	{"mount", func() {
		os.MkdirAll(G, 0755)
		say(errText(syscall.Mount("cgroup2", "/g", "cgroup2", 0, "nonsense")))
		say(errText(syscall.Mount("cgroup2", "/g", "cgroup2", syscall.MS_NOSUID|syscall.MS_NODEV|syscall.MS_NOEXEC, "nsdelegate,memory_recursiveprot")))
		b, _ := os.ReadFile("/proc/self/mountinfo")
		for _, l := range strings.Split(string(b), "\n") {
			if f := strings.Fields(l); len(f) > 6 && f[4] == "/g" {
				say(f[3:])
			}
		}
		var st syscall.Statfs_t
		syscall.Statfs("/g", &st)
		say(fmt.Sprintf("%x %d %d %d", st.Type, st.Bsize, st.Blocks, st.Namelen))
		files("")
		b, _ = os.ReadFile("/proc/self/cgroup")
		say(string(b))
		for _, c := range strings.Fields(read("cgroup.controllers")) {
			if c == "cpu" || c == "memory" || c == "pids" {
				say("controller", c)
			}
		}
		say(read("cgroup.subtree_control"), read("cgroup.stat"))
		say(errText(syscall.Access("/sys/fs/cgroup", 0)))
	}},
	{"tree", func() {
		say(mk("a"), mk("a"), mk("a/b"), mk("x\ny"), mk("a/cgroup.procs"))
		files("a")
		say(rm("a"), rm("a/b"), rm("a/b"), rm("a/cgroup.procs"))
		say(errText(syscall.Unlink(G+"a/cgroup.procs")), errText(syscall.Symlink("q", G+"a/l")), errText(syscall.Rename(G+"a", G+"z")), errText(syscall.Mknod(G+"a/f", syscall.S_IFREG|0644, 0)))
		_, e := syscall.Open(G+"a/new", syscall.O_CREAT|syscall.O_WRONLY, 0644)
		say(errText(e))
		_, e = syscall.Open(G+"a/cgroup.controllers", syscall.O_WRONLY, 0)
		say(errText(e), write("a/cgroup.events", "1"), read("a/cgroup.kill"))
		say(read("a/cgroup.type"), "/", read("a/cgroup.events"), "/", read("a/cgroup.stat"), "/", read("a/cgroup.procs"))
		say(errText(os.Chown(G+"a", 5, 6)), errText(os.Chmod(G+"a", 0700)))
		var st syscall.Stat_t
		syscall.Stat(G+"a", &st)
		say(st.Uid, st.Gid, fmt.Sprintf("%o", st.Mode), st.Nlink)
		set("a/cgroup.max.depth", "1", "0", "-1", "x", "max", "99999999999")
		set("a/cgroup.max.descendants", "2")
		write("a/cgroup.max.depth", "1")
		say(mk("a/1"), mk("a/1/2"), mk("a/3"), mk("a/4"), read("a/cgroup.stat"))
		say(rm("a/1"), rm("a/3"), rm("a"))
	}},
	{"controllers", func() {
		mk("a")
		mk("a/b")
		set("a/cgroup.subtree_control", "+cpu", "cpu", "+nonsense", "")
		set("cgroup.subtree_control", "+cpu +memory +pids")
		say(read("a/cgroup.controllers"))
		files("a")
		files("a/b")
		set("a/cgroup.subtree_control", "+pids", "+pids -pids", "+memory", "-cpu")
		files("a/b")
		say(write("cgroup.subtree_control", "-pids"), write("cgroup.subtree_control", "-cpu"), read("cgroup.subtree_control"))
		files("a")
		say(write("cgroup.subtree_control", "+cpu +pids"), rm("a/b"), rm("a"))
	}},
	{"moving", func() {
		mk("a")
		mk("a/b")
		c := child("", "sleep")
		p := strconv.Itoa(c.Process.Pid)
		say(write("a/cgroup.procs", "x"), write("a/cgroup.procs", "-3"), write("a/cgroup.procs", "99999"), write("a/cgroup.procs", p+" "+p))
		say(write("a/cgroup.procs", p), read("a/cgroup.procs") == p, read("a/cgroup.events"), "|", read("a/b/cgroup.events"))
		b, _ := os.ReadFile("/proc/" + p + "/cgroup")
		say(string(b))
		say(rm("a/b"), rm("a"), mk("a/b"))
		say(write("a/cgroup.subtree_control", "+memory"), write("a/cgroup.subtree_control", "+pids"), read("a/cgroup.type"), "|", read("a/b/cgroup.type"))
		say(write("a/b/cgroup.procs", p), read("a/b/cgroup.procs") == p, read("a/b/cgroup.procs") == "errno 95")
		say(write("a/cgroup.subtree_control", "-pids"), read("a/cgroup.type"), read("a/b/cgroup.type"), write("a/b/cgroup.procs", p))
		say(read("a/cgroup.events"), "|", read("a/b/cgroup.events"), "|", read("a/cgroup.procs"))
		say(write("a/cgroup.subtree_control", "+memory"), write("a/cgroup.procs", p), write("a/cgroup.threads", p), write("a/b/cgroup.threads", p))
		say(until(func() bool { return strings.Contains(read("a/b/cgroup.threads"), " | ") }))
		kill(c)
		say(until(func() bool { return read("a/cgroup.events") == "populated 0 | frozen 0" }), rm("a/b"))
		fd, _ := syscall.Open(G+"a/cgroup.events", syscall.O_RDONLY, 0)
		say(rm("a"))
		var x [9]byte
		_, e := syscall.Read(fd, x[:])
		say(errText(e))
		syscall.Close(fd)
	}},
	{"clone into", func() {
		mk("a")
		c := child("a", "sleep")
		b, _ := os.ReadFile(fmt.Sprintf("/proc/%d/cgroup", c.Process.Pid))
		say(string(b), read("a/cgroup.events"))
		fd, _ := syscall.Open(G+"a/cgroup.events", syscall.O_RDONLY, 0)
		var x [64]byte
		n, _ := syscall.Read(fd, x[:])
		say(n, poll(fd, 0))
		go func() { time.Sleep(50 * time.Millisecond); kill(c) }()
		p := ""
		until(func() bool { p = poll(fd, 0); return p != "1 0x1" })
		say(p)
		syscall.Seek(fd, 0, 0)
		n, _ = syscall.Read(fd, x[:])
		say(string(x[:n]), poll(fd, 0))
		syscall.Close(fd)
		say(rm("a"))
	}},
	{"kill", func() {
		mk("a")
		mk("a/b")
		c, d := child("a", "sleep"), child("a/b", "sleep")
		say(write("a/cgroup.kill", "0"), write("a/cgroup.kill", "2"), write("a/cgroup.kill", "x"), write("a/cgroup.kill", "1"))
		say(end(c), end(d), rm("a/b"), rm("a"))
	}},
	{"freeze", func() {
		mk("a")
		mk("a/b")
		say(write("a/cgroup.freeze", "2"), write("a/cgroup.freeze", "1"), read("a/cgroup.freeze"), read("a/b/cgroup.freeze"), until(func() bool { return field("a/b/cgroup.events", "frozen") == 1 }))
		say(write("a/cgroup.freeze", "0"), read("a/b/cgroup.events"))
		c := child("a/b", "count")
		moves := func() bool {
			x := field("a/cpu.stat", "usage_usec")
			time.Sleep(200 * time.Millisecond)
			return field("a/cpu.stat", "usage_usec")-x > 20000
		}
		say(moves(), write("a/cgroup.freeze", "1"), until(func() bool { return read("a/cgroup.events") == "populated 1 | frozen 1" }), read("a/b/cgroup.events"))
		say(moves())
		c.Process.Signal(syscall.SIGTERM)
		time.Sleep(50 * time.Millisecond)
		say(syscall.Kill(c.Process.Pid, 0) == nil, write("a/cgroup.freeze", "0"), end(c))
		s := child("a/b", "sleep")
		time.Sleep(50 * time.Millisecond)
		write("a/b/cgroup.freeze", "1")
		say(until(func() bool {
			return field("a/cgroup.events", "frozen") == 0 && field("a/b/cgroup.events", "frozen") == 1
		}))
		say(write("cgroup.procs", strconv.Itoa(s.Process.Pid)), read("a/b/cgroup.events"))
		say(write("a/b/cgroup.procs", strconv.Itoa(s.Process.Pid)), until(func() bool { return field("a/b/cgroup.events", "frozen") == 1 }))
		s.Process.Kill()
		say(end(s), read("a/b/cgroup.events"), rm("a/b"), rm("a"))
	}},
	{"pids", func() {
		mk("a")
		mk("a/b")
		write("a/cgroup.subtree_control", "+pids")
		set("a/pids.max", "0", "-1", "x", "5000000", "max", "3")
		say(read("a/pids.current"), read("a/pids.peak"), read("a/pids.events"))
		write("a/pids.max", "max")
		c := child("a/b", "forks")
		say(end(c), read("a/pids.events"), "|", read("a/b/pids.events"), "|", read("a/pids.events.local"), "|", read("a/b/pids.events.local"), "|", until(func() bool { return num("a/pids.current") == 0 }))
		write("a/pids.max", "0")
		child("a/b", "sleep")
		say(read("a/pids.events"), "|", read("a/b/pids.events.local"))
		write("a/pids.max", "max")
		say(rm("a/b"), rm("a"))
	}},
	{"cpu", func() {
		mk("a")
		set("a/cpu.max", "max", "50000", "1000 1000", "999 1000", "50000 2000000", "x", "", "max 50000", "20000 100000")
		set("a/cpu.weight", "1", "10000", "0", "10001", "x", "100")
		set("a/cpu.weight.nice", "5", "-20", "19", "20", "0")
		set("a/cpu.idle", "1", "2")
		say(read("a/cpu.weight"), write("a/cpu.weight", "50"), write("a/cpu.idle", "0"), read("a/cpu.weight"))
		c := child("a", "count")
		time.Sleep(200 * time.Millisecond)
		x, p, t := field("a/cpu.stat", "usage_usec"), field("a/cpu.stat", "nr_periods"), field("a/cpu.stat", "nr_throttled")
		time.Sleep(2 * time.Second)
		u := field("a/cpu.stat", "usage_usec") - x
		p, t = field("a/cpu.stat", "nr_periods")-p, field("a/cpu.stat", "nr_throttled")-t
		in := func(v, lo, hi int) string {
			if v < lo || v > hi {
				return fmt.Sprintf("%d is not in %d..%d", v, lo, hi)
			}
			return "as it must"
		}
		say("a fifth of a CPU:", in(u, 340000, 470000), "periods", in(p, 17, 23), "throttled", in(t, 15, 23), field("a/cpu.stat", "throttled_usec") > 1000000)
		kill(c)
		write("a/cpu.max", "max 100000")
		// Two groups, one CPU, weights 1 : 3; the one with less has more threads.
		mk("b")
		write("a/cpu.weight", "100")
		write("b/cpu.weight", "300")
		one := child("a", "count", "0")
		one2 := child("a", "count", "0")
		two := child("b", "count", "0")
		time.Sleep(200 * time.Millisecond)
		// (of the threads that are held to CPU 0: Go has others)
		used := func(cs ...*exec.Cmd) (n int) {
			for _, c := range cs {
				b, _ := os.ReadFile(fmt.Sprintf("/proc/%d/task/%d/stat", c.Process.Pid, c.Process.Pid))
				f := strings.Fields(string(b))
				u, _ := strconv.Atoi(f[13])
				s, _ := strconv.Atoi(f[14])
				n += u + s
			}
			return n
		}
		x, y := used(one, one2), used(two)
		time.Sleep(3 * time.Second)
		x, y = used(one, one2)-x, used(two)-y
		fmt.Println("[linux] shares", x, y)
		say("a quarter:", in(x*1000/max(x+y, 1), 215, 290))
		for _, c := range []*exec.Cmd{one, one2, two} {
			kill(c)
		}
		say(rm("a"), rm("b"))
	}},
	{"memory", func() {
		mk("a")
		mk("a/b")
		write("a/cgroup.subtree_control", "+memory")
		set("a/memory.max", "100M", "0x100000", "1g", "5000", "-1", "x", "10k ", "max", "64M")
		set("a/memory.high", "20000000", "max")
		set("a/memory.low", "4096", "max", "0")
		set("a/memory.min", "8k", "0")
		set("a/memory.oom.group", "1", "2", "0")
		say(field("a/memory.events", "oom_kill"), "|", read("a/b/memory.events.local"))
		c := child("a/b", "memory", "32")
		until(func() bool { return num("a/b/memory.current") > 32<<20 })
		below := num("a/b/memory.current")
		say(num("a/memory.current") >= below, below < 48<<20, until(func() bool { return field("a/b/memory.stat", "anon") >= 32<<20 }))
		c.Process.Kill()
		say(end(c), until(func() bool { return num("a/b/memory.current") < 4<<20 }), num("a/memory.peak") > 32<<20)
		c = child("a/b", "memory", "128")
		say(end(c), field("a/memory.events", "oom_kill"), field("a/b/memory.events", "oom_kill"), field("a/memory.events.local", "oom_kill"), field("a/b/memory.events.local", "oom_kill"),
			field("a/memory.events", "oom") > 0, field("a/memory.events.local", "max") > 0, field("a/b/memory.events", "oom"), field("a/memory.events", "oom_group_kill"))
		// The largest goes, the other stays.
		small, big := child("a/b", "memory", "16"), (*exec.Cmd)(nil)
		until(func() bool { return num("a/b/memory.current") > 16<<20 })
		big = child("a/b", "memory", "80")
		say(end(big), syscall.Kill(small.Process.Pid, 0) == nil)
		write("a/b/memory.oom.group", "1")
		big = child("a/b", "memory", "80")
		say(end(big), end(small), field("a/b/memory.events", "oom_group_kill"))
		// Lowered below what is there.
		small = child("a/b", "memory", "32")
		until(func() bool { return num("a/b/memory.current") > 32<<20 })
		time.Sleep(100 * time.Millisecond)
		say(write("a/b/memory.max", "8M"), end(small))
		write("a/b/memory.max", "max")
		// memory.high slows, and does not kill.
		write("a/b/memory.high", "16M")
		big = child("a/b", "memory", "24")
		say(until(func() bool { return field("a/b/memory.events", "high") > 0 }), field("a/b/memory.events", "oom_kill") >= 6) // (6 on Linux if the chosen one's memory was gone before its group's turn, else 7)
		big.Process.Kill()
		say(end(big))
		write("a/b/memory.high", "max")
		// Files of tmpfs count, and stay with the group when the process is gone.
		os.MkdirAll("/t", 0755)
		syscall.Mount("t", "/t", "tmpfs", 0, "")
		say(end(child("a/b", "file", "20")))
		say(num("a/b/memory.current") >= 20<<20, field("a/b/memory.stat", "shmem"))
		os.Remove("/t/file")
		say(until(func() bool { return num("a/b/memory.current") < 6<<20 }), field("a/b/memory.stat", "shmem"))
		// The peak from now on, for one open file only.
		pf, _ := os.OpenFile(G+"a/b/memory.peak", os.O_RDWR, 0)
		qf, _ := os.OpenFile(G+"a/b/memory.peak", os.O_RDWR, 0)
		peak := func(f *os.File) int {
			var b [32]byte
			n, e := f.ReadAt(b[:], 0)
			if n == 0 {
				say("BROKEN peak", e)
			}
			v, _ := strconv.Atoi(strings.TrimSpace(string(b[:n])))
			return v >> 20
		}
		_, e := pf.Write([]byte("x\n"))
		say(errText(e), peak(pf) < 8, peak(qf) > 60, num("a/b/memory.peak")>>20 > 60)
		c = child("a/b", "memory", "24")
		until(func() bool { return num("a/b/memory.current") > 24<<20 })
		kill(c)
		until(func() bool { return num("a/b/memory.current") < 8<<20 })
		say(peak(pf) >= 24, peak(pf) < 40)
		_, e = qf.Write([]byte("x")) // (Linux forgets pf's peak here, against its own documentation)
		say(errText(e), peak(qf) < 8)
		pf.Close()
		qf.Close()
		// Shared memory.
		c = child("a/b", "shared", "20")
		say(until(func() bool { return field("a/b/memory.stat", "shmem") >= 20<<20 }))
		c.Process.Kill()
		say(end(c), until(func() bool { return field("a/b/memory.stat", "shmem") == 0 }))
		say(rm("a/b"), rm("a"))
	}},
	{"namespace", func() {
		mk("a")
		mk("a/b")
		mk("c")
		c := child("a", "ns")
		say(end(c))
		say(read("a/b/cgroup.procs"), rm("a/b"), rm("a"), rm("c"))
	}},
	{"not root", func() {
		mk("a")
		mk("a/b")
		mk("c")
		for _, f := range []string{"a", "a/cgroup.procs", "a/cgroup.subtree_control", "a/cgroup.threads"} {
			os.Chown(G+f, 1000, 1000)
		}
		c := child("a", "user")
		say(end(c))
		say(rm("a/mine"), rm("a/b"), rm("a"), rm("c"))
	}},
}

func hold() {
	for {
		time.Sleep(time.Hour)
	}
}

func work(a []string) {
	arg := 0
	if len(a) > 1 {
		arg, _ = strconv.Atoi(a[1])
	}
	switch a[0] {
	case "sleep":
		hold()
	case "count":
		if len(a) > 1 { // on this CPU only
			runtime.LockOSThread()
			m := uint64(1) << arg
			syscall.RawSyscall(syscall.SYS_SCHED_SETAFFINITY, 0, 8, uintptr(unsafe.Pointer(&m)))
		}
		for i := uint64(0); ; i++ {
			_ = i
		}
	case "forks":
		// Without the Go runtime's own threads: only system calls until the
		// limit is off again.
		fd, _ := syscall.Open(G+"a/pids.max", syscall.O_WRONLY, 0)
		time.Sleep(50 * time.Millisecond)
		n := num("a/pids.current")
		low, high := []byte(strconv.Itoa(n+2)), []byte("max")
		var r [3]uintptr
		var e [3]syscall.Errno
		syscall.RawSyscall(syscall.SYS_WRITE, uintptr(fd), uintptr(unsafe.Pointer(&low[0])), uintptr(len(low)))
		for i := range r {
			r[i], _, e[i] = syscall.RawSyscall6(syscall.SYS_CLONE, uintptr(syscall.SIGCHLD), 0, 0, 0, 0, 0)
			if r[i] == 0 && e[i] == 0 {
				for {
					ts := syscall.Timespec{Sec: 100}
					syscall.RawSyscall(syscall.SYS_NANOSLEEP, uintptr(unsafe.Pointer(&ts)), 0, 0)
				}
			}
		}
		syscall.RawSyscall(syscall.SYS_WRITE, uintptr(fd), uintptr(unsafe.Pointer(&high[0])), 3)
		say("forks", errText0(e[0]), errText0(e[1]), errText0(e[2]), num("a/pids.current")-n, num("a/b/pids.peak")-n)
		for i, p := range r {
			if e[i] == 0 {
				syscall.Kill(int(p), 9)
				syscall.Wait4(int(p), nil, 0, nil)
			}
		}
	case "memory":
		b, e := syscall.Mmap(-1, 0, arg<<20, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_PRIVATE|syscall.MAP_ANON)
		if e != nil {
			say("BROKEN mmap", e)
		}
		for i := 0; i < len(b); i += 4096 {
			b[i] = 1
		}
		hold()
	case "shared":
		b, _ := syscall.Mmap(-1, 0, arg<<20, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED|syscall.MAP_ANON)
		for i := 0; i < len(b); i += 4096 {
			b[i] = 1
		}
		hold()
	case "file":
		f, _ := os.Create("/t/file")
		b := make([]byte, 1<<20)
		for i := 0; i < arg; i++ {
			f.Write(b)
		}
		f.Close()
	case "ns":
		runtime.LockOSThread()
		cat := func(f string) string { b, e := os.ReadFile(f); return strings.TrimSpace(string(b)) + errText(e) }
		say(errText(syscall.Unshare(0x02000000)))
		say(cat("/proc/thread-self/cgroup"), cat("/proc/1/cgroup"))
		say(errText(syscall.Unshare(syscall.CLONE_NEWNS)), errText(syscall.Mount("", "/", "", syscall.MS_REC|syscall.MS_PRIVATE, "")))
		os.MkdirAll("/h", 0755)
		say(errText(syscall.Mount("c", "/h", "cgroup2", 0, "")))
		b, _ := os.ReadFile("/proc/thread-self/mountinfo")
		for _, l := range strings.Split(string(b), "\n") {
			if f := strings.Fields(l); len(f) > 6 && (f[4] == "/g" || f[4] == "/h") {
				say(f[3:5])
			}
		}
		d, _ := os.ReadDir("/h")
		for _, x := range d {
			if x.IsDir() {
				say("dir", x.Name())
			}
		}
		me := strconv.Itoa(os.Getpid())
		say(write("c/cgroup.procs", me), write("a/b/cgroup.procs", me), write("a/cgroup.procs", me))
		say(cat("/proc/self/cgroup"), read("a/b/cgroup.procs") == me)
	case "user":
		syscall.Setgid(1000)
		syscall.Setuid(1000)
		me := strconv.Itoa(os.Getpid())
		say(mk("c/x"), mk("a/mine"), rm("a/b"), write("c/cgroup.procs", me), write("a/mine/cgroup.procs", me), write("cgroup.procs", me))
		say(write("a/cgroup.freeze", "1"), write("a/mine/cgroup.freeze", "0"), write("a/cgroup.max.depth", "1"), write("a/mine/cgroup.max.depth", "3"))
		var st syscall.Stat_t
		syscall.Stat(G+"a/mine/cgroup.procs", &st)
		say(st.Uid, st.Gid)
	}
	os.Exit(0)
}

func main() {
	if os.Getpid() != 1 {
		work(os.Args[1:])
	}
	for _, m := range [][3]string{{"proc", "/proc", "proc"}, {"sysfs", "/sys", "sysfs"}, {"devtmpfs", "/dev", "devtmpfs"}} {
		os.MkdirAll(m[1], 0755)
		syscall.Mount(m[0], m[1], m[2], 0, "")
	}
	say("== START")
	for _, s := range steps {
		if only := os.Args[1:]; s.name != "mount" && len(only) > 0 && !slices.Contains(only, strings.ReplaceAll(s.name, " ", "-")) {
			continue
		}
		say("-- " + s.name)
		s.f()
	}
	say("== END")
	syscall.Sync()
	syscall.Reboot(syscall.LINUX_REBOOT_CMD_POWER_OFF)
}
