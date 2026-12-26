package main

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"os"
	"runtime"
	"syscall"
	"time"
	"unsafe"
)

// splice(2) and tee(2) between pipes, files and sockets.

func call(nr uintptr, a ...uintptr) string {
	var x [6]uintptr
	copy(x[:], a)
	n, _, e := syscall.Syscall6(nr, x[0], x[1], x[2], x[3], x[4], x[5])
	if e != 0 {
		return e.Error()
	}
	return fmt.Sprint(int(n))
}

func splice() {
	const spl, tee, nonblock = 76, 77, 2
	pipe := func(fl int) (r, w uintptr) {
		var p [2]int
		syscall.Pipe2(p[:], fl)
		return uintptr(p[0]), uintptr(p[1])
	}
	put := func(fd uintptr, s string) { syscall.Write(int(fd), []byte(s)) }
	get := func(fd uintptr) string {
		b := make([]byte, 200000)
		syscall.SetNonblock(int(fd), true)
		n, err := syscall.Read(int(fd), b)
		syscall.SetNonblock(int(fd), false)
		if n > 40 {
			return fmt.Sprintf("%d bytes", n)
		}
		return fmt.Sprintf("%q %v", b[:max(n, 0)], err)
	}
	say := func(name string, v ...any) { fmt.Println(append([]any{"splice", name + ":"}, v...)...) }
	ptr := func(v *int64) uintptr { return uintptr(unsafe.Pointer(v)) }

	r, w := pipe(0)
	r2, w2 := pipe(0)
	os.WriteFile("/splice", []byte("0123456789"), 0o644)
	f, _ := os.OpenFile("/splice", os.O_RDWR, 0)
	fd := f.Fd()
	defer runtime.KeepAlive(f)
	off := int64(3)

	say("nothing", call(spl, 99, 0, 98, 0, 0, 0), call(tee, 99, 98, 0, 0))
	say("flags", call(spl, r, 0, w2, 0, 1, 16), call(tee, r, w2, 1, 16), call(spl, 99, 0, 98, 0, 0, 16), call(tee, r, w2, 0, 16))
	say("bad descriptors", call(spl, 99, 0, w, 0, 1, 0), call(spl, r, 0, 99, 0, 1, 0), call(spl, w, 0, w2, 0, 1, 0), call(spl, r, 0, r2, 0, 1, 0), call(tee, 99, w, 1, 0))
	say("no pipe", call(spl, fd, 0, fd, 0, 1, 0), call(tee, fd, w, 1, 0), call(tee, r, fd, 1, 0))
	say("one pipe", call(spl, r, 0, w, 0, 1, 0), call(tee, r, w, 1, 0))
	say("offset of a pipe", call(spl, r, ptr(&off), w2, 0, 1, 0), call(spl, r, 0, w2, ptr(&off), 1, 0), call(spl, fd, 0, w2, ptr(&off), 1, 0))
	say("empty", call(spl, r, 0, w2, 0, 1, nonblock), call(tee, r, w2, 1, nonblock), call(spl, r, 0, fd, 0, 1, nonblock))
	neg := int64(-1)
	say("bad offsets", call(spl, fd, ptr(&neg), w, 0, 1, 0), call(spl, fd, 1, w, 0, 1, 0))

	say("file to pipe", call(spl, fd, 0, w, 0, 4, 0), get(r))
	pos, _ := f.Seek(0, 1)
	say("position", pos)
	say("with an offset", call(spl, fd, ptr(&off), w, 0, 100, 0), off, get(r))
	pos, _ = f.Seek(0, 1)
	say("position", pos)
	off = 10
	say("at the end", call(spl, fd, ptr(&off), w, 0, 5, 0), off)

	put(w, "abcdef")
	say("tee", call(tee, r, w2, 4, 0), get(r2))
	say("pipe to pipe", call(spl, r, 0, w2, 0, 2, 0), get(r2))
	off = 8
	say("pipe to file", call(spl, r, 0, fd, ptr(&off), 100, 0), off, get(r))
	put(w, "xy")
	say("at the position", call(spl, r, 0, fd, 0, 100, 0))
	pos, _ = f.Seek(0, 1)
	b, err := os.ReadFile("/splice")
	say("file", pos, string(b), err)
	put(w, "k")
	a, _ := os.OpenFile("/splice", os.O_WRONLY|os.O_APPEND, 0)
	say("append", call(spl, r, 0, a.Fd(), 0, 1, 0), get(r))
	d, _ := os.Open("/")
	say("directory", call(spl, d.Fd(), 0, w, 0, 1, 0))
	null, _ := os.OpenFile("/dev/null", os.O_RDWR, 0)
	zero, _ := os.OpenFile("/dev/zero", os.O_RDWR, 0)
	put(w, "gone")
	say("to null", call(spl, r, 0, null.Fd(), 0, 100, 0), get(r))
	say("from zero", call(spl, zero.Fd(), 0, w, 0, 3, 0), get(r))

	// Waiting: for data, for the end, for space.
	go func() { time.Sleep(100 * time.Millisecond); put(w, "late") }()
	say("waits for data", call(spl, r, 0, w2, 0, 10, 0), get(r2))
	// A signal with SA_RESTART (the garbage collector's) while it waits: the
	// call starts again, with the arguments it had.
	bad, stop := "", make(chan bool)
	go func() {
		for {
			select {
			case <-stop:
				close(stop)
				return
			default:
				runtime.GC()
			}
		}
	}()
	for i := 0; i < 600; i++ {
		go func() { time.Sleep(time.Duration(i%3) * time.Millisecond); put(w, "late") }()
		if n := call(spl, r, 0, w2, 0, 10, 0); n != "4" {
			bad = n
			time.Sleep(10 * time.Millisecond)
			get(r)
		}
		get(r2)
	}
	stop <- true
	<-stop
	say("waits, with signals", bad)
	put(w, "all")
	syscall.Close(int(w))
	say("last data", call(spl, r, 0, w2, 0, 10, 0), get(r2))
	say("end", call(spl, r, 0, w2, 0, 10, 0), call(tee, r, w2, 10, 0), call(spl, r, 0, fd, 0, 10, 0))
	r3, w3 := pipe(syscall.O_NONBLOCK)
	put(w3, string(make([]byte, 65536)))
	say("full", call(spl, fd, ptr(new(int64)), w3, 0, 1, 0))
	say("empty, O_NONBLOCK", call(spl, r2, 0, w3, 0, 1, 0))
	// (r has no writers any more: at the end; w4 no readers.)
	r4, w4 := pipe(0)
	syscall.Close(int(r4))
	say("no readers", call(spl, r, 0, w4, 0, 1, 0), call(spl, fd, ptr(new(int64)), w4, 0, 1, 0))
	syscall.Close(int(r3))

	// Sockets; and what Go's io.Copy does with them.
	sv, _ := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	put(uintptr(sv[0]), "over a socket")
	say("socket to pipe", call(spl, uintptr(sv[1]), 0, w2, 0, 100, 0), get(r2))
	put(w2, "and back")
	say("pipe to socket", call(spl, r2, 0, uintptr(sv[1]), 0, 100, 0), get(uintptr(sv[0])))
	say("offset of a socket", call(spl, uintptr(sv[1]), ptr(&off), w2, 0, 1, 0))
	say("empty socket", call(spl, uintptr(sv[1]), 0, w2, 0, 1, nonblock))
	syscall.Close(sv[0])
	say("closed socket", call(spl, uintptr(sv[1]), 0, w2, 0, 1, 0))

	ifr := make([]byte, 40) // the loopback interface up
	copy(ifr, "lo")
	ifr[16] = syscall.IFF_UP
	sk, _ := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, 0)
	say("lo up", ioc(sk, syscall.SIOCSIFFLAGS, ifr))
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		say("listen", err)
		return
	}
	data := bytes.Repeat([]byte("Cookie splice. "), 40000)
	go func() {
		c, _ := l.Accept()
		c.Write(data)
		c.Close()
	}()
	c, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		say("dial", err)
		return
	}
	pr, pw, _ := os.Pipe()
	done := make(chan []byte)
	go func() { b, _ := io.ReadAll(pr); done <- b }()
	n, err := io.Copy(pw, c)
	pw.Close()
	say("TCP to pipe", n, err, bytes.Equal(<-done, data))
}
