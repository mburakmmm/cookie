// What a host does with IPv6 and IPv4 packets that are not plain: fragments,
// headers in between, routers' complaints, path MTU. The other side is this
// program, at a TUN interface. PID 1; the same program runs on Linux 6.12
// (scripts/m11.py).
package main

import (
	"encoding/binary"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

var (
	be       = binary.BigEndian
	me6, he6 = netip.MustParseAddr("fd00::1").As16(), netip.MustParseAddr("fd00::2").As16()
	me4, he4 = [4]byte{10, 9, 0, 1}, [4]byte{10, 9, 0, 2}
	tun      int
)

func say(a ...any) { fmt.Println(append([]any{" "}, a...)...) }

func no(e error) int {
	if e == nil {
		return 0
	}
	if n, ok := e.(syscall.Errno); ok {
		return int(n)
	}
	return -1
}

func must(what string, e error) {
	if no(e) != 0 {
		say("BROKEN", what, e)
	}
}

// --- the interface ------------------------------------------------------------

func rtnl(typ, flags uint16, body []byte) {
	s, e := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_RAW, 0)
	must("netlink", e)
	defer syscall.Close(s)
	h := make([]byte, 16)
	binary.LittleEndian.PutUint32(h, uint32(16+len(body)))
	binary.LittleEndian.PutUint16(h[4:], typ)
	binary.LittleEndian.PutUint16(h[6:], flags|5)
	must("send", syscall.Sendto(s, append(h, body...), 0, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK}))
	b := make([]byte, 4096)
	n, _, e := syscall.Recvfrom(s, b, 0)
	must("answer", e)
	if n >= 20 {
		if e := -int32(binary.LittleEndian.Uint32(b[16:])); e != 0 {
			say("BROKEN netlink", typ, syscall.Errno(e))
		}
	}
}

func attr(b []byte, typ uint16, v []byte) []byte {
	b = binary.LittleEndian.AppendUint16(b, uint16(4+len(v)))
	b = append(binary.LittleEndian.AppendUint16(b, typ), v...)
	for len(b)%4 != 0 {
		b = append(b, 0)
	}
	return b
}

func setup() {
	fd, e := syscall.Open("/dev/net/tun", syscall.O_RDWR|syscall.O_NONBLOCK, 0)
	must("tun", e)
	tun = fd
	var r [40]byte
	copy(r[:], "tun0")
	binary.LittleEndian.PutUint16(r[16:], 0x1001) // TUN, no header
	_, _, no := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), 0x400454ca, uintptr(unsafe.Pointer(&r[0])))
	if no != 0 {
		say("BROKEN tun", no)
	}
	s, _ := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, 0)
	defer syscall.Close(s)
	syscall.Syscall(syscall.SYS_IOCTL, uintptr(s), 0x8933, uintptr(unsafe.Pointer(&r[0])))
	idx := binary.LittleEndian.Uint32(r[16:])
	for _, n := range []uint32{1, idx} {
		b := make([]byte, 16)
		binary.LittleEndian.PutUint32(b[4:], n)
		b[8], b[12] = 1, 1 // up
		rtnl(16, 0, b)
	}
	a := func(fam, plen byte, ip []byte) {
		b := make([]byte, 8)
		b[0], b[1] = fam, plen
		if fam == 10 {
			b[2] = 2 // no question whether somebody has it
		}
		binary.LittleEndian.PutUint32(b[4:], idx)
		rtnl(20, 0x600, attr(attr(b, 2, ip), 1, ip))
	}
	a(2, 24, me4[:])
	a(10, 64, me6[:])
	time.Sleep(100 * time.Millisecond)
	for len(all(20)) > 0 {
	}
}

// --- packets --------------------------------------------------------------------

func sum(b []byte, s uint32) uint16 {
	for ; len(b) >= 2; b = b[2:] {
		s += uint32(be.Uint16(b))
	}
	if len(b) == 1 {
		s += uint32(b[0]) << 8
	}
	for s>>16 != 0 {
		s = s&0xffff + s>>16
	}
	return ^uint16(s)
}

func part(a, b []byte, proto byte, n int) uint32 {
	return uint32(^sum(append(append([]byte{}, a...), b...), uint32(proto)+uint32(n)))
}

func ip6(nh byte, body []byte) []byte {
	p := make([]byte, 40, 40+len(body))
	p[0], p[6], p[7] = 0x60, nh, 64
	be.PutUint16(p[4:], uint16(len(body)))
	copy(p[8:], he6[:])
	copy(p[24:], me6[:])
	return append(p, body...)
}

func icmp(v6 bool, kind, code byte, info uint32, data []byte) []byte {
	m := append([]byte{kind, code, 0, 0, 0, 0, 0, 0}, data...)
	be.PutUint32(m[4:], info)
	if v6 {
		be.PutUint16(m[2:], sum(m, part(he6[:], me6[:], 58, len(m))))
		return m
	}
	be.PutUint16(m[2:], sum(m, 0))
	return m
}

func ip4(proto byte, id, frag uint16, body []byte) []byte {
	p := make([]byte, 20, 20+len(body))
	p[0], p[8], p[9] = 0x45, 64, proto
	be.PutUint16(p[2:], uint16(20+len(body)))
	be.PutUint16(p[4:], id)
	be.PutUint16(p[6:], frag)
	copy(p[12:], he4[:])
	copy(p[16:], me4[:])
	be.PutUint16(p[10:], sum(p, 0))
	return append(p, body...)
}

func frag6(nh byte, id uint32, at int, more bool, b []byte) []byte {
	h := []byte{nh, 0, byte(at >> 8), byte(at), 0, 0, 0, 0}
	if more {
		h[3] |= 1
	}
	be.PutUint32(h[4:], id)
	return ip6(44, append(h, b...))
}

func put(p ...[]byte) {
	for _, b := range p {
		if n, e := syscall.Write(tun, b); n != len(b) {
			say("BROKEN write", len(b), n, e)
		}
	}
}

// all is what the host sends until it is quiet for so many milliseconds, but
// for what it says by itself (listener reports, router solicitations).
func all(quiet int) (l [][]byte) {
	b := make([]byte, 65536)
	for end := time.Now().Add(time.Duration(quiet) * time.Millisecond); time.Now().Before(end); {
		n, e := syscall.Read(tun, b)
		if e != nil {
			time.Sleep(time.Millisecond)
			continue
		}
		p := slices.Clone(b[:n])
		if p[0]>>4 == 6 && (p[6] == 0 || p[6] == 58 && p[40] >= 130 && p[40] < 144) {
			continue
		}
		l = append(l, p)
		end = time.Now().Add(time.Duration(quiet) * time.Millisecond)
	}
	return
}

// look says what came: what matters of each packet, and of pieces the whole.
func look(l [][]byte) string {
	var o []string
	whole := map[int][]byte{}
	for _, p := range l {
		var proto byte
		var b []byte
		var src, dst []byte
		at, more, df := 0, false, ""
		if p[0]>>4 == 6 {
			src, dst = p[8:24], p[24:40]
			proto, b = p[6], p[40:]
			if proto == 44 {
				at, more = int(be.Uint16(b[2:])&^7), b[3]&1 != 0
				proto, b = b[0], b[8:]
				if at == 0 && !more {
					df = " atomic"
				}
			}
		} else {
			src, dst = p[12:16], p[16:20]
			if sum(p[:20], 0) != 0 {
				df = " BAD HEADER"
			}
			proto, b = p[9], p[20:]
			at, more = int(be.Uint16(p[6:])&0x1fff)*8, p[6]&0x20 != 0
			if p[6]&0x40 != 0 {
				df += " df"
			}
		}
		s := fmt.Sprintf("%d%s", len(p), df)
		if at != 0 || more {
			s += fmt.Sprintf(" piece %d", at)
			if whole[0] = append(whole[0], b...); more {
				o = append(o, s)
				continue
			}
			b = whole[0]
			whole[0] = nil
			s += fmt.Sprintf(" of %d:", len(b))
		}
		seed := uint32(0)
		if proto != 1 {
			seed = part(src, dst, proto, len(b))
		}
		if sum(b, seed) != 0 {
			s += " BAD SUM"
		}
		switch proto {
		case 1, 58:
			s += fmt.Sprintf(" icmp %d/%d", b[0], b[1])
			if (proto == 58) == (b[0] < 128) && b[0] != 0 && b[0] != 8 {
				s += fmt.Sprintf(" %#x about %d", be.Uint32(b[4:]), len(b)-8)
			}
		case 6:
			s += fmt.Sprintf(" tcp %#x %d", b[13], len(b)-int(b[12]>>4)*4)
		case 17:
			s += fmt.Sprintf(" udp %d", len(b)-8)
		default:
			s += fmt.Sprintf(" proto %d", proto)
		}
		o = append(o, s)
	}
	if o == nil {
		return "nothing"
	}
	return strings.Join(o, " | ")
}

func noise(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(i*7 + i>>8)
	}
	return b
}

func fragments() {
	fmt.Println("== fragments")
	b := icmp(true, 128, 0, 1<<16|1, noise(2992))
	f := func(id uint32, at, end int) []byte { return frag6(58, id, at, end < len(b), b[at:end]) }
	put(f(1, 0, 1448), f(1, 1448, 2896), f(1, 2896, 3000))
	say("in order", look(all(150)))
	put(f(2, 2896, 3000), f(2, 1448, 2896), f(2, 1448, 2896), f(2, 0, 1448))
	say("backwards, one twice", look(all(150)))
	put(f(3, 0, 1448), f(3, 1440, 2896), f(3, 1448, 2896), f(3, 2896, 3000))
	say("overlapping", look(all(150)))
	put(f(4, 0, 1448), frag6(58, 4, 1448, false, b[1448:1500]), f(4, 1448, 2896))
	say("more behind the last", look(all(150)))
	s := icmp(true, 128, 0, 1<<16|2, noise(20))
	put(frag6(58, 5, 0, false, s))
	say("one that is all", look(all(150)))
	put(frag6(58, 6, 0, true, b[:1445]))
	say("not a multiple of 8", look(all(150)))
	put(frag6(58, 7, 65528, false, b[:16]))
	say("too long", look(all(150)))
	b = icmp(false, 8, 0, 1<<16|1, noise(2992))
	g := func(id uint16, at, end int) []byte {
		fo := uint16(at / 8)
		if end < len(b) {
			fo |= 0x2000
		}
		return ip4(1, id, fo, b[at:end])
	}
	put(g(1, 0, 1480), g(1, 1480, 2960), g(1, 2960, 3000))
	say("IPv4", look(all(150)))
	put(g(2, 2960, 3000), g(2, 1480, 2960), g(2, 0, 1480))
	say("IPv4 backwards", look(all(150)))
	put(g(3, 0, 1480), g(3, 1472, 2960), g(3, 2960, 3000))
	say("IPv4 overlapping", look(all(150)))
}

func headers() {
	fmt.Println("== headers")
	echo := icmp(true, 128, 0, 1<<16|3, noise(8))
	pad := func(next byte) []byte { return []byte{next, 0, 1, 4, 0, 0, 0, 0} }
	opt := func(kind byte) []byte { return append([]byte{58, 0, kind, 4, 0, 0, 0, 0}, echo...) }
	for _, x := range []struct {
		what string
		p    []byte
	}{
		{"options for the hops and the end", ip6(0, append(append(pad(60), pad(58)...), echo...))},
		{"options for the hops, not first", ip6(60, append(append(pad(0), pad(58)...), echo...))},
		{"unknown option, pass over", ip6(60, opt(0x1e))},
		{"unknown option, drop", ip6(60, opt(0x5e))},
		{"unknown option, tell", ip6(60, opt(0x9e))},
		{"unknown option, tell if alone", ip6(60, opt(0xde))},
		{"a way that is over", ip6(43, append([]byte{58, 0, 77, 0, 0, 0, 0, 0}, echo...))},
		{"a way that goes on", ip6(43, append([]byte{58, 0, 77, 1, 0, 0, 0, 0}, echo...))},
		{"nothing follows", ip6(59, noise(8))},
		{"unknown protocol", ip6(200, noise(8))},
		{"unknown behind options", ip6(60, append(pad(200), noise(8)...))},
		{"IPv4, unknown protocol", ip4(200, 9, 0, noise(8))},
		{"UDP, nobody there", ip6(17, func() []byte {
			u := []byte{1, 1, 2, 2, 0, 12, 0, 0, 1, 2, 3, 4}
			be.PutUint16(u[6:], sum(u, part(he6[:], me6[:], 17, 12)))
			return u
		}())},
	} {
		put(x.p)
		say(x.what+":", look(all(100)))
	}
}

func getint(s, level, name int) string {
	v, e := syscall.GetsockoptInt(s, level, name)
	return fmt.Sprint(v, " ", no(e))
}

func datagrams() {
	fmt.Println("== datagrams")
	for _, v6 := range []bool{true, false} {
		fam, level, discover, mtu := syscall.AF_INET6, 41, 23, 24
		var to syscall.Sockaddr = &syscall.SockaddrInet6{Port: 7, Addr: he6}
		if !v6 {
			fam, level, discover, mtu = syscall.AF_INET, 0, 10, 14
			to = &syscall.SockaddrInet4{Port: 7, Addr: he4}
		}
		s, e := syscall.Socket(fam, syscall.SOCK_DGRAM, 0)
		must("socket", e)
		syscall.SetsockoptInt(s, 1, syscall.SO_SNDBUF, 200000)
		send := func(n int) string {
			e := syscall.Sendto(s, noise(n), 0, to)
			l := all(60)
			if len(l) > 6 {
				return fmt.Sprint(no(e), " ", len(l), " pieces, the last ", look(l)[strings.LastIndex(look(l), "|")+1:])
			}
			return fmt.Sprint(no(e), " ", look(l))
		}
		say("v6", v6, "discover", getint(s, level, discover), "mtu", getint(s, level, mtu))
		for _, n := range []int{1452, 1453, 1472, 1473, 4000, 65507, 65508, 65527, 65528} {
			say(n, send(n))
		}
		for _, d := range []int{0, 2, 3, 4, 5, 6, -1} {
			e := syscall.SetsockoptInt(s, level, discover, d)
			say("discover", d, no(e), getint(s, level, discover), "1400:", send(1400), "2000:", send(2000))
		}
		if v6 {
			syscall.SetsockoptInt(s, level, discover, 1)
			say("dontfrag", getint(s, 41, 62), no(syscall.SetsockoptInt(s, 41, 62, 1)), getint(s, 41, 62), send(2000), no(syscall.SetsockoptInt(s, 41, 62, 0)), send(2000))
		}
		say("connect", no(syscall.Connect(s, to)), "mtu", getint(s, level, mtu))
		syscall.Close(s)
	}
}

type peer struct {
	v6       bool
	fd       int
	sp       uint16
	seq, ack uint32 // the host's next, ours
	syn      []byte
}

func (c *peer) tcp(flags byte, opts []byte) {
	h := make([]byte, 20, 24)
	be.PutUint16(h, 80)
	be.PutUint16(h[2:], c.sp)
	be.PutUint32(h[4:], c.ack)
	be.PutUint32(h[8:], c.seq)
	h[12], h[13], h[14], h[15] = byte(20+len(opts))<<2, flags, 0xff, 0xff
	h = append(h, opts...)
	if c.v6 {
		be.PutUint16(h[16:], sum(h, part(he6[:], me6[:], 6, len(h))))
		put(ip6(6, h))
		return
	}
	be.PutUint16(h[16:], sum(h, part(he4[:], me4[:], 6, len(h))))
	put(ip4(6, 0, 0, h))
}

func (c *peer) head() int {
	if c.v6 {
		return 40
	}
	return 20
}

// dial has the host send a SYN.
func dial(v6 bool) *peer {
	c := &peer{v6: v6, ack: 5000}
	fam := syscall.AF_INET
	var to syscall.Sockaddr = &syscall.SockaddrInet4{Port: 80, Addr: he4}
	if v6 {
		fam, to = syscall.AF_INET6, &syscall.SockaddrInet6{Port: 80, Addr: he6}
	}
	c.fd, _ = syscall.Socket(fam, syscall.SOCK_STREAM|syscall.SOCK_NONBLOCK, 0)
	if e := syscall.Connect(c.fd, to); e != syscall.EINPROGRESS {
		say("BROKEN connect", e)
	}
	l := all(50)
	if len(l) == 0 {
		say("BROKEN no SYN")
		return c
	}
	c.syn = l[0]
	h := c.syn[c.head():]
	c.sp, c.seq = be.Uint16(h), be.Uint32(h[4:])+1
	return c
}

func (c *peer) complain(kind, code byte, info uint32, p []byte) {
	if c.v6 {
		put(ip6(58, icmp(true, kind, code, info, p[:min(len(p), 1232)])))
	} else {
		put(ip4(1, 0, 0, icmp(false, kind, code, info, p[:min(len(p), 548)])))
	}
}

func pathMTU() {
	fmt.Println("== path MTU")
	for _, v6 := range []bool{true, false} {
		c := dial(v6)
		say("v6", v6, "MSS", be.Uint16(c.syn[c.head()+22:]))
		c.tcp(0x12, []byte{2, 4, 0x05, 0xb4})
		c.ack++
		all(50)
		n, e := syscall.Write(c.fd, noise(6000))
		time.Sleep(50 * time.Millisecond)
		l := all(20)
		var first []byte
		got := 0
		for _, p := range l {
			if d := len(p) - c.head() - int(p[c.head()+12]>>4)*4; d > 0 {
				if first == nil {
					first = p
				}
				got += d
			}
		}
		say("wrote", n, no(e), "longest", len(slices.MaxFunc(l, func(a, b []byte) int { return len(a) - len(b) })), "bytes", got)
		kind, code := byte(2), byte(0)
		level, mtu := 41, 24
		if !v6 {
			kind, code, level, mtu = 3, 4, 0, 14
		}
		say("mtu", getint(c.fd, level, mtu))
		bad := slices.Clone(first)
		bad[c.head()+4] ^= 0x40
		c.complain(kind, code, 1300, bad)
		say("a number that was never sent", getint(c.fd, level, mtu))
		all(20)
		c.complain(kind, code, 1400, first)
		say("1400", getint(c.fd, level, mtu))
		var next []byte
		for end := time.Now().Add(4 * time.Second); time.Now().Before(end) && next == nil; {
			for _, p := range all(20) {
				if be.Uint32(p[c.head()+4:]) == c.seq && next == nil {
					next = p
				}
			}
		}
		say("again", next != nil && len(next) <= 1400 && len(next) > 1300)
		c.complain(kind, code, 1450, first)
		say("not larger", getint(c.fd, level, mtu))
		c.complain(kind, code, 300, first)
		say("not too small", getint(c.fd, level, mtu))
		for at := 0; at < 6000; { // it all arrives
			c.seq += 1000
			at += 1000
			c.tcp(0x10, nil)
			all(5)
		}
		all(50)
		syscall.Write(c.fd, noise(3000))
		l = all(50)
		say("new data", len(l) > 0 && len(slices.MaxFunc(l, func(a, b []byte) int { return len(a) - len(b) })) <= 1280)
		c.tcp(4, nil)
		syscall.Close(c.fd)
		all(20)
	}
}

func refusals() {
	fmt.Println("== a connection that does not come")
	try := func(v6 bool, kind, code byte) {
		c := dial(v6)
		c.complain(kind, code, 0, c.syn)
		time.Sleep(30 * time.Millisecond)
		e, _ := syscall.GetsockoptInt(c.fd, 1, syscall.SO_ERROR)
		say("v6", v6, kind, code, "error", e)
		syscall.Close(c.fd)
		all(20)
	}
	for code := range byte(7) {
		try(true, 1, code)
	}
	for _, code := range []byte{0, 1, 2, 3, 9, 10, 11, 13} {
		try(false, 3, code)
	}
}

func settings() {
	fmt.Println("== settings")
	const conf = "/proc/sys/net/ipv6/conf/"
	read := func(n string) string {
		b, e := os.ReadFile(conf + n)
		if p, ok := e.(*os.PathError); ok {
			return fmt.Sprint("errno ", no(p.Err))
		}
		return strings.TrimSpace(string(b))
	}
	write := func(n, v string) int {
		f, e := os.OpenFile(conf+n, os.O_WRONLY, 0)
		if e != nil {
			return no(e.(*os.PathError).Err)
		}
		defer f.Close()
		_, e = syscall.Write(int(f.Fd()), []byte(v))
		return no(e)
	}
	for _, n := range []string{"lo/disable_ipv6", "lo/mtu", "all/mtu", "tun0/mtu", "tun0/hop_limit", "tun0/forwarding", "default/use_tempaddr", "default/accept_ra", "default/autoconf", "default/addr_gen_mode", "default/stable_secret"} {
		say(n, read(n))
	}
	loop := func() int {
		s, _ := syscall.Socket(syscall.AF_INET6, syscall.SOCK_DGRAM, 0)
		defer syscall.Close(s)
		return no(syscall.Bind(s, &syscall.SockaddrInet6{Addr: [16]byte{15: 1}}))
	}
	say("::1", loop(), "off", write("lo/disable_ipv6", "1"), read("lo/disable_ipv6"), loop(), "on", write("lo/disable_ipv6", "0"), loop())
	say("mode", write("default/addr_gen_mode", "2"), write("default/addr_gen_mode", "4"), write("default/addr_gen_mode", "1"), read("default/addr_gen_mode"), write("default/addr_gen_mode", "x"))
	say("secret", write("default/stable_secret", "nonsense"), write("default/stable_secret", "2001:db8::1:2"), read("default/stable_secret"), read("default/addr_gen_mode"))
	v6 := func() (n int) {
		b, _ := os.ReadFile("/proc/net/if_inet6")
		return strings.Count(string(b), "tun0")
	}
	say("tun0", v6(), write("tun0/disable_ipv6", "1"), v6(), read("tun0/disable_ipv6"), write("tun0/disable_ipv6", "0"), v6())
	say("all", write("all/disable_ipv6", "1"), v6(), loop(), read("lo/disable_ipv6"), read("default/disable_ipv6"), read("tun0/disable_ipv6"), write("all/disable_ipv6", "0"), v6(), loop())
	fi, e := os.Stat(conf + "default/stable_secret")
	if e == nil {
		say(fi.Mode())
	}
}

func main() {
	for _, d := range []string{"dev", "proc"} {
		os.Mkdir("/"+d, 0o755)
	}
	syscall.Mount("dev", "/dev", "devtmpfs", 0, "")
	syscall.Mount("proc", "/proc", "proc", 0, "")
	mods, _ := filepath.Glob("/mods/*.ko") // (built into Cookie, a module in the reference kernel)
	for _, m := range mods {
		f, _ := os.Open(m)
		p := []byte{0}
		if _, _, e := syscall.Syscall(uintptr(map[string]int{"arm64": 273, "amd64": 313}[runtime.GOARCH]), f.Fd(), uintptr(unsafe.Pointer(&p[0])), 0); e != 0 {
			fmt.Println("BROKEN module", m, e)
		}
	}
	fmt.Println("== START")
	setup()
	fragments()
	headers()
	datagrams()
	pathMTU()
	refusals()
	settings()
	fmt.Println("== END")
	syscall.Sync()
	syscall.Reboot(syscall.LINUX_REBOOT_CMD_POWER_OFF)
}
