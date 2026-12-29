// Command mq says what POSIX message queues do: the calls, their limits, the
// notifications and the file system. scripts/m11.py runs it as init on Cookie
// and on Linux, and compares.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"sort"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const (
	rd, wr, rw    = syscall.O_RDONLY, syscall.O_WRONLY, syscall.O_RDWR
	creat, excl   = syscall.O_CREAT, syscall.O_EXCL
	nonblock      = syscall.O_NONBLOCK
	newIPC        = 0x08000000
	mqMax, mqSize = 10, 8192
)

func no(err error) int {
	switch e := err.(type) {
	case nil:
		return 0
	case *os.PathError:
		return no(e.Err)
	case *os.LinkError:
		return no(e.Err)
	case *os.SyscallError:
		return no(e.Err)
	case syscall.Errno:
		return int(e)
	}
	return -1
}

func say(v ...any) { fmt.Println(append([]any{" "}, v...)...) }

func call(n int, a ...uintptr) (int, int) {
	a = append(a, 0, 0, 0, 0, 0)
	r, _, e := syscall.Syscall6(uintptr(nrOpen+n), a[0], a[1], a[2], a[3], a[4], 0)
	return int(r), int(e)
}

func cstr(s string) uintptr { p, _ := syscall.BytePtrFromString(s); return uintptr(unsafe.Pointer(p)) }

type attr struct{ flags, most, size, now, r0, r1, r2, r3 int64 }

func open(name string, flags int, mode uint32, at ...int64) (int, int) {
	p, _ := syscall.BytePtrFromString(name)
	var a *attr
	if len(at) > 0 {
		a = &attr{most: at[0], size: at[1]}
	}
	r, _, e := syscall.Syscall6(nrOpen, uintptr(unsafe.Pointer(p)), uintptr(flags), uintptr(mode), uintptr(unsafe.Pointer(a)), 0, 0)
	return int(r), int(e)
}

// try opens and closes: only the error matters.
func try(name string, flags int, mode uint32, at ...int64) int {
	fd, e := open(name, flags, mode, at...)
	if e == 0 {
		syscall.Close(fd)
	}
	return e
}

func must(name string, flags int, at ...int64) int {
	fd, e := open(name, flags, 0600, at...)
	if e != 0 {
		say("BROKEN open", name, e)
	}
	return fd
}

func unlink(name string) int {
	p, _ := syscall.BytePtrFromString(name)
	_, _, e := syscall.Syscall(nrOpen+1, uintptr(unsafe.Pointer(p)), 0, 0)
	return int(e)
}

func until(d time.Duration) *syscall.Timespec {
	ts := syscall.NsecToTimespec(time.Now().Add(d).UnixNano())
	return &ts
}

func send(fd int, s string, prio uint32, ts *syscall.Timespec) int {
	b := append([]byte(s), 0)
	_, _, e := syscall.Syscall6(nrOpen+2, uintptr(fd), uintptr(unsafe.Pointer(&b[0])), uintptr(len(s)), uintptr(prio), uintptr(unsafe.Pointer(ts)), 0)
	return int(e)
}

func recv(fd, room int, ts *syscall.Timespec) string {
	b := make([]byte, room+1)
	var prio uint32
	r, _, e := syscall.Syscall6(nrOpen+3, uintptr(fd), uintptr(unsafe.Pointer(&b[0])), uintptr(room), uintptr(unsafe.Pointer(&prio)), uintptr(unsafe.Pointer(ts)), 0)
	if e != 0 {
		return fmt.Sprint("errno ", int(e))
	}
	s := string(b[:r])
	if len(s) > 20 {
		s = fmt.Sprint(len(s), " bytes")
	}
	return fmt.Sprintf("%q/%d", s, prio)
}

func getattr(fd int) string {
	var a attr
	_, _, e := syscall.Syscall(nrOpen+5, uintptr(fd), 0, uintptr(unsafe.Pointer(&a)))
	return fmt.Sprint(int(e), a)
}

func setattr(fd int, flags int64) string {
	n, a := attr{flags: flags, most: 77, size: 88, now: 99}, attr{}
	_, _, e := syscall.Syscall(nrOpen+5, uintptr(fd), uintptr(unsafe.Pointer(&n)), uintptr(unsafe.Pointer(&a)))
	return fmt.Sprint(int(e), a)
}

type sigevent struct {
	val      uint64
	sig, how int32
	_        [6]uint64
}

func notify(fd int, ev *sigevent) int {
	_, _, e := syscall.Syscall(nrOpen+4, uintptr(fd), uintptr(unsafe.Pointer(ev)), 0)
	return int(e)
}

func text(path string) string { b, e := os.ReadFile(path); return fmt.Sprintf("%q %d", b, no(e)) }

func poll(fd int) string {
	p := struct {
		fd      int32
		ev, rev int16
	}{int32(fd), 0x7f, 0}
	var ts syscall.Timespec
	n, _, _ := syscall.Syscall6(ppoll, uintptr(unsafe.Pointer(&p)), 1, uintptr(unsafe.Pointer(&ts)), 0, 0, 0)
	return fmt.Sprintf("%d/%#x", n, p.rev)
}

var mapGid bool

// as runs step what of this program as a user, or in new namespaces.
func as(what string, uid uint32, flags uintptr) {
	c := exec.Command("/proc/self/exe", what)
	c.Env = []string{"MQ=1"}
	c.Stdout, c.Stderr = os.Stdout, os.Stderr
	c.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uid, Gid: uid}, Cloneflags: flags}
	if flags&syscall.CLONE_NEWUSER != 0 {
		c.SysProcAttr.Credential = nil
		c.SysProcAttr.UidMappings = []syscall.SysProcIDMap{{Size: 1, HostID: 0}}
		if mapGid { // (without, nothing can be made: the group has no number there)
			c.SysProcAttr.GidMappings = c.SysProcAttr.UidMappings
		}
	}
	if e := c.Run(); e != nil {
		say(what, e)
	}
}

func ls(dir string) string {
	l, e := os.ReadDir(dir)
	var s []string
	for _, x := range l {
		s = append(s, x.Name())
	}
	sort.Strings(s)
	return fmt.Sprint(s, no(e))
}

var children = map[string]func(){
	"user": func() {
		say(try("root", rd, 0), try("root", rw, 0), try("mine", creat|rw, 0600), try("mine", rw, 0), unlink("root"), unlink("mine"))
		say(try("big", creat|rw, 0600, 11, 100), try("big", creat|rw, 0600, 10, 8193), try("big", creat|rw, 0600, 10, 8192), unlink("big"))
		say(try("shared", rd, 0), try("shared", wr, 0), try("shared", rw, 0))
		n := 0
		for ; n < 50; n++ {
			if _, e := open(fmt.Sprint("n", n), creat|rw, 0600); e != 0 {
				say("after", n, "errno", e)
				break
			}
		}
		say(unlink("n0"), try("again", creat|rw, 0600))
		for i := range n {
			unlink(fmt.Sprint("n", i))
		}
		say(try("again", creat|rw, 0600), no(os.WriteFile("/proc/sys/fs/mqueue/msg_max", []byte("5"), 0)))
	},
	"space": func() {
		say(try("root", rd, 0), unlink("root"), try("here", creat|rw, 0600), try("here", rd, 0))
		say("mounted before", ls("/mq"))
		say(no(syscall.Mount("mqueue", "/t", "mqueue", 0, "")), ls("/t"))
		say(text("/proc/sys/fs/mqueue/msg_max"), no(os.WriteFile("/proc/sys/fs/mqueue/msg_max", []byte("5"), 0)), text("/proc/sys/fs/mqueue/msg_max"))
		if fd, e := open("five", creat|rw, 0600); e != 0 {
			say("errno", e)
		} else {
			say(getattr(fd))
		}
	},
	"inherited": func() { // descriptor 3 was opened by the parent
		say(getattr(3), send(3, "from the child", 1, nil))
		say(notify(3, &sigevent{sig: 10}))
	},
}

var steps = []struct {
	name string
	f    func()
}{
	{"open", func() {
		say(try("a", rd, 0), try("a", creat|rd, 0600), try("a", rd, 0), try("a", creat|excl|rd, 0600), try("a", 3, 0), try("a", creat|3, 0), try("b", creat|3, 0600), unlink("b"))
		say(try("", creat|rd, 0600), try("/a", rd, 0), try("x/y", creat, 0600), try(".", rd, 0), try("..", rd, 0), try(strings.Repeat("n", 255), creat, 0600), try(strings.Repeat("n", 256), creat, 0600))
		say(unlink(strings.Repeat("n", 255)), unlink("none"), unlink(""), unlink("/a"), unlink("."), unlink("a"), unlink("a"))
		_, e := call(0, 1, rd)
		_, e1 := call(1, 1)
		_, e2 := call(0, cstr("a"), creat|rw, 0600, 1)
		say(e, e1, e2)
		fd := must("f", creat|rw)
		fl, _, _ := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_GETFD, 0)
		gl, _, _ := syscall.Syscall(syscall.SYS_FCNTL, uintptr(fd), syscall.F_GETFL, 0)
		say(fl, gl&0xfff, getattr(fd), unlink("f"), getattr(fd), try("f", rd, 0))
		syscall.Close(fd)
	}},
	{"attributes", func() {
		for _, a := range [][2]int64{{0, 10}, {10, 0}, {-1, 10}, {10, -1}, {1, 1}, {65536, 1}, {65537, 1}, {1, 16777216}, {1, 16777217}, {5, 819200}} {
			fd, e := open("q", creat|rw, 0600, a[0], a[1])
			if say(a, e); e == 0 {
				say(getattr(fd))
				syscall.Close(fd)
				unlink("q")
			}
		}
		fd := must("q", creat|rw, 3, 30)
		say(setattr(fd, nonblock), getattr(fd), recv(fd, 30, nil), setattr(fd, 0), setattr(fd, 1), setattr(fd, nonblock|2), getattr(fd))
		say(getattr(99), getattr(0), setattr(99, 1))
		syscall.Close(fd)
		unlink("q")
	}},
	{"order", func() {
		fd := must("q", creat|rw|nonblock, 6, 30)
		for i, p := range []uint32{1, 5, 1, 32767, 0, 5} {
			fmt.Print(" ", send(fd, fmt.Sprint("m", i), p, nil))
		}
		say(send(fd, "x", 0, nil), send(fd, "x", 32768, nil), poll(fd), getattr(fd))
		for range 7 {
			fmt.Print(" ", recv(fd, 30, nil))
		}
		say(poll(fd))
		say(send(fd, "", 0, nil), send(fd, strings.Repeat("x", 30), 0, nil), send(fd, strings.Repeat("x", 31), 0, nil), recv(fd, 29, nil), recv(fd, 100, nil), recv(fd, 100, nil), recv(fd, 100, nil))
		_, e := call(2, uintptr(fd), 1, 5)
		_, e1 := call(3, uintptr(fd), 1, 30)
		say(e, e1, send(fd, "lost", 0, nil))
		_, e = call(3, uintptr(fd), 1, 30)
		say(e, recv(fd, 30, nil))
		r, w := must("q", rd), must("q", wr)
		say(send(r, "x", 0, nil), recv(w, 30, nil), send(0, "x", 0, nil), recv(99, 30, nil))
		say(unlink("q"))
	}},
	{"time", func() {
		fd := must("q", creat|rw, 1, 30)
		at := time.Now()
		say(recv(fd, 30, until(100*time.Millisecond)), time.Since(at) >= 99*time.Millisecond, recv(fd, 30, until(-time.Second)), recv(fd, 30, &syscall.Timespec{Sec: -1}), recv(fd, 30, &syscall.Timespec{Nsec: 1e9}))
		say(send(fd, "a", 0, until(-time.Second)), send(fd, "b", 0, until(-time.Second)), send(fd, "b", 0, until(60*time.Millisecond)), send(fd, "b", 0, &syscall.Timespec{Nsec: -1}), recv(fd, 30, &syscall.Timespec{Nsec: -1}), recv(fd, 30, until(-time.Second)))
		_, e := call(3, uintptr(fd), 0, 30, 0, 1)
		say(e, unlink("q"))
	}},
	{"waiting", func() {
		fd := must("q", creat|rw, 2, 30)
		c := make(chan string)
		go func() { c <- recv(fd, 30, nil) }()
		time.Sleep(80 * time.Millisecond)
		say(send(fd, "first", 3, nil), <-c, getattr(fd))
		say(send(fd, "a", 1, nil), send(fd, "b", 1, nil))
		go func() { c <- fmt.Sprint(send(fd, "urgent", 9, nil)) }()
		time.Sleep(80 * time.Millisecond)
		say(recv(fd, 30, nil), <-c, recv(fd, 30, nil), recv(fd, 30, nil), getattr(fd))
		for i := range 3 {
			go func() { c <- recv(fd, 30, nil) }()
			time.Sleep(time.Duration(60) * time.Millisecond)
			_ = i
		}
		for i := range 3 { // the longest waiting first
			send(fd, fmt.Sprint(i), 0, nil)
			fmt.Print(" ", <-c)
		}
		n := 0
		go func() {
			for i := range 2000 {
				send(fd, fmt.Sprint(i), 0, nil)
			}
			c <- "sent"
		}()
		for i := range 2000 {
			if recv(fd, 30, nil) == fmt.Sprintf("%q/0", fmt.Sprint(i)) {
				n++
			}
		}
		say(<-c, n, getattr(fd))
		unlink("q")
		syscall.Close(fd)
	}},
	{"notify", func() {
		fd := must("q", creat|rw|nonblock, 4, 30)
		ch := make(chan os.Signal, 9)
		signal.Notify(ch, syscall.SIGUSR1)
		got := func() string {
			select {
			case s := <-ch:
				return s.String()
			case <-time.After(200 * time.Millisecond):
				return "nothing"
			}
		}
		say(notify(fd, &sigevent{sig: 10}), notify(fd, &sigevent{sig: 10}), notify(fd, &sigevent{how: 1}), text("/mq/q"))
		say(send(fd, "a", 0, nil), got(), text("/mq/q"), send(fd, "b", 0, nil), got())
		say(notify(fd, &sigevent{sig: 10}), send(fd, "c", 0, nil), got(), recv(fd, 30, nil), recv(fd, 30, nil), recv(fd, 30, nil), send(fd, "d", 0, nil), got(), recv(fd, 30, nil))
		say(notify(fd, &sigevent{sig: 10}), notify(fd, nil), notify(fd, nil), send(fd, "e", 0, nil), got(), recv(fd, 30, nil))
		say(notify(fd, &sigevent{how: 1}), text("/mq/q"), send(fd, "e", 0, nil), got(), recv(fd, 30, nil), text("/mq/q"))
		say(notify(fd, &sigevent{sig: 65}), notify(fd, &sigevent{sig: -1}), notify(fd, &sigevent{how: 3}), notify(fd, &sigevent{how: 4, sig: 10}), notify(99, &sigevent{sig: 10}), notify(0, nil), notify(fd, &sigevent{sig: 0}), notify(fd, nil))
		// any close by the owner ends it
		say(notify(fd, &sigevent{sig: 10}))
		syscall.Close(must("q", rd))
		say(text("/mq/q"), notify(fd, &sigevent{sig: 10}))
		c := exec.Command("/proc/self/exe", "inherited")
		c.Env, c.Stdout = []string{"MQ=1"}, os.Stdout
		c.ExtraFiles = []*os.File{os.NewFile(uintptr(must("q", rw)), "q")}
		say(no(c.Run()), got(), recv(fd, 30, nil))
		// a waiting receiver gets it, not the owner
		setattr(fd, 0)
		say(notify(fd, &sigevent{sig: 10}))
		s := make(chan string)
		go func() { s <- recv(fd, 30, nil) }()
		time.Sleep(80 * time.Millisecond)
		say(send(fd, "f", 0, nil), <-s, got(), send(fd, "g", 0, nil), got(), recv(fd, 30, nil))
		unlink("q")
	}},
	{"thread", func() { // what the C library makes of SIGEV_THREAD
		fd := must("q", creat|rw|nonblock, 4, 30)
		s, _ := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_RAW|syscall.SOCK_NONBLOCK, 0)
		u, _ := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
		cookie := []byte("0123456789abcdef0123456789abcde")
		cookie = append(cookie, 7)
		ev := func(fd int) *sigevent {
			return &sigevent{val: uint64(uintptr(unsafe.Pointer(&cookie[0]))), sig: int32(fd), how: 2}
		}
		b := make([]byte, 100)
		read := func() string { n, e := syscall.Read(s, b); return fmt.Sprintf("%d %d %q", n, no(e), b[:max(n, 0)]) }
		say(notify(fd, ev(99)), notify(fd, ev(u)), notify(fd, ev(fd)), notify(fd, &sigevent{val: 1, sig: int32(s), how: 2}), notify(fd, ev(s)), read())
		say(send(fd, "a", 0, nil), read(), read(), recv(fd, 30, nil))
		say(notify(fd, ev(s)), text("/mq/q"), notify(fd, nil), read())
		syscall.Close(s)
		syscall.Close(u)
		unlink("q")
	}},
	{"files", func() {
		fd := must("q", creat|rw, 4, 30)
		var st syscall.Stat_t
		var sf syscall.Statfs_t
		say(no(syscall.Stat("/mq/q", &st)), fmt.Sprintf("%o %d %d", st.Mode, st.Size, st.Nlink), no(syscall.Fstat(fd, &st)), st.Size, no(syscall.Statfs("/mq", &sf)), fmt.Sprintf("%#x", sf.Type), sf.Bsize, sf.Namelen, no(syscall.Stat("/mq", &st)), fmt.Sprintf("%o", st.Mode))
		send(fd, "twelve bytes", 0, nil)
		b := make([]byte, 10)
		n, e := syscall.Read(fd, b)
		m, e1 := syscall.Write(fd, b)
		say(ls("/mq"), text("/mq/q"), n, no(e), string(b), m, no(e1))
		_, e = syscall.Mmap(fd, 0, 4096, 1, syscall.MAP_SHARED)
		say(no(e), no(os.Mkdir("/mq/d", 0700)), no(os.Symlink("x", "/mq/s")), no(os.Rename("/mq/q", "/mq/r")), no(os.Link("/mq/q", "/mq/l")), no(syscall.Mknod("/mq/f", syscall.S_IFIFO|0600, 0)))
		f, e := os.OpenFile("/mq/new", os.O_CREATE|os.O_RDWR, 0640)
		say(no(e), getattr(int(f.Fd())), ls("/mq"), send(int(f.Fd()), "x", 0, nil), text("/mq/new"))
		l, _ := os.Readlink(fmt.Sprint("/proc/self/fd/", fd))
		say(l, no(os.Chmod("/mq/q", 0400)), no(os.Remove("/mq/new")), try("new", rd, 0), no(os.Remove("/mq/q")), ls("/mq"), recv(fd, 30, nil))
		say(no(syscall.Mount("m2", "/t", "mqueue", 0, "")), try("q", creat|rw, 0600), ls("/t"), ls("/mq"), no(syscall.Unmount("/t", 0)), no(syscall.Mount("m2", "/t", "mqueue", 0, "x=1")), unlink("q"))
		d, e := os.ReadFile("/proc/filesystems")
		say(strings.Contains(string(d), "nodev\tmqueue\n"), no(e))
	}},
	{"limits", func() {
		for _, f := range []string{"queues_max", "msg_max", "msgsize_max", "msg_default", "msgsize_default"} {
			p := "/proc/sys/fs/mqueue/" + f
			old, _ := os.ReadFile(p)
			say(f, text(p))
			for _, v := range []string{"-1", "0", "1", "127", "128", "65537", "16777217"} {
				fmt.Print(" ", v, ":", no(os.WriteFile(p, []byte(v), 0)))
			}
			fmt.Println()
			os.WriteFile(p, old, 0)
		}
		os.WriteFile("/proc/sys/fs/mqueue/msg_default", []byte("3"), 0)
		os.WriteFile("/proc/sys/fs/mqueue/msgsize_default", []byte("300"), 0)
		say(getattr(must("d", creat|rw)), unlink("d"))
		os.WriteFile("/proc/sys/fs/mqueue/msg_max", []byte("2"), 0)
		say(getattr(must("d", creat|rw)), unlink("d"))
		for f, v := range map[string]string{"msg_default": "10", "msgsize_default": "8192", "msg_max": "10"} {
			os.WriteFile("/proc/sys/fs/mqueue/"+f, []byte(v), 0)
		}
		b, _ := os.ReadFile("/proc/self/limits")
		for _, l := range strings.Split(string(b), "\n") {
			if strings.Contains(l, "msgqueue") {
				say(l)
			}
		}
	}},
	{"others", func() {
		must("root", creat|rw)
		syscall.Umask(0)
		fd, _ := open("shared", creat|rw, 0444)
		syscall.Close(fd)
		as("user", 1000, 0)
		as("space", 0, newIPC|syscall.CLONE_NEWNS)
		as("space", 0, newIPC|syscall.CLONE_NEWNS|syscall.CLONE_NEWUSER)
		mapGid = true
		as("space", 0, newIPC|syscall.CLONE_NEWNS|syscall.CLONE_NEWUSER)
		say(ls("/mq"), unlink("root"), unlink("shared"), unlink("again"))
	}},
}

func main() {
	if os.Getenv("MQ") != "" {
		children[os.Args[1]]()
		return
	}
	for _, d := range []string{"/proc", "/sys", "/t", "/dev", "/mq"} {
		os.Mkdir(d, 0755)
	}
	syscall.Mknod("/dev/null", syscall.S_IFCHR|0666, 1<<8|3)
	syscall.Chmod("/dev/null", 0666)
	syscall.Mount("proc", "/proc", "proc", 0, "")
	if e := syscall.Mount("mqueue", "/mq", "mqueue", 0, ""); e != nil {
		fmt.Println("BROKEN mount", e)
	}
	fmt.Println("== START")
	for _, s := range steps {
		fmt.Println("--", s.name)
		s.f()
	}
	fmt.Println("== END")
	syscall.Sync()
	syscall.Reboot(syscall.LINUX_REBOOT_CMD_POWER_OFF)
}
