// landlock (M11): what threads may still do that gave up rights over files,
// ports and others outside. PID 1; the same program runs on Linux 6.12
// (scripts/m11.py). Every case is a process of its own.
package main

import (
	"encoding/binary"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const (
	exe = 1 << iota
	wfile
	rfile
	rdir
	rmdir
	rmfile
	mkchar
	mkdir
	mkreg
	mksock
	mkfifo
	mkblock
	mksym
	refer
	trunc
	ioctldev
	all = 1<<16 - 1
)

func say(a ...any) { fmt.Println(a...) }

func raw(nr uintptr, a ...uintptr) (int, int) {
	var x [6]uintptr
	copy(x[:], a)
	r, _, e := syscall.RawSyscall6(nr, x[0], x[1], x[2], x[3], x[4], x[5])
	return int(r), int(e)
}

func no(e error) string {
	if e == nil {
		return "ok"
	}
	for {
		switch x := e.(type) {
		case syscall.Errno:
			return fmt.Sprint("errno ", int(x))
		case interface{ Unwrap() error }:
			e = x.Unwrap()
		default:
			return e.Error()
		}
	}
}

func ptr(b []byte) uintptr {
	if len(b) == 0 {
		return 0
	}
	return uintptr(unsafe.Pointer(&b[0]))
}

func u64s(v ...uint64) (b []byte) {
	for _, x := range v {
		b = binary.LittleEndian.AppendUint64(b, x)
	}
	return
}

func create(v ...uint64) (int, int) {
	b := u64s(v...)
	return raw(444, ptr(b), uintptr(len(b)), 0)
}

func addPath(fd int, access uint64, dir int) int {
	b := binary.LittleEndian.AppendUint32(u64s(access), uint32(dir))
	_, e := raw(445, uintptr(fd), 1, ptr(b), 0)
	return e
}

func addPort(fd int, access, port uint64) int {
	_, e := raw(445, uintptr(fd), 2, ptr(u64s(access, port)), 0)
	return e
}

func nnp() { raw(syscall.SYS_PRCTL, 38, 1, 0, 0, 0) }

type rule struct {
	path   string
	access uint64
}

// restrict adds a layer about fs, net and scoped with these rules.
func restrict(fs, network, scoped uint64, rules ...rule) {
	nnp()
	fd, e := create(fs, network, scoped)
	if e != 0 {
		say("BROKEN create", e)
	}
	for _, r := range rules {
		d, err := syscall.Open(r.path, 0x200000|syscall.O_CLOEXEC, 0)
		if err != nil {
			say("BROKEN open", r.path, err)
		}
		if e := addPath(fd, r.access, d); e != 0 {
			say("BROKEN rule", r.path, e)
		}
		syscall.Close(d)
	}
	if _, e := raw(446, uintptr(fd), 0); e != 0 {
		say("restrict", e)
	}
	syscall.Close(fd)
}

func open(path string, flags int) string {
	fd, err := syscall.Open(path, flags|syscall.O_CLOEXEC, 0644)
	if err == nil {
		syscall.Close(fd)
	}
	return no(err)
}

func tree() {
	for _, d := range []string{"a/b/c", "d/e", "m", "x"} {
		os.MkdirAll("/w/"+d, 0777)
	}
	for _, f := range []string{"a/f", "a/b/f", "a/b/c/f", "d/f", "d/e/f", "x/f"} {
		os.WriteFile("/w/"+f, []byte("text"), 0755)
	}
	os.Symlink("../d/f", "/w/a/l")
}

// probe tries everything on some files.
func probe() {
	for _, p := range []string{"/w/a/f", "/w/a/b/f", "/w/a/b/c/f", "/w/a/l", "/w/d/f", "/w/d/e/f"} {
		say("file", p, "r", open(p, 0), "w", open(p, 1), "rw", open(p, 2), "trunc", open(p, 0x200), open(p, 0x201), "path", open(p, 0x200000), "truncate", no(syscall.Truncate(p, 3)))
	}
	for _, p := range []string{"/w", "/w/a", "/w/a/b", "/w/d", "/w/x"} {
		say("dir", p, open(p, 0), "make", open(p+"/n", syscall.O_CREAT|1), no(syscall.Mkdir(p+"/nd", 0755)), no(syscall.Mknod(p+"/nf", syscall.S_IFIFO|0644, 0)),
			no(syscall.Mknod(p+"/nc", syscall.S_IFCHR|0644, 0x103)), no(syscall.Mknod(p+"/nb", syscall.S_IFBLK|0644, 0xfd00)), no(syscall.Mknod(p+"/nr", syscall.S_IFREG|0644, 0)), no(syscall.Symlink("f", p+"/ns")))
		s, _ := syscall.Socket(1, 1, 0)
		say("  sock", no(syscall.Bind(s, &syscall.SockaddrUnix{Name: p + "/nk"})), "link", no(os.Link(p+"/f", p+"/nl")), "rename", no(syscall.Rename(p+"/nr", p+"/nr2")))
		syscall.Close(s)
		for _, n := range []string{"n", "nf", "nc", "nb", "nr", "nr2", "ns", "nk", "nl"} {
			fmt.Print(" ", no(syscall.Unlink(p+"/"+n)))
		}
		say(" rmdir", no(syscall.Rmdir(p+"/nd")))
	}
	_, err := os.Stat("/w/d/e/f")
	say("stat", no(err), "chdir", no(os.Chdir("/w/d")), "chmod", no(os.Chmod("/w/d/f", 0755)), "access", no(syscall.Access("/w/d/f", 4)), "readlink", func() string { s, e := os.Readlink("/w/a/l"); return s + no(e) }())
}

func run(path string) string {
	out, err := exec.Command(path, "case", "hello").CombinedOutput()
	if err != nil && len(out) == 0 {
		return no(err)
	}
	return strings.TrimSpace(string(out))
}

func move(a, b string) string {
	r := no(syscall.Rename(a, b))
	if r == "ok" {
		if e := syscall.Rename(b, a); e != nil {
			r += " (back: " + no(e) + ")"
		}
	}
	return r
}

func exchange(a, b string) string {
	pa, _ := syscall.BytePtrFromString(a)
	pb, _ := syscall.BytePtrFromString(b)
	at := -100
	_, e := raw(sysRenameat2, uintptr(at), uintptr(unsafe.Pointer(pa)), uintptr(at), uintptr(unsafe.Pointer(pb)), 2)
	return fmt.Sprint(e)
}

func moves() {
	say("same dir", move("/w/a/f", "/w/a/g"), "over", func() string { os.WriteFile("/w/a/o", nil, 0644); return no(syscall.Rename("/w/a/o", "/w/a/f")) }())
	for _, m := range [][2]string{{"/w/a/f", "/w/a/b/g"}, {"/w/a/b/f", "/w/a/g"}, {"/w/a/f", "/w/d/g"}, {"/w/d/f", "/w/a/g"}, {"/w/a/b", "/w/d/b"}, {"/w/d/e", "/w/a/e"}, {"/w/d/f", "/w/x/g"}, {"/w/x/f", "/w/d/g"}} {
		say("move", m[0], m[1], move(m[0], m[1]), "link", no(syscall.Link(m[0], m[1]+"l")))
	}
	for _, m := range [][2]string{{"/w/a/f", "/w/a/b/f"}, {"/w/a/f", "/w/d/f"}, {"/w/a/b", "/w/d/e"}, {"/w/a/f", "/w/d/e"}, {"/w/d/f", "/w/x/f"}} {
		say("exchange", m[0], m[1], exchange(m[0], m[1]))
	}
}

func dial(port int) string {
	fd, _ := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	defer syscall.Close(fd)
	return no(syscall.Connect(fd, &syscall.SockaddrInet4{Port: port, Addr: [4]byte{127, 0, 0, 1}}))
}

func bind(port, typ int) string {
	fd, _ := syscall.Socket(syscall.AF_INET, typ, 0)
	defer syscall.Close(fd)
	return no(syscall.Bind(fd, &syscall.SockaddrInet4{Port: port, Addr: [4]byte{127, 0, 0, 1}}))
}

func abstract(name string, typ int) string {
	fd, _ := syscall.Socket(1, typ, 0)
	defer syscall.Close(fd)
	return no(syscall.Connect(fd, &syscall.SockaddrUnix{Name: name}))
}

func sendto(name string) string {
	fd, _ := syscall.Socket(1, syscall.SOCK_DGRAM, 0)
	defer syscall.Close(fd)
	return no(syscall.Sendto(fd, []byte("x"), 0, &syscall.SockaddrUnix{Name: name}))
}

// child starts a sleeper from here and gives its pid.
func child() *exec.Cmd {
	c := exec.Command("/proc/self/exe", "case", "sleep")
	out, _ := c.StdoutPipe()
	c.Start()
	out.Read(make([]byte, 9))
	return c
}

func ioctls(path string, fd int) {
	var b [64]byte
	for _, c := range []uintptr{0x5401, 0x5451, 0x5450, 0x5421, 0x541b, 0x1268, 0x80081272, 2, 0x5413} {
		_, e := raw(syscall.SYS_IOCTL, uintptr(fd), c, uintptr(unsafe.Pointer(&b)))
		say("ioctl", path, fmt.Sprintf("%#x", c), "refused by the rules", e == 13)
	}
}

var cases = map[string]func(){
	"hello": func() { say("hello") },
	"sleep": func() { say("x"); time.Sleep(time.Minute) },
	"args": func() {
		say("version", fmt.Sprint(raw(444, 0, 0, 1)), fmt.Sprint(raw(444, 0, 8, 1)), fmt.Sprint(raw(444, ptr(u64s(1)), 0, 1)), fmt.Sprint(raw(444, 0, 0, 4)))
		say("errata", fmt.Sprint(raw(444, 0, 0, 2)))
		say("create", fmt.Sprint(raw(444, 0, 8, 0)), fmt.Sprint(raw(444, 8, 8, 0)), fmt.Sprint(raw(444, ptr(u64s(1)), 7, 0)), fmt.Sprint(raw(444, ptr(u64s(1)), 4097, 0)))
		for _, v := range [][]uint64{{0}, {0, 0, 0}, {1 << 16}, {1, 4}, {1, 0, 4}, {1, 0, 0, 1}, {1 << 40}} {
			_, e := create(v...)
			say("create", v, e)
		}
		for _, v := range [][]uint64{{1}, {0, 1}, {0, 0, 1}, {all, 3, 3, 0, 0}} {
			fd, e := create(v...)
			l, _ := os.Readlink(fmt.Sprint("/proc/self/fd/", fd))
			fl, _ := raw(syscall.SYS_FCNTL, uintptr(fd), 1, 0)
			fs, _ := raw(syscall.SYS_FCNTL, uintptr(fd), 3, 0)
			_, er := syscall.Read(fd, make([]byte, 9))
			_, ew := syscall.Write(fd, make([]byte, 9))
			say("create", v, e, l, fl, fs&3, no(er), no(ew))
			syscall.Close(fd)
		}
		fd, _ := create(rfile|rdir, 1)
		w, _ := syscall.Open("/w", 0x200000, 0)
		f, _ := syscall.Open("/w/a/f", 0, 0)
		ns, _ := syscall.Open("/proc/self/ns/net", 0, 0)
		var p [2]int
		syscall.Pipe(p[:])
		s, _ := syscall.Socket(1, 1, 0)
		say("add", addPath(fd, rfile, w), addPath(fd, rfile, w), addPath(fd, 0, w), addPath(fd, wfile, w), addPath(fd, refer, w), addPath(fd, rfile, 99), addPath(fd, 0, 99), addPath(fd, wfile, 99), addPath(99, rfile, w), addPath(w, rfile, w), addPath(f, rfile, w))
		say("add file", addPath(fd, rfile, f), addPath(fd, rdir, f), addPath(fd, rfile|rdir, f), "itself", addPath(fd, rfile, fd), "ns", addPath(fd, rfile, ns), "pipe", addPath(fd, rfile, p[0]), "socket", addPath(fd, rfile, s))
		say("add port", addPort(fd, 1, 80), addPort(fd, 1, 80), addPort(fd, 0, 80), addPort(fd, 2, 80), addPort(fd, 1, 65535), addPort(fd, 1, 65536), addPort(fd, 1, 0))
		b := u64s(rfile, 0)
		_, e1 := raw(445, uintptr(fd), 0, ptr(b), 0)
		_, e2 := raw(445, uintptr(fd), 3, ptr(b), 0)
		_, e3 := raw(445, uintptr(fd), 1, 8, 0)
		_, e4 := raw(445, uintptr(fd), 1, ptr(b), 1)
		say("add", e1, e2, e3, e4)
		_, e1 = raw(446, uintptr(fd), 1)
		_, e2 = raw(446, 99, 0)
		_, e3 = raw(446, uintptr(f), 0)
		_, e4 = raw(446, uintptr(w), 0)
		say("restrict", e1, e2, e3, e4)
		syscall.Setresuid(1000, 1000, 1000)
		_, e1 = raw(446, uintptr(fd), 0)
		_, e2 = raw(446, 99, 1)
		nnp()
		_, e3 = raw(446, uintptr(fd), 0)
		say("restrict as another", e1, e2, e3)
		n := 1
		for ; n < 40; n++ {
			if _, e := raw(446, uintptr(fd), 0); e != 0 {
				say("layer", n+1, e)
				break
			}
		}
		say("port 80", bind(80, 1), "81", bind(81, 1), "open", open("/w/a/f", 0), open("/w/x/f", 0), open("/proc/version", 0))
	},
	"nothing": func() { probe(); moves() },
	"empty": func() {
		restrict(all, 0, 0)
		probe()
		moves()
		say("exec", run("/w/self"), "ns", open("/proc/self/ns/net", 0), "proc", open("/proc/self/stat", 0), "null", open("/dev/null", 2))
		var p [2]int
		say("pipe", no(syscall.Pipe(p[:])), "again", open(fmt.Sprint("/proc/self/fd/", p[0]), 0), open(fmt.Sprint("/proc/self/fd/", p[1]), 1))
		say("mount", no(syscall.Mount("t", "/w/m", "tmpfs", 0, "")), no(syscall.Unmount("/w/m2", 0)), no(syscall.PivotRoot("/w", "/w/m")), "chroot", no(syscall.Chroot("/w")))
	},
	"read": func() {
		restrict(all, 0, 0, rule{"/w/a", rfile | rdir}, rule{"/w/d/f", rfile | wfile | trunc})
		probe()
		moves()
	},
	"some": func() {
		restrict(wfile|mkdir|rmfile, 0, 0, rule{"/w/a/b", wfile | mkdir | rmfile}, rule{"/w/d", mkdir})
		probe()
		moves()
	},
	"most": func() {
		restrict(all, 0, 0, rule{"/w", all &^ (wfile | rmdir | trunc | mkchar)}, rule{"/w/a/b", all}, rule{"/w/d/e", wfile})
		probe()
		moves()
		say("exec", run("/w/self"), run("/w/a/f"))
	},
	"noexec": func() {
		restrict(exe|rfile, 0, 0, rule{"/w", rfile}, rule{"/proc", rfile})
		say("exec", run("/w/self"), open("/w/self", 0))
	},
	"noread": func() {
		restrict(exe|rfile, 0, 0, rule{"/w", exe}, rule{"/proc", rfile})
		say("exec", run("/w/self"), open("/w/self", 0))
	},
	"script": func() {
		os.WriteFile("/w/a/s", []byte("#!/w/self hello\n"), 0755)
		say(run("/w/a/s"))
		restrict(exe, 0, 0, rule{"/w/a", exe})
		say(run("/w/a/s"), run("/w/self"))
	},
	"layers": func() {
		restrict(rfile|wfile, 0, 0, rule{"/w/a", rfile | wfile}, rule{"/w/d", rfile})
		probe()
		restrict(rfile|rdir, 0, 0, rule{"/w/a/b", rfile | rdir}, rule{"/w", rdir})
		say("a second")
		probe()
		moves()
	},
	"refer": func() {
		restrict(rfile, 0, 0, rule{"/w", rfile})
		moves()
	},
	"refer2": func() {
		restrict(rfile|refer, 0, 0, rule{"/w", rfile | refer})
		moves()
		restrict(0, 1, 0)
		say("a layer about ports")
		moves()
	},
	"refer3": func() {
		restrict(rfile|wfile|refer|mkreg|rmfile, 0, 0, rule{"/w/a", rfile | refer | mkreg | rmfile}, rule{"/w/d", rfile | wfile | refer | mkreg | rmfile}, rule{"/w/x", refer | mkreg})
		moves()
	},
	"refer4": func() {
		restrict(rfile|wfile|refer, 0, 0, rule{"/w", refer}, rule{"/w/a/f", rfile | wfile}, rule{"/w/d", rfile}, rule{"/w/a/b", wfile})
		moves()
	},
	"mounts": func() { // a rule on a directory holds in what is mounted below it, and one on what is mounted
		restrict(rfile|rdir, 0, 0, rule{"/w/a", rfile | rdir}, rule{"/w/m/sub", rfile})
		for _, p := range []string{"/w/a/t/f", "/w/a/t", "/w/m", "/w/m/f", "/w/m/sub/f", "/w/m/sub", "/w/x/bind/f", "/w/x/bind/sub/f"} {
			say(p, open(p, 0))
		}
	},
	"root": func() {
		restrict(rfile|wfile, 0, 0, rule{"/", rfile})
		say(open("/w/a/f", 0), open("/w/a/f", 1), open("/proc/self/stat", 0), open("/proc/self/comm", 1), open("/sys/class", 0), open("/dev/zero", 0), open("/dev/null", 1))
	},
	"proc": func() {
		restrict(rfile|wfile|rdir, 0, 0, rule{"/proc", rfile | rdir}, rule{"/dev/zero", rfile}, rule{"/proc/sys/kernel/ostype", rfile})
		say(open("/proc/self/stat", 0), open("/proc/self", 0), open("/proc/sys/kernel/ostype", 0), open("/proc/version", 0), open("/proc/self/comm", 1), open("/dev/zero", 0), open("/dev/null", 0))
	},
	"files": func() { // what is open stays as it is
		before, _ := os.OpenFile("/w/a/f", os.O_RDWR, 0)
		dir, _ := syscall.Open("/w/d", 0, 0)
		zero, _ := syscall.Open("/dev/zero", syscall.O_RDWR|syscall.O_NOCTTY, 0)
		restrict(all&^refer, 0, 0, rule{"/w/a", rfile | wfile}, rule{"/w/d", rfile | wfile | trunc}, rule{"/dev", rfile | wfile})
		after, _ := os.OpenFile("/w/a/b/f", os.O_RDWR, 0)
		third, _ := os.OpenFile("/w/d/f", os.O_RDWR, 0)
		say("before", no(before.Truncate(2)), "after", no(after.Truncate(2)), "third", no(third.Truncate(2)))
		fd, e := syscall.Openat(dir, "f", 0, 0)
		say("openat", fd > 0, no(e), "names", func() string {
			b := make([]byte, 999)
			n, e := syscall.ReadDirent(dir, b)
			return fmt.Sprint(n > 0) + no(e)
		}())
		say("again", open(fmt.Sprint("/proc/self/fd/", before.Fd()), 2), open(fmt.Sprint("/proc/self/fd/", before.Fd()), 0x202))
		ioctls("zero before", zero)
		z, _ := syscall.Open("/dev/zero", syscall.O_RDWR|syscall.O_NOCTTY, 0)
		ioctls("zero after", z)
		ioctls("file", int(after.Fd()))
		ioctls("pipe", func() int { var p [2]int; syscall.Pipe(p[:]); return p[0] }())
		syscall.Unlink("/w/a/b/f")
		say("one that is gone", open(fmt.Sprint("/proc/self/fd/", before.Fd()), 0))
	},
	"moved": func() { // out of what a mount shows of the tree
		os.Mkdir("/w/x/b2", 0777)
		say(no(syscall.Mount("/w/a/b", "/w/x/b2", "", syscall.MS_BIND, "")), no(os.Chdir("/w/x/b2/c")), no(os.Rename("/w/a/b/c", "/w/d/c")))
		try := func(rules ...rule) {
			done := make(chan int)
			go func() { // (a thread for each)
				runtime.LockOSThread()
				restrict(rfile|wfile, 0, 0, rules...)
				say(open("f", 0), open("f", 1), "by name", open("/w/d/c/f", 0), "..", open("../f", 0), "link", no(syscall.Link("f", "../g")), "make", open("n", syscall.O_CREAT))
				done <- 0
			}()
			<-done
		}
		try(rule{"/w/d", rfile})
		try(rule{"/w/x", rfile})
		try(rule{"/w/x", rfile}, rule{"/w/d", wfile})
		try(rule{"/w/a", rfile})
		try(rule{"/w/x/b2", wfile})
		try(rule{"/w", wfile})
		say(no(os.Chdir("/")), no(syscall.Unmount("/w/x/b2", 2)))
	},
	"net": func() {
		l, err := net.Listen("tcp4", "127.0.0.1:7000")
		if err != nil {
			say("BROKEN", err)
			return
		}
		defer l.Close()
		nnp()
		fd, _ := create(0, 3)
		addPort(fd, 1, 7001)
		addPort(fd, 2, 7000)
		addPort(fd, 3, 0)
		raw(446, uintptr(fd), 0)
		say("bind", bind(7001, 1), bind(7002, 1), bind(0, 1), bind(80, 1), "udp", bind(7002, 2), "connect", dial(7000), dial(7001), dial(7002))
		fd, _ = create(0, 1)
		addPort(fd, 1, 7003)
		raw(446, uintptr(fd), 0)
		say("bind", bind(7001, 1), bind(7003, 1), "connect", dial(7000), dial(7003), "files", open("/w/a/f", 2), no(syscall.Mount("t", "/w/x", "tmpfs", 0, "")))
	},
	"scope": func() {
		out := child()
		say("before", no(syscall.Kill(out.Process.Pid, 0)), abstract("@srv", 1), abstract("@dgr", 2), sendto("@dgr"), abstract("/w/srv", 1))
		dg, _ := syscall.Socket(1, 2, 0)
		syscall.Connect(dg, &syscall.SockaddrUnix{Name: "@dgr"})
		pid := os.Getpid()
		restrict(0, 0, 3)
		in := child()
		say("kill outside", no(syscall.Kill(out.Process.Pid, 0)), no(syscall.Kill(1, 0)), "inside", no(syscall.Kill(in.Process.Pid, 0)), "me", no(syscall.Kill(pid, 0)), "all", no(syscall.Kill(-1, 0)))
		say("abstract", abstract("@srv", 1), abstract("@dgr", 2), sendto("@dgr"), "named", abstract("/w/srv", 1), "connected", no(syscall.Sendto(dg, []byte("x"), 0, nil)))
		_, e := syscall.Write(dg, []byte("y"))
		say("connected", no(e))
		mine, _ := syscall.Socket(1, 1, 0)
		syscall.Bind(mine, &syscall.SockaddrUnix{Name: "@mine"})
		syscall.Listen(mine, 5)
		say("mine", abstract("@mine", 1))
		o, _ := exec.Command("/proc/self/exe", "case", "scope2", fmt.Sprint(pid), fmt.Sprint(in.Process.Pid)).CombinedOutput()
		fmt.Print(string(o))
		_, e = os.Readlink(fmt.Sprintf("/proc/%d/exe", out.Process.Pid))
		_, e2 := os.Readlink(fmt.Sprintf("/proc/%d/exe", in.Process.Pid))
		_, e3 := os.ReadFile(fmt.Sprintf("/proc/%d/stat", out.Process.Pid))
		say("look at", no(e), no(e2), no(e3))
		out2 := no(syscall.Kill(in.Process.Pid, 9))
		in.Wait()
		say("end", out2)
	},
	"scope2": func() {
		say("from below: up", no(kill(os.Args[3])), "beside", no(kill(os.Args[4])), abstract("@mine", 1), abstract("@srv", 1))
		restrict(0, 0, 3)
		say("with a layer more: up", no(kill(os.Args[3])), "beside", no(kill(os.Args[4])), abstract("@mine", 1))
	},
	"trace": func() { // any domain keeps from looking outside
		out := child()
		_, e := os.Readlink(fmt.Sprintf("/proc/%d/exe", out.Process.Pid))
		restrict(rfile, 0, 0, rule{"/", rfile})
		in := child()
		_, e1 := os.Readlink(fmt.Sprintf("/proc/%d/exe", out.Process.Pid))
		_, e2 := os.Readlink(fmt.Sprintf("/proc/%d/exe", in.Process.Pid))
		_, e3 := os.Readlink("/proc/1/exe")
		say(no(e), no(e1), no(e2), no(e3), "kill", no(syscall.Kill(out.Process.Pid, 9)), no(syscall.Kill(in.Process.Pid, 9)))
	},
	"threads": func() { // only the thread, and what it starts
		nnp()
		done := make(chan string)
		go func() { runtime.LockOSThread(); restrict(rfile, 0, 0); done <- open("/w/a/f", 0) }()
		say("the thread", <-done, "another", open("/w/a/f", 0))
		tid := make(chan int)
		other := syscall.Gettid()
		go func() {
			runtime.LockOSThread()
			restrict(0, 0, 2)
			_, e := raw(syscall.SYS_TGKILL, uintptr(os.Getpid()), uintptr(other), 0)
			_, e2 := raw(syscall.SYS_KILL, uintptr(os.Getpid()), 0)
			say("signal a thread of the same process", e, e2)
			tid <- 0
		}()
		<-tid
	},
}

func kill(pid string) error {
	var n int
	fmt.Sscan(pid, &n)
	return syscall.Kill(n, 0)
}

func main() {
	if len(os.Args) > 2 && os.Args[1] == "hello" { // the script
		say("hello", os.Args[2:])
		return
	}
	if len(os.Args) > 2 && os.Args[1] == "case" {
		runtime.LockOSThread()
		syscall.Umask(0)
		cases[os.Args[2]]()
		return
	}
	for _, d := range []string{"/proc", "/dev", "/sys", "/w"} {
		os.Mkdir(d, 0755)
	}
	syscall.Mount("proc", "/proc", "proc", 0, "")
	syscall.Mount("dev", "/dev", "devtmpfs", 0, "")
	syscall.Mount("sys", "/sys", "sysfs", 0, "")
	up := [40]byte{'l', 'o', 16: 1}
	s, _ := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, 0)
	raw(syscall.SYS_IOCTL, uintptr(s), 0x8914, uintptr(unsafe.Pointer(&up)))
	syscall.Close(s)
	say("== START")
	var names []string
	for n := range cases {
		if n != "hello" && n != "sleep" && n != "scope2" {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	self, _ := os.ReadFile("/proc/self/exe")
	for _, n := range names {
		syscall.Mount("w", "/w", "tmpfs", 0, "mode=777")
		tree()
		os.WriteFile("/w/self", self, 0755)
		os.MkdirAll("/w/a/t", 0777)
		syscall.Mount("t", "/w/a/t", "tmpfs", 0, "")
		os.WriteFile("/w/a/t/f", nil, 0644)
		syscall.Mount("t", "/w/m", "tmpfs", 0, "")
		os.MkdirAll("/w/m/sub", 0777)
		os.WriteFile("/w/m/f", nil, 0644)
		os.WriteFile("/w/m/sub/f", nil, 0644)
		os.Mkdir("/w/x/bind", 0777)
		syscall.Mount("/w/m", "/w/x/bind", "", syscall.MS_BIND, "")
		if n == "scope" {
			for _, a := range []string{"@srv", "/w/srv"} {
				if _, err := net.Listen("unix", a); err != nil {
					say("BROKEN", err)
				}
			}
			net.ListenPacket("unixgram", "@dgr")
		}
		say("--", n)
		c := exec.Command("/proc/self/exe", "case", n)
		c.Stdin, _ = os.Open("/dev/null")
		c.Stdout, c.Stderr = os.Stdout, os.Stdout
		if err := c.Run(); err != nil {
			say("BROKEN", n, err)
		}
		var left []string
		filepath.Walk("/w", func(p string, i os.FileInfo, err error) error {
			if err == nil && !i.IsDir() {
				left = append(left, strings.TrimPrefix(p, "/w/"))
			}
			return nil
		})
		say("left", left)
		for _, m := range []string{"/w/x/bind", "/w/m", "/w/a/t", "/w"} {
			if err := syscall.Unmount(m, 2); err != nil {
				say("umount", m, no(err))
			}
		}
	}
	say("== END")
	syscall.Sync()
	syscall.Reboot(syscall.LINUX_REBOOT_CMD_POWER_OFF)
}
