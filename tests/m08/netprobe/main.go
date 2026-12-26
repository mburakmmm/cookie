//go:build linux && (arm64 || amd64)

// Command netprobe exercises raw IP sockets through raw system calls and
// prints every result, and the files of /sys/class/net; scripts/fsdiff.sh
// runs it on Cookie and on Linux 6.12 and compares the output. It needs lo
// and eth0 (10.0.2.15/24, a gateway that answers pings at 10.0.2.2).
package main

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const (
	inet, inet6  = 2, 10
	raw          = 3
	solIP, sol6  = 0, 41
	solRaw       = 255
	peek, trunc  = 2, 0x20
	dontwait     = 0x40
	icmp, icmp6  = 1, 58
	sendto, recv = syscall.SYS_SENDTO, syscall.SYS_RECVFROM
)

func call(n int, a ...uintptr) (int, syscall.Errno) {
	var x [6]uintptr
	copy(x[:], a)
	r, _, e := syscall.Syscall6(uintptr(n), x[0], x[1], x[2], x[3], x[4], x[5])
	return int(r), e
}

func p(b []byte) uintptr {
	if len(b) == 0 {
		return 0
	}
	return uintptr(unsafe.Pointer(&b[0]))
}

func say(what string, r int, e syscall.Errno) {
	if e != 0 {
		fmt.Printf("%s: errno %d (%v)\n", what, int(e), e)
	} else {
		fmt.Printf("%s: %d\n", what, r)
	}
}

func sock(fam, typ, proto int) int {
	fd, e := call(syscall.SYS_SOCKET, uintptr(fam), uintptr(typ), uintptr(proto))
	if e != 0 {
		say(fmt.Sprintf("socket %d %d %d", fam, typ, proto), fd, e)
		return -1
	}
	return fd
}

func try(what string, fam, typ, proto int) {
	fd, e := call(syscall.SYS_SOCKET, uintptr(fam), uintptr(typ), uintptr(proto))
	if e == 0 {
		syscall.Close(fd)
		fd = 0
	}
	say("socket "+what, fd, e)
}

func in4(fam int, port int, a, b, c, d byte) []byte {
	x := make([]byte, 16)
	binary.LittleEndian.PutUint16(x, uint16(fam))
	binary.BigEndian.PutUint16(x[2:], uint16(port))
	copy(x[4:], []byte{a, b, c, d})
	return x
}

func loop6() []byte {
	x := make([]byte, 28)
	x[0], x[8+15] = inet6, 1
	return x
}

func set(fd, level, name int, b []byte) string {
	_, e := call(syscall.SYS_SETSOCKOPT, uintptr(fd), uintptr(level), uintptr(name), p(b), uintptr(len(b)))
	if e != 0 {
		return fmt.Sprint("errno ", int(e))
	}
	return "ok"
}

func get(fd, level, name, n int) string {
	b := make([]byte, n+1)
	l := []byte{byte(n), 0, 0, 0}
	if _, e := call(syscall.SYS_GETSOCKOPT, uintptr(fd), uintptr(level), uintptr(name), p(b), p(l)); e != 0 {
		return fmt.Sprint("errno ", int(e))
	}
	return fmt.Sprintf("%d:%x", l[0], b[:min(n, int(l[0]))])
}

func i32(v int) []byte { b := make([]byte, 4); binary.LittleEndian.PutUint32(b, uint32(v)); return b }

func sum(b []byte) uint16 {
	s := uint32(0)
	for i := 0; i+1 < len(b); i += 2 {
		s += uint32(binary.BigEndian.Uint16(b[i:]))
	}
	if len(b)&1 != 0 {
		s += uint32(b[len(b)-1]) << 8
	}
	for s>>16 != 0 {
		s = s&0xffff + s>>16
	}
	return ^uint16(s)
}

func echo(typ byte, id, seq, n int) []byte {
	m := make([]byte, 8+n)
	m[0] = typ
	binary.BigEndian.PutUint16(m[4:], uint16(id))
	binary.BigEndian.PutUint16(m[6:], uint16(seq))
	for i := range m[8:] {
		m[8+i] = byte(i)
	}
	if typ == 8 {
		binary.BigEndian.PutUint16(m[2:], sum(m))
	}
	return m
}

func send(what string, fd int, b, to []byte) {
	r, e := call(sendto, uintptr(fd), p(b), uintptr(len(b)), 0, p(to), uintptr(len(to)))
	say("send "+what, r, e)
}

// take receives one packet; the IP id, the checksum and the source port are left out.
func take(what string, fd, size, flags int) {
	b, from, l := make([]byte, size), make([]byte, 32), []byte{32, 0, 0, 0}
	var r int
	var e syscall.Errno
	for i := 0; i < 100; i++ {
		r, e = call(recv, uintptr(fd), p(b), uintptr(size), uintptr(flags|dontwait), p(from), p(l))
		if e != syscall.EAGAIN || flags&dontwait != 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if e != 0 {
		say("recv "+what, r, e)
		return
	}
	d := b[:min(size, r)]
	if len(d) >= 20 && d[0]>>4 == 4 && size > 20 {
		d[4], d[5], d[6], d[7], d[10], d[11] = 0, 0, 0, 0, 0, 0
	}
	fmt.Printf("recv %s: %d from %x: %x\n", what, r, from[:l[0]], d)
}

type msghdr struct {
	name    uintptr
	namelen uint32
	_       uint32
	iov     uintptr
	iovlen  uint64
	ctl     uintptr
	ctllen  uint64
	flags   int32
	_       int32
}

func takeMsg(what string, fd, size, room, flags int) {
	b, name, ctl := make([]byte, size), make([]byte, 32), make([]byte, 64)
	iov := [2]uint64{uint64(p(b)), uint64(size)}
	h := msghdr{name: p(name), namelen: 32, iov: uintptr(unsafe.Pointer(&iov)), iovlen: 1, ctl: p(ctl), ctllen: uint64(room)}
	time.Sleep(20 * time.Millisecond)
	r, e := call(syscall.SYS_RECVMSG, uintptr(fd), uintptr(unsafe.Pointer(&h)), uintptr(flags|dontwait))
	if e != 0 {
		say("recvmsg "+what, r, e)
		return
	}
	fmt.Printf("recvmsg %s: %d name %d flags %#x control %x\n", what, r, h.namelen, h.flags, ctl[:min(h.ctllen, 64)])
}

func name(what string, fd int) {
	for i, n := range []string{"sockname", "peername"} {
		b, l := make([]byte, 32), []byte{32, 0, 0, 0}
		if _, e := call(syscall.SYS_GETSOCKNAME+i, uintptr(fd), p(b), p(l)); e != 0 {
			fmt.Printf("%s %s: errno %d\n", what, n, int(e))
		} else {
			fmt.Printf("%s %s: %x\n", what, n, b[:l[0]])
		}
	}
}

func poll(fd int) string {
	f := struct {
		fd     int32
		ev, re int16
	}{int32(fd), 5, 0}
	ts := [2]int64{}
	n, _ := call(syscall.SYS_PPOLL, uintptr(unsafe.Pointer(&f)), 1, uintptr(unsafe.Pointer(&ts)), 0)
	q := make([]byte, 4)
	_, e := call(syscall.SYS_IOCTL, uintptr(fd), 0x541b, p(q))
	return fmt.Sprintf("poll %d %#x queued %d errno %d", n, f.re, binary.LittleEndian.Uint32(q), int(e))
}

func v4() {
	try("raw 0", inet, raw, 0)
	try("raw 256", inet, raw, 300)
	try("raw -1", inet, raw, -1)
	try("ping", inet, 2, icmp)
	try("ping6", inet6, 2, icmp6)
	try("raw nonblock", inet, raw|0x80800, icmp)
	lo, any, gw := in4(inet, 7, 127, 0, 0, 1), in4(inet, 0, 0, 0, 0, 0), in4(inet, 0, 10, 0, 2, 2)
	fd := sock(inet, raw, icmp)
	name("new", fd)
	fmt.Println("idle", poll(fd))
	take("nothing", fd, 100, dontwait)
	send("without an address", fd, echo(8, 1, 1, 4), nil)
	send("short address", fd, echo(8, 1, 1, 4), lo[:8])
	send("wrong family", fd, echo(8, 1, 1, 4), in4(inet6, 0, 127, 0, 0, 1))
	send("one byte", fd, []byte{8}, lo)
	send("broadcast", fd, echo(8, 1, 1, 4), in4(inet, 0, 255, 255, 255, 255))
	send("net broadcast", fd, echo(8, 1, 1, 4), in4(inet, 0, 10, 0, 2, 255))
	send("too long", fd, make([]byte, 65536), lo)
	send("echo", fd, echo(8, 0x1234, 1, 12), lo)
	time.Sleep(20 * time.Millisecond)
	fmt.Println("two packets", poll(fd))
	take("peek", fd, 200, peek)
	take("request", fd, 200, 0) // a raw socket sees the request too
	take("reply, short", fd, 24, trunc)
	fmt.Println("empty", poll(fd))
	// Options.
	fmt.Println("filter", get(fd, solRaw, 1, 4), set(fd, solRaw, 1, i32(^(1<<0))), get(fd, solRaw, 1, 4), set(fd, solRaw, 2, i32(1)))
	fmt.Println("ttl", get(fd, solIP, 2, 4), set(fd, solIP, 2, i32(0)), set(fd, solIP, 2, i32(256)), set(fd, solIP, 2, nil), set(fd, solIP, 2, []byte{9}), get(fd, solIP, 2, 4))
	fmt.Println("tos", get(fd, solIP, 1, 4), set(fd, solIP, 1, i32(0x10)), get(fd, solIP, 1, 4))
	fmt.Println("multicast ttl", get(fd, solIP, 33, 4), set(fd, solIP, 33, i32(300)), set(fd, solIP, 33, i32(-1)))
	fmt.Println("hdrincl", get(fd, solIP, 3, 4), "recvttl", get(fd, solIP, 12, 4), set(fd, solIP, 12, i32(1)), get(fd, solIP, 12, 4))
	fmt.Println("type and protocol", get(fd, 1, 3, 4), get(fd, 1, 38, 4), get(fd, 1, 39, 4))
	send("echo, ttl 9", fd, echo(8, 0x1234, 2, 3), lo)
	take("only the reply", fd, 200, 0)
	take("nothing more", fd, 200, dontwait)
	for _, room := range []int{64, 24, 20, 18, 16, 8, 0} {
		send("echo", fd, echo(8, 1, room, 1), lo)
		takeMsg(fmt.Sprint("room ", room), fd, 100, room, 0)
	}
	send("echo", fd, echo(8, 1, 1, 50), lo)
	takeMsg("truncated", fd, 30, 0, 0)
	send("echo", fd, echo(8, 1, 1, 50), lo)
	takeMsg("truncated, MSG_TRUNC", fd, 30, 0, trunc)
	send("AF_UNSPEC", fd, echo(8, 1, 1, 0), in4(0, 0, 127, 0, 0, 1))
	take("reply", fd, 100, 0)
	send("0.0.0.0", fd, echo(8, 1, 1, 0), any)
	take("reply", fd, 100, 0)
	send("own address", fd, echo(8, 1, 1, 0), in4(inet, 0, 10, 0, 2, 15))
	take("reply", fd, 100, 0)
	fmt.Println("ttl back", set(fd, solIP, 2, i32(-1)), get(fd, solIP, 2, 4), set(fd, solIP, 1, i32(0)))
	send("gateway", fd, echo(8, 5, 1, 0), gw)
	for i := 0; i < 200 && strings.Contains(poll(fd), " 0x4 "); i++ {
		time.Sleep(10 * time.Millisecond)
	}
	b, l := make([]byte, 100), 0
	if n, e := call(recv, uintptr(fd), p(b), 100, dontwait, 0, 0); e == 0 {
		l = n
	}
	fmt.Printf("from the gateway: %d %x %x\n", l, b[12:20], b[20:28])
	// bind, connect, shutdown
	say2 := func(what string, n int, a ...uintptr) { r, e := call(n, a...); say(what, r, e) }
	bad := in4(inet, 0, 10, 9, 9, 9)
	say2("bind elsewhere", syscall.SYS_BIND, uintptr(fd), p(bad), 16)
	say2("bind short", syscall.SYS_BIND, uintptr(fd), p(lo), 8)
	say2("bind", syscall.SYS_BIND, uintptr(fd), p(lo), 16)
	name("bound", fd)
	send("bound echo", fd, echo(8, 2, 1, 0), nil)
	say2("shutdown unconnected", syscall.SYS_SHUTDOWN, uintptr(fd), 2)
	say2("listen", syscall.SYS_LISTEN, uintptr(fd), 1)
	say2("connect", syscall.SYS_CONNECT, uintptr(fd), p(lo), 16)
	name("connected", fd)
	send("connected echo", fd, echo(8, 2, 1, 0), nil)
	take("connected", fd, 100, 0)
	say2("disconnect", syscall.SYS_CONNECT, uintptr(fd), p(in4(0, 0, 0, 0, 0, 0)), 16)
	name("disconnected", fd)
	say2("connect again", syscall.SYS_CONNECT, uintptr(fd), p(lo), 16)
	say2("shutdown", syscall.SYS_SHUTDOWN, uintptr(fd), 0)
	take("after the shutdown", fd, 100, 0)
	syscall.Close(fd)
	// IP_HDRINCL
	h, r := sock(inet, raw, 255), sock(inet, raw, icmp)
	fmt.Println("IPPROTO_RAW", get(h, solIP, 3, 4), "filter", get(h, solRaw, 1, 4), set(h, solRaw, 1, i32(0)))
	send("bad header", h, make([]byte, 19), lo)
	send("bad header length", h, append([]byte{0x4f}, make([]byte, 27)...), lo)
	m := echo(8, 3, 1, 0)
	pk := append([]byte{0x45, 0, 9, 9, 0, 1, 0, 0, 33, 1, 7, 7, 0, 0, 0, 0, 127, 0, 0, 1}, m...)
	send("whole packet", h, pk, lo)
	take("its request", r, 100, 0)
	take("its reply", r, 100, 0)
	syscall.Close(h)
	syscall.Close(r)
	// Other protocols: a UDP datagram is seen by a raw UDP socket, headers and all.
	u, c := sock(inet, raw, 17), sock(inet, 2, 0)
	to := in4(inet, 9, 127, 0, 0, 1)
	call(syscall.SYS_BIND, uintptr(c), p(in4(inet, 4000, 127, 0, 0, 1)), 16)
	send("udp", c, []byte("hello"), in4(inet, 4000, 127, 0, 0, 1))
	b = make([]byte, 100)
	time.Sleep(20 * time.Millisecond)
	n, e := call(recv, uintptr(u), p(b), 100, dontwait, 0, 0)
	say("udp packet", n, e)
	if e == 0 {
		fmt.Printf("%x %x %q\n", b[9:10], b[12:26], b[28:n])
	}
	_ = to
	syscall.Close(u)
	syscall.Close(c)
	// A broadcast with leave: no reply from ourselves.
	fd = sock(inet, raw, icmp)
	fmt.Println("SO_BROADCAST", set(fd, 1, 6, i32(1)), "bind to device", set(fd, 1, 25, []byte("lo\x00")), set(fd, 1, 25, []byte("nosuch\x00")))
	syscall.Close(fd)
}

func v6() {
	fd, lo := sock(inet6, raw, icmp6), loop6()
	name("new6", fd)
	send("short address", fd, echo(128, 1, 1, 4), lo[:20])
	send("no address", fd, echo(128, 1, 1, 4), nil)
	send("echo", fd, echo(128, 0x77, 1, 4), lo)
	take("request", fd, 100, 0)
	take("reply", fd, 100, 0)
	f := make([]byte, 32)
	for i := range f {
		f[i] = 0xff
	}
	f[16] = 0xfd // only 129
	fmt.Println("filter", get(fd, icmp6, 1, 32), set(fd, icmp6, 1, f), get(fd, icmp6, 1, 32))
	fmt.Println("checksum", get(fd, solRaw, 7, 4), set(fd, solRaw, 7, i32(2)), set(fd, solRaw, 7, i32(3)), set(fd, sol6, 7, i32(2)))
	fmt.Println("hops", get(fd, sol6, 16, 4), set(fd, sol6, 16, i32(256)), set(fd, sol6, 16, i32(5)), get(fd, sol6, 16, 4), set(fd, sol6, 16, []byte{1}))
	fmt.Println("multicast hops", get(fd, sol6, 18, 4), "recvhoplimit", get(fd, sol6, 51, 4), set(fd, sol6, 51, i32(1)), get(fd, sol6, 51, 4))
	send("echo", fd, echo(128, 0x77, 2, 0), lo)
	takeMsg("hop limit", fd, 100, 64, 0)
	fmt.Println("old hoplimit", get(fd, sol6, 8, 4), set(fd, sol6, 8, i32(1)), get(fd, sol6, 8, 4))
	for _, room := range []int{64, 44, 41, 30} {
		send("echo", fd, echo(128, 0x77, 2, 0), lo)
		takeMsg(fmt.Sprint("both hop limits, room ", room), fd, 100, room, 0)
	}
	send("one byte", fd, []byte{128}, lo)
	call(syscall.SYS_CONNECT, uintptr(fd), p(lo), 28)
	name("connected6", fd)
	send("connected", fd, echo(128, 0x77, 3, 0), nil)
	take("reply", fd, 100, 0)
	syscall.Close(fd)
}

func sys() {
	d := "/sys/class/net"
	for _, i := range []string{"eth0", "lo"} {
		t, err := filepath.EvalSymlinks(d + "/" + i)
		fi, _ := os.Lstat(d + "/" + i)
		fmt.Println(i, err, fi != nil && fi.Mode()&os.ModeSymlink != 0, filepath.Base(filepath.Dir(t)), filepath.Base(t))
		s, err := filepath.EvalSymlinks(t + "/subsystem")
		fmt.Println(i, "subsystem", s, err)
		_, err = os.Stat(t + "/device/net/" + i)
		fmt.Println(i, "device", err == nil)
		for _, f := range strings.Fields("address broadcast addr_len addr_assign_type type mtu tx_queue_len ifindex iflink dev_id dev_port link_mode netdev_group uevent carrier dormant speed duplex flags operstate") {
			b, err := os.ReadFile(t + "/" + f)
			if err != nil {
				fmt.Println(i, f, err.(*os.PathError).Err)
				continue
			}
			fmt.Printf("%s %s %q\n", i, f, b)
		}
		l, _ := filepath.Glob(t + "/statistics/*")
		sort.Strings(l)
		for _, f := range l {
			b, err := os.ReadFile(f)
			fmt.Println(i, filepath.Base(f), len(b) > 1 && b[len(b)-1] == '\n', err)
		}
		rx, _ := os.ReadFile(t + "/statistics/rx_packets")
		by, _ := os.ReadFile(t + "/statistics/tx_bytes")
		fmt.Println(i, "traffic counted", string(rx) != "0\n", string(by) != "0\n")
	}
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "sys" {
		sys()
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "user" {
		syscall.Setuid(1000)
		try("raw", inet, raw, icmp)
		try("raw 0", inet, raw, 0)
		try("raw 300", inet, raw, 300)
		try("raw6", inet6, raw, icmp6)
		try("ping", inet, 2, icmp)
		return
	}
	v4()
	v6()
}
