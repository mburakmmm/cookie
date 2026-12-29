// Command notify says which events inotify gives for what is done to files.
// scripts/m11.py runs it as init on Cookie and on Linux, and compares.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const (
	all                                = 0xfff
	onlydir, dontFollow, excl          = 0x1000000, 0x2000000, 0x4000000
	maskCreate, maskAdd, isdir, onesht = 0x10000000, 0x20000000, 0x40000000, 0x80000000
)

var names = []string{"ACCESS", "MODIFY", "ATTRIB", "CLOSE_WRITE", "CLOSE_NOWRITE", "OPEN", "MOVED_FROM", "MOVED_TO", "CREATE", "DELETE", "DELETE_SELF", "MOVE_SELF",
	"", "UNMOUNT", "OVERFLOW", "IGNORED"}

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

type watcher struct {
	fd      int
	cookies map[uint32]int
}

func open(flags int) *watcher {
	fd, e := syscall.InotifyInit1(flags)
	if e != nil {
		say("BROKEN init", e)
	}
	return &watcher{fd, map[uint32]int{}}
}

func (w *watcher) add(path string, mask uint32) string {
	wd, e := syscall.InotifyAddWatch(w.fd, path, mask)
	return fmt.Sprint(wd, "/", no(e))
}

func (w *watcher) rm(wd int) int { _, e := syscall.InotifyRmWatch(w.fd, uint32(wd)); return no(e) }

func (w *watcher) read(n int) (string, int) {
	b := make([]byte, n)
	r, e := syscall.Read(w.fd, b)
	if e != nil {
		return "", no(e)
	}
	var o []string
	for at := 0; at < r; {
		h := (*[4]uint32)(unsafe.Pointer(&b[at]))
		s := fmt.Sprint(int32(h[0]), ":")
		var m []string
		for i, n := range names {
			if h[1]>>i&1 != 0 {
				m = append(m, n)
			}
		}
		if h[1]&isdir != 0 {
			m = append(m, "DIR")
		}
		if x := h[1] &^ (0xffff | isdir); x != 0 {
			m = append(m, fmt.Sprintf("%#x", x))
		}
		s += strings.Join(m, "+")
		if h[3] > 0 {
			s += fmt.Sprintf(" %s(%d)", strings.TrimRight(string(b[at+16:at+16+int(h[3])]), "\x00"), h[3])
		}
		if h[2] != 0 {
			if w.cookies[h[2]] == 0 {
				w.cookies[h[2]] = len(w.cookies) + 1
			}
			s += fmt.Sprint(" #", w.cookies[h[2]])
		}
		o = append(o, s)
		at += 16 + int(h[3])
	}
	return strings.Join(o, " | "), 0
}

func (w *watcher) say(what string) {
	s, e := w.read(1 << 16)
	fmt.Printf("  %-22s %d %s\n", what+":", e, s)
}

func (w *watcher) queued() int {
	n := int32(-1)
	syscall.Syscall(syscall.SYS_IOCTL, uintptr(w.fd), 0x541B, uintptr(unsafe.Pointer(&n)))
	return int(n)
}

func (w *watcher) poll(ms int) int {
	ep, _ := syscall.EpollCreate1(0)
	defer syscall.Close(ep)
	syscall.EpollCtl(ep, syscall.EPOLL_CTL_ADD, w.fd, &syscall.EpollEvent{Events: syscall.EPOLLIN})
	ev := make([]syscall.EpollEvent, 1)
	n, _ := syscall.EpollWait(ep, ev, ms)
	return n
}

func write(path, s string) int { return no(os.WriteFile(path, []byte(s), 0644)) }

func files(w *watcher, d string) {
	do := func(what string, f func() error) {
		e := no(f())
		w.say(fmt.Sprint(what, "=", e))
	}
	var f *os.File
	do("create", func() (e error) { f, e = os.OpenFile(d+"/a", os.O_CREATE|os.O_RDWR, 0600); return })
	do("write", func() error { _, e := f.WriteString("hello world"); return e })
	do("write twice", func() error { f.WriteString("x"); _, e := f.WriteString("y"); return e })
	do("write nothing", func() error { _, e := syscall.Write(int(f.Fd()), nil); return e })
	do("pwrite", func() error { _, e := f.WriteAt([]byte("H"), 0); return e })
	do("pread", func() error { _, e := f.ReadAt(make([]byte, 3), 0); return e })
	do("read at the end", func() error { _, e := syscall.Read(int(f.Fd()), make([]byte, 3)); return e })
	do("ftruncate", func() error { return f.Truncate(3) })
	do("fchmod", func() error { return f.Chmod(0644) })
	do("fchown", func() error { return f.Chown(1, 1) })
	do("futimes", func() error {
		return syscall.Futimes(int(f.Fd()), []syscall.Timeval{{Sec: 1}, {Sec: 2}})
	})
	do("fsync", func() error { return f.Sync() })
	do("dup, close", func() error { n, e := syscall.Dup(int(f.Fd())); syscall.Close(n); return e })
	do("close", func() error { return f.Close() })
	do("open read", func() (e error) { f, e = os.Open(d + "/a"); return })
	do("read", func() error { _, e := f.Read(make([]byte, 2)); return e })
	do("close", func() error { return f.Close() })
	do("open trunc", func() (e error) { f, e = os.OpenFile(d+"/a", os.O_WRONLY|os.O_TRUNC, 0); return })
	do("close", func() error { return f.Close() })
	do("path only", func() error { n, e := syscall.Open(d+"/a", 0x200000, 0); syscall.Close(n); return e })
	do("truncate", func() error { return os.Truncate(d+"/a", 100) })
	do("chmod", func() error { return os.Chmod(d+"/a", 0640) })
	do("chown", func() error { return os.Chown(d+"/a", 0, 0) })
	for _, x := range []struct {
		what string
		a, m int64
	}{{"utimes", 1, 1}, {"atime only", 1, 1<<30 - 2}, {"mtime only", 1<<30 - 2, 1}, {"no time", 1<<30 - 2, 1<<30 - 2}} {
		do(x.what, func() error {
			return syscall.UtimesNano(d+"/a", []syscall.Timespec{{Sec: 5, Nsec: x.a}, {Sec: 5, Nsec: x.m}})
		})
	}
	do("stat", func() error { _, e := os.Stat(d + "/a"); return e })
	do("link", func() error { return os.Link(d+"/a", d+"/b") })
	do("symlink", func() error { return os.Symlink("a", d+"/l") })
	do("through symlink", func() error { _, e := os.ReadFile(d + "/l"); return e })
	do("readlink", func() error { _, e := os.Readlink(d + "/l"); return e })
	do("lchown", func() error { return os.Lchown(d+"/l", 2, 2) })
	do("rename", func() error { return os.Rename(d+"/a", d+"/a-longer-name") })
	do("rename over", func() error { return os.Rename(d+"/l", d+"/b") })
	do("rename same", func() error { return os.Rename(d+"/b", d+"/b") })
	do("mkdir", func() error { return os.Mkdir(d+"/dir", 0755) })
	do("chmod dir", func() error { return os.Chmod(d+"/dir", 0700) })
	do("in a dir below", func() error { return os.WriteFile(d+"/dir/x", []byte("1"), 0600) })
	do("list dir below", func() error { _, e := os.ReadDir(d + "/dir"); return e })
	do("list", func() error { _, e := os.ReadDir(d); return e })
	do("move into dir", func() error { return os.Rename(d+"/b", d+"/dir/b") })
	do("move out", func() error { return os.Rename(d+"/dir/b", d+"/c") })
	do("rename dir", func() error { return os.Rename(d+"/dir", d+"/dir2") })
	do("exchange", func() error {
		a, _ := syscall.BytePtrFromString(d + "/dir2")
		b, _ := syscall.BytePtrFromString(d + "/c")
		at := -100
		_, _, e := syscall.Syscall6(sysRenameat2, uintptr(at), uintptr(unsafe.Pointer(a)), uintptr(at), uintptr(unsafe.Pointer(b)), 2, 0)
		if e != 0 {
			return e
		}
		return nil
	})
	do("mkfifo", func() error { return syscall.Mkfifo(d+"/fifo", 0600) })
	do("fifo", func() error {
		f, e := os.OpenFile(d+"/fifo", os.O_RDWR, 0)
		f.WriteString("abc")
		f.Read(make([]byte, 3))
		f.Close()
		return e
	})
	do("rmdir full", func() error { return syscall.Rmdir(d + "/c") })
	os.Remove(d + "/c/x")
	w.say("in c")
	do("rmdir", func() error { return syscall.Rmdir(d + "/c") })
	do("unlink", func() error { return os.Remove(d + "/fifo") })
	do("open, unlink", func() (e error) { f, e = os.OpenFile(d+"/a-longer-name", os.O_RDWR, 0); os.Remove(f.Name()); return })
	do("write unlinked", func() error { _, e := f.WriteString("z"); return e })
	do("close unlinked", func() error { return f.Close() })
	do("rename while open", func() error {
		f, e := os.Create(d + "/tmp")
		f.WriteString("1")
		os.Rename(d+"/tmp", d+"/final")
		f.WriteString("2")
		f.Close()
		return e
	})
}

var steps = []struct {
	name string
	f    func()
}{
	{"arguments", func() {
		_, e := syscall.InotifyInit1(1)
		say(no(e))
		w := open(syscall.O_NONBLOCK)
		os.WriteFile("/t/f", nil, 0644)
		os.Symlink("f", "/t/l")
		os.Symlink("nowhere", "/t/dead")
		say(w.add("/t", 0), w.add("/t", 0x1000), w.add("/none", all), w.add("/t/f", onlydir|1), w.add("/t/dead", 1), w.add("/t/dead", dontFollow|1))
		say(w.add("/t", 1), w.add("/t", 2), w.add("/t", maskAdd|4), w.add("/t", maskCreate|1), w.add("/t", maskCreate|maskAdd|1), w.add("/t/l", 1), w.add("/t/f", 2), w.add("/t/l", dontFollow|1))
		say(w.add("", 1), w.add("/t/f", 0x2000), w.add("/t/f", 0x40000000))
		say(w.rm(3), w.rm(3), w.rm(-1), w.rm(0), w.rm(99))
		w.say("ignored")
		_, e = syscall.InotifyAddWatch(99, "/t", 1)
		_, f := syscall.InotifyAddWatch(1, "/t", 1)
		_, g := syscall.InotifyRmWatch(1, 1)
		_, h := syscall.Write(w.fd, []byte("x"))
		_, i := syscall.Seek(w.fd, 0, 0)
		_, j := syscall.Pread(w.fd, make([]byte, 100), 0)
		say(no(e), no(f), no(g), no(h), no(i), no(j))
		l, _ := os.Readlink(fmt.Sprint("/proc/self/fd/", w.fd))
		b, _ := os.ReadFile(fmt.Sprint("/proc/self/fdinfo/", w.fd))
		n := 0
		for _, s := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(s, "inotify wd:") {
				n++
			}
		}
		say(l, n)
		for _, s := range []string{"max_queued_events", "max_user_instances"} {
			b, e := os.ReadFile("/proc/sys/fs/inotify/" + s)
			say(s, strings.TrimSpace(string(b)), no(e))
		}
		syscall.Close(w.fd)
	}},
	{"reading", func() {
		w := open(0)
		w.add("/t", all)
		say(w.queued(), w.poll(0))
		go func() { time.Sleep(200 * time.Millisecond); os.WriteFile("/t/one", nil, 0644) }()
		say(w.poll(3000))
		time.Sleep(100 * time.Millisecond)
		say(w.queued())
		for _, n := range []int{0, 15, 16, 31, 32, 50, 1000} {
			s, e := w.read(n)
			say(n, e, s)
			if n == 32 {
				say(w.queued())
			}
		}
		go func() { time.Sleep(200 * time.Millisecond); os.Remove("/t/one") }()
		s, e := w.read(1000)
		say(e, s)
		for _, n := range []string{"123456789012345", "1234567890123456"} {
			os.Mkdir("/t/"+n, 0700)
			w.say("name")
			os.Remove("/t/" + n)
			w.say("name")
		}
		syscall.Close(w.fd)
	}},
	{"tmpfs", func() { onOne("/t") }},
	{"disk or first", func() { os.Mkdir("/w", 0755); onOne("/w") }},
	{"itself", func() {
		w := open(syscall.O_NONBLOCK)
		os.WriteFile("/t/f", []byte("123"), 0644)
		say(w.add("/t/f", all))
		os.ReadFile("/t/f")
		w.say("read")
		write("/t/f", "4")
		w.say("write")
		os.Chmod("/t/f", 0600)
		w.say("chmod")
		os.Link("/t/f", "/t/g")
		w.say("link")
		write("/t/g", "5")
		w.say("by its other name")
		os.Remove("/t/f")
		w.say("one name less")
		os.Rename("/t/g", "/t/h")
		w.say("rename")
		f, _ := os.Open("/t/h")
		os.Remove("/t/h")
		w.say("unlinked, open")
		f.Close()
		w.say("closed")
		say(w.rm(1))
		os.Mkdir("/t/d", 0700)
		say(w.add("/t/d", all))
		os.Chmod("/t/d", 0755)
		w.say("chmod dir")
		os.Rename("/t/d", "/t/e")
		w.say("rename dir")
		os.ReadDir("/t/e")
		w.say("list")
		os.Remove("/t/e")
		w.say("rmdir")
		write("/t/x", "1")
		write("/t/y", "1")
		say(w.add("/t/x", all), w.add("/t/y", all))
		os.Rename("/t/y", "/t/x")
		w.say("y over x")
		syscall.Close(w.fd)
	}},
	{"both, in what order", func() {
		w := open(syscall.O_NONBLOCK)
		write("/t/f", "1")
		say(w.add("/t/f", all), w.add("/t", all))
		write("/t/f", "2")
		w.say("write")
		os.Chmod("/t/f", 0600)
		w.say("chmod")
		os.Rename("/t/f", "/t/g")
		w.say("rename")
		os.Remove("/t/g")
		w.say("remove")
		os.Mkdir("/t/d", 0700)
		say(w.add("/t/d", all))
		w.say("mkdir")
		os.ReadDir("/t/d")
		w.say("list")
		os.Remove("/t/d")
		w.say("rmdir")
		os.Chmod("/t", 0777)
		w.say("chmod top")
		syscall.Close(w.fd)
	}},
	{"flags", func() {
		w := open(syscall.O_NONBLOCK)
		say(w.add("/t", 0x100|onesht))
		write("/t/a", "1")
		write("/t/b", "1")
		w.say("one shot")
		say(w.add("/t", 0x100), w.add("/t", 0x200))
		write("/t/c", "1")
		os.Remove("/t/c")
		w.say("replaced")
		say(w.add("/t", maskAdd|0x100))
		write("/t/c", "1")
		os.Remove("/t/c")
		w.say("added")
		say(w.add("/t", all|excl))
		f, _ := os.OpenFile("/t/a", os.O_RDWR, 0)
		w.say("excl")
		os.Remove("/t/a")
		w.say("excl")
		f.WriteString("1")
		f.Close()
		w.say("excl")
		say(w.add("/t", 0x100|0x200))
		v := open(syscall.O_NONBLOCK)
		say(v.add("/t", 0x100))
		write("/t/z", "1")
		os.Remove("/t/z")
		w.say("first")
		v.say("second")
		syscall.Close(v.fd)
		syscall.Close(w.fd)
	}},
	{"umount", func() {
		os.Mkdir("/t/m", 0755)
		say(no(syscall.Mount("tmpfs", "/t/m", "tmpfs", 0, "")))
		w := open(syscall.O_NONBLOCK)
		write("/t/m/f", "1")
		say(w.add("/t/m", all), w.add("/t/m/f", all), w.add("/t", all))
		os.Chmod("/t/m", 0700)
		w.say("chmod root of it")
		say(no(syscall.Unmount("/t/m", 0)))
		w.say("umount")
		os.Remove("/t/m")
		w.say("rmdir")
		syscall.Close(w.fd)
	}},
	{"overflow", func() {
		os.WriteFile("/proc/sys/fs/inotify/max_queued_events", []byte("5"), 0)
		w := open(syscall.O_NONBLOCK)
		w.add("/t", 0x100)
		for i := range 9 {
			write(fmt.Sprint("/t/o", i), "")
		}
		say(w.queued())
		w.say("queue")
		write("/t/p", "")
		w.say("again")
		syscall.Close(w.fd)
		os.WriteFile("/proc/sys/fs/inotify/max_queued_events", []byte("16384"), 0)
	}},
	{"limits", func() {
		var l []*watcher
		n := 0
		for ; n < 1000; n++ {
			fd, e := syscall.InotifyInit()
			if e != nil {
				say(n, no(e))
				break
			}
			l = append(l, &watcher{fd: fd})
		}
		for _, w := range l {
			syscall.Close(w.fd)
		}
		time.Sleep(100 * time.Millisecond)
		os.Chmod("/t", 0777)
		os.WriteFile("/t/secret", nil, 0600)
		c := exec.Command("/proc/self/exe", "--", "user")
		c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
		c.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 1000, Gid: 1000}}
		say(no(c.Run()))
	}},
	{"control groups", func() {
		os.MkdirAll("/sys/fs/cgroup", 0755)
		say(no(syscall.Mount("cgroup2", "/sys/fs/cgroup", "cgroup2", 0, "")))
		w := open(syscall.O_NONBLOCK)
		g := "/sys/fs/cgroup"
		say(w.add(g, all))
		os.Mkdir(g+"/a", 0755)
		w.say("mkdir")
		say(w.add(g+"/a/cgroup.events", 2), w.add(g+"/a", 0xf00))
		c := exec.Command("/proc/self/exe", "--", "sleep")
		c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
		say(no(c.Start()))
		write(g+"/a/cgroup.procs", fmt.Sprint(c.Process.Pid))
		time.Sleep(100 * time.Millisecond)
		w.say("one goes in")
		c.Process.Kill()
		c.Wait()
		say(w.poll(2000))
		time.Sleep(100 * time.Millisecond)
		w.say("and ends")
		say(no(os.Remove(g + "/a")))
		w.say("rmdir")
		syscall.Close(w.fd)
	}},
	{"generated files", func() {
		w := open(syscall.O_NONBLOCK)
		say(w.add("/proc/sys/kernel/hostname", all), w.add("/proc/sys/kernel", all))
		os.ReadFile("/proc/sys/kernel/hostname")
		w.say("read")
		os.WriteFile("/proc/sys/kernel/hostname", []byte("x"), 0)
		w.say("write")
		syscall.Close(w.fd)
	}},
	{"device", func() {
		w := open(syscall.O_NONBLOCK)
		os.MkdirAll("/t/dev", 0755)
		syscall.Mknod("/t/dev/null", syscall.S_IFCHR|0666, 1<<8|3)
		say(w.add("/t/dev", all))
		write("/t/dev/null", "abc")
		w.say("write null")
		os.ReadFile("/t/dev/null")
		w.say("read null")
		syscall.Mkfifo("/t/dev/fifo", 0600)
		w.say("mkfifo")
		say(w.add("/t/dev/null", all), w.add("/t/dev/fifo", all))
		write("/t/dev/null", "abc")
		w.say("null itself")
		f, _ := os.OpenFile("/t/dev/fifo", os.O_RDWR, 0)
		w.say("open")
		syscall.Write(int(f.Fd()), []byte("abc"))
		w.say("write")
		syscall.Read(int(f.Fd()), make([]byte, 9))
		w.say("read")
		f.Close()
		w.say("close")
		syscall.Close(w.fd)
	}},
	{"copying", func() {
		w := open(syscall.O_NONBLOCK)
		write("/t/a", "12345678")
		say(w.add("/t", all))
		a, _ := os.Open("/t/a")
		b, _ := os.Create("/t/b")
		w.say("open")
		n, e := syscall.Sendfile(int(b.Fd()), int(a.Fd()), nil, 4)
		say(n, no(e))
		w.say("sendfile")
		r, _, er := syscall.Syscall6(sysCopyFileRange, a.Fd(), 0, b.Fd(), 0, 4, 0)
		say(r, int(er))
		w.say("copy_file_range")
		say(no(syscall.Fallocate(int(b.Fd()), 0, 0, 100)))
		w.say("fallocate")
		p := make([]int, 2)
		syscall.Pipe(p)
		a.Seek(0, 0)
		n6, e := syscall.Splice(int(a.Fd()), nil, p[1], nil, 4, 0)
		say(n6, no(e))
		w.say("splice from")
		n6, e = syscall.Splice(p[0], nil, int(b.Fd()), nil, 4, 0)
		say(n6, no(e))
		w.say("splice to")
		iov := []syscall.Iovec{{Base: &[]byte("ab")[0], Len: 2}, {Base: &[]byte("cd")[0], Len: 2}}
		r, _, er = syscall.Syscall(syscall.SYS_WRITEV, b.Fd(), uintptr(unsafe.Pointer(&iov[0])), 2)
		say(r, int(er))
		w.say("writev")
		m, e := syscall.Mmap(int(b.Fd()), 0, 4, 3, syscall.MAP_SHARED)
		if e == nil {
			m[0] = 'Q'
			syscall.Munmap(m)
		}
		say(no(e))
		w.say("mmap")
		a.Close()
		b.Close()
		w.say("close")
		syscall.Close(w.fd)
	}},
}

func onOne(d string) {
	w := open(syscall.O_NONBLOCK)
	say(w.add(d, all))
	files(w, d)
	syscall.Close(w.fd)
	l, _ := os.ReadDir(d)
	var o []string
	for _, e := range l {
		o = append(o, e.Name())
	}
	sort.Strings(o)
	say(o)
}

func main() {
	words := os.Args[1:]
	if len(words) > 0 && words[0] == "--" {
		words = words[1:]
	}
	if os.Getpid() != 1 {
		if words[0] == "sleep" {
			time.Sleep(time.Minute)
		}
		w := open(syscall.O_NONBLOCK)
		say(w.add("/t/secret", all), w.add("/t", all))
		say(write("/proc/sys/fs/inotify/max_queued_events", "7"))
		return
	}
	for _, d := range []string{"/proc", "/sys", "/t", "/dev"} {
		os.Mkdir(d, 0755)
	}
	syscall.Mount("proc", "/proc", "proc", 0, "")
	syscall.Mount("sysfs", "/sys", "sysfs", 0, "")
	fmt.Println("== START")
	for _, s := range steps {
		if len(words) > 0 && !strings.Contains(strings.Join(words, " "), s.name) {
			continue
		}
		fmt.Println("--", s.name)
		if e := syscall.Mount("tmpfs", "/t", "tmpfs", 0, ""); e != nil {
			say("BROKEN", e)
		}
		s.f()
		syscall.Unmount("/t", syscall.MNT_DETACH)
	}
	fmt.Println("== END")
	syscall.Sync()
	syscall.Reboot(syscall.LINUX_REBOOT_CMD_POWER_OFF)
}
