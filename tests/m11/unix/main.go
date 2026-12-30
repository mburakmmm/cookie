// Command unix says what AF_UNIX sockets do: their three types, who sent a
// message (SCM_CREDENTIALS, pidfds, times), names, shutdown, readiness.
// scripts/m11.py runs it as init on Cookie and on Linux, and compares.
package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const (
	stream, dgram, seqpacket          = 1, 2, 5
	passcred, timestamp, timestampns  = 16, 29, 35
	peercred, peergroups              = 17, 59
	passpidfd, peerpidfd              = 76, 77
	peek, trunc, waitall, dontwait    = 2, 0x20, 0x100, 0x40
	nosignal, cloexec, oob, errqueue  = 0x4000, 0x40000000, 1, 0x2000
	nonblock                          = syscall.SOCK_NONBLOCK
	pollin, pollout, pollerr, pollhup = 1, 4, 8, 0x10
)

func no(err error) int {
	switch e := err.(type) {
	case nil:
		return 0
	case *os.PathError:
		return no(e.Err)
	case syscall.Errno:
		return int(e)
	}
	return -1
}

func say(v ...any) { fmt.Println(append([]any{" "}, v...)...) }

func pair(typ int) (int, int) {
	p, e := syscall.Socketpair(1, typ, 0)
	if e != nil {
		say("BROKEN socketpair", e)
	}
	return p[0], p[1]
}

func shut(fds ...int) {
	for _, f := range fds {
		syscall.Close(f)
	}
}

func setopt(fd, name, v int) int { return no(syscall.SetsockoptInt(fd, 1, name, v)) }
func getopt(fd, name int) string {
	v, e := syscall.GetsockoptInt(fd, 1, name)
	return fmt.Sprint(v, "/", no(e))
}

func cmsg(typ int, data []byte) []byte {
	b := make([]byte, syscall.CmsgSpace(len(data)))
	h := (*syscall.Cmsghdr)(unsafe.Pointer(&b[0]))
	h.Level, h.Type = 1, int32(typ)
	h.SetLen(syscall.CmsgLen(len(data)))
	copy(b[16:], data)
	return b
}

func cred(pid, uid, gid int) []byte {
	v := [3]int32{int32(pid), int32(uid), int32(gid)}
	return cmsg(2, unsafe.Slice((*byte)(unsafe.Pointer(&v[0])), 12))
}

func send(fd int, s string, oob []byte, flags int) string {
	n, e := syscall.SendmsgN(fd, []byte(s), oob, nil, flags|nosignal)
	return fmt.Sprint(n, "/", no(e))
}

func pidname(p int32) string {
	switch int(p) {
	case os.Getpid():
		return "me"
	case os.Getppid():
		return "parent"
	case 0:
		return "0"
	case child:
		return "child"
	}
	return "other"
}

var child int

// recv prints a message: bytes, flags, and everything that came with it.
func recv(fd, n, room, flags int) string {
	b, oob := make([]byte, n), make([]byte, room)
	r, o, fl, from, e := syscall.Recvmsg(fd, b, oob, flags)
	if e != nil {
		return fmt.Sprint("errno ", no(e))
	}
	s := fmt.Sprintf("%d %q flags %#x control %d", r, clip(string(b[:min(r, n)])), fl&^cloexec, o)
	if from != nil {
		if u, ok := from.(*syscall.SockaddrUnix); ok {
			if len(u.Name) == 6 && u.Name[0] == '@' {
				u.Name = "@auto"
			}
			s += fmt.Sprintf(" from %q", u.Name)
		}
	}
	for at := 0; at+16 <= o; {
		h := (*syscall.Cmsghdr)(unsafe.Pointer(&oob[at]))
		d := oob[at+16 : max(at+16, min(at+int(h.Len), o))]
		i32 := func(i int) int32 {
			if len(d) < i*4+4 {
				return -9999
			}
			return *(*int32)(unsafe.Pointer(&d[i*4]))
		}
		switch h.Type {
		case 1:
			s += fmt.Sprint(" [", len(d)/4, " files")
			for i := range len(d) / 4 {
				l, _ := os.Readlink(fmt.Sprint("/proc/self/fd/", i32(i)))
				if strings.Contains(l, ":[") {
					l, _, _ = strings.Cut(l, ":")
				}
				s += " " + l
				syscall.Close(int(i32(i)))
			}
			s += "]"
		case 2:
			s += fmt.Sprint(" [len ", h.Len, " cred ", pidname(i32(0)), " ", i32(1), " ", i32(2), "]")
		case 4:
			l := "error"
			if i32(0) >= 0 {
				l, _ = os.Readlink(fmt.Sprint("/proc/self/fd/", i32(0)))
				syscall.Close(int(i32(0)))
			}
			s += fmt.Sprint(" [pidfd ", l, "]")
		case timestamp, timestampns:
			v := (*[2]int64)(unsafe.Pointer(&oob[at+16]))
			now := time.Now().Unix()
			s += fmt.Sprint(" [time ", h.Type, " len ", h.Len, " ", v[0] >= now-5 && v[0] <= now, "]")
		default:
			s += fmt.Sprint(" [type ", h.Type, "]")
		}
		at += (int(h.Len) + 7) &^ 7
		if h.Len < 16 {
			break
		}
	}
	return s
}

func clip(s string) string {
	if len(s) > 24 {
		return fmt.Sprint(s[:8], "...", len(s))
	}
	return s
}

func poll(fd int) string {
	p := struct {
		fd      int32
		ev, rev int16
	}{int32(fd), 0x7fff &^ 0x20, 0}
	ts := syscall.Timespec{}
	syscall.Syscall6(syscall.SYS_PPOLL, uintptr(unsafe.Pointer(&p)), 1, uintptr(unsafe.Pointer(&ts)), 0, 0, 0)
	return fmt.Sprintf("%#x", uint16(p.rev))
}

func inq(fd int) string {
	n := int32(-1)
	_, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), 0x541B, uintptr(unsafe.Pointer(&n)))
	return fmt.Sprint(n, "/", int(e))
}

func sock(typ int) int {
	fd, e := syscall.Socket(1, typ, 0)
	if e != nil {
		say("BROKEN socket", e)
	}
	return fd
}

func bind(fd int, name string) int { return no(syscall.Bind(fd, &syscall.SockaddrUnix{Name: name})) }
func dial(fd int, name string) int {
	return no(syscall.Connect(fd, &syscall.SockaddrUnix{Name: name}))
}
func name(fd int, peer bool) string {
	var a syscall.Sockaddr
	var e error
	if peer {
		a, e = syscall.Getpeername(fd)
	} else {
		a, e = syscall.Getsockname(fd)
	}
	if e != nil {
		return fmt.Sprint("errno ", no(e))
	}
	return fmt.Sprintf("%q", a.(*syscall.SockaddrUnix).Name)
}

func accept(fd int) (int, string) {
	n, a, e := syscall.Accept4(fd, 0)
	if e != nil {
		return -1, fmt.Sprint("errno ", no(e))
	}
	return n, fmt.Sprintf("%q", a.(*syscall.SockaddrUnix).Name)
}

func each(f func(typ int)) {
	for _, t := range []struct {
		n string
		t int
	}{{"stream", stream}, {"dgram", dgram}, {"seqpacket", seqpacket}} {
		say("* " + t.n)
		f(t.t)
	}
}

// as runs this program again as uid with a word, and fd 3.
func as(uid uint32, fd int, words ...string) *exec.Cmd {
	c := exec.Command("/proc/self/exe", append([]string{"--"}, words...)...)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, os.Stdout, os.Stderr
	d, _ := syscall.Dup(fd)
	c.ExtraFiles = []*os.File{os.NewFile(uintptr(d), "s")}
	c.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uid, Gid: uid, Groups: []uint32{uid, 77}}}
	if e := c.Start(); e != nil {
		say("BROKEN start", e)
	}
	c.ExtraFiles[0].Close()
	child = c.Process.Pid
	return c
}

var steps = []struct {
	name string
	f    func()
}{
	{"making", func() {
		for _, a := range [][3]int{{1, 1, 0}, {1, 2, 0}, {1, 3, 0}, {1, 4, 0}, {1, 5, 0}, {1, 1, 1}, {1, 1, 2}, {1, 6, 0}, {1, 5, 1}} {
			fd, e := syscall.Socket(a[0], a[1], a[2])
			p, f := syscall.Socketpair(a[0], a[1], a[2])
			s := ""
			if e == nil {
				s = fmt.Sprint(getopt(fd, 3), " ", getopt(fd, 38), " ", getopt(fd, 39), " ", poll(fd))
				shut(fd)
			}
			if f == nil {
				s += " " + poll(p[0])
				shut(p[0], p[1])
			}
			say(a, no(e), no(f), s)
		}
	}},
	{"a file that is only a place", func() { // O_PATH goes through too
		os.WriteFile("/place", []byte("content"), 0644)
		p, e := syscall.Open("/place", 0x200000, 0)
		a, b := pair(1)
		n := make([]byte, 4)
		n[0] = byte(p)
		say(no(e), send(a, "x", cmsg(1, n), 0))
		shut(p)
		oob := make([]byte, 64)
		_, on, _, _, e := syscall.Recvmsg(b, make([]byte, 4), oob, 0)
		m, _ := syscall.ParseSocketControlMessage(oob[:on])
		say(no(e), len(m))
		if len(m) == 1 {
			fds, _ := syscall.ParseUnixRights(&m[0])
			_, e = syscall.Read(fds[0], n)
			var st syscall.Stat_t
			say(len(fds), "read", no(e), "stat", no(syscall.Fstat(fds[0], &st)), st.Size)
			t, e := os.ReadFile(fmt.Sprint("/proc/self/fd/", fds[0]))
			say(string(t), no(e))
			shut(fds...)
		}
		shut(a, b)
	}},
	{"messages", func() {
		each(func(typ int) {
			a, b := pair(typ | nonblock)
			say(send(a, "one", nil, 0), send(a, "two", nil, 0), send(a, "", nil, 0), send(a, "three", nil, 0), inq(b), poll(b))
			say(recv(b, 2, 0, peek), recv(b, 2, 0, 0))
			say(recv(b, 2, 0, trunc), recv(b, 100, 0, 0), recv(b, 100, 0, 0), recv(b, 100, 0, 0), recv(b, 100, 0, 0))
			say(send(b, "back", nil, 0), recv(a, 100, 0, 0), poll(a), poll(b))
			n, e := syscall.Write(a, []byte("written"))
			x := make([]byte, 4)
			m, f := syscall.Read(b, x)
			o, g := syscall.Read(b, x)
			say(n, no(e), m, no(f), o, no(g))
			shut(a)
			say(recv(b, 100, 0, 0), send(b, "x", nil, 0), poll(b))
			shut(b)
		})
	}},
	{"closing with unread bytes", func() {
		each(func(typ int) {
			a, b := pair(typ | nonblock)
			send(a, "unread", nil, 0)
			send(b, "waiting", nil, 0)
			shut(b)
			say(poll(a), recv(a, 100, 0, 0), poll(a), recv(a, 100, 0, 0), recv(a, 100, 0, 0), poll(a), getopt(a, 4))
			shut(a)
		})
	}},
	{"shutdown", func() {
		each(func(typ int) {
			for how := range 3 {
				a, b := pair(typ | nonblock)
				send(a, "before", nil, 0)
				say(how, no(syscall.Shutdown(a, how)), poll(a), poll(b), send(a, "x", nil, 0), send(b, "y", nil, 0), recv(b, 100, 0, 0), recv(b, 100, 0, 0), recv(a, 100, 0, 0), poll(a), poll(b))
				shut(a, b)
			}
			a := sock(typ)
			say(no(syscall.Shutdown(a, 0)), no(syscall.Shutdown(a, 3)), poll(a))
			shut(a)
		})
	}},
	{"sizes", func() {
		each(func(typ int) {
			a, b := pair(typ | nonblock)
			for _, n := range []int{65536, 100000, 212959, 212960, 212961, 300000} {
				if typ == stream && n != 100000 {
					continue
				}
				s := send(a, strings.Repeat("x", n), nil, 0)
				if typ == stream {
					s = ""
				}
				got := 0
				for {
					m, e := syscall.Read(b, make([]byte, 1<<20))
					if e != nil || m == 0 {
						break
					}
					got += m
				}
				say(n, s, typ == stream || got == n)
			}
			k := 0
			for ; k < 1000; k++ {
				if s := send(a, "m", nil, 0); s != "1/0" {
					if typ != stream {
						say("full after", k, s, poll(a), poll(b))
					}
					break
				}
			}
			shut(a, b)
		})
	}},
	{"names", func() {
		each(func(typ int) {
			s, c := sock(typ|nonblock), sock(typ|nonblock)
			p := fmt.Sprint("/t/s", typ)
			say(name(s, false), name(s, true), bind(s, p), bind(s, p+"x"), name(s, false), bind(c, p))
			say(dial(c, p), dial(c, "/t/none"), dial(c, "@none"), no(syscall.Listen(c, 1)), no(syscall.Listen(s, 1)), getopt(s, 30), poll(s))
			say(dial(c, p), dial(c, p), name(c, true), name(c, false), poll(c), poll(s))
			n, from := accept(s)
			say(n >= 0, from)
			_, from = accept(s)
			say(from)
			if n >= 0 {
				say(name(n, false), name(n, true), send(c, "hi", nil, 0), recv(n, 9, 0, 0), send(n, "ho", nil, 0), recv(c, 9, 0, 0))
				shut(n)
				say(poll(c), recv(c, 9, 0, 0), send(c, "x", nil, 0))
			} else {
				say(send(c, "hi", nil, 0), recv(s, 9, 0, 0), bind(c, "@c"), send(c, "ho", nil, 0), recv(s, 9, 0, 0))
				say(no(syscall.Sendto(s, []byte("direct"), 0, &syscall.SockaddrUnix{Name: "@c"})), recv(c, 9, 0, 0))
			}
			d := sock((stream + dgram) - (typ&3 | 0) | nonblock)
			if typ == seqpacket {
				shut(d)
				d = sock(dgram)
			}
			say("another type", dial(d, p))
			shut(d, s)
			e := sock(typ)
			say("nobody", dial(e, p), send(c, "x", nil, 0), poll(c))
			os.Remove(p)
			say(dial(e, p))
			shut(e, c)
		})
	}},
	{"autobind", func() {
		for range 2 {
			s := sock(dgram)
			b := [2]byte{1, 0}
			_, _, e := syscall.Syscall(syscall.SYS_BIND, uintptr(s), uintptr(unsafe.Pointer(&b)), 2)
			n := name(s, false)
			say(int(e), len(n), n[1] == '@', n[2:7] == strings.ToLower(n[2:7]))
			shut(s)
		}
		s, c := sock(dgram|nonblock), sock(dgram|nonblock)
		say(bind(s, "@srv"), setopt(c, passcred, 1), dial(c, "@srv"), len(name(c, false)))
		say(send(c, "x", nil, 0), len(recv(s, 9, 0, 0)))
		shut(s, c)
	}},
	{"dgram connected", func() {
		s, c, d := sock(dgram|nonblock), sock(dgram|nonblock), sock(dgram|nonblock)
		say(bind(s, "@s"), bind(c, "@c"), bind(d, "@d"))
		say(dial(s, "@c"), dial(c, "@s"), dial(d, "@s"), no(syscall.Sendto(d, []byte("x"), 0, &syscall.SockaddrUnix{Name: "@s"})), no(syscall.Sendto(c, []byte("y"), 0, nil)), recv(s, 9, 0, 0))
		b := [2]byte{}
		_, _, e := syscall.Syscall(syscall.SYS_CONNECT, uintptr(s), uintptr(unsafe.Pointer(&b)), 2)
		say(int(e), dial(d, "@s"), name(s, true), send(s, "x", nil, 0))
		shut(s)
		say(send(d, "x", nil, 0), send(d, "x", nil, 0), poll(d))
		shut(c, d)
	}},
	{"accept queue", func() {
		s := sock(stream | nonblock)
		say(bind(s, "@q"), no(syscall.Listen(s, 1)))
		var l []int
		for range 5 {
			c := sock(stream | nonblock)
			say(dial(c, "@q"))
			l = append(l, c)
		}
		send(l[0], "early", nil, 0)
		shut(l[0])
		n, _ := accept(s)
		say(recv(n, 9, 0, 0), recv(n, 9, 0, 0))
		say(dial(l[4], "@q"))
		c := sock(stream)
		go func() { time.Sleep(150 * time.Millisecond); accept(s) }()
		t := time.Now()
		say(dial(c, "@q"), time.Since(t) > 100*time.Millisecond)
		shut(s)
		say(poll(l[1]), recv(l[1], 9, 0, 0), recv(l[1], 9, 0, 0))
		shut(c)
		shut(l[1:]...)
	}},
	{"files", func() {
		each(func(typ int) {
			a, b := pair(typ | nonblock)
			f := int(os.Stdout.Fd())
			null, _ := syscall.Open("/t", 0, 0)
			fds := func(l ...int32) []byte { return cmsg(1, unsafe.Slice((*byte)(unsafe.Pointer(&l[0])), 4*len(l))) }
			say(send(a, "one", fds(int32(null)), 0), send(a, "two", nil, 0), send(a, "three", fds(int32(null), int32(b)), 0))
			say(recv(b, 1, 100, 0))
			say(recv(b, 100, 100, 0))
			say(recv(b, 100, 100, peek))
			say(recv(b, 100, 100, 0))
			say(recv(b, 100, 100, 0))
			for _, room := range []int{0, 8, 16, 20, 23, 24, 28} {
				send(a, "x", fds(int32(null), int32(null), int32(null)), 0)
				say(room, recv(b, 100, room, 0))
			}
			say(send(a, "bad", fds(-1), 0), send(a, "bad", fds(99), 0), send(a, "bad", cmsg(7, []byte("1234")), 0), send(a, "", fds(int32(null)), 0))
			say(recv(b, 100, 100, 0))
			_ = f
			shut(a, b, null)
		})
	}},
	{"credentials", func() {
		each(func(typ int) {
			a, b := pair(typ | nonblock)
			say(getopt(b, passcred), send(a, "before", nil, 0), setopt(b, passcred, 1), getopt(b, passcred), send(a, "after", nil, 0))
			say(recv(b, 100, 100, 0))
			say(recv(b, 100, 100, 0))
			me := os.Getpid()
			say(send(a, "me", cred(me, 0, 0), 0), send(a, "other", cred(me, 5, 6), 0), send(a, "nobody", cred(9999, 0, 0), 0), send(a, "short", cmsg(2, make([]byte, 8)), 0), send(a, "bad", cred(me, -1, 0), 0))
			say(recv(b, 100, 100, 0))
			say(recv(b, 100, 100, 0))
			for _, room := range []int{0, 15, 16, 20, 28, 31, 32} {
				send(a, "r", nil, 0)
				say(room, recv(b, 100, room, 0))
			}
			setopt(b, passcred, 0)
			send(a, "un", cred(me, 5, 6), 0)
			say(recv(b, 100, 100, 0))
			setopt(a, passcred, 1)
			send(a, "wanted by the sender", nil, 0)
			setopt(b, passcred, 1)
			say(recv(b, 100, 100, 0))
			shut(a, b)
		})
	}},
	{"other senders", func() {
		each(func(typ int) {
			a, b := pair(typ | nonblock)
			setopt(b, passcred, 1)
			send(a, "mine", nil, 0)
			c := as(1000, a, "talk")
			say(no(c.Wait()))
			send(a, "again", nil, 0)
			for range 7 {
				say(recv(b, 100, 100, 0))
			}
			shut(a, b)
		})
	}},
	{"pidfds", func() {
		each(func(typ int) {
			a, b := pair(typ | nonblock)
			say(setopt(b, passpidfd, 1), getopt(b, passpidfd), send(a, "x", nil, 0), recv(b, 9, 100, 0))
			say(setopt(b, passcred, 1), send(a, "x", nil, 0), recv(b, 9, 100, 0))
			send(a, "x", nil, 0)
			say(recv(b, 9, 32, 0))
			c := as(1000, a, "one")
			c.Wait()
			say(recv(b, 9, 100, 0))
			v, e := syscall.GetsockoptInt(b, 1, peerpidfd)
			l, _ := os.Readlink(fmt.Sprint("/proc/self/fd/", v))
			say(no(e), l)
			shut(v, a, b)
		})
		s := sock(stream)
		say(getopt(s, peerpidfd))
		shut(s)
	}},
	{"times", func() {
		each(func(typ int) {
			a, b := pair(typ | nonblock)
			for _, o := range []int{timestamp, timestampns} {
				say(setopt(b, o, 1), getopt(b, timestamp), getopt(b, timestampns), send(a, "x", nil, 0), recv(b, 9, 100, 0))
			}
			setopt(b, passcred, 1)
			send(a, "x", nil, 0)
			say(recv(b, 9, 200, 0))
			shut(a, b)
		})
	}},
	{"peers", func() {
		cr := func(fd int) string {
			u, e := syscall.GetsockoptUcred(fd, 1, peercred)
			if e != nil {
				return fmt.Sprint("errno ", no(e))
			}
			var g [64]uint32
			l := uint32(256)
			_, _, f := syscall.Syscall6(syscall.SYS_GETSOCKOPT, uintptr(fd), 1, peergroups, uintptr(unsafe.Pointer(&g)), uintptr(unsafe.Pointer(&l)), 0)
			if f != 0 {
				l = 0
			}
			return fmt.Sprint(pidname(u.Pid), " ", u.Uid, " ", int32(u.Gid), " groups ", int(f), " ", g[:l/4])
		}
		each(func(typ int) {
			a, b := pair(typ)
			u := sock(typ)
			say(cr(a), "|", cr(u))
			shut(a, b, u)
		})
		s := sock(stream)
		bind(s, "/t/s")
		os.Chmod("/t/s", 0777)
		syscall.Listen(s, 5)
		say(cr(s))
		c := as(1000, s, "dial")
		n, _ := accept(s)
		say(cr(n))
		var g [1]uint32
		l := uint32(4)
		_, _, f := syscall.Syscall6(syscall.SYS_GETSOCKOPT, uintptr(n), 1, peergroups, uintptr(unsafe.Pointer(&g)), uintptr(unsafe.Pointer(&l)), 0)
		say(int(f), l)
		send(n, "go", nil, 0)
		c.Wait()
		shut(s, n)
	}},
	{"waiting", func() {
		a, b := pair(stream)
		go func() {
			for _, s := range []string{"ab", "cd", "ef"} {
				time.Sleep(50 * time.Millisecond)
				send(a, s, nil, 0)
			}
			time.Sleep(50 * time.Millisecond)
			shut(a)
		}()
		say(recv(b, 5, 0, waitall), recv(b, 5, 0, waitall), recv(b, 5, 0, waitall))
		shut(b)
		each(func(typ int) {
			a, b := pair(typ)
			go func() { time.Sleep(80 * time.Millisecond); syscall.Shutdown(b, 2) }()
			say(recv(b, 9, 0, 0))
			shut(a, b)
			a, b = pair(typ)
			tv := syscall.Timeval{Usec: 50000}
			syscall.SetsockoptTimeval(b, 1, 20, &tv)
			say(recv(b, 9, 0, 0))
			go func() { time.Sleep(80 * time.Millisecond); shut(a) }()
			tv = syscall.Timeval{Usec: 300000}
			syscall.SetsockoptTimeval(b, 1, 20, &tv)
			say(recv(b, 9, 0, 0))
			shut(b)
		})
	}},
	{"signals", func() {
		runtime.LockOSThread()
		a, b := pair(stream)
		shut(b)
		var old [1]uint64
		set := [1]uint64{1 << 12}
		syscall.Syscall6(syscall.SYS_RT_SIGPROCMASK, 0, uintptr(unsafe.Pointer(&set)), uintptr(unsafe.Pointer(&old)), 8, 0, 0)
		_, e := syscall.Write(a, []byte("x"))
		var pend [1]uint64
		syscall.RawSyscall(syscall.SYS_RT_SIGPENDING, uintptr(unsafe.Pointer(&pend)), 8, 0)
		say(no(e), pend[0])
		ts := syscall.Timespec{}
		syscall.Syscall6(syscall.SYS_RT_SIGTIMEDWAIT, uintptr(unsafe.Pointer(&set)), 0, uintptr(unsafe.Pointer(&ts)), 8, 0, 0)
		say(send(a, "x", nil, 0))
		shut(a)
		for _, t := range []int{dgram, seqpacket} {
			a, b := pair(t)
			shut(b)
			_, e := syscall.Write(a, []byte("x"))
			syscall.RawSyscall(syscall.SYS_RT_SIGPENDING, uintptr(unsafe.Pointer(&pend)), 8, 0)
			say(no(e), pend[0])
			syscall.Syscall6(syscall.SYS_RT_SIGTIMEDWAIT, uintptr(unsafe.Pointer(&set)), 0, uintptr(unsafe.Pointer(&ts)), 8, 0, 0)
			shut(a)
		}
	}},
}

func main() {
	if os.Getenv("GODEBUG") == "" {
		// Without the signals of Go's scheduler: a wait with a time limit ends with EINTR when one comes.
		os.Setenv("GODEBUG", "asyncpreemptoff=1")
		fmt.Println("BROKEN exec", syscall.Exec(os.Args[0], os.Args, os.Environ()))
	}
	words := os.Args[1:]
	if len(words) > 0 && words[0] == "--" {
		words = words[1:]
	}
	if os.Getpid() != 1 {
		switch words[0] {
		case "talk":
			send(3, "theirs", nil, 0)
			send(3, "theirs too", cred(os.Getpid(), 1000, 1000), 0)
			say(send(3, "not root", cred(os.Getpid(), 0, 0), 0), send(3, "not init", cred(1, 1000, 1000), 0))
		case "one":
			send(3, "x", nil, 0)
		case "dial":
			c := sock(stream)
			if dial(c, "/t/s") == 0 {
				u, _ := syscall.GetsockoptUcred(c, 1, peercred)
				say(u.Pid, u.Uid, u.Gid, recv(c, 9, 0, 0))
			}
		}
		return
	}
	for _, d := range []string{"/proc", "/sys", "/t", "/dev"} {
		os.Mkdir(d, 0755)
	}
	syscall.Mount("proc", "/proc", "proc", 0, "")
	fmt.Println("== START")
	for _, s := range steps {
		if len(words) > 0 && !strings.Contains(strings.Join(words, " "), s.name) {
			continue
		}
		fmt.Println("--", s.name)
		if e := syscall.Mount("tmpfs", "/t", "tmpfs", 0, ""); e != nil {
			say("BROKEN", e)
		}
		os.Chmod("/t", 0777)
		s.f()
		syscall.Unmount("/t", syscall.MNT_DETACH)
	}
	fmt.Println("== END")
	_ = bytes.Equal
	syscall.Sync()
	syscall.Reboot(syscall.LINUX_REBOOT_CMD_POWER_OFF)
}
