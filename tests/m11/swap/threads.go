package main

import (
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

// The links of /proc/self/task are "..", "." and one for each thread;
// Chromium counts its threads by them, by name and with the directory open.
func threads() {
	d, err := os.Open("/proc/self/task")
	if err != nil {
		say("open", err)
		return
	}
	defer d.Close()
	count := func() (threads, byName, open int) {
		for { // Go may start a thread in between
			var a, b syscall.Stat_t
			l, _ := os.ReadDir("/proc/self/task")
			syscall.Stat("/proc/self/task", &a)
			syscall.Fstat(int(d.Fd()), &b)
			if m, _ := os.ReadDir("/proc/self/task"); len(m) == len(l) {
				return len(l), int(a.Nlink), int(b.Nlink)
			}
		}
	}
	l, n, o := count()
	say("links beside threads", n-l, o-l)
	const more = 20
	at, end := make(chan bool), make(chan bool)
	for range more {
		go func() {
			runtime.LockOSThread() // (it ends with the goroutine)
			at <- true
			<-end
		}()
	}
	for range more {
		<-at
	}
	l, n, o = count()
	say("with more of them", n-l, o-l, n >= 2+more)
	close(end)
}

// Open files that have no name, by /proc/self/fd/N.
func nameless() {
	kind := func(fd int) (t uint32, same bool, open int) {
		p := "/proc/self/fd/" + strconv.Itoa(fd)
		var a, b syscall.Stat_t
		if err := syscall.Stat(p, &a); err != nil {
			return 0, false, no(err)
		}
		syscall.Fstat(fd, &b)
		n, err := syscall.Open(p, syscall.O_RDWR|syscall.O_CLOEXEC, 0)
		if err == nil {
			syscall.Close(n)
		}
		return a.Mode, a.Ino == b.Ino && a.Mode == b.Mode, no(err)
	}
	s, _ := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_SEQPACKET, 0)
	t, _ := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	e, _ := syscall.EpollCreate1(0)
	n, _ := syscall.InotifyInit1(0)
	for _, x := range []struct {
		what string
		fd   int
	}{{"unix", s[0]}, {"tcp", t}, {"epoll", e}, {"inotify", n}} {
		k, same, open := kind(x.fd)
		say(x.what, fmt.Sprintf("%o", k), same, open)
		syscall.Close(x.fd)
	}
	syscall.Close(s[1])
}

// What a program writes over its arguments is what others see (setproctitle).
func cmdline() {
	show := func(what string) {
		b, err := os.ReadFile("/proc/self/cmdline")
		say(what, len(b), strings.ReplaceAll(string(b), "\x00", "|"), err)
	}
	args := unsafe.Slice((*byte)(unsafe.Pointer(unsafe.StringData(os.Args[0]))), 1<<10)
	n := 0
	for _, a := range os.Args {
		n += len(a) + 1
	}
	show("as started")
	args[0] = '#'
	show("changed")
	clear(args[:n])
	copy(args[:n], "new")
	show("shorter")
	b, _ := os.ReadFile("/proc/self/environ")
	for i := range n {
		args[i] = 'x'
	}
	copy(args[n:n+4], "yz\x00w")
	show("into the environment")
	c, _ := os.ReadFile("/proc/self/environ")
	say("the environment too", len(b) == len(c), string(c[:2]) == "yz")
}

// How a connection asks whether its peer is still there: what may be set
// (kernel/net has the test of what it does).
func keepalive() {
	const tcp, idle, every, count = syscall.IPPROTO_TCP, 4, 5, 6
	get := func(fd int) (l []int) {
		for _, o := range []int{idle, every, count} {
			v, _ := syscall.GetsockoptInt(fd, tcp, o)
			l = append(l, v)
		}
		v, _ := syscall.GetsockoptInt(fd, syscall.SOL_SOCKET, syscall.SO_KEEPALIVE)
		return append(l, v)
	}
	l, _ := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
	defer syscall.Close(l)
	say("a new one", get(l))
	for _, x := range [][2]int{{idle, 0}, {idle, 32768}, {every, 0}, {every, 32768}, {count, 0}, {count, 128}, {idle, 32767}, {every, 32767}, {count, 127}, {idle, 1}, {every, 1}, {count, 2}} {
		fmt.Print("  ", x, " ", no(syscall.SetsockoptInt(l, tcp, x[0], x[1])))
	}
	fmt.Println()
	syscall.SetsockoptInt(l, syscall.SOL_SOCKET, syscall.SO_KEEPALIVE, 1)
	say("set", get(l))
}
