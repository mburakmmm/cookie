// Command ns says what namespaces do. scripts/m11.py runs it as init on
// Cookie and on Linux, and compares.
package main

import (
	"fmt"
	"net"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const (
	newTime, newNS, newCgroup, newUTS = 0x80, 0x20000, 0x2000000, 0x4000000
	newIPC, newUser, newPID, newNet   = 0x8000000, 0x10000000, 0x20000000, 0x40000000

	unbindable, private, slave, shared = 1 << 17, 1 << 18, 1 << 19, 1 << 20
	bind, move, rec, remount, detach   = 4096, 8192, 16384, 32, 2
)

const self = "/me"

func no(err error) int {
	if err == nil {
		return 0
	}
	for {
		u, ok := err.(interface{ Unwrap() error })
		if !ok {
			break
		}
		err = u.Unwrap()
	}
	if e, ok := err.(syscall.Errno); ok {
		return int(e)
	}
	return -1
}

func say(what string, v ...any) { fmt.Println(append([]any{"  " + what + ":"}, v...)...) }

func cat(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return fmt.Sprint("E", no(err))
	}
	return strings.TrimRight(string(b), "\n")
}

func put(p, s string) int { return no(os.WriteFile(p, []byte(s), 0644)) }

// ---- a list of system calls, done by a forked child with one thread ----

type op struct {
	nr   uintptr
	a    [6]uintptr
	name string
	sub  []op // for clone: what the child does
	at   int
}

const refBit = 1 << 61

var results []int64

func sys(name string, nr uintptr, a ...any) op {
	o := op{nr: nr, name: name}
	for i, v := range a {
		switch v := v.(type) {
		case int:
			o.a[i] = uintptr(v)
		case uintptr:
			o.a[i] = v
		case string:
			p, _ := syscall.BytePtrFromString(v)
			keep = append(keep, p)
			o.a[i] = uintptr(unsafe.Pointer(p))
		}
	}
	return o
}

var keep []any

func fork(name string, flags int, sub ...op) op {
	return op{nr: syscall.SYS_CLONE, a: [6]uintptr{uintptr(flags) | 17}, name: name, sub: sub}
}

func number(ops []op, n int) int {
	for i := range ops {
		ops[i].at = n
		if n++; ops[i].nr == syscall.SYS_CLONE {
			n = number(ops[i].sub, n) + 1 // (its exit)
		}
	}
	return n
}

// link: a string "$name" as an argument is the result of that call.
func link(all, ops []op) {
	var find func(ops []op, name string) int
	find = func(ops []op, name string) int {
		for _, o := range ops {
			if o.name == name {
				return o.at
			}
			if n := find(o.sub, name); n >= 0 {
				return n
			}
		}
		return -1
	}
	for i := range ops {
		for j, a := range ops[i].a {
			if a == 0 {
				continue
			}
			for _, p := range keep {
				if b, ok := p.(*byte); ok && uintptr(unsafe.Pointer(b)) == a && *b == '$' {
					s := unsafe.Slice(b, 64)
					e := slices.Index(s, 0)
					ops[i].a[j] = refBit | uintptr(find(all, string(s[1:e])))
				}
			}
		}
		link(all, ops[i].sub)
	}
}

// flat is the list as play takes it: a clone, what its child does, an exit.
type raw struct {
	nr, skip uintptr
	a        [6]uintptr
}

func flat(ops []op, out []raw) []raw {
	for _, o := range ops {
		i := len(out)
		out = append(out, raw{nr: o.nr, a: o.a})
		if o.nr == syscall.SYS_CLONE {
			out = append(flat(o.sub, out), raw{nr: syscall.SYS_EXIT_GROUP})
			out[i].skip = uintptr(len(out))
		}
	}
	return out
}

// play must not be split: a forked child whose parent had just been asked to
// give up its thread would wait for the scheduler for ever.
//
//go:nosplit
//go:norace
func play(l *raw, n uintptr, res *int64) {
	for i := uintptr(0); i < n; {
		o := (*raw)(unsafe.Add(unsafe.Pointer(l), i*unsafe.Sizeof(raw{})))
		a := o.a
		for j := range a {
			if a[j]&refBit != 0 && a[j]>>62 == 0 {
				a[j] = uintptr(*(*int64)(unsafe.Add(unsafe.Pointer(res), (a[j]&^refBit)*8)))
			}
		}
		r, _, e := syscall.RawSyscall6(o.nr, a[0], a[1], a[2], a[3], a[4], a[5])
		at := (*int64)(unsafe.Add(unsafe.Pointer(res), i*8))
		if i++; o.nr == syscall.SYS_CLONE {
			if e == 0 && r == 0 {
				continue
			}
			i = o.skip
		}
		if *at = int64(r); e != 0 {
			*at = -int64(e)
		}
	}
}

func names(ops []op, show string) (out []string) {
	for _, o := range ops {
		if o.name != "" && o.name[0] != '.' {
			r := results[o.at]
			switch {
			case r > 0 && (o.nr == syscall.SYS_CLONE || o.nr == syscall.SYS_WAIT4):
				r = 1 // some number
			case r > 2 && slices.Contains([]uintptr{syscall.SYS_GETPID, syscall.SYS_GETPPID, syscall.SYS_GETPGID, syscall.SYS_GETSID}, o.nr):
				r = 999
			}
			out = append(out, fmt.Sprint(o.name, "=", r))
		}
		out = append(out, names(o.sub, show)...)
	}
	return
}

// do has a new child do them, and says what each named one gave.
func do(what string, ops ...op) {
	ops = []op{fork(".all", 0, ops...)}
	n := number(ops, 0)
	clear(results[:n])
	link(ops, ops)
	remember(ops)
	l := flat(ops, nil)
	play(&l[0], uintptr(len(l)), &results[0])
	var ws syscall.WaitStatus
	syscall.Wait4(int(results[0]), &ws, 0, nil)
	s := ""
	if ws != 0 {
		s = fmt.Sprintf(" status=%x", uint32(ws))
	}
	fmt.Println("  "+what+":", strings.Join(names(ops, what), " ")+s)
	runtime.KeepAlive(keep)
	keep = nil
}

func words(a ...string) uintptr {
	p, _ := syscall.SlicePtrFromStrings(a)
	keep = append(keep, p)
	return uintptr(unsafe.Pointer(&p[0]))
}

func mnt(name, src, dst, fs string, flags int, data string) op {
	return sys(name, syscall.SYS_MOUNT, src, dst, fs, flags, data)
}
func unshare(name string, flags int) op { return sys(name, syscall.SYS_UNSHARE, flags) }
func umount(name, p string, f int) op   { return sys(name, syscall.SYS_UMOUNT2, p, f) }
func chdir(p string) op                 { return sys("", syscall.SYS_CHDIR, p) }
func open(name, p string, f int) op     { return sys(name, syscall.SYS_OPENAT, -100, p, f, 0644) }
func mkdir(p string) op                 { return sys("", syscall.SYS_MKDIRAT, -100, p, 0755) }
func write(name, fd, s string) op       { return sys(name, syscall.SYS_WRITE, fd, s, len(s)) }
func wait(name, pid string) op          { return waitOp(name, pid) }
func waitOp(name, pid string) op {
	if pid == "-1x" {
		return sys(name, syscall.SYS_WAIT4, -1, 0, 0, 0)
	}
	return sys(name, syscall.SYS_WAIT4, pid, 0, 0, 0)
}
func setns(name, fd string, f int) op { return sys(name, sysSetns, fd, f) }
func setuid(id int) op                { return sys("", syscall.SYS_SETRESUID, id, id, id) }
func setgid(id int) op                { return sys("", syscall.SYS_SETRESGID, id, id, id) }
func become(w ...string) op {
	return sys("exec", syscall.SYS_EXECVE, self, words(append([]string{self}, w...)...), words("GOGC=off"))
}

// dfl gives a signal its default action: Go's runtime handles most.
func dfl(sig int) op {
	z := &[4]uint64{}
	keep = append(keep, z)
	return sys("", syscall.SYS_RT_SIGACTION, sig, uintptr(unsafe.Pointer(z)), 0, 8)
}
func nap(ms int) op {
	ts := &[2]int64{0, int64(ms) * 1e6}
	keep = append(keep, ts)
	return sys("", syscall.SYS_NANOSLEEP, uintptr(unsafe.Pointer(ts)), 0)
}

// ---- texts ----

// mounts is /proc/self/mountinfo without its numbers: every mount by its
// place in the list.
func mounts() {
	at := map[string]string{}
	for i, l := range strings.Split(cat("/proc/self/mountinfo"), "\n") {
		f := strings.Fields(l)
		if len(f) < 10 {
			say("mountinfo", l)
			return
		}
		at[f[0]] = strconv.Itoa(i)
		p := at[f[1]]
		sb := slices.Index(f, "-")
		if f[4] == "/" {
			p = "?"
		}
		fmt.Println("   ", i, p, f[3], f[4], f[5], strings.Join(f[6:sb], ","), f[sb+1], f[sb+2])
	}
}

func hello(w ...string) {
	for _, x := range w {
		switch x {
		case "mounts":
			mounts()
		case "ids":
			say("ids", os.Getuid(), os.Geteuid(), os.Getgid(), os.Getegid())
			for _, l := range strings.Split(cat("/proc/self/status"), "\n") {
				k, v, _ := strings.Cut(l, ":")
				if slices.Contains([]string{"Uid", "Gid", "Groups", "CapInh", "CapPrm", "CapEff", "CapBnd"}, k) {
					fmt.Print(" ", k, "=", strings.Join(strings.Fields(v), ","))
				}
			}
			fmt.Println()
			for _, n := range []string{"uid_map", "gid_map", "setgroups"} {
				say(n, strings.Join(strings.Fields(cat("/proc/self/"+n)), " "))
			}
		case "files":
			for _, n := range []string{"/t/root", "/t/mine", "/t/theirs"} {
				var st syscall.Stat_t
				e := no(syscall.Stat(n, &st))
				say(n, st.Uid, st.Gid, e, "read", len(cat(n)), "chown0", no(os.Chown(n, 0, 0)), "chown5", no(os.Chown(n, 5, 5)), "chmod", no(os.Chmod(n, 0644)))
			}
			os.Remove("/t/new")
			say("new", put("/t/new", "x"))
			var st syscall.Stat_t
			syscall.Stat("/t/new", &st)
			say("new", st.Uid, st.Gid)
		case "pids":
			g, _ := syscall.Getpgid(0)
			s, _, _ := syscall.RawSyscall(syscall.SYS_GETSID, 0, 0, 0)
			say("pids", small(fmt.Sprint(os.Getpid(), " ", os.Getppid(), " ", g, " ", s)), syscall.Gettid() == os.Getpid())
			for _, l := range strings.Split(cat("/proc/self/status"), "\n") {
				k, v, _ := strings.Cut(l, ":")
				if k == "Pid" || k == "PPid" || k == "Tgid" || strings.HasPrefix(k, "NS") {
					fmt.Print(" ", k, "=", small(strings.Join(strings.Fields(v), ",")))
				}
			}
			fmt.Println()
		case "newproc":
			say("mount proc", no(syscall.Mount("proc", "/proc", "proc", 0, "")))
			d, _ := os.ReadDir("/proc")
			var n []string
			for _, e := range d {
				if _, err := strconv.Atoi(e.Name()); err == nil {
					n = append(n, e.Name())
				}
			}
			l, _ := os.Readlink("/proc/self")
			say("proc", n, l)
		case "kill1":
			say("kill 1", no(syscall.Kill(1, 9)), no(syscall.Kill(1, 15)), no(syscall.Kill(99999, 0)), no(syscall.Kill(-1, 0)))
		case "child":
			c := exec.Command(self, "hello", "pids")
			c.Stdout = os.Stdout
			say("child", no(c.Run()))
		case "uts":
			var u syscall.Utsname
			syscall.Uname(&u)
			say("uts", utsText(u.Nodename[:]), utsText(u.Domainname[:]), cat("/proc/sys/kernel/hostname"), cat("/proc/sys/kernel/domainname"))
		case "net":
			d := strings.Split(cat("/proc/net/dev"), "\n")
			for _, l := range d[min(2, len(d)):] {
				if n, _, _ := strings.Cut(strings.TrimSpace(l), ":"); n == "lo" || n == "eth0" { // (Linux may have more)
					say("dev", n)
				}
			}
			say("route", len(strings.Split(cat("/proc/net/route"), "\n")))
			i, err := net.InterfaceByName("lo")
			if err == nil {
				a, _ := i.Addrs()
				say("lo", i.Index, i.MTU, i.Flags, a)
			}
		case "class":
			d, _ := os.ReadDir("/m/class/net")
			for _, e := range d {
				say("class", e.Name(), cat("/m/class/net/"+e.Name()+"/operstate"))
			}
		case "suid":
			say("suid", os.Geteuid())
		}
	}
}

// ---- the steps ----

func flags(c int, w ...string) (*exec.Cmd, error) {
	x := exec.Command(self, append([]string{"hello"}, w...)...)
	x.Stdout, x.Stderr = os.Stdout, os.Stderr
	x.SysProcAttr = &syscall.SysProcAttr{Cloneflags: uintptr(c)}
	return x, x.Run()
}

type step struct {
	name string
	f    func()
}

var steps = []step{
	{"files", func() {
		d, _ := os.ReadDir("/proc/self/ns")
		for _, e := range d {
			l, err := os.Readlink("/proc/self/ns/" + e.Name())
			if strings.HasPrefix(l, "mnt") || strings.HasPrefix(l, "net") {
				l = l[:3]
			}
			var a, b syscall.Stat_t
			syscall.Stat("/proc/self/ns/"+e.Name(), &a)
			syscall.Stat("/proc/1/ns/"+e.Name(), &b)
			if !strings.HasPrefix(e.Name(), "time") {
				say(e.Name(), l, no(err), a.Ino == b.Ino && a.Dev == b.Dev, fmt.Sprintf("%o %d", a.Mode, a.Nlink))
			}
		}
		f, err := os.Open("/proc/self/ns/uts")
		say("open", no(err))
		for _, c := range []uintptr{0xb701, 0xb702, 0xb703, 0xb704, 0xb7ff} {
			r, _, e := syscall.RawSyscall(syscall.SYS_IOCTL, f.Fd(), c, 0)
			if c == 0xb701 && e == 0 {
				r = 1
			}
			say(fmt.Sprintf("%x", c), r, int(e))
		}
		_, err = f.Read(make([]byte, 4))
		say("read", no(err))
		_, err = f.Write([]byte("x"))
		say("write", no(err))
		_, err = os.OpenFile("/proc/self/ns/uts", os.O_RDWR, 0)
		say("open rw", no(err))
		f, _ = os.Open("/proc/self/ns/user")
		var id uint32 = 7
		_, _, e := syscall.RawSyscall(syscall.SYS_IOCTL, f.Fd(), 0xb704, uintptr(unsafe.Pointer(&id)))
		say("owner", id, int(e))
	}},
	{"unshare flags", func() {
		for _, f := range []int{0, 0x100, 0x200, 0x400, 0x800, 0x10000, 0x40000, 0x1000, 0x4000, 0x80000, 0x200000, 1, newNS, newUTS, newIPC, newPID, newUser, newUser | newNS | newPID | newUTS | newIPC} {
			do(fmt.Sprintf("%x", f), unshare("root", f))
			do(fmt.Sprintf("%x", f), setgid(1000), setuid(1000), unshare("user", f))
		}
		// (this process has several threads)
		for _, f := range []uintptr{0x100, 0x800, 0x10000, newUser} {
			_, _, e := syscall.RawSyscall(syscall.SYS_UNSHARE, f, 0, 0)
			say(fmt.Sprintf("threads %x", f), int(e))
		}
	}},
	{"clone flags", func() {
		for _, f := range []int{0, 0x200, 0x400, 0x600, 0x800, 0x8000, 0x40000, 0x80000000, 0x10000, 0x800000, 0x400000,
			newNS | 0x200, newUser | 0x200, newIPC | 0x40000, newPID, newPID | 0x8000, newUTS | newIPC | newNS} {
			do(fmt.Sprintf("%x", f), fork("clone", f), wait("wait", "-1x"))
		}
	}},
	{"shared files", func() {
		do("files", fork("a", 0x400, open("in", "/t/root", 0)), nap(20), wait("", "$a"), sys("fcntl", syscall.SYS_FCNTL, "$in", 1), sys("close", syscall.SYS_CLOSE, "$in"))
		do("not", fork("a", 0, open("in", "/t/root", 0)), wait("", "$a"), sys("fcntl", syscall.SYS_FCNTL, "$in", 1))
		do("fs", fork("a", 0x200, chdir("/t"), sys("", syscall.SYS_UMASK, 077)), wait("", "$a"), open("rel", "root", 0), sys("umask", syscall.SYS_UMASK, 0))
		do("fs unshared", fork("a", 0x200, unshare("u", 0x200), chdir("/t")), wait("", "$a"), open("rel", "root", 0))
		do("files unshared", fork("a", 0x400, unshare("u", 0x400), open("in", "/t/root", 0)), wait("", "$a"), sys("fcntl", syscall.SYS_FCNTL, "$in", 1))
	}},
	{"uts", func() {
		syscall.Sethostname([]byte("first"))
		x := exec.Command(self, "hello", "uts")
		x.Stdout = os.Stdout
		x.Run()
		long := strings.Repeat("h", 65)
		do("new", unshare("u", newUTS), sys("host", syscall.SYS_SETHOSTNAME, "second", 6), sys("domain", syscall.SYS_SETDOMAINNAME, "dom.ain", 7),
			sys("long", syscall.SYS_SETHOSTNAME, long, 65), sys("64", syscall.SYS_SETHOSTNAME, long, 64), sys("neg", syscall.SYS_SETHOSTNAME, long, -1),
			sys("host", syscall.SYS_SETHOSTNAME, "third", 5), become("hello", "uts"))
		x = exec.Command(self, "hello", "uts")
		x.Stdout = os.Stdout
		x.Run()
		do("user", setgid(1000), setuid(1000), sys("host", syscall.SYS_SETHOSTNAME, "x", 1))
		do("userns", setgid(1000), setuid(1000), unshare("u", newUser), sys("host", syscall.SYS_SETHOSTNAME, "x", 1), unshare("u", newUTS), sys("host", syscall.SYS_SETHOSTNAME, "x", 1))
	}},
	{"user", func() {
		for _, who := range []int{0, 1000} {
			for _, m := range [][3]string{{"", "", ""}, {"deny", "0 1000 1", "0 1000 1"}, {"", "0 1000 1", "0 1000 1"}, {"deny", "1000 1000 1", "1000 1000 1"},
				{"deny", "0 0 1", "0 0 1"}, {"deny", "0 1000 2", "0 1000 2"}, {"allow", "0 100000 1000\n1000 1000 1", "0 0 10"}} {
				w := []op{open(".g", "/proc/self/setgroups", 1), open(".u", "/proc/self/uid_map", 1), open(".i", "/proc/self/gid_map", 1)}
				if m[0] != "" {
					w = append(w, write("sg", "$.g", m[0]))
				}
				if m[1] != "" {
					w = append(w, write("um", "$.u", m[1]), write("gm", "$.i", m[2]), write("again", "$.u", m[1]))
				}
				w = append(w, sys("setgroups", syscall.SYS_SETGROUPS, 0, 0), sys("setuid7", syscall.SYS_SETUID, 7), become("hello", "ids", "files"))
				do(fmt.Sprint(who, " ", m), append([]op{setgid(who), setuid(who), sys("", syscall.SYS_PRCTL, 4, 1), unshare("u", newUser)}, w...)...)
				reset()
			}
		}
	}},
	{"maps from outside", func() {
		for _, m := range []string{"0 0 4294967295", "0 0 0", "0 100000 65536", "1 1 1\n1 5 1", "0 0 10\n20 5 10", "a", "0 1", "0 1 2 3", "", "  5   6   7  \n", "0 0 1\n\n", "4294967295 0 1", "0 0 4294967296", strings.Repeat("1 1 1\n", 341), many(340), many(341)} {
			c := exec.Command(self, "sleep")
			c.SysProcAttr = &syscall.SysProcAttr{Cloneflags: newUser}
			c.Start()
			p := fmt.Sprintf("/proc/%d/", c.Process.Pid)
			e := put(p+"uid_map", m)
			n := m
			if len(n) > 30 {
				n = n[:30]
			}
			t := strings.Fields(cat(p + "uid_map"))
			say(fmt.Sprintf("%q", n), e, len(t), strings.Join(t[:min(6, len(t))], " "), put(p+"setgroups", "maybe"), put(p+"setgroups", "deny"), put(p+"setgroups", "allow"), put(p+"gid_map", "0 0 1"))
			c.Process.Kill()
			c.Wait()
		}
	}},
	{"user mounts", func() {
		flags(newUser|newNS, "mounts")
		var g [3]op
		g[0], g[1], g[2] = open(".g", "/proc/self/setgroups", 1), open(".u", "/proc/self/uid_map", 1), open(".i", "/proc/self/gid_map", 1)
		do("root", append([]op{mnt("", "t", "/m", "tmpfs", 6, ""), mnt("", "t2", "/m", "tmpfs", 0, ""), mkdir("/m/x"), setgid(1000), setuid(1000), sys("", syscall.SYS_PRCTL, 4, 1),
			unshare("u", newUser), mnt("host ns", "x", "/m", "tmpfs", 0, ""), unshare("n", newNS)},
			g[0], g[1], g[2], write("sg", "$.g", "deny"), write("um", "$.u", "0 1000 1"), write("gm", "$.i", "0 1000 1"),
			mnt("tmpfs", "a", "/m/x", "tmpfs", 0, ""), mnt("devtmpfs", "/dev/x", "/m/x", "devtmpfs", 0, ""), mnt("proc", "p", "/m/x", "proc", 0, ""), mnt("nofs", "p", "/m/x", "nofs", 0, ""),
			sys("dev", syscall.SYS_MKNODAT, -100, "/m/x/null", 0020666, 0x103), sys("mkdir", syscall.SYS_MKDIRAT, -100, "/m/x/y", 0755),
			umount("own", "/m/x", 0), umount("locked", "/m", 0), umount("locked", "/m", detach), umount("locked", "/proc", detach),
			mnt("bind", "/m", "/m/x", "", bind, ""), mnt("bind /", "/", "/m/x", "", bind, ""), mnt("rbind /", "/", "/m/x", "", bind|rec, ""),
			mnt("remount", "", "/proc", "", bind|remount, ""), mnt("remount ro", "", "/m", "", bind|remount|1, ""), mnt("sb", "", "/m", "", remount|1, ""),
			become("hello", "mounts"))...)
		// A tmpfs is its mounter's.
		do("tmpfs", append([]op{mnt("", "t", "/m", "tmpfs", 0, ""), mkdir("/m/x"), setgid(1000), setuid(1000), sys("", syscall.SYS_PRCTL, 4, 1), unshare("", newUser|newNS)},
			g[0], g[1], g[2], write("", "$.g", "deny"), write("", "$.u", "1000 1000 1"), write("", "$.i", "1000 1000 1"),
			mnt("mode", "a", "/m/x", "tmpfs", 0, "mode=0755"), sys("mkdir", syscall.SYS_MKDIRAT, -100, "/m/x/y", 0755), sys("chmod", syscall.SYS_FCHMODAT, -100, "/m/x", 0700),
			mnt("uid", "a", "/m/x", "tmpfs", 0, "mode=0755,uid=1000,gid=1000"), sys("mkdir", syscall.SYS_MKDIRAT, -100, "/m/x/y", 0755),
			mnt("unknown", "a", "/m/x", "tmpfs", 0, "uid=0"), mnt("unknown", "a", "/m/x", "tmpfs", 0, "gid=5"))...)
		do("flags", mnt("", "t", "/m", "tmpfs", 1|2|8, ""), setgid(1000), setuid(1000), unshare("u", newUser|newNS),
			mnt("rw", "", "/m", "", bind|remount|2|8, ""), mnt("suid", "", "/m", "", bind|remount|1|8, ""), mnt("exec", "", "/m", "", bind|remount|1|2, ""), mnt("same", "", "/m", "", bind|remount|1|2|8, ""), mnt("more", "", "/m", "", bind|remount|1|2|8|4, ""))
		clean()
	}},
	{"how many", func() {
		const at = "/proc/sys/user/"
		d, _ := os.ReadDir(at)
		for _, e := range d {
			if n := e.Name(); strings.HasSuffix(n, "namespaces") && n != "max_time_namespaces" {
				i, _ := e.Info()
				v, _ := strconv.Atoi(cat(at + n))
				say(n, i.Mode(), v > 100, put(at+n, "-1"), put(at+n, "x"), put(at+n, "2147483648"))
			}
		}
		set := func(kind, v string) []op {
			return []op{open(".m"+kind+v, at+"max_"+kind+"_namespaces", 1), write("set "+kind+" "+v, "$.m"+kind+v, v)}
		}
		ids := func(uid int) []op {
			m := fmt.Sprintf("%d %d 1", uid, uid)
			return []op{open(".g", "/proc/self/setgroups", 1), open(".u", "/proc/self/uid_map", 1), open(".i", "/proc/self/gid_map", 1), write("", "$.g", "deny"), write("um", "$.u", m), write("", "$.i", m)}
		}
		var user []op
		user = append(user, setgid(1000), setuid(1000), sys("", syscall.SYS_PRCTL, 4, 1))
		join := func(l ...[]op) []op { return slices.Concat(l...) }
		// As bubblewrap does it (--disable-userns).
		do("not another", join(user, []op{unshare("u1", newUser)}, ids(1000), set("user", "1"), []op{unshare("u2", newUser)}, ids(1000), []op{unshare("u3", newUser)}, set("user", "7"), []op{unshare("u4", newUser)})...)
		do("not one", join(user, []op{unshare("u1", newUser|newNS)}, set("mnt", "1"), []op{unshare("mnt", newNS), unshare("mnt", newNS)}, set("uts", "0"), []op{unshare("uts", newUTS), unshare("both", newUTS|newIPC), unshare("ipc", newIPC)})...)
		do("unwritten", join(user, set("user", "5"), []op{unshare("u", newUser)})...)
		for _, x := range []struct {
			name string
			flag int
		}{{"uts", newUTS}, {"ipc", newIPC}, {"pid", newPID}, {"net", newNet}, {"cgroup", newCgroup}, {"mnt", newNS}, {"user", newUser}} {
			f := at + "max_" + x.name + "_namespaces"
			was := cat(f)
			say(x.name, put(f, "0"), cat(f))
			do(x.name, unshare("none", x.flag))
			do(x.name, fork("clone", x.flag|17), wait("wait", "-1x"))
			put(f, was)
			do(x.name, unshare("again", x.flag))
		}
		// Those that are gone do not count.
		was := cat(at + "max_uts_namespaces")
		put(at+"max_uts_namespaces", "3")
		for range 5 {
			do("gone", unshare("uts", newUTS))
			time.Sleep(50 * time.Millisecond)
		}
		do("one after the other", unshare("1", newUTS), unshare("2", newUTS), unshare("3", newUTS), unshare("4", newUTS), unshare("5", newUTS))
		put(at+"max_uts_namespaces", was)
	}},
	{"chrooted", func() {
		do("chroot", sys("c", syscall.SYS_CHROOT, "/t"), unshare("user", newUser), unshare("ns", newNS))
		do("chroot /", sys("c", syscall.SYS_CHROOT, "/"), unshare("user", newUser))
		do("suid", unshare("u", newUser), sys("exec", syscall.SYS_EXECVE, "/suid", words("/suid", "hello", "suid"), words("GOGC=off")))
	}},
	{"nested", func() {
		var x []op
		for i := range 34 {
			x = append(x, unshare(fmt.Sprint(i), newUser))
		}
		do("user", x...)
	}},
	{"pid", func() {
		x, err := flags(newPID|newNS, "pids", "newproc", "pids", "kill1", "child")
		say("ended", no(err), x.ProcessState)
		// Locks whose word has the owner's number, as this name space counts.
		w := uintptr(unsafe.Pointer(&results[8000]))
		past := &[2]int64{0, 1}
		pi := func(name string, what int, t uintptr) op { return sys(name, syscall.SYS_FUTEX, w, what, 0, t, 0, 0) }
		results[8000] = 0
		do("pi", fork("", newPID, pi("lock", 6, 0), fork("other", 0, pi("try", 8, 0), pi("late", 13, uintptr(unsafe.Pointer(past))), pi("waited", 6, 0), pi("give", 7, 0)),
			nap(100), pi("unlock", 7, 0), wait("", "$other")), sys("", syscall.SYS_WAIT4, -1, 0, 0, 0))
		runtime.KeepAlive(past)
		say("the word", results[8000])
		x, err = flags(newPID, "pids", "child")
		say("ended", no(err), x.ProcessState)
		do("unshare", unshare("u", newPID), sys("getpid", syscall.SYS_GETPID), unshare("again", newPID),
			fork("a", 0, dfl(15), sys("pid", syscall.SYS_GETPID), sys("ppid", syscall.SYS_GETPPID), sys("tid", syscall.SYS_GETTID), sys("pgid", syscall.SYS_GETPGID, 0), sys("sid", syscall.SYS_GETSID, 0),
				sys("setpgid", syscall.SYS_SETPGID, 0, 0), sys("setsid", syscall.SYS_SETSID), sys("kill0", syscall.SYS_KILL, 0, 0), sys("kill1", syscall.SYS_KILL, 1, 9), sys("gsid", syscall.SYS_GETSID, 0),
				fork("aa", 0, sys("pid2", syscall.SYS_GETPID), sys("ppid2", syscall.SYS_GETPPID), sys("up", syscall.SYS_KILL, 1, 15), sys("sid2", syscall.SYS_GETSID, 0)), wait("wa", "$aa")),
			wait("wb", "$a"), fork("late", 0))
		do("second", unshare("u", newPID), fork("a", 0, nap(50), sys("alive", syscall.SYS_GETPID)), fork("b", 0, sys("pid", syscall.SYS_GETPID), sys("ppid", syscall.SYS_GETPPID), nap(300), sys("never", syscall.SYS_GETPID)), nap(150), sys("not yet", syscall.SYS_WAIT4, "$a", 0, 1, 0), wait("wb", "$b"), wait("wa", "$a"))
		do("terms", unshare("u", newPID), dfl(12), fork("a", 0, nap(80), sys("alive", syscall.SYS_GETPID), nap(2000), sys("dead", syscall.SYS_GETPID)), nap(20), sys("user1", syscall.SYS_KILL, "$a", 12), nap(100), sys("kill", syscall.SYS_KILL, "$a", 9), wait("w", "$a"))
	}},
	{"orphans", func() {
		do("in ns", unshare("u", newPID), fork("a", 0,
			fork("b", 0, fork("c", 0, nap(60), sys("parent", syscall.SYS_GETPPID)), nap(20)), wait("wb", "$b"), wait("wc", "-1x")), wait("", "$a"))
		do("subreaper", sys("set", syscall.SYS_PRCTL, 36, 1), sys("me", syscall.SYS_GETPID),
			fork("b", 0, fork("c", 0, nap(60), sys("parent", syscall.SYS_GETPPID)), nap(20)), wait("wb", "$b"), wait("wc", "-1x"), wait("none", "-1x"))
		say("subreaper took it", results[find("parent")] == results[find("me")])
		do("not", fork("b", 0, fork("c", 0, nap(60), sys("parent", syscall.SYS_GETPPID)), nap(20)), wait("wb", "$b"), wait("wc", "-1x"), nap(80))
		do("deathsig", sys("set", syscall.SYS_PRCTL, 36, 1), fork("b", 0, fork("c", 0, sys("bad", syscall.SYS_PRCTL, 1, 65), sys("on", syscall.SYS_PRCTL, 1, 10), dfl(10), nap(400), sys("never", syscall.SYS_GETPID)), nap(50)), wait("wb", "$b"), wait("wc", "-1x"))
		do("deathsig off after fork", sys("set", syscall.SYS_PRCTL, 36, 1), fork("b", 0, sys("on", syscall.SYS_PRCTL, 1, 10), fork("c", 0, nap(100), sys("alive", syscall.SYS_GETPPID)), nap(20)), wait("wb", "$b"), wait("wc", "-1x"))
	}},
	{"propagation", func() {
		for _, k := range []int{shared, slave, private, unbindable} {
			do(fmt.Sprintf("%x", k), unshare("", newNS), mnt("", "a", "/m", "tmpfs", 0, ""), mnt("first", "", "/m", "", shared, ""), mkdir("/m/x"), mkdir("/m/y"), mkdir("/m/x/z"),
				mnt("", "b", "/m/x", "tmpfs", 0, ""), mkdir("/m/x/z"), mnt("bind", "/m", "/m2", "", bind|rec, ""), mnt("set", "", "/m2", "", k|rec, ""),
				mnt("on m", "c", "/m/y", "tmpfs", 0, ""), mnt("on m2", "d", "/m2/x/z", "tmpfs", 0, ""), mnt("bind it", "/m2", "/m3", "", bind, ""), umount("um", "/m/x", 0), umount("um", "/m/x", detach), umount("um2", "/m2/y", 0),
				become("hello", "mounts"))
		}
		do("bad", mnt("two", "", "/", "", shared|private, ""), mnt("flags", "", "/", "", shared|1, ""), mnt("silent", "", "/proc", "", private|1<<15, ""), mnt("no mount", "", "/t", "", private, ""), mnt("file", "", "/t/root", "", private, ""))
		do("ns", unshare("", newNS), mnt("", "a", "/m", "tmpfs", 0, ""), mnt("", "", "/m", "", shared, ""), mkdir("/m/x"), mkdir("/m/y"),
			fork("k", newNS, mnt("in", "b", "/m/x", "tmpfs", 0, ""), nap(60)), nap(20), mnt("out", "c", "/m/y", "tmpfs", 0, ""), wait("", "$k"), become("hello", "mounts"))
		do("slave ns", unshare("", newNS), mnt("", "a", "/m", "tmpfs", 0, ""), mnt("", "", "/m", "", shared, ""), mkdir("/m/x"), mkdir("/m/y"),
			fork("k", newNS, mnt("", "", "/m", "", slave, ""), mnt("in", "b", "/m/x", "tmpfs", 0, ""), nap(60), become("hello", "mounts")), nap(20), mnt("out", "c", "/m/y", "tmpfs", 0, ""), wait("", "$k"), become("hello", "mounts"))
		do("slave shared", unshare("", newNS), mnt("", "a", "/m", "tmpfs", 0, ""), mnt("", "", "/m", "", shared, ""), mkdir("/m/x"), mkdir("/m/y"), mnt("", "/m", "/m2", "", bind, ""), mnt("", "", "/m2", "", slave, ""), mnt("", "", "/m2", "", shared, ""),
			mnt("", "/m2", "/m3", "", bind, ""), mnt("1", "b", "/m/x", "tmpfs", 0, ""), mnt("2", "c", "/m2/y", "tmpfs", 0, ""), become("hello", "mounts"))
		do("move", unshare("", newNS), mnt("", "a", "/m", "tmpfs", 0, ""), mnt("move", "/m", "/m2", "", move, ""), mnt("", "", "/m2", "", shared, ""), mkdir("/m2/x"), mnt("", "b", "/m2/x", "tmpfs", 0, ""), mnt("from shared", "/m2/x", "/m", "", move, ""),
			mnt("below itself", "/m2", "/m2/x", "", move, ""), mnt("not a mount", "/t", "/m", "", move, ""), mnt("whole", "/m2", "/m3", "", move, ""), become("hello", "mounts"))
	}},
	{"pivot", func() {
		piv := func(n, a, b string) op { return sys(n, syscall.SYS_PIVOT_ROOT, a, b) }
		do("usual", unshare("", newNS), mnt("", "a", "/m", "tmpfs", 0, ""), mkdir("/m/old"), mkdir("/m/proc"), mnt("", "/proc", "/m/proc", "", move, ""),
			piv("not a mount", "/t", "/t"), piv("outside", "/m", "/t"), piv("nodir", "/m", "/t/root"), piv("same", "/", "/"), piv("ok", "/m", "/m/old"), sys("cwd", syscall.SYS_CHDIR, "/"),
			sys("exec", syscall.SYS_EXECVE, "/old/me", words("/me", "hello", "mounts"), words("GOGC=off")))
		do("dot", unshare("", newNS), mnt("", "a", "/m", "tmpfs", 0, ""), mnt("", "/", "/m", "", bind|rec, ""), mnt("", "/proc", "/m/proc", "", move, ""), chdir("/m"), piv("ok", ".", "."), umount("old", ".", detach), umount("again", ".", detach), umount("third", ".", detach), umount("busy", ".", 0), mnt("in it", "x", ".", "tmpfs", 0, ""), mnt("bind to it", "/proc", ".", "", bind, ""), mnt("bind of it", ".", "/proc", "", bind, ""), mnt("move", "/proc", ".", "", move, ""), mnt("move it", ".", "/proc", "", move, ""), mnt("remount", "", ".", "", 32, ""), mnt("private", "", ".", "", private, ""), mnt("no such", "x", ".", "nofs", 0, ""), chdir("/"), become("hello", "mounts"))
		do("off", unshare("", newNS), mnt("", "a", "/m", "tmpfs", 0, ""), mkdir("/m/d"), chdir("/m/d"), umount("lazy", "/m", detach), mnt("in it", "x", ".", "tmpfs", 0, ""), mnt("bind to it", "/proc", ".", "", bind, ""), mnt("bind of it", ".", "/t", "", bind, ""), mnt("move", "/proc", ".", "", move, ""), mnt("remount", "", ".", "", 32, ""), mnt("private", "", ".", "", private, ""), mnt("no such", "x", ".", "nofs", 0, ""), chdir("/"))
		do("shared", unshare("", newNS), mnt("", "", "/", "", shared|rec, ""), mnt("", "a", "/m", "tmpfs", 0, ""), mkdir("/m/old"), piv("no", "/m", "/m/old"))
		do("user", setgid(1000), setuid(1000), piv("no", "/m", "/m"))
	}},
	{"setns", func() {
		c := exec.Command(self, "sleep")
		c.SysProcAttr = &syscall.SysProcAttr{Cloneflags: newUTS | newNS | newPID | newIPC | newUser, UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: 0, Size: 5}}, GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: 0, Size: 5}}}
		if err := c.Start(); err != nil {
			say("start", no(err))
			return
		}
		time.Sleep(200 * time.Millisecond)
		p := fmt.Sprintf("/proc/%d/", c.Process.Pid)
		for _, n := range strings.Fields("uts mnt pid pid_for_children ipc user") {
			do(n, open(".f", p+"ns/"+n, 0), setns("wrong", "$.f", newCgroup), setns("s", "$.f", 0), fork(".c", 0, sys("pid", syscall.SYS_GETPID), sys("uid", syscall.SYS_GETUID)), wait("", "$.c"), setns("twice", "$.f", 0))
			do(n+" by a user", open(".f", p+"ns/"+n, 0), setgid(1000), setuid(1000), setns("s", "$.f", 0))
		}
		do("not one", open(".f", "/t/root", 0), setns("s", "$.f", 0), sys("bad", sysSetns, 99, 0))
		all := newUTS | newNS | newPID | newIPC | newUser
		do("pidfd", sys(".p", sysPidfdOpen, c.Process.Pid, 0), setns("0", "$.p", 0), setns("bad", "$.p", 0x100), setns("all", "$.p", all), fork(".c", 0, sys("pid", syscall.SYS_GETPID), become("hello", "ids")), wait("w", "$.c"))
		do("own", open(".f", "/proc/self/ns/pid", 0), unshare("", newPID), setns("back", "$.f", 0), fork(".c", 0, sys(".pid", syscall.SYS_GETPID)), wait("w", "$.c"))
		do("held open", fork(".c", newUTS|0x400, sys("", syscall.SYS_SETHOSTNAME, "held", 4), open(".f", "/proc/self/ns/uts", 0)), wait("", "$.c"), setns("in", "$.f", newUTS), become("hello", "uts"))
		do("mounts held open", mnt("", "t", "/m3", "tmpfs", 0, ""), fork(".c", newNS|0x400, mkdir("/m3/a"), mnt("", "b", "/m3/a", "tmpfs", 0, ""), open(".f", "/proc/self/ns/mnt", 0)), wait("", "$.c"), umount("", "/m3", 0), setns("in", "$.f", newNS), become("hello", "mounts"))
		do("kept", open("", "/t/uts", 0100), fork(".c", newUTS, sys("", syscall.SYS_SETHOSTNAME, "kept", 4), mnt("bind", "/proc/self/ns/uts", "/t/uts", "", bind, "")), wait("", "$.c"), open(".f", "/t/uts", 0), setns("in", "$.f", newUTS), umount("um", "/t/uts", detach), become("hello", "uts"))
		c.Process.Kill()
		c.Wait()
	}},
	{"net", netStep},
	{"seen from outside", func() {
		c := exec.Command(self, "sleep")
		c.SysProcAttr = &syscall.SysProcAttr{Cloneflags: newPID | newUser | newNS, Setsid: true, UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: 1000, Size: 5}}, GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: 1000, Size: 5}}, Credential: &syscall.Credential{Uid: 1, Gid: 1}}
		if err := c.Start(); err != nil {
			say("start", no(err))
			return
		}
		time.Sleep(200 * time.Millisecond)
		p := fmt.Sprintf("/proc/%d/", c.Process.Pid)
		for _, l := range strings.Split(cat(p+"status"), "\n") {
			k, v, _ := strings.Cut(l, ":")
			if slices.Contains([]string{"Uid", "Gid", "PPid"}, k) || strings.HasPrefix(k, "NS") {
				say(k, small(strings.Join(strings.Fields(v), " ")))
			}
		}
		for _, n := range []string{"uid_map", "setgroups"} {
			say(n, strings.Join(strings.Fields(cat(p+n)), " "))
		}
		l, err := os.Readlink(p + "root")
		say("root", l, no(err))
		l, err = os.Readlink(p + "cwd")
		say("cwd", l, no(err))
		say("through root", cat(p+"root/t/root"))
		c.Process.Kill()
		c.Wait()
		say("ended", c.ProcessState)
	}},
}

// small keeps the numbers up to 2: how many there were before is not the point.
func small(s string) string { return regexp.MustCompile(`\d\d+|[3-9]`).ReplaceAllString(s, "N") }

func find(name string) int { return last[name] }

var last = map[string]int{} // of the list done last: where a name's result is

func remember(ops []op) {
	for _, o := range ops {
		last[o.name] = o.at
		remember(o.sub)
	}
}

func utsText[T int8 | uint8](b []T) (s string) {
	for _, c := range b {
		if c == 0 {
			break
		}
		s += string(rune(c))
	}
	return
}

func many(n int) string {
	var b strings.Builder
	for i := range n {
		fmt.Fprintf(&b, "%d %d 1\n", 2*i, 2*i)
	}
	return b.String()
}

func reset() {
	for p, u := range map[string]int{"/t/root": 0, "/t/mine": 1000, "/t/theirs": 2000} {
		os.WriteFile(p, []byte("abc"), 0644)
		os.Chown(p, u, u)
		os.Chmod(p, 0644)
	}
	os.Remove("/t/new")
}

func clean() {
	for _, p := range []string{"/m", "/m2", "/m3"} {
		for syscall.Unmount(p, detach) == nil {
		}
	}
}

func initMain() {
	os.Mkdir("/proc", 0755)
	os.Mkdir("/r", 0755)
	syscall.Mount("proc", "/proc", "proc", 0, "")
	fmt.Println("== START")
	b, _ := os.ReadFile("/proc/self/exe")
	syscall.Mount("r", "/r", "tmpfs", 0, "mode=755")
	syscall.Umask(0)
	for _, d := range []string{"/r/proc", "/r/dev", "/r/t", "/r/m", "/r/m2", "/r/m3"} {
		os.Mkdir(d, 0755)
	}
	os.Chmod("/r/t", 0777)
	os.Chmod("/r/m", 0777)
	syscall.Mknod("/r/dev/null", syscall.S_IFCHR|0666, 0x103)
	os.WriteFile("/r/me", b, 0755)
	os.WriteFile("/r/suid", b, 0755)
	os.Chmod("/r/suid", 04755)
	syscall.Mount("proc", "/r/proc", "proc", 0, "")
	os.Chdir("/r")
	if e := syscall.Mount("/r", "/", "", move, ""); e != nil {
		fmt.Println("BROKEN: move", e)
	}
	syscall.Chroot(".")
	os.Chdir("/")
	reset()
	for i, s := range steps {
		if len(os.Args) > 1 && !slices.Contains(os.Args[1:], strconv.Itoa(i)) {
			continue
		}
		fmt.Println(s.name)
		c := exec.Command(self, "step", strconv.Itoa(i))
		c.Stdout, c.Stderr = os.Stdout, os.Stderr
		c.SysProcAttr = &syscall.SysProcAttr{Cloneflags: newNS, Setsid: true}
		if err := c.Run(); err != nil {
			fmt.Println("  BROKEN:", err)
		}
		clean()
	}
	fmt.Println("== END")
	syscall.Sync()
	syscall.Reboot(syscall.LINUX_REBOOT_CMD_POWER_OFF)
}

func init() { runtime.LockOSThread() } // (the main thread stays main's)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "hello" {
		hello(os.Args[2:]...)
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "sleep" {
		time.Sleep(20 * time.Second)
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "step" {
		m, err := syscall.Mmap(-1, 0, 1<<16, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED|syscall.MAP_ANON)
		if err != nil {
			fmt.Println("BROKEN: mmap", err)
		}
		results = unsafe.Slice((*int64)(unsafe.Pointer(&m[0])), len(m)/8)
		i, _ := strconv.Atoi(os.Args[2])
		steps[i].f()
		return
	}
	initMain()
}

// ---- network ----

func sockaddr(ip [4]byte, port int) uintptr {
	b := &[16]byte{2, 0, byte(port >> 8), byte(port), ip[0], ip[1], ip[2], ip[3]}
	keep = append(keep, b)
	return uintptr(unsafe.Pointer(b))
}

func unixaddr(name string) uintptr {
	b := &[110]byte{1, 0}
	copy(b[2:], name)
	keep = append(keep, b)
	return uintptr(unsafe.Pointer(b))
}

func ifreq(name string, flags byte) uintptr {
	b := &[40]byte{}
	copy(b[:], name)
	b[16] = flags
	keep = append(keep, b)
	return uintptr(unsafe.Pointer(b))
}

func socket(name string, a ...any) op { return sys(name, syscall.SYS_SOCKET, a...) }
func bindTo(name, fd string, a uintptr, n int) op {
	return sys(name, syscall.SYS_BIND, fd, a, n)
}
func dial(name, fd string, a uintptr, n int) op {
	return sys(name, syscall.SYS_CONNECT, fd, a, n)
}
func ioctl(name, fd string, cmd int, a uintptr) op {
	return sys(name, syscall.SYS_IOCTL, fd, cmd, a)
}

func netStep() {
	lo := [4]byte{127, 0, 0, 1}
	up := func(name, fd string) op { return ioctl(name, fd, 0x8914, ifreq("lo", 1)) }
	do("first up", socket(".s", 2, 2, 0), up("up", "$.s"))
	do("new", unshare("u", newNet), socket(".s", 2, 2, 0), socket(".t", 2, 1, 0), dial("down", "$.t", sockaddr(lo, 9), 16), up("up", "$.s"),
		bindTo("bind", "$.t", sockaddr(lo, 80), 16), sys("listen", syscall.SYS_LISTEN, "$.t", 1), socket(".c", 2, 1, 0), dial("connect", "$.c", sockaddr(lo, 80), 16),
		ioctl("eth0", "$.s", 0x8913, ifreq("eth0", 0)), become("hello", "net"))
	do("same port", socket(".a", 2, 1, 0), bindTo("a", "$.a", sockaddr(lo, 4000), 16), socket(".b", 2, 1, 0), bindTo("b", "$.b", sockaddr(lo, 4000), 16),
		unshare("u", newNet), socket(".s", 2, 2, 0), up("up", "$.s"), socket(".c", 2, 1, 0), bindTo("c", "$.c", sockaddr(lo, 4000), 16), sys("listen a", syscall.SYS_LISTEN, "$.a", 1),
		socket(".d", 2, 1, 0), dial("a from here", "$.d", sockaddr(lo, 4000), 16))
	do("abstract", socket(".a", 1, 1, 0), bindTo("a", "$.a", unixaddr("\x00name"), 7), sys("", syscall.SYS_LISTEN, "$.a", 1), socket(".b", 1, 1, 0), bindTo("b", "$.b", unixaddr("\x00name"), 7),
		unshare("u", newNet), socket(".c", 1, 1, 0), dial("other", "$.c", unixaddr("\x00name"), 7), bindTo("c", "$.c", unixaddr("\x00name"), 7), dial("its own", "$.b", unixaddr("\x00name"), 7),
		sys("", syscall.SYS_CLOSE, "$.c"), socket(".d", 1, 1, 0), bindTo("again", "$.d", unixaddr("\x00name"), 7))
	do("user", setgid(1000), setuid(1000), socket("raw", 2, 3, 1), socket("packet", 17, 3, 0x300), socket(".s", 2, 2, 0), up("up", "$.s"), unshare("u", newUser), socket("raw", 2, 3, 1), up("up", "$.s"),
		unshare("n", newNet), socket("raw", 2, 3, 1), socket("packet", 17, 3, 0x300), up("old", "$.s"), socket(".t", 2, 2, 0), up("new", "$.t"),
		socket(".u", 2, 1, 0), bindTo("80", "$.u", sockaddr(lo, 80), 16), mnt("sysfs", "s", "/m", "sysfs", 0, ""), unshare("m", newNS), mnt("sysfs", "s", "/m", "sysfs", 0, ""))
	do("setns", open(".f", "/proc/self/ns/net", 0), unshare("u", newNet), socket(".s", 2, 2, 0), up("up", "$.s"), setns("back", "$.f", newNet), become("hello", "net"))
	do("sysfs", unshare("u", newNet|newNS), mnt("sysfs", "s", "/m", "sysfs", 0, ""), sys("exec", syscall.SYS_EXECVE, self, words(self, "hello", "class"), words("GOGC=off")))
	do("held by a socket", fork(".c", newNet|0x400, socket(".s", 2, 2, 0), up("up", "$.s"), socket(".t", 2, 1, 0), bindTo("bind", "$.t", sockaddr(lo, 80), 16), sys("listen", syscall.SYS_LISTEN, "$.t", 1)), wait("", "$.c"), nap(50),
		dial("still", "$.s", sockaddr(lo, 80), 16), socket(".n", 2, 1, 0), dial("not here", "$.n", sockaddr(lo, 80), 16))
}
