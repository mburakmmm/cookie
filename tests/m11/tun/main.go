// /dev/net/tun and routes (M11.5): the device, rtnetlink and the ioctls of its
// interface, packets both ways, checksums and segments left to the kernel.
// PID 1; the same program runs on Linux 6.12 (scripts/m11.py).
package main

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const (
	setIff, getIff, features         = 0x400454ca, 0x800454d2, 0x800454cf
	persist, setOwner, setGroup      = 0x400454cb, 0x400454cc, 0x400454ce
	setLink, offload                 = 0x400454cd, 0x400454d0
	getSnd, setSnd, getHdr, setHdr   = 0x800454d3, 0x400454d4, 0x800454d7, 0x400454d8
	carrier                          = 0x400454e2
	iffTun, iffTap, noPI, vnet, excl = 1, 2, 0x1000, 0x4000, 0x8000
	newLink, delLink, getLink        = 16, 17, 18
	newAddr, delAddr, getAddr        = 20, 21, 22
	newRule, delRule, getRule        = 32, 33, 34
	newRoute, delRoute, getRoute     = 24, 25, 26
	fExcl, fReplace, fCreate, fDump  = 0x200, 0x100, 0x400, 0x300
	bindToDevice                     = 25
	gFlags, sFlags, gAddr, sAddr     = 0x8913, 0x8914, 0x8915, 0x8916
	gMask, sMask, gDst, sDst, gBrd   = 0x891b, 0x891c, 0x8917, 0x8918, 0x8919
	gMTU, sMTU, gIndex, gQlen, gHW   = 0x8921, 0x8922, 0x8933, 0x8942, 0x8927
	gName, gConf, gMetric, addrt     = 0x8910, 0x8912, 0x891d, 0x890b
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

func ioctl(fd int, req uintptr, p unsafe.Pointer) int {
	_, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), req, uintptr(p))
	return int(e)
}

func ioctlN(fd int, req, v uintptr) int {
	_, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), req, v)
	return int(e)
}

type ifreq struct {
	name [16]byte
	data [24]byte
}

func req(name string) *ifreq { r := &ifreq{}; copy(r.name[:], name); return r }
func (r *ifreq) str() string { s, _, _ := strings.Cut(string(r.name[:]), "\x00"); return s }
func (r *ifreq) u16() uint16 { return binary.LittleEndian.Uint16(r.data[:]) }

func open() int {
	fd, e := syscall.Open("/dev/net/tun", syscall.O_RDWR|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if e != nil {
		say("BROKEN open", e)
	}
	return fd
}

func set(fd int, name string, flags uint16) string {
	r := req(name)
	binary.LittleEndian.PutUint16(r.data[:], flags)
	e := ioctl(fd, setIff, unsafe.Pointer(r))
	return fmt.Sprintf("%d %q %#x", e, r.str(), r.u16())
}

func iff(fd int) string {
	r := &ifreq{}
	e := ioctl(fd, getIff, unsafe.Pointer(r))
	return fmt.Sprintf("%d %q %#x", e, r.str(), r.u16())
}

func tun(name string, flags uint16) int {
	fd := open()
	if s := set(fd, name, iffTun|flags); !strings.HasPrefix(s, "0 ") {
		say("BROKEN tun", s)
	}
	return fd
}

func poll(fd int, ms int) string {
	p := struct {
		fd      int32
		ev, rev int16
	}{int32(fd), 0x1f, 0}
	ts := syscall.NsecToTimespec(int64(ms) * 1e6)
	n, _, e := syscall.Syscall6(syscall.SYS_PPOLL, uintptr(unsafe.Pointer(&p)), 1, uintptr(unsafe.Pointer(&ts)), 0, 0, 0)
	return fmt.Sprintf("%d %d %#x", n, e, p.rev)
}

func read(fd, n int) ([]byte, int) {
	b := make([]byte, n)
	m, e := syscall.Read(fd, b)
	return b[:max(m, 0)], no(e)
}

func write(fd int, b []byte) string {
	n, e := syscall.Write(fd, b)
	return fmt.Sprint(n, " ", no(e))
}

// ---- rtnetlink ----

var ctl int

func attr(b []byte, typ uint16, v []byte) []byte {
	h := make([]byte, 4)
	binary.LittleEndian.PutUint16(h, uint16(4+len(v)))
	binary.LittleEndian.PutUint16(h[2:], typ)
	b = append(append(b, h...), v...)
	for len(b)%4 != 0 {
		b = append(b, 0)
	}
	return b
}

func u32(v int) []byte { return binary.LittleEndian.AppendUint32(nil, uint32(v)) }

func ask(typ, flags uint16, body []byte) (msgs [][]byte, errno int) {
	b := make([]byte, 16, 16+len(body))
	binary.LittleEndian.PutUint16(b[4:], typ)
	binary.LittleEndian.PutUint16(b[6:], flags|5)
	binary.LittleEndian.PutUint32(b[8:], 1)
	b = append(b, body...)
	binary.LittleEndian.PutUint32(b, uint32(len(b)))
	fd, _ := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_RAW, 0)
	defer syscall.Close(fd)
	syscall.Sendto(fd, b, 0, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK})
	r := make([]byte, 1<<16)
	for {
		n, _, e := syscall.Recvfrom(fd, r, 0)
		if e != nil {
			return msgs, no(e)
		}
		for d := r[:n]; len(d) >= 16; {
			l := int(binary.LittleEndian.Uint32(d))
			switch t := binary.LittleEndian.Uint16(d[4:]); t {
			case 2:
				return msgs, -int(int32(binary.LittleEndian.Uint32(d[16:])))
			case 3:
				return msgs, 0
			default:
				msgs = append(msgs, slices.Clone(d[:l]))
				if flags&fDump == 0 && t != typ {
					return msgs, 0
				}
			}
			d = d[min((l+3)&^3, len(d)):]
		}
	}
}

func index(name string) int {
	r := req(name)
	if ioctl(ctl, gIndex, unsafe.Pointer(r)) != 0 {
		return 0
	}
	return int(binary.LittleEndian.Uint32(r.data[:]))
}

func name(idx int) string {
	r := &ifreq{}
	binary.LittleEndian.PutUint32(r.data[:], uint32(idx))
	if e := ioctl(ctl, gName, unsafe.Pointer(r)); e != 0 {
		return fmt.Sprint("?", e)
	}
	return r.str()
}

func attrs(b []byte) map[uint16][]byte {
	m := map[uint16][]byte{}
	for len(b) >= 4 {
		l := int(binary.LittleEndian.Uint16(b))
		if l < 4 || l > len(b) {
			break
		}
		m[binary.LittleEndian.Uint16(b[2:])&0x3fff] = b[4:l]
		b = b[min((l+3)&^3, len(b)):]
	}
	return m
}

func ip(b []byte) string {
	a, ok := netip.AddrFromSlice(b)
	if !ok {
		return hex.EncodeToString(b)
	}
	if a.IsLinkLocalUnicast() && a.Is6() {
		return "fe80::*" // (by chance)
	}
	return a.String()
}

// show is what a message says, as far as it is compared.
func show(m []byte) string {
	typ, b := binary.LittleEndian.Uint16(m[4:]), m[16:]
	switch typ {
	case newLink, delLink:
		a := attrs(b[16:])
		s := fmt.Sprintf("%s %s type %d flags %#x mtu %d qlen %d oper %d", map[uint16]string{newLink: "link", delLink: "no link"}[typ], strings.TrimRight(string(a[3]), "\x00"),
			binary.LittleEndian.Uint16(b[2:]), binary.LittleEndian.Uint32(b[8:]), binary.LittleEndian.Uint32(a[4]), binary.LittleEndian.Uint32(a[13]), a[16])
		if v, ok := a[1]; ok {
			s += fmt.Sprint(" address ", hex.EncodeToString(v))
		}
		if v, ok := a[18]; ok {
			s += fmt.Sprintf(" kind %q", strings.TrimRight(string(attrs(v)[1]), "\x00"))
		}
		return s
	case newAddr, delAddr:
		a := attrs(b[8:])
		s := fmt.Sprintf("%s %s family %d /%d flags %#x scope %d", map[uint16]string{newAddr: "addr", delAddr: "no addr"}[typ], name(int(binary.LittleEndian.Uint32(b[4:]))), b[0], b[1], b[2], b[3])
		for _, k := range []uint16{1, 2, 4} {
			if v, ok := a[k]; ok {
				s += fmt.Sprintf(" %d=%s", k, ip(v))
			}
		}
		if v, ok := a[3]; ok {
			s += fmt.Sprintf(" label %q", v)
		}
		return s
	case newRoute, delRoute:
		a := attrs(b[12:])
		s := fmt.Sprintf("%s family %d /%d table %d proto %d scope %d type %d", map[uint16]string{newRoute: "route", delRoute: "no route"}[typ], b[0], b[1], b[4], b[5], b[6], b[7])
		for _, k := range []uint16{1, 5, 7} {
			if v, ok := a[k]; ok {
				s += fmt.Sprintf(" %s=%s", map[uint16]string{1: "dst", 5: "via", 7: "src"}[k], ip(v))
			}
		}
		if v, ok := a[4]; ok {
			s += " dev " + name(int(binary.LittleEndian.Uint32(v)))
		}
		if v, ok := a[6]; ok {
			s += fmt.Sprint(" metric ", binary.LittleEndian.Uint32(v))
		}
		return s
	}
	switch typ {
	case newRule, delRule:
		a := attrs(b[12:])
		s := fmt.Sprintf("%s family %d dst /%d src /%d table %d action %d flags %#x", map[uint16]string{newRule: "rule", delRule: "no rule"}[typ], b[0], b[1], b[2], b[4], b[7], binary.LittleEndian.Uint32(b[8:]))
		for _, k := range []uint16{1, 2, 3, 6, 10, 14, 15, 16, 17, 21} {
			if v, ok := a[k]; ok {
				s += fmt.Sprintf(" %d=%x", k, v)
			}
		}
		return s
	}
	return fmt.Sprint("type ", typ)
}

// list dumps what there is of a kind (the main table's routes).
func list(what string, fam byte, skip ...string) {
	typ := map[string]uint16{"links": getLink, "addrs": getAddr, "routes": getRoute, "tables": getRoute, "rules": getRule}[what]
	body := make([]byte, map[string]int{"links": 16, "addrs": 8, "routes": 12, "tables": 12, "rules": 12}[what])
	body[0] = fam
	msgs, e := ask(typ, fDump, body)
	// Linux first looks whether somebody else has a new address (tentative).
	tentative := func(m []byte) bool { return what == "addrs" && m[16] == 10 && m[16+2]&0x40 != 0 }
	for i := 0; i < 30 && slices.ContainsFunc(msgs, tentative); i++ {
		time.Sleep(100 * time.Millisecond)
		msgs, e = ask(typ, fDump, body)
	}
	var l []string
	for _, m := range msgs {
		if what == "routes" && (m[16+4] != 254 || m[16+7] != 1) {
			continue // (local and broadcast routes, and multicast)
		}
		if what == "tables" && (m[16+4] == 255 || m[16+7] == 5 || m[16] == 10 && m[16+4] == 254) {
			continue
		}
		s := show(m)
		if what == "addrs" && fam == 0 && strings.Contains(s, "fe80") && slices.Contains(skip, "ll") {
			continue
		}
		l = append(l, s)
	}
	if fam != 2 {
		sort.Strings(l)
	}
	say(what, e, len(l))
	for _, s := range l {
		say(" ", s)
	}
}

func up(dev string, on int) int {
	b := make([]byte, 16)
	binary.LittleEndian.PutUint32(b[4:], uint32(index(dev)))
	binary.LittleEndian.PutUint32(b[8:], uint32(on))
	binary.LittleEndian.PutUint32(b[12:], 1)
	_, e := ask(newLink, 0, b)
	return e
}

func addr(typ, flags uint16, dev, a, peer string) int {
	p := netip.MustParsePrefix(a)
	b := make([]byte, 8)
	b[0], b[1] = 2, byte(p.Bits())
	if p.Addr().Is6() {
		b[0] = 10
	}
	binary.LittleEndian.PutUint32(b[4:], uint32(index(dev)))
	b = attr(b, 2, p.Addr().AsSlice())
	if peer != "" {
		b = attr(b, 1, netip.MustParseAddr(peer).AsSlice())
	} else {
		b = attr(b, 1, p.Addr().AsSlice())
	}
	_, e := ask(typ, flags, b)
	return e
}

// route: dst via gw dev metric (each may be missing: "" or 0).
func route(typ, flags uint16, dst, gw, dev string, metric int, src string) int {
	p := netip.MustParsePrefix(dst)
	b := make([]byte, 12)
	b[0], b[1], b[4], b[5], b[7] = 2, byte(p.Bits()), 254, 3, 1
	if p.Addr().Is6() {
		b[0] = 10
	}
	if gw == "" && b[0] == 2 {
		b[6] = 253
	}
	if typ == delRoute {
		b[5], b[6] = 0, 255
	}
	if p.Bits() > 0 {
		b = attr(b, 1, p.Addr().AsSlice())
	}
	if gw != "" {
		b = attr(b, 5, netip.MustParseAddr(gw).AsSlice())
	}
	if dev != "" {
		b = attr(b, 4, u32(index(dev)))
	}
	if metric != 0 {
		b = attr(b, 6, u32(metric))
	}
	if src != "" {
		b = attr(b, 7, netip.MustParseAddr(src).AsSlice())
	}
	_, e := ask(typ, flags, b)
	return e
}

// ---- packets ----

func sum(b []byte, s uint32) uint16 {
	for ; len(b) > 1; b = b[2:] {
		s += uint32(b[0])<<8 | uint32(b[1])
	}
	if len(b) == 1 {
		s += uint32(b[0]) << 8
	}
	for s > 0xffff {
		s = s>>16 + s&0xffff
	}
	return ^uint16(s)
}

// packet makes an IP packet; half: only the pseudo header's sum is in it.
func packet(src, dst string, proto byte, body []byte, half bool) []byte {
	s, d := netip.MustParseAddr(src).AsSlice(), netip.MustParseAddr(dst).AsSlice()
	off := map[byte]int{1: 2, 58: 2, 6: 16, 17: 6}[proto]
	body = slices.Clone(body)
	body[off], body[off+1] = 0, 0
	ps := uint32(0)
	if proto != 1 {
		ps = uint32(^sum(append(slices.Clone(s), d...), uint32(proto)+uint32(len(body))))
	}
	if half {
		binary.BigEndian.PutUint16(body[off:], uint16(ps))
	} else {
		binary.BigEndian.PutUint16(body[off:], sum(body, ps))
	}
	if len(s) == 16 {
		h := make([]byte, 8)
		h[0], h[6], h[7] = 0x60, proto, 64
		binary.BigEndian.PutUint16(h[4:], uint16(len(body)))
		return slices.Concat(h, s, d, body)
	}
	h := make([]byte, 12)
	h[0], h[6], h[8], h[9] = 0x45, 0x40, 64, proto
	binary.BigEndian.PutUint16(h[2:], uint16(20+len(body)))
	h = slices.Concat(h, s, d)
	binary.BigEndian.PutUint16(h[10:], sum(h, 0))
	return append(h, body...)
}

func udp(sp, dp int, data string) []byte {
	b := make([]byte, 8)
	binary.BigEndian.PutUint16(b, uint16(sp))
	binary.BigEndian.PutUint16(b[2:], uint16(dp))
	binary.BigEndian.PutUint16(b[4:], uint16(8+len(data)))
	return append(b, data...)
}

func tcp(sp, dp int, seq, ack uint32, flags byte, data []byte) []byte {
	b := make([]byte, 20)
	binary.BigEndian.PutUint16(b, uint16(sp))
	binary.BigEndian.PutUint16(b[2:], uint16(dp))
	binary.BigEndian.PutUint32(b[4:], seq)
	binary.BigEndian.PutUint32(b[8:], ack)
	b[12], b[13], b[14] = 0x50, flags, 0xff
	return append(b, data...)
}

// tell is a packet that came out, without what is by chance.
func tell(p []byte) string {
	if len(p) < 20 {
		return fmt.Sprintf("% x", p)
	}
	var proto byte
	var a, b string
	var body []byte
	ok, ttl := true, byte(0)
	ps := uint32(0)
	if p[0]>>4 == 4 {
		proto, ttl, a, b, body = p[9], p[8], ip(p[12:16]), ip(p[16:20]), p[20:]
		ok = p[0] == 0x45 && sum(p[:20], 0) == 0 && int(binary.BigEndian.Uint16(p[2:])) == len(p)
		ps = uint32(^sum(p[12:20], uint32(proto)+uint32(len(body))))
	} else {
		if len(p) < 40 {
			return fmt.Sprintf("% x", p)
		}
		proto, ttl, a, b, body = p[6], p[7], ip(p[8:24]), ip(p[24:40]), p[40:]
		ok = int(binary.BigEndian.Uint16(p[4:])) == len(body)
		ps = uint32(^sum(p[8:40], uint32(proto)+uint32(len(body))))
	}
	if proto == 1 {
		ps = 0
	}
	s := fmt.Sprintf("%s > %s proto %d ttl %d length %d sums %v %v", a, b, proto, ttl, len(p), ok, sum(body, ps) == 0)
	switch {
	case proto == 17 && len(body) >= 8:
		s += fmt.Sprintf(" udp to %d %q", binary.BigEndian.Uint16(body[2:]), body[8:min(len(body), 40)])
	case proto == 6 && len(body) >= 20:
		s += fmt.Sprintf(" tcp flags %#x data %d", body[13], len(body)-int(body[12]>>4)*4)
	case (proto == 1 || proto == 58) && len(body) >= 8:
		s += fmt.Sprintf(" icmp %d %d %q", body[0], body[1], body[8:min(len(body), 40)])
	}
	return s
}

// next is the next packet that comes out of fd; what the machine sends by
// itself (router and group messages, to ff02::) is left out.
func next(fd, head int) []byte {
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end); {
		b, e := read(fd, 70000)
		if e != 0 {
			time.Sleep(2 * time.Millisecond)
			continue
		}
		if p := b[head:]; len(p) >= 40 && p[0]>>4 == 6 && p[24] == 0xff {
			continue
		}
		return b
	}
	return nil
}

func quiet(fd, head int) string { // nothing comes
	time.Sleep(50 * time.Millisecond)
	for {
		b, e := read(fd, 70000)
		if e != 0 {
			return fmt.Sprint("nothing ", e)
		}
		if p := b[head:]; len(p) < 40 || p[0]>>4 != 6 || p[24] != 0xff {
			return tell(p)
		}
	}
}

func sock(typ int, bind string) int {
	a := netip.MustParseAddrPort(bind)
	fam := syscall.AF_INET
	var sa syscall.Sockaddr = &syscall.SockaddrInet4{Port: int(a.Port())}
	if a.Addr().Is6() {
		fam, sa = syscall.AF_INET6, &syscall.SockaddrInet6{Port: int(a.Port()), Addr: a.Addr().As16()}
	} else {
		sa.(*syscall.SockaddrInet4).Addr = a.Addr().As4()
	}
	fd, _ := syscall.Socket(fam, typ|syscall.SOCK_CLOEXEC, 0)
	syscall.SetsockoptTimeval(fd, 1, 20, &syscall.Timeval{Sec: 2})
	if e := syscall.Bind(fd, sa); e != nil {
		say("bind", no(e))
	}
	return fd
}

func to(a string) syscall.Sockaddr {
	x := netip.MustParseAddrPort(a)
	if x.Addr().Is6() {
		return &syscall.SockaddrInet6{Port: int(x.Port()), Addr: x.Addr().As16()}
	}
	return &syscall.SockaddrInet4{Port: int(x.Port()), Addr: x.Addr().As4()}
}

func toAddr(a string) syscall.Sockaddr { return to(a) }

func recv(fd int) string {
	b := make([]byte, 200)
	n, from, e := syscall.Recvfrom(fd, b, 0)
	if e != nil {
		return fmt.Sprint("errno ", no(e))
	}
	switch s := from.(type) {
	case *syscall.SockaddrInet4:
		return fmt.Sprintf("%q from %v:%d", b[:n], netip.AddrFrom4(s.Addr), s.Port)
	case *syscall.SockaddrInet6:
		return fmt.Sprintf("%q from %v:%d", b[:n], netip.AddrFrom16(s.Addr), s.Port)
	}
	return fmt.Sprintf("%q", b[:n])
}

// from is the address that a connect to a takes.
func from(a string) string {
	fam := syscall.AF_INET
	if strings.Contains(a, "[") {
		fam = syscall.AF_INET6
	}
	fd, _ := syscall.Socket(fam, syscall.SOCK_DGRAM, 0)
	defer syscall.Close(fd)
	if e := syscall.Connect(fd, to(a)); e != nil {
		return fmt.Sprint("errno ", no(e))
	}
	n, _ := syscall.Getsockname(fd)
	switch s := n.(type) {
	case *syscall.SockaddrInet4:
		return netip.AddrFrom4(s.Addr).String()
	case *syscall.SockaddrInet6:
		return ip(s.Addr[:])
	}
	return "?"
}

func cat(f string) string {
	b, e := os.ReadFile(f)
	if e != nil {
		return fmt.Sprint("errno ", no(e.(*os.PathError).Err))
	}
	return fmt.Sprintf("%q", b)
}

func ipv4(fd int, r uintptr, dev string, a string) string {
	q := req(dev)
	if a != "" {
		q.data[0] = 2
		x := netip.MustParseAddr(a).As4()
		copy(q.data[4:], x[:])
	}
	e := ioctl(fd, r, unsafe.Pointer(q))
	return fmt.Sprintf("%d %d %s", e, q.u16(), ip(q.data[4:8]))
}

var steps = []struct {
	name string
	f    func()
}{
	{"not attached", func() {
		var st syscall.Stat_t
		syscall.Stat("/dev/net/tun", &st)
		say(fmt.Sprintf("%#o %#x", st.Mode, st.Rdev))
		fd := open()
		var v uint32
		say(ioctl(fd, features, unsafe.Pointer(&v)), v&(iffTun|noPI|0x2000|vnet) == iffTun|noPI|0x2000|vnet)
		_, e := read(fd, 100)
		say(e, write(fd, make([]byte, 40)), poll(fd, 0), iff(fd))
		say(ioctlN(fd, persist, 1), ioctlN(fd, setOwner, 1), ioctlN(fd, offload, 0), ioctl(fd, getSnd, unsafe.Pointer(&v)), ioctlN(fd, 0x5401, 0), ioctlN(fd, 0x12345, 0))
		say(ioctlN(fd, setIff, 1), set(fd, "", 0), set(fd, "", noPI), set(fd, "", 3))
		syscall.Close(fd)
	}},
	{"names", func() {
		a, b, c := open(), open(), open()
		say(set(a, "", iffTun), "|", set(a, "", iffTun), "|", iff(a))
		say(set(b, "vpn%d", iffTun|noPI|vnet), "|", iff(b))
		say(set(c, "vpn0", iffTun), "|", set(c, "tun0", iffTun|excl), "|", set(c, "tun0", iffTap), "|", set(c, "lo", iffTun))
		for _, n := range []string{"a/b", "a b", ".", "..", "x%s", "x%d%d", "a:b", "fifteen_letters", "sixteen__letters_"} {
			f := open()
			say(n, set(f, n, iffTun|noPI))
			syscall.Close(f)
		}
		say(name(index("tun0")), index("tun0") > 0, index("nope"), name(9999))
		list("links", 0)
		for _, f := range []int{a, b, c} {
			syscall.Close(f)
		}
		say(index("tun0"), index("vpn0"))
	}},
	{"settings", func() {
		fd := tun("t", noPI)
		var v, w uint32
		say(ioctl(fd, getSnd, unsafe.Pointer(&v)), v, ioctl(fd, setSnd, unsafe.Pointer(&w)))
		w = 5000
		say(ioctl(fd, setSnd, unsafe.Pointer(&w)), ioctl(fd, getSnd, unsafe.Pointer(&v)), v)
		say(ioctl(fd, getHdr, unsafe.Pointer(&v)), v)
		for _, x := range []uint32{12, 9, 0, 10} {
			say(ioctl(fd, setHdr, unsafe.Pointer(&x)), ioctl(fd, getHdr, unsafe.Pointer(&v)), v)
		}
		for _, x := range []uintptr{0, 1, 2, 4, 7, 15, 8, 0x100, 0x101, 1} {
			say("offload", x, ioctlN(fd, offload, x))
		}
		say(ioctl(fd, getSnd, nil), ioctlN(fd, setLink, 512), ioctlN(fd, 0x5401, 0), ioctlN(fd, 0x12345, 0))
		list("links", 0)
		ioctlN(fd, setLink, 0xfffe)
		say(up("t", 1), ioctlN(fd, setLink, 512))
		say(ioctlN(fd, carrier, 0))
		x := uint32(0)
		say(ioctl(fd, carrier, unsafe.Pointer(&x)))
		time.Sleep(1200 * time.Millisecond) // (Linux tells of it later, at most once in a second)
		list("links", 0)
		say(cat("/sys/class/net/t/operstate"))
		x = 1
		say(ioctl(fd, carrier, unsafe.Pointer(&x)))
		time.Sleep(1200 * time.Millisecond) // (Linux tells of it later, at most once in a second)
		list("links", 0)
		say(cat("/sys/class/net/t/operstate"))
		syscall.Close(fd)
	}},
	{"who may", func() {
		runtime.LockOSThread()
		setuid := func(u int) { syscall.RawSyscall(syscall.SYS_SETRESUID, ^uintptr(0), uintptr(u), ^uintptr(0)) }
		fd, fd2 := tun("mine", noPI), open()
		say(ioctlN(fd, setOwner, 1000), ioctlN(fd, persist, 1), iff(fd), cat("/sys/class/net/mine/owner"), cat("/sys/class/net/mine/tun_flags"), cat("/sys/class/net/mine/group"))
		say(set(fd2, "mine", iffTun|noPI))
		syscall.Close(fd)
		say(index("mine") > 0)
		list("links", 0)
		setuid(1001)
		say(set(fd2, "mine", iffTun|noPI), set(fd2, "other", iffTun))
		setuid(0)
		setuid(1000)
		say(set(fd2, "mine", iffTun))
		s := req("mine")
		s.data[0] = 1
		say(ioctl(ctl, sFlags, unsafe.Pointer(s)), up("mine", 1), addr(newAddr, fCreate, "mine", "10.0.0.1/24", ""), route(newRoute, fCreate, "10.0.0.0/8", "", "mine", 0, ""))
		setuid(0)
		say(ioctlN(fd2, persist, 0))
		syscall.Close(fd2)
		say(index("mine"))
	}},
	{"addresses", func() {
		fd := tun("t", noPI)
		list("addrs", 0)
		say(addr(newAddr, fCreate|fExcl, "t", "10.9.0.1/24", ""), addr(newAddr, fCreate|fExcl, "t", "10.9.0.1/24", ""), addr(newAddr, fCreate|fReplace, "t", "10.9.0.1/24", ""),
			addr(newAddr, fCreate|fExcl, "t", "fd00::1/64", ""), addr(newAddr, fCreate|fExcl, "t", "fd00::1/64", ""))
		time.Sleep(100 * time.Millisecond) // (duplicate address detection is over at once, but by itself)
		list("addrs", 0)
		list("routes", 2)
		say(from("10.9.0.7:9"), from("10.9.0.1:9"))
		say(up("t", 1))
		list("addrs", 0)
		list("routes", 2)
		list("routes", 10)
		say(from("10.9.0.7:9"), from("10.9.0.1:9"), from("10.9.1.7:9"), from("[fd00::9]:9"), from("[fd01::9]:9"))
		say(addr(newAddr, fCreate|fExcl, "t", "10.9.0.2/24", ""), addr(newAddr, fCreate|fExcl, "t", "10.8.0.1/32", ""), addr(newAddr, fCreate|fExcl, "t", "10.7.0.1/32", "10.7.0.2"), addr(newAddr, fCreate|fExcl, "t", "10.6.0.1/16", ""),
			addr(newAddr, fCreate|fExcl, "t", "fd02::1/128", ""))
		list("routes", 2)
		list("routes", 10)
		say(from("10.7.0.2:9"), from("10.6.3.3:9"))
		say(addr(delAddr, 0, "t", "10.6.0.1/16", ""), addr(delAddr, 0, "t", "10.6.0.1/16", ""), addr(delAddr, 0, "t", "10.7.0.1/32", "10.7.0.2"), addr(delAddr, 0, "t", "fd02::1/128", ""), addr(delAddr, 0, "t", "fd02::1/128", ""))
		list("addrs", 0)
		list("routes", 2)
		list("routes", 10)
		say(up("t", 0))
		list("addrs", 0)
		list("routes", 2)
		list("routes", 10)
		say(up("t", 1))
		list("addrs", 0, "ll")
		list("routes", 2)
		syscall.Close(fd)
		list("addrs", 0)
		list("routes", 2)
	}},
	{"routes", func() {
		a, b := tun("a", noPI), tun("b", noPI)
		say(route(newRoute, fCreate|fExcl, "10.1.0.0/16", "", "a", 0, ""), route(newRoute, fCreate|fExcl, "10.1.0.0/16", "", "", 0, ""))
		addr(newAddr, fCreate, "a", "10.9.0.1/24", "")
		addr(newAddr, fCreate, "b", "10.8.0.1/24", "")
		up("a", 1)
		up("b", 1)
		c := uint16(fCreate | fExcl)
		say(route(newRoute, c, "10.1.0.0/16", "", "a", 0, ""), route(newRoute, c, "10.1.0.0/16", "", "a", 0, ""), route(newRoute, c, "10.1.0.0/16", "", "b", 0, ""), route(newRoute, c, "10.1.0.0/16", "", "b", 7, ""),
			route(newRoute, c, "10.1.2.0/24", "10.8.0.9", "b", 0, ""), route(newRoute, c, "10.1.3.0/24", "10.8.0.9", "", 0, ""), route(newRoute, c, "10.1.4.0/24", "10.5.0.9", "", 0, ""), route(newRoute, c, "10.1.4.0/24", "10.5.0.9", "b", 0, ""),
			route(newRoute, c, "10.1.4.1/24", "", "b", 0, ""), route(newRoute, c, "10.1.4.0/24", "10.8.0.1", "b", 0, ""), route(newRoute, c, "10.1.4.0/24", "", "b", 0, "10.9.0.1"), route(newRoute, c, "10.1.5.0/24", "", "b", 0, "10.99.0.1"),
			route(newRoute, fReplace, "10.77.0.0/16", "", "a", 0, ""), route(newRoute, 0, "10.77.0.0/16", "", "a", 0, ""), route(newRoute, c, "0.0.0.0/0", "10.9.0.254", "a", 50, ""), route(newRoute, c, "0.0.0.0/0", "", "b", 40, ""))
		list("routes", 2)
		for _, x := range []string{"10.1.9.9", "10.1.2.9", "10.1.4.9", "8.8.8.8", "10.8.0.200"} {
			say(x, from(x+":9"))
		}
		say(route(newRoute, fCreate|fReplace, "10.1.2.0/24", "", "a", 0, ""), route(newRoute, fReplace, "10.1.0.0/16", "", "b", 7, "10.9.0.1"))
		say(route(delRoute, 0, "10.1.3.0/24", "10.8.0.8", "", 0, ""), route(delRoute, 0, "10.1.3.0/24", "", "a", 0, ""), route(delRoute, 0, "10.1.3.0/24", "", "", 0, ""), route(delRoute, 0, "10.1.3.0/24", "", "", 0, ""), route(delRoute, 0, "0.0.0.0/0", "", "", 40, ""))
		list("routes", 2)
		say(from("8.8.8.8:9"))
		say(cat("/proc/net/route"))
		addr(newAddr, fCreate, "a", "fd00::1/64", "")
		say(route(newRoute, c, "fd05::/16", "", "a", 0, ""), route(newRoute, c, "fd05::/16", "", "a", 0, ""), route(newRoute, c, "::/0", "", "b", 9, ""), route(newRoute, c, "fd06::/16", "fd00::9", "a", 0, ""), route(newRoute, c, "fd07::/16", "fd99::9", "a", 0, ""), route(newRoute, c, "fd06::/16", "", "b", 0, ""))
		list("routes", 10)
		say(from("[fd05::9]:9"), from("[fd06::9]:9"))
		say(route(delRoute, 0, "fd05::/16", "", "", 0, ""), route(delRoute, 0, "fd05::/16", "", "", 0, ""))
		say(addr(delAddr, 0, "a", "10.9.0.1/24", ""))
		list("routes", 2)
		up("b", 0)
		list("routes", 2)
		list("routes", 10)
		syscall.Close(a)
		syscall.Close(b)
	}},
	{"rules", func() {
		type at map[uint16][]byte
		rule := func(typ, flags uint16, fam, dlen, slen, table, action byte, fl uint32, a at) int {
			b := []byte{fam, dlen, slen, 0, table, 0, 0, action, byte(fl), 0, 0, 0}
			keys := []uint16{}
			for k := range a {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			for _, k := range keys {
				b = attr(b, k, a[k])
			}
			_, e := ask(typ, flags, b)
			return e
		}
		to := func(typ, flags uint16, table int, kind byte, dst, gw, dev string, metric int) int { // a route in a table
			p := netip.MustParsePrefix(dst)
			b := make([]byte, 12)
			b[0], b[1], b[4], b[5], b[7] = 2, byte(p.Bits()), byte(table), 3, kind
			if p.Addr().Is6() {
				b[0] = 10
			} else if gw == "" && kind == 1 {
				b[6] = 253
			}
			if typ == delRoute {
				b[6] = 255
			}
			if p.Bits() > 0 {
				b = attr(b, 1, p.Addr().AsSlice())
			}
			if gw != "" {
				b = attr(b, 5, netip.MustParseAddr(gw).AsSlice())
			}
			if dev != "" {
				b = attr(b, 4, u32(index(dev)))
			}
			if metric != 0 {
				b = attr(b, 6, u32(metric))
			}
			_, e := ask(typ, flags, attr(b, 15, u32(table)))
			return e
		}
		mark := 0
		way := func(a string) string { // the source says which way
			fam := syscall.AF_INET
			if a[0] == '[' {
				fam = syscall.AF_INET6
			}
			fd, _ := syscall.Socket(fam, syscall.SOCK_DGRAM, 0)
			defer syscall.Close(fd)
			syscall.SetsockoptInt(fd, 1, 36, mark)
			if e := syscall.Connect(fd, toAddr(a)); e != nil {
				return fmt.Sprint("errno ", no(e))
			}
			n, _ := syscall.Getsockname(fd)
			if s, ok := n.(*syscall.SockaddrInet4); ok {
				return netip.AddrFrom4(s.Addr).String()
			}
			return ip(n.(*syscall.SockaddrInet6).Addr[:])
		}
		list("rules", 2)
		list("rules", 10)
		a, b := tun("a", noPI), tun("b", noPI)
		addr(newAddr, fCreate, "a", "10.9.0.1/24", "")
		addr(newAddr, fCreate, "b", "10.8.0.1/24", "")
		addr(newAddr, fCreate, "a", "fd09::1/64", "")
		addr(newAddr, fCreate, "b", "fd08::1/64", "")
		up("a", 1)
		up("b", 1)
		c := uint16(fCreate | fExcl)
		say(to(newRoute, c, 254, 1, "0.0.0.0/0", "", "a", 0), to(newRoute, c, 52, 1, "0.0.0.0/0", "10.8.0.2", "b", 0), to(newRoute, c, 52, 9, "10.77.0.0/16", "", "", 0), to(newRoute, c, 52, 7, "10.78.0.0/16", "", "", 0),
			to(newRoute, c, 52, 6, "10.79.0.0/16", "", "", 0), to(newRoute, c, 52, 8, "10.80.0.0/16", "", "", 0), to(newRoute, c, 52, 7, "10.81.0.0/16", "", "b", 0), to(newRoute, c, 1000, 1, "10.82.0.0/16", "", "b", 5), to(newRoute, c, 52, 7, "10.78.0.0/16", "", "", 0))
		list("tables", 2)
		say(way("1.2.3.4:5"), way("10.78.0.1:5"))
		say(rule(newRule, c, 2, 0, 0, 52, 1, 0, at{6: u32(5270)}), rule(newRule, c, 2, 0, 0, 52, 1, 0, at{6: u32(5270)}), rule(newRule, fCreate, 2, 0, 0, 52, 1, 0, at{6: u32(5270)}), rule(delRule, 0, 2, 0, 0, 52, 0, 0, nil))
		for _, d := range []string{"1.2.3.4", "10.77.0.1", "10.78.0.1", "10.79.0.1", "10.80.0.1", "10.82.0.1", "10.8.0.9", "10.9.0.9"} {
			say(d, way(d+":5"))
		}
		say(rule(newRule, c, 2, 0, 0, 254, 1, 0, at{6: u32(5210), 10: u32(0x80000), 16: u32(0xff0000)}), rule(newRule, c, 2, 0, 0, 0, 7, 0, at{6: u32(5250), 10: u32(0x90000), 16: u32(0xff0000)}))
		for _, mark = range []int{0, 0x80000, 0x180001, 0x90000, 0} {
			say(mark, way("1.2.3.4:5"), way("10.82.0.1:5"))
		}
		say(rule(newRule, c, 2, 16, 0, 0, 1, 0, at{1: {10, 82, 0, 0}, 15: u32(1000)}), rule(newRule, c, 2, 16, 0, 0, 1, 0, at{1: {10, 82, 1, 0}, 15: u32(1000)}), rule(newRule, c, 2, 0, 32, 254, 1, 0, at{2: {10, 9, 0, 1}, 6: u32(100)}), rule(newRule, c, 2, 0, 0, 0, 8, 0, at{17: []byte("b\x00"), 6: u32(90)}),
			rule(newRule, c, 2, 0, 0, 0, 1, 0, nil), rule(newRule, c, 2, 0, 0, 254, 0, 0, at{6: u32(1)}), way("1.2.3.4:5"), rule(delRule, 0, 2, 0, 0, 0, 0, 0, at{6: u32(1)}), rule(newRule, c, 2, 33, 0, 254, 1, 0, at{1: {1, 2, 3, 4}}), rule(newRule, c, 2, 0, 0, 52, 1, 2, at{10: u32(77), 6: u32(80), 14: u32(0)}))
		list("rules", 2)
		say(way("10.82.0.1:5"), way("1.2.3.4:5"), way("10.77.0.1:5"))
		mark = 77
		say(way("1.2.3.4:5"))
		mark = 0
		fd, _ := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, 0)
		syscall.SetsockoptString(fd, 1, bindToDevice, "b")
		say(no(syscall.Connect(fd, toAddr("1.2.3.4:5"))))
		syscall.Close(fd)
		say(rule(delRule, 0, 2, 0, 0, 0, 0, 0, at{6: u32(4)}), rule(delRule, 0, 2, 0, 0, 0, 0, 0, at{10: u32(77)}), rule(delRule, 0, 2, 0, 0, 0, 8, 0, nil), rule(delRule, 0, 2, 0, 32, 0, 0, 0, at{2: {10, 9, 0, 1}}), rule(delRule, 0, 2, 16, 0, 0, 0, 0, at{1: {10, 82, 0, 0}}), rule(delRule, 0, 2, 16, 0, 0, 0, 0, at{1: {10, 82, 1, 0}}), rule(delRule, 0, 2, 0, 0, 1, 0, 0, nil), rule(delRule, 0, 2, 0, 0, 254, 0, 0, at{6: u32(5210)}), rule(delRule, 0, 2, 0, 0, 0, 7, 0, nil), rule(delRule, 0, 2, 0, 0, 52, 0, 0, nil), rule(delRule, 0, 2, 0, 0, 52, 0, 0, nil))
		list("rules", 2)
		say(way("1.2.3.4:5"))
		say(to(newRoute, c, 52, 1, "fd55::/16", "", "b", 0), to(newRoute, c, 52, 7, "fd56::/16", "", "", 0), to(newRoute, c, 52, 9, "fd09::/64", "", "", 0), to(newRoute, c, 254, 1, "fd55::/16", "", "a", 0), rule(newRule, c, 10, 0, 0, 52, 1, 0, at{6: u32(5270)}))
		list("rules", 10)
		list("tables", 10)
		say(way("[fd55::1]:5"), way("[fd56::1]:5"), way("[fd09::2]:5"))
		say(rule(delRule, 0, 10, 0, 0, 52, 0, 0, nil), way("[fd55::1]:5"))
		say(to(delRoute, 0, 52, 1, "10.78.0.0/16", "", "", 0), to(delRoute, 0, 52, 7, "10.78.0.0/16", "", "", 0), to(delRoute, 0, 1000, 0, "10.82.0.0/16", "", "", 0), to(delRoute, 0, 1000, 0, "10.82.0.0/16", "", "", 0))
		syscall.Close(a)
		syscall.Close(b)
		list("tables", 2)
		say(to(delRoute, 0, 52, 0, "10.77.0.0/16", "", "", 0), to(delRoute, 0, 52, 0, "10.79.0.0/16", "", "", 0), to(delRoute, 0, 52, 0, "10.80.0.0/16", "", "", 0), to(delRoute, 0, 52, 0, "fd56::/16", "", "", 0), to(delRoute, 0, 52, 0, "fd09::/64", "", "", 0))
	}},
	{"with IPv6 or not", func() {
		fd := tun("t", noPI)
		s := sock(syscall.SOCK_DGRAM, "0.0.0.0:0")
		conf := func() {
			l, e := os.ReadDir("/proc/sys/net/ipv6/conf")
			n := []string{fmt.Sprint(e != nil)}
			for _, x := range l {
				if x.Name() == "t" {
					n = append(n, "t")
				}
			}
			say(n, cat("/proc/sys/net/ipv6/conf/t/disable_ipv6"), cat("/proc/sys/net/ipv6/conf/all/disable_policy"))
		}
		mtu := func(m uint32) {
			var r [40]byte
			copy(r[:], "t")
			binary.LittleEndian.PutUint32(r[16:], m)
			say("mtu", m, ioctl(s, 0x8922, unsafe.Pointer(&r)))
			time.Sleep(2500 * time.Millisecond) // (until Linux has seen that nobody else has the addresses)
			conf()
		}
		conf()
		up("t", 1)
		addr(newAddr, fCreate, "t", "fd00::1/64", "")
		mtu(1280)
		list("addrs", 10)
		mtu(1279)
		list("addrs", 10)
		list("routes", 10)
		say(addr(newAddr, fCreate, "t", "fd00::2/64", ""))
		mtu(1500)
		list("addrs", 10)
		say(addr(newAddr, fCreate, "t", "fd00::2/64", ""))
		time.Sleep(2500 * time.Millisecond)
		list("addrs", 10)
		up("t", 0)
		conf()
		syscall.Close(s)
		syscall.Close(fd)
		conf()
	}},
	{"in parts", func() {
		fd := tun("t", noPI|vnet)
		addr(newAddr, fCreate, "t", "10.9.0.1/24", "")
		up("t", 1)
		quiet(fd, 10)
		vec := func(call uintptr, fd int, l ...[]byte) string {
			v := make([]syscall.Iovec, len(l))
			for i, b := range l {
				if len(b) > 0 {
					v[i] = syscall.Iovec{Base: &b[0], Len: uint64(len(b))}
				}
			}
			n, _, e := syscall.Syscall(call, uintptr(fd), uintptr(unsafe.Pointer(&v[0])), uintptr(len(v)))
			return fmt.Sprint(int(n), " ", int(e))
		}
		u := sock(syscall.SOCK_DGRAM, "10.9.0.1:99")
		p := packet("10.9.0.2", "10.9.0.1", 17, udp(7, 99, "in three parts"), false)
		say(vec(syscall.SYS_WRITEV, fd, make([]byte, 10), nil, p[:30], p[30:]), recv(u))
		syscall.Sendto(u, []byte("out in parts"), 0, to("10.9.0.2:7"))
		time.Sleep(20 * time.Millisecond)
		h, x, y := make([]byte, 10), make([]byte, 28), make([]byte, 100)
		say(vec(syscall.SYS_READV, fd, h, x, y), strings.TrimRight(string(y), "\x00"))
		say(vec(syscall.SYS_READV, fd, h, x, y))
		// A datagram socket too.
		syscall.Connect(u, to("10.9.0.1:99"))
		say(vec(syscall.SYS_WRITEV, u, []byte("one "), []byte("datagram")), recv(u))
		say(vec(syscall.SYS_WRITEV, u, []byte("one "), []byte("datagram")), vec(syscall.SYS_READV, u, x[:3], y[:5]), string(x[:3]), string(y[:5]))
		say(vec(syscall.SYS_WRITEV, u, nil), poll(u, 0))
		syscall.Close(u)
		syscall.Close(fd)
	}},
	{"the old way", func() {
		fd := tun("t", noPI)
		show := func() {
			say(ipv4(ctl, gFlags, "t", ""), "|", ipv4(ctl, gAddr, "t", ""), "|", ipv4(ctl, gMask, "t", ""), "|", ipv4(ctl, gDst, "t", ""), "|", ipv4(ctl, gBrd, "t", ""))
		}
		show()
		say(ipv4(ctl, sMask, "t", "255.255.255.0"), ipv4(ctl, sDst, "t", "10.9.0.2"))
		say(ipv4(ctl, sAddr, "t", "10.9.0.1"))
		show()
		say(ipv4(ctl, sDst, "t", "10.9.0.2"))
		show()
		say(ipv4(ctl, sMask, "t", "255.255.255.0"), ipv4(ctl, sMask, "t", "255.0.255.0"))
		show()
		s := req("t")
		s.data[0] = 1
		say(ioctl(ctl, sFlags, unsafe.Pointer(s)))
		show()
		list("addrs", 2)
		list("routes", 2)
		for _, m := range []uint32{1400, 67, 68, 65535, 65536, 0, 1500} {
			s := req("t")
			binary.LittleEndian.PutUint32(s.data[:], m)
			e := ioctl(ctl, sMTU, unsafe.Pointer(s))
			s = req("t")
			f := ioctl(ctl, gMTU, unsafe.Pointer(s))
			say("mtu", m, e, f, binary.LittleEndian.Uint32(s.data[:]))
		}
		say(ipv4(ctl, gHW, "t", ""), "|", ipv4(ctl, gQlen, "t", ""), "|", ipv4(ctl, gMetric, "t", ""), "|", ipv4(ctl, gAddr, "nope", ""))
		var buf [400]byte
		conf := struct {
			n int32
			p unsafe.Pointer
		}{400, unsafe.Pointer(&buf[0])}
		say(ioctl(ctl, gConf, unsafe.Pointer(&conf)), conf.n)
		for i := 0; i < int(conf.n); i += 40 {
			say(" ", strings.TrimRight(string(buf[i:i+16]), "\x00"), ip(buf[i+20:i+24]))
		}
		say(ipv4(ctl, sAddr, "t", "0.0.0.0"))
		show()
		syscall.Close(fd)
	}},
	{"files", func() {
		fd := tun("t", noPI|vnet)
		for i := 0; i < 2; i++ {
			for _, f := range []string{"address", "broadcast", "addr_len", "type", "mtu", "tx_queue_len", "carrier", "operstate", "flags", "tun_flags", "owner", "group", "uevent", "statistics/rx_packets", "statistics/tx_bytes"} {
				s := cat("/sys/class/net/t/" + f)
				if f == "uevent" {
					s, _, _ = strings.Cut(s, "IFINDEX")
				}
				say(f, s)
			}
			l, e := os.Readlink("/sys/class/net/t")
			say(l, no(e))
			up("t", 1)
		}
		syscall.Close(fd)
		_, e := os.Stat("/sys/class/net/t")
		say(os.IsNotExist(e))
		m, _ := filepath.Glob("/sys/class/net/*")
		say(m)
	}},
	{"packets", func() {
		fd := tun("t", noPI)
		addr(newAddr, fCreate, "t", "10.9.0.1/24", "")
		p := packet("10.9.0.2", "10.9.0.1", 17, udp(7, 99, "x"), false)
		say(write(fd, p), poll(fd, 0))
		up("t", 1)
		addr(newAddr, fCreate, "t", "fd00::1/64", "")
		quiet(fd, 0)
		say(poll(fd, 0), quiet(fd, 0))
		for _, b := range [][]byte{nil, {0}, {0x45}, {0x55, 1, 2, 3}, p[:19], p[:20], p} {
			say(len(b), write(fd, b))
		}
		u := sock(syscall.SOCK_DGRAM, "0.0.0.0:99")
		say(write(fd, p), recv(u))
		say(no(syscall.Sendto(u, []byte("hello"), 0, to("10.9.0.2:7"))), poll(fd, 1000), tell(next(fd, 0)))
		syscall.Sendto(u, []byte("cut short"), 0, to("10.9.0.2:7"))
		time.Sleep(20 * time.Millisecond)
		b, e := read(fd, 30)
		say(len(b), e, quiet(fd, 0))
		say(no(syscall.Sendto(u, []byte("to myself"), 0, to("10.9.0.1:99"))), recv(u), quiet(fd, 0))
		say(write(fd, packet("10.9.0.2", "10.9.0.1", 1, append([]byte{8, 0, 0, 0, 1, 2, 0, 3}, "ping"...), false)), tell(next(fd, 0)))
		say(write(fd, packet("fd00::2", "fd00::1", 58, append([]byte{128, 0, 0, 0, 1, 2, 0, 3}, "ping"...), false)), tell(next(fd, 0)))
		say(write(fd, packet("10.9.0.2", "10.9.0.77", 17, udp(7, 99, "not here"), false)), quiet(fd, 0))
		u6 := sock(syscall.SOCK_DGRAM, "[::]:98")
		say(write(fd, packet("fd00::2", "fd00::1", 17, udp(7, 98, "six"), false)), recv(u6))
		say(no(syscall.Sendto(u6, []byte("six back"), 0, to("[fd00::2]:7"))), tell(next(fd, 0)))
		// More than the interface takes at once is refused or cut, not sent as it is.
		s := req("t")
		binary.LittleEndian.PutUint32(s.data[:], 1300)
		say(ioctl(ctl, sMTU, unsafe.Pointer(s)))
		say(no(syscall.Sendto(u, make([]byte, 1272), 0, to("10.9.0.2:7"))), tell(next(fd, 0)))
		// The queue has an end.
		for i := 0; i < 700; i++ {
			syscall.Sendto(u, []byte("many"), 0, to("10.9.0.2:7"))
		}
		n := 0
		for {
			if _, e := read(fd, 2000); e != 0 {
				break
			}
			n++
		}
		say(n > 480 && n <= 500, cat("/sys/class/net/t/statistics/rx_packets"))
		// Bound to an interface.
		o := tun("o", noPI)
		addr(newAddr, fCreate, "o", "10.8.0.1/24", "")
		up("o", 1)
		say(no(syscall.SetsockoptString(u, 1, bindToDevice, "nope")), no(syscall.SetsockoptString(u, 1, bindToDevice, "o")))
		say(no(syscall.Sendto(u, []byte("by o"), 0, to("10.8.0.2:7"))), tell(next(o, 0)))
		say(write(fd, p), quiet(fd, 0))
		syscall.SetsockoptTimeval(u, 1, 20, &syscall.Timeval{Usec: 100000})
		say(recv(u))
		say(write(o, packet("10.8.0.2", "10.8.0.1", 17, udp(7, 99, "through o"), false)), recv(u))
		syscall.Close(o)
		say(up("t", 0), write(fd, p), poll(fd, 0))
		_, e = read(fd, 100)
		say(e)
		syscall.Close(u)
		syscall.Close(u6)
		syscall.Close(fd)
	}},
	{"shared ports", func() {
		opt := func(fd, o int) string { v, e := syscall.GetsockoptInt(fd, 1, o); return fmt.Sprint(v, " ", no(e)) }
		one := func(typ int, opts ...int) (int, int) {
			fd, _ := syscall.Socket(syscall.AF_INET, typ, 0)
			for _, o := range opts {
				syscall.SetsockoptInt(fd, 1, o, 1)
			}
			return fd, no(syscall.Bind(fd, to("127.0.0.1:70")))
		}
		for _, typ := range []int{syscall.SOCK_DGRAM, syscall.SOCK_STREAM} {
			for _, o := range [][2][]int{{nil, nil}, {{2}, nil}, {{2}, {2}}, {{15}, nil}, {{15}, {2}}, {{15}, {15}}, {{2, 15}, {2, 15}}} {
				a, x := one(typ, o[0]...)
				b, y := one(typ, o[1]...)
				say(typ, o, x, y, opt(a, 2), opt(a, 15), no(syscall.Listen(a, 5)), no(syscall.Listen(b, 5)))
				syscall.Close(a)
				syscall.Close(b)
			}
		}
		// Every sender is heard once, and always by the same one.
		var l [3]int
		for i := range l {
			l[i], _ = one(syscall.SOCK_DGRAM, 15)
			syscall.SetNonblock(l[i], true)
		}
		heard, same := 0, true
		used := map[int]bool{}
		for i := 0; i < 60; i++ {
			fd, _ := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, 0)
			who := -1
			for j := 0; j < 3; j++ {
				syscall.Sendto(fd, []byte("x"), 0, to("127.0.0.1:70"))
				time.Sleep(time.Millisecond)
				for k, x := range l {
					if n, _, e := syscall.Recvfrom(x, make([]byte, 9), 0); e == nil && n == 1 {
						heard++
						same = same && (who < 0 || who == k)
						who, used[k] = k, true
					}
				}
			}
			syscall.Close(fd)
		}
		say(heard, same, len(used))
		// With SO_REUSEADDR the last one has it.
		a, _ := one(syscall.SOCK_DGRAM, 2)
		say(no(syscall.Close(a)), no(syscall.Close(l[0])), no(syscall.Close(l[1])), no(syscall.Close(l[2])))
		a, x := one(syscall.SOCK_DGRAM, 2)
		b, y := one(syscall.SOCK_DGRAM, 2)
		syscall.SetsockoptTimeval(a, 1, 20, &syscall.Timeval{Usec: 100000})
		syscall.SetsockoptTimeval(b, 1, 20, &syscall.Timeval{Usec: 100000})
		c := sock(syscall.SOCK_DGRAM, "127.0.0.1:71")
		say(x, y, no(syscall.Sendto(c, []byte("which"), 0, to("127.0.0.1:70"))), recv(a), recv(b))
		say(no(syscall.Connect(a, to("127.0.0.1:71"))), no(syscall.Sendto(c, []byte("which"), 0, to("127.0.0.1:70"))), recv(a), recv(b))
		// SO_MARK and the size of the queue.
		say(opt(a, 36), no(syscall.SetsockoptInt(a, 1, 36, 0x80000)), opt(a, 36), opt(a, 8))
		for _, v := range []int{1000, 5000, 1 << 20, 0, -1} {
			say(v, no(syscall.SetsockoptInt(a, 1, 8, v)), opt(a, 8), no(syscall.SetsockoptInt(a, 1, 33, v)), opt(a, 8), no(syscall.SetsockoptInt(a, 1, 32, 1000)))
		}
		runtime.LockOSThread()
		syscall.RawSyscall(syscall.SYS_SETRESUID, ^uintptr(0), 1000, ^uintptr(0))
		say(no(syscall.SetsockoptInt(a, 1, 36, 1)), no(syscall.SetsockoptInt(a, 1, 33, 1000)), no(syscall.SetsockoptInt(a, 1, 32, 1000)), no(syscall.SetsockoptInt(a, 1, 8, 1000)))
		syscall.RawSyscall(syscall.SYS_SETRESUID, ^uintptr(0), 0, ^uintptr(0))
		for _, fd := range []int{a, b, c} {
			syscall.Close(fd)
		}
	}},
	{"nobody there", func() {
		for _, a := range []string{"127.0.0.1:77", "[::1]:77"} {
			fam := syscall.AF_INET
			if a[0] == '[' {
				fam = syscall.AF_INET6
			}
			fd, _ := syscall.Socket(fam, syscall.SOCK_DGRAM, 0)
			syscall.SetsockoptTimeval(fd, 1, 20, &syscall.Timeval{Usec: 200000})
			say(no(syscall.Sendto(fd, []byte("x"), 0, to(a))), recv(fd), no(syscall.Connect(fd, to(a))), poll(fd, 0))
			for i := 0; i < 2; i++ {
				_, e := syscall.Write(fd, []byte("x"))
				time.Sleep(20 * time.Millisecond)
				say(no(e), poll(fd, 0), recv(fd), poll(fd, 0))
			}
			syscall.Write(fd, []byte("x"))
			time.Sleep(20 * time.Millisecond)
			say(write(fd, []byte("x")), write(fd, []byte("x")))
			time.Sleep(20 * time.Millisecond)
			v, e := syscall.GetsockoptInt(fd, 1, 4)
			say(v, no(e))
			v, e = syscall.GetsockoptInt(fd, 1, 4)
			say(v, no(e))
			syscall.Close(fd)
		}
	}},
	{"with a head", func() {
		fd := tun("t", 0)
		addr(newAddr, fCreate, "t", "10.9.0.1/24", "")
		up("t", 1)
		addr(newAddr, fCreate, "t", "fd00::1/64", "")
		quiet(fd, 4)
		u := sock(syscall.SOCK_DGRAM, "[::]:99")
		p := packet("10.9.0.2", "10.9.0.1", 17, udp(7, 99, "x"), false)
		say(write(fd, p[:3]), write(fd, append([]byte{0, 0, 8, 0}, p...)), recv(u))
		say(write(fd, append([]byte{0, 0, 0x86, 0xdd}, packet("fd00::2", "fd00::1", 17, udp(7, 99, "six"), false)...)), recv(u))
		say(write(fd, append([]byte{0, 0, 0x12, 0x34}, p...)))
		syscall.Sendto(u, []byte("hello"), 0, to("[::ffff:10.9.0.2]:7"))
		b := next(fd, 4)
		say(fmt.Sprintf("% x", b[:4]), tell(b[4:]))
		syscall.Sendto(u, []byte("hello"), 0, to("[fd00::2]:7"))
		b = next(fd, 4)
		say(fmt.Sprintf("% x", b[:4]), tell(b[4:]))
		for _, n := range []int{20, 3} {
			syscall.Sendto(u, []byte("hello"), 0, to("[::ffff:10.9.0.2]:7"))
			time.Sleep(20 * time.Millisecond)
			b, e := read(fd, n)
			say(len(b), e, fmt.Sprintf("% x", b[:min(len(b), 4)]))
		}
		syscall.Close(u)
		syscall.Close(fd)
	}},
	{"sums and segments", func() {
		fd := tun("t", noPI|vnet)
		say(ioctlN(fd, offload, 7))
		addr(newAddr, fCreate, "t", "10.9.0.1/24", "")
		up("t", 1)
		quiet(fd, 10)
		u := sock(syscall.SOCK_DGRAM, "10.9.0.1:99")
		head := func(flags, gso byte, hdr, size, start, off int) []byte {
			b := []byte{flags, gso}
			for _, v := range []int{hdr, size, start, off} {
				b = binary.LittleEndian.AppendUint16(b, uint16(v))
			}
			return b
		}
		p := packet("10.9.0.2", "10.9.0.1", 17, udp(7, 99, "whole"), false)
		h := packet("10.9.0.2", "10.9.0.1", 17, udp(7, 99, "half"), true)
		say(write(fd, append(head(0, 0, 0, 0, 0, 0), p...)), recv(u))
		say(write(fd, append(head(1, 0, 0, 0, 20, 6), h...)), recv(u))
		say(write(fd, append(head(1, 0, 0, 0, 20, 60), h...)), write(fd, append(head(0, 0, 200, 0, 0, 0), p...)), write(fd, append(head(0, 9, 0, 9, 0, 0), p...)), write(fd, append(head(1, 1, 40, 0, 20, 6), p...)), write(fd, head(0, 0, 0, 0, 0, 0)), write(fd, make([]byte, 5)))
		syscall.Sendto(u, []byte("out"), 0, to("10.9.0.2:7"))
		b := next(fd, 10)
		say(len(b), b[1])
		// A TCP connection from the other side.
		l := sock(syscall.SOCK_STREAM, "10.9.0.1:80")
		syscall.Listen(l, 5)
		send := func(seq, ack uint32, flags byte, data []byte) string {
			t := tcp(4000, 80, seq, ack, flags, data)
			if len(data) <= 1460 {
				return write(fd, append(head(0, 0, 0, 0, 0, 0), packet("10.9.0.2", "10.9.0.1", 6, t, false)...))
			}
			return write(fd, append(head(1, 1, 40, 1460, 20, 16), packet("10.9.0.2", "10.9.0.1", 6, t, true)...))
		}
		say(send(100, 0, 2, nil))
		b = next(fd, 10)
		if len(b) < 50 {
			say("BROKEN no answer")
			return
		}
		say(fmt.Sprintf("flags %#x ack %d", b[10+33], binary.BigEndian.Uint32(b[10+28:])))
		seq := binary.BigEndian.Uint32(b[10+24:]) + 1
		send(101, seq, 0x10, nil)
		c, _, e := syscall.Accept(l)
		say(no(e))
		data := make([]byte, 20000)
		for i := range data {
			data[i] = byte(i * 7)
		}
		say(send(101, seq, 0x18, data))
		got := []byte{}
		for len(got) < len(data) {
			b := make([]byte, 30000)
			n, e := syscall.Read(c, b)
			if e != nil || n == 0 {
				say("BROKEN read", n, e)
				break
			}
			got = append(got, b[:n]...)
		}
		say(len(got), slices.Equal(got, data))
		say(no(syscall.SetsockoptInt(c, 6, 1, 1)))
		syscall.Write(c, []byte("answer"))
		for {
			b = next(fd, 10)
			if len(b) == 0 {
				say("BROKEN nothing came")
				break
			}
			if n := len(b) - 10 - 20 - int(b[10+32]>>4)*4; n > 0 {
				say(fmt.Sprintf("%q ack %d", b[len(b)-n:], binary.BigEndian.Uint32(b[10+28:])))
				break
			}
		}
		send(20101, seq+6, 4, nil) // RST
		_, e = syscall.Read(c, make([]byte, 10))
		say(no(e))
		syscall.Close(c)
		syscall.Close(l)
		syscall.Close(u)
		syscall.Close(fd)
	}},
	{"told", func() {
		s, _ := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_RAW, 0)
		syscall.Bind(s, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK, Groups: 0x1 | 0x10 | 0x100})
		syscall.SetsockoptTimeval(s, 1, 20, &syscall.Timeval{Usec: 100000})
		heard := func(what string) {
			var l []string
			b := make([]byte, 1<<16)
			for {
				n, _, e := syscall.Recvfrom(s, b, 0)
				if e != nil {
					break
				}
				for d := b[:n]; len(d) >= 16; {
					k := int(binary.LittleEndian.Uint32(d))
					m := show(d[:k])
					if !strings.Contains(m, "fe80") && (len(l) == 0 || l[len(l)-1] != m) {
						l = append(l, m)
					}
					d = d[min((k+3)&^3, len(d)):]
				}
			}
			say(what)
			for _, m := range l {
				say(" ", strings.Replace(m, name(0), "", 1))
			}
		}
		fd := tun("t", noPI)
		heard("made")
		addr(newAddr, fCreate, "t", "10.9.0.1/24", "")
		addr(delAddr, 0, "t", "10.9.0.1/24", "")
		heard("address")
		up("t", 1)
		heard("up")
		b := make([]byte, 16)
		binary.LittleEndian.PutUint32(b[4:], uint32(index("t")))
		_, e := ask(delLink, 0, b)
		say(e, index("t"))
		_, r := read(fd, 100)
		say(r, write(fd, make([]byte, 40)), poll(fd, 0), iff(fd))
		syscall.Close(fd)
	}},
}

func main() {
	runtime.LockOSThread()
	for _, m := range [][3]string{{"proc", "/proc", "proc"}, {"sysfs", "/sys", "sysfs"}, {"devtmpfs", "/dev", "devtmpfs"}} {
		os.MkdirAll(m[1], 0755)
		syscall.Mount(m[0], m[1], m[2], 0, "")
	}
	mods, _ := filepath.Glob("/mods/*.ko") // (built into Cookie, a module in the reference kernel)
	for _, m := range mods {
		f, _ := os.Open(m)
		p, _ := syscall.BytePtrFromString("")
		if _, _, e := syscall.Syscall(uintptr(map[string]int{"arm64": 273, "amd64": 313}[runtime.GOARCH]), f.Fd(), uintptr(unsafe.Pointer(p)), 0); e != 0 {
			fmt.Println("BROKEN module", m, e)
		}
	}
	ctl, _ = syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC, 0)
	fmt.Println("== START")
	up("lo", 1)
	for _, s := range steps {
		if only := os.Args[1:]; len(only) > 0 && !slices.Contains(only, strings.ReplaceAll(s.name, " ", "-")) {
			continue
		}
		fmt.Println("-- " + s.name)
		s.f()
	}
	fmt.Println("== END")
	syscall.Sync()
	syscall.Reboot(syscall.LINUX_REBOOT_CMD_POWER_OFF)
}
