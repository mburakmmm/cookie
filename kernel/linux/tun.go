package linux

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	knet "cookie/kernel/net"
)

// /dev/net/tun (linux/if_tun.h): a program opens it, names an interface and
// then reads the packets that the machine sends through it and writes those
// that arrive. What VPN programs are made with (WireGuard's, Tailscale's).
//
// IFF_TUN only: whole IP packets. Not provided, and refused: IFF_TAP (Ethernet
// frames), several queues, filters, UDP segmentation (TUN_F_USO*). A packet
// longer than the MTU that a program hands over as several TCP segments in one
// (IFF_VNET_HDR) is taken as it is; none is ever handed to a program so.

const (
	tunMinor = 200

	iffTun, iffTap       = 0x1, 0x2
	iffTunNoCarrier      = 0x40
	iffMultiQueue        = 0x100
	iffPersist           = 0x800
	iffNoPI, iffOneQueue = 0x1000, 0x2000
	iffVnetHdr, iffExcl  = 0x4000, 0x8000
	tunFeatures          = iffNoPI | iffOneQueue | iffVnetHdr

	tunSetNoCsum, tunSetDebug, tunSetIff     = 0x400454c8, 0x400454c9, 0x400454ca
	tunSetPersist, tunSetOwner, tunSetLink   = 0x400454cb, 0x400454cc, 0x400454cd
	tunSetGroup, tunGetFeatures              = 0x400454ce, 0x800454cf
	tunSetOffload, tunGetIff                 = 0x400454d0, 0x800454d2
	tunGetSndbuf, tunSetSndbuf               = 0x800454d3, 0x400454d4
	tunGetVnetHdrSz, tunSetVnetHdrSz         = 0x800454d7, 0x400454d8
	tunSetCarrier                            = 0x400454e2
	tunFCsum, tunFTSO4, tunFTSO6, tunFTSOECN = 1, 2, 4, 8
	tunFUFO                                  = 0x10

	vnetNeedsCsum, vnetHdrLen    = 1, 10
	gsoNone, gsoTCP4, gsoTCP6    = 0, 1, 4
	gsoECN                       = 0x80
	arphrdNone                   = 0xfffe
	iffPointopoint, iffNoarp     = 0x10, 0x80
	ifaFStable                   = 0x800 // IFA_F_STABLE_PRIVACY
	rtmgrpIPv6Ifaddr, rtmgrpIPv6 = 0x100, 0x400
)

// tunDev is one interface.
type tunDev struct {
	*knet.Tun
	w            *netNS
	name         string
	flags        uint16
	persist      bool
	owner, group int64 // who may take it, -1: anybody (that made it so with TUNSETPERSIST)
	typ          uint16
	sndbuf       int32
	hdr          int
	told         bool   // its carrier has changed
	soft         uint32 // the flags that programs may change, but for IFF_UP
	file         *tunFile
	off6         bool // disable_ipv6
}

// tunFile is an open /dev/net/tun, with or without its interface.
type tunFile struct {
	k *Kernel
	f *openFile
	w *netNS // the network namespace that it was opened in
	d *tunDev
}

func (k *Kernel) openTun(t *Thread, f *openFile) (chardev, int64) {
	w := t.netw(k)
	w.socks++
	return &tunFile{k: k, f: f, w: w}, 0
}

func (w *netNS) tunAt(idx int) *tunDev {
	for _, d := range w.tuns {
		if d.Index == idx {
			return d
		}
	}
	return nil
}

// ifIndex is the number of the interface with this name (0: there is none).
func (w *netNS) ifIndex(name string) int {
	switch {
	case name == "lo":
		return knet.IfLo
	case name == "eth0" && w.nic:
		return knet.IfCard
	}
	for _, d := range w.tuns {
		if d.name == name {
			return d.Index
		}
	}
	return 0
}

func (w *netNS) ifName(idx int) string {
	switch {
	case idx == knet.IfLo:
		return "lo"
	case idx == knet.IfCard && w.nic:
		return "eth0"
	}
	if d := w.tunAt(idx); d != nil {
		return d.name
	}
	return ""
}

func inGroup(c *Cred, g uint32) bool { return c.EGID == g || slices.Contains(c.Groups, g) }

func devName(s string) bool {
	return s != "" && len(s) < 16 && s != "." && s != ".." && !strings.ContainsAny(s, "/: \t\n\v\f\r")
}

// attach is TUNSETIFF.
func (u *tunFile) attach(t *Thread, name string, flags uint16) int64 {
	w, k := u.w, u.k
	admin := t.cred.capIn(w.owner, capNetAdmin)
	if i := w.ifIndex(name); i != 0 {
		d := w.tunAt(i)
		switch {
		case flags&iffExcl != 0:
			return -EBUSY
		case d == nil || flags&iffTun == 0 || flags&iffMultiQueue != 0:
			return -EINVAL
		case (d.owner >= 0 && d.owner != int64(t.cred.EUID) || d.group >= 0 && !inGroup(&t.cred, uint32(d.group))) && !admin:
			return -EPERM
		case d.file != nil:
			return -EBUSY
		}
		d.flags = d.flags&^tunFeatures | flags&tunFeatures
		d.file, u.d = u, d
		d.carrier(flags&iffTunNoCarrier == 0)
		w.linkChanged(rtmNewlink, d)
		return 0
	}
	if !admin {
		return -EPERM
	}
	if flags&iffTun == 0 || flags&iffMultiQueue != 0 { // (with both, TAP is ignored)
		return -EINVAL
	}
	if name == "" {
		name = "tun%d"
	}
	if strings.Contains(name, "%") {
		if strings.Count(name, "%") != 1 || !strings.Contains(name, "%d") {
			return -EINVAL
		}
		for i := 0; ; i++ {
			if n := strings.Replace(name, "%d", fmt.Sprint(i), 1); w.ifIndex(n) == 0 {
				name = n
				break
			}
		}
	}
	if !devName(name) || name == "eth0" {
		return -EINVAL // (eth0 is the card's, also while there is none)
	}
	if len(w.tuns) >= 256 {
		return -ENOMEM
	}
	d := &tunDev{Tun: w.NewTun(name), w: w, name: name, flags: iffTun | flags&tunFeatures, owner: -1, group: -1,
		typ: arphrdNone, sndbuf: math.MaxInt32, hdr: vnetHdrLen, soft: iffNoarp | iffMulticast, file: u, off6: w.def6.Off}
	if flags&iffTunNoCarrier != 0 {
		d.carrier(false)
	}
	w.tuns = append(w.tuns, d)
	u.d = d
	k.sysTun(d, true)
	w.linkChanged(rtmNewlink, d)
	return 0
}

func (w *netNS) linkChanged(typ uint16, d *tunDev) {
	w.nlNotify(rtmgrpLink, func(s, p uint32) []byte { return w.nlLinkMsg(typ, 0, s, p, d.Index) })
	w.k.anyChangedLocked()
}

// remove takes the interface away.
func (d *tunDev) remove() {
	if d.file != nil {
		d.file.d = nil
	}
	if d.State().Up {
		d.SetUp(false)
	}
	d.w.linkChanged(rtmDellink, d)
	d.w.tuns = slices.DeleteFunc(slices.Clone(d.w.tuns), func(o *tunDev) bool { return o == d })
	d.Remove()
	d.w.k.sysTun(d, false)
}

func (u *tunFile) closeFile(k *Kernel) {
	if d := u.d; d != nil {
		u.d, d.file = nil, nil
		if d.persist {
			d.carrier(false)
			u.w.linkChanged(rtmNewlink, d)
		} else {
			d.remove()
		}
	}
	if u.w.socks--; u.w.socks == 0 {
		k.nsGC()
	}
}

func (u *tunFile) seekable() bool { return false }

func (u *tunFile) ready() uint32 {
	if u.d == nil {
		return epollErr
	}
	r := uint32(0)
	if u.d.Waiting() > 0 {
		r |= epollIn
	}
	if u.d.State().Up {
		r |= epollOut
	}
	return r
}

func (u *tunFile) read(k *Kernel, t *Thread, f *openFile, buf, n uint64) int64 {
	b, e := u.get(k, t, f, int(min(n, 1<<20)))
	if e == 0 && k.copyOutLocked(t.p, buf, b) != nil {
		return -EFAULT
	}
	return e + int64(len(b))
}

func (u *tunFile) write(k *Kernel, t *Thread, f *openFile, buf, n uint64) int64 {
	b := make([]byte, min(n, 1<<20))
	if k.copyInLocked(t.p, buf, b) != nil {
		return -EFAULT
	}
	return u.put(k, b)
}

func (u *tunFile) get(k *Kernel, t *Thread, f *openFile, n int) ([]byte, int64) {
	if u.d == nil {
		return nil, -EBADFD
	}
	var p []byte
	if ok, e := k.waitDev(t, f, func() bool {
		if u.d == nil {
			return true
		}
		p = u.d.Output()
		return p != nil
	}); !ok {
		return nil, e
	}
	if u.d == nil {
		return nil, -EBADFD
	}
	var b []byte
	if u.d.flags&iffNoPI == 0 { // struct tun_pi: flags, protocol
		b = append(b, 0, 0, 0x08, 0)
		if p[0]>>4 == 6 {
			b[2], b[3] = 0x86, 0xdd
		}
	}
	if u.d.flags&iffVnetHdr != 0 {
		b = append(b, make([]byte, u.d.hdr)...)
	}
	if n < len(b) {
		return nil, -EINVAL
	}
	if u.d.flags&iffNoPI == 0 && n < len(b)+len(p) {
		b[0] = 1 // TUN_PKT_STRIP
	}
	b = append(b, p...)
	return b[:min(n, len(b))], 0
}

func (u *tunFile) put(k *Kernel, b []byte) int64 {
	d, n := u.d, len(b)
	if d == nil {
		return -EBADFD
	}
	head := 0
	if d.flags&iffNoPI == 0 {
		head = 4
	}
	at := head
	if d.flags&iffVnetHdr != 0 {
		head += d.hdr
	}
	if n <= head || n > head+65535 {
		return -EINVAL
	}
	p := b[head:]
	sum, start, off := false, 0, 0
	if d.flags&iffVnetHdr != 0 { // struct virtio_net_hdr
		h := b[at:]
		u16 := func(o int) int { return int(binary.LittleEndian.Uint16(h[o:])) }
		sum, start, off = h[0]&vnetNeedsCsum != 0, u16(6), u16(8)
		hlen := u16(2)
		if sum {
			hlen = max(hlen, start+off+2)
		}
		if hlen > len(p) {
			return -EINVAL
		}
		switch h[1] &^ gsoECN {
		case gsoNone:
		case gsoTCP4, gsoTCP6:
			if u16(4) == 0 {
				return -EINVAL
			}
		default:
			return -EINVAL
		}
	}
	if d.flags&iffNoPI == 0 {
		v := map[uint16]byte{0x0800: 4, 0x86dd: 6}[binary.BigEndian.Uint16(b[2:])]
		if v != p[0]>>4 {
			if !d.State().Up {
				return -EIO
			}
			return int64(n) // no protocol here takes it
		}
	}
	switch e := d.Input(p, sum, start, off); {
	case errors.Is(e, knet.ErrIO):
		return -EIO
	case e != nil:
		return -EINVAL
	}
	return int64(n)
}

func (u *tunFile) ioctl(k *Kernel, t *Thread, f *openFile, cmd uint32, arg uint64) int64 {
	put := func(v uint32) int64 {
		var b [4]byte
		put32(b[:], v)
		if k.copyOutLocked(t.p, arg, b[:]) != nil {
			return -EFAULT
		}
		return 0
	}
	get := func() (int32, int64) {
		var b [4]byte
		if k.copyInLocked(t.p, arg, b[:]) != nil {
			return 0, -EFAULT
		}
		return int32(le32(b[:])), 0
	}
	switch cmd {
	case tunGetFeatures:
		return put(iffTun | iffTunNoCarrier | tunFeatures)
	case tunSetIff:
		var r [40]byte
		if k.copyInLocked(t.p, arg, r[:]) != nil {
			return -EFAULT
		}
		if u.d != nil {
			return -EEXIST
		}
		r[15] = 0
		if e := u.attach(t, string(trimNul(r[:16])), binary.LittleEndian.Uint16(r[16:])); e != 0 {
			return e
		}
		clear(r[:16])
		copy(r[:16], u.d.name)
		if k.copyOutLocked(t.p, arg, r[:]) != nil {
			return -EFAULT
		}
		return 0
	}
	d := u.d
	if d == nil {
		return -EBADFD
	}
	switch cmd {
	case tunGetIff:
		var r [40]byte
		copy(r[:16], d.name)
		fl := d.flags | 0x1000 // IFF_NOFILTER
		if d.persist {
			fl |= iffPersist
		}
		binary.LittleEndian.PutUint16(r[16:], fl)
		if k.copyOutLocked(t.p, arg, r[:]) != nil {
			return -EFAULT
		}
	case tunSetNoCsum: // (without effect on Linux too)
	case tunSetPersist:
		d.persist = arg != 0
	case tunSetOwner:
		d.owner = int64(uint32(arg))
	case tunSetGroup:
		d.group = int64(uint32(arg))
	case tunSetLink:
		if d.State().Up {
			return -EBUSY
		}
		d.typ = uint16(arg)
	case tunSetOffload:
		a := arg
		if a&tunFCsum != 0 {
			a &^= tunFCsum
			if a&(tunFTSO4|tunFTSO6) != 0 {
				a &^= tunFTSOECN | tunFTSO4 | tunFTSO6
			}
			a &^= tunFUFO
		}
		if a != 0 {
			return -EINVAL
		}
	case tunGetSndbuf:
		return put(uint32(d.sndbuf))
	case tunSetSndbuf:
		v, e := get()
		if e != 0 {
			return e
		}
		if v <= 0 {
			return -EINVAL
		}
		d.sndbuf = v // the queue is counted in packets
	case tunGetVnetHdrSz:
		return put(uint32(d.hdr))
	case tunSetVnetHdrSz:
		v, e := get()
		if e != 0 {
			return e
		}
		if v < vnetHdrLen || v > 4096 {
			return -EINVAL
		}
		d.hdr = int(v)
	case tunSetCarrier:
		v, e := get()
		if e != 0 {
			return e
		}
		d.carrier(v != 0)
		d.w.linkChanged(rtmNewlink, d)
	default:
		return -EINVAL
	}
	return 0
}

// iff are its IFF_* flags.
func (d *tunDev) iff() uint32 {
	s := d.State()
	f := iffPointopoint | d.soft
	if s.Up {
		f |= iffUp
		if s.Carrier {
			f |= iffRunning | iffLowerUp
		}
	}
	return f
}

// carrier says whether somebody takes the packets.
func (d *tunDev) carrier(on bool) {
	d.told = d.told || d.State().Carrier != on
	d.SetCarrier(on)
}

// oper is the operational state while it works: unknown, until it has once
// been told of.
func (d *tunDev) oper() byte {
	if d.told {
		return ifOperUp
	}
	return ifOperUnknown
}

// setFlags is SIOCSIFFLAGS: IFF_UP, and those that only are remembered.
func (d *tunDev) setFlags(f uint32) int64 {
	const mine = 0xf3a4 // DEBUG, NOTRAILERS, NOARP, PROMISC, ALLMULTI, MULTICAST, PORTSEL, AUTOMEDIA, DYNAMIC
	up := f&iffUp != 0
	was := d.soft
	d.soft = f & mine
	if up != d.State().Up {
		d.setUp(up)
	} else if d.soft != was {
		d.w.linkChanged(rtmNewlink, d)
	}
	return 0
}

// setUp brings it up or down. IPv6 gives it a link-local address of its own
// then, by chance: it has no hardware address to make one from.
func (d *tunDev) setUp(on bool) {
	s := d.State()
	if s.Up == on {
		return
	}
	d.SetUp(on)
	if on && s.MTU >= knet.MinMTU6 {
		d.linkLocal()
	}
	d.w.linkChanged(rtmNewlink, d)
}

func (d *tunDev) linkLocal() {
	if d.off6 {
		return
	}
	b := make([]byte, 16)
	b[0], b[1] = 0xfe, 0x80
	rand.Read(b[8:])
	d.AddAddr(knet.IfAddr{IP: knet.From16(b), Plen: 64, Flags: knet.IfaFPermanent | ifaFStable})
}

// ifIoctl: the SIOC* requests for it; r is the struct ifreq.
func (d *tunDev) ifIoctl(k *Kernel, t *Thread, cmd uint32, arg uint64, r []byte) int64 {
	s := d.State()
	var a knet.IfAddr // the first IPv4 address
	i := slices.IndexFunc(s.Addrs, func(a knet.IfAddr) bool { return a.IP.Is4() })
	if i >= 0 {
		a = s.Addrs[i]
	}
	in := func(ip knet.IP) int64 {
		if i < 0 {
			return -EADDRNOTAVAIL
		}
		clear(r[16:32])
		binary.LittleEndian.PutUint16(r[16:], afInet)
		copy(r[20:], ip.Bytes())
		return 0
	}
	val := func(v uint32) int64 { clear(r[16:]); put32(r[16:], v); return 0 }
	again := func(n knet.IfAddr) int64 { // the address, changed
		if i >= 0 {
			d.DelAddr(a.IP, a.Plen)
		}
		n.Flags = knet.IfaFPermanent
		return sockErrno(d.AddAddr(n))
	}
	switch cmd {
	case siocSifflags, siocSifaddr, siocSifnetmask, siocSifbrdaddr, siocSifdstaddr, siocSifmtu:
		if !t.cred.capIn(d.w.owner, capNetAdmin) {
			return -EPERM
		}
	}
	ip := knet.From4(r[20:24])
	e := int64(0)
	switch cmd {
	case siocGifflags:
		clear(r[16:])
		binary.LittleEndian.PutUint16(r[16:], uint16(d.iff()))
	case siocSifflags:
		return d.setFlags(uint32(binary.LittleEndian.Uint16(r[16:])))
	case siocGifaddr:
		e = in(a.IP)
	case siocGifdstaddr:
		e = in(a.Peer)
	case siocGifnetmask:
		e = in(lenMask(a.Plen))
	case siocGifbrdaddr:
		e = in(knet.Any4)
	case siocSifaddr:
		if ip.IsZero() {
			if i >= 0 {
				d.DelAddr(a.IP, a.Plen)
			}
			return 0
		}
		return again(knet.IfAddr{IP: ip, Plen: 32})
	case siocSifdstaddr:
		if i < 0 {
			return -EADDRNOTAVAIL
		}
		return again(knet.IfAddr{IP: a.IP, Peer: ip, Plen: a.Plen})
	case siocSifnetmask:
		n := maskLen(ip)
		if i < 0 {
			return -EADDRNOTAVAIL
		}
		if lenMask(n) != ip {
			return -EINVAL
		}
		return again(knet.IfAddr{IP: a.IP, Peer: a.Peer, Plen: n})
	case siocSifbrdaddr:
		return 0
	case siocGifmtu:
		e = val(uint32(s.MTU))
	case siocSifmtu:
		return d.setMTU(int(int32(le32(r[16:]))))
	case siocGifmetric:
		e = val(0)
	case siocGiftxqlen:
		e = val(500)
	case siocGifhwaddr:
		clear(r[16:])
		binary.LittleEndian.PutUint16(r[16:], d.typ)
	case siocGifindex:
		e = val(uint32(d.Index))
	default:
		return -ENOTTY
	}
	if e == 0 && k.copyOutLocked(t.p, arg, r) != nil {
		return -EFAULT
	}
	return e
}

// setOff6 is its disable_ipv6.
func (d *tunDev) setOff6(off bool) {
	if d.off6 == off {
		return
	}
	d.off6 = off
	if s := d.State(); off {
		for _, a := range s.Addrs {
			if !a.IP.Is4() {
				d.changeAddr(false, 0, a.IP, a.Peer, a.Plen)
			}
		}
	} else if s.Up && s.MTU >= knet.MinMTU6 {
		d.linkLocal()
	}
}

func (d *tunDev) setMTU(n int) int64 {
	s := d.State()
	if s.MTU == n {
		return 0
	}
	if d.SetMTU(n) != nil {
		return -EINVAL
	}
	if n < knet.MinMTU6 { // IPv6 is off now
		for _, a := range s.Addrs {
			if !a.IP.Is4() {
				d.w.nlNotify(rtmgrpIPv6Ifaddr, func(s, p uint32) []byte { return d.addrMsg(rtmDeladdr, 0, s, p, a) })
			}
		}
	} else if s.MTU < knet.MinMTU6 && s.Up {
		d.linkLocal()
	}
	d.w.linkChanged(rtmNewlink, d)
	return 0
}

// linkMsg puts what rtnetlink says of it into body's message.
func (d *tunDev) linkMsg(typ, flags uint16, seq, pid uint32) []byte {
	s := d.State()
	body := make([]byte, 16)
	binary.LittleEndian.PutUint16(body[2:], d.typ)
	put32(body[4:], uint32(d.Index))
	put32(body[8:], d.iff())
	m := newNlMsg(typ, flags, seq, pid, body)
	m.attr(iflaIfname, append([]byte(d.name), 0))
	m.attr32(iflaTxqlen, 500)
	oper := byte(ifOperDown)
	if s.Up && s.Carrier {
		oper = d.oper()
	}
	m.attr(iflaOperstate, []byte{oper})
	m.attr(iflaLinkmode, []byte{0})
	m.attr32(iflaMtu, uint32(s.MTU))
	at := len(m.b)
	m.attr(iflaLinkinfo, nil)
	m.attr(1, []byte("tun\x00")) // IFLA_INFO_KIND
	binary.LittleEndian.PutUint16(m.b[at:], uint16(len(m.b)-at))
	return m.bytes()
}

// addrMsg is a's message.
func (d *tunDev) addrMsg(typ, flags uint16, seq, pid uint32, a knet.IfAddr) []byte {
	if !a.IP.Is4() {
		return nlAddr6Msg(typ, flags, seq, pid, d.info6(a))
	}
	body := make([]byte, 8)
	body[0], body[1], body[2] = afInet, byte(a.Plen), byte(a.Flags)
	put32(body[4:], uint32(d.Index))
	m := newNlMsg(typ, flags, seq, pid, body)
	m.attr(ifaAddress, a.Peer.Bytes())
	m.attr(ifaLocal, a.IP.Bytes())
	m.attr(ifaLabel, append([]byte(d.name), 0))
	return m.bytes()
}

// tunAddrs are the addresses of all of them.
func (w *netNS) tunAddrs(v4 bool, seq, pid uint32) (l [][]byte) {
	for _, d := range w.tuns {
		for _, a := range d.State().Addrs {
			if a.IP.Is4() == v4 {
				l = append(l, d.addrMsg(rtmNewaddr, nlmFMulti, seq, pid, a))
			}
		}
	}
	return l
}

func (d *tunDev) info6(a knet.IfAddr) knet.Addr6Info {
	return knet.Addr6Info{IP: a.IP, Prefix: a.Plen, Flags: a.Flags, Scope: knet.Scope6(a.IP), Ifindex: d.Index,
		Valid: math.MaxUint32, Preferred: math.MaxUint32, Created: a.Created, Updated: a.Created}
}

// changeAddr is RTM_NEWADDR and RTM_DELADDR.
func (d *tunDev) changeAddr(add bool, flags uint16, ip, peer knet.IP, plen int) int64 {
	a := knet.IfAddr{IP: ip, Peer: peer, Plen: plen, Flags: knet.IfaFPermanent, Created: time.Now()}
	if a.Peer.IsZero() {
		a.Peer = ip
	}
	typ, l := uint16(rtmNewaddr), []knet.IfAddr{a}
	if add && d.off6 && !ip.Is4() {
		return -EACCES
	}
	if add {
		if e := d.AddAddr(a); errors.Is(e, knet.ErrExist) {
			if flags&nlmFExcl != 0 || flags&nlmFReplace == 0 {
				return -EEXIST
			}
			return 0
		} else if errors.Is(e, knet.ErrInval) {
			return -EINVAL
		} else if e != nil {
			return -ENODEV
		}
	} else {
		old, e := d.DelAddr(ip, plen)
		if e != nil {
			return -EADDRNOTAVAIL
		}
		typ, l = rtmDeladdr, old
	}
	group := uint32(rtmgrpIPv4Ifaddr)
	if !ip.Is4() {
		group = rtmgrpIPv6Ifaddr
	}
	for _, a := range l {
		d.w.nlNotify(group, func(s, p uint32) []byte { return d.addrMsg(typ, 0, s, p, a) })
	}
	return 0
}

// sysTun puts it into the mounted /sys, or takes it away, and says so.
func (k *Kernel) sysTun(d *tunDev, there bool) {
	at := "devices/virtual/net/" + d.name
	k.eachSys(func(root *inode) {
		if root.nsObj != d.w {
			return
		}
		if !there {
			k.sysDrop(root, "class/net/"+d.name)
			k.sysDrop(root, at)
			return
		}
		k.sysTunAt(k.sysDir(root, "devices", "virtual", "net"), k.sysDir(root, "class", "net"), d)
	})
	if d.w == k.net {
		action := "add"
		if !there {
			action = "remove"
		}
		k.uevent(action, &SysDevice{Path: []string{"virtual", "net", d.name}, Class: "net",
			Env: []string{"INTERFACE=" + d.name, fmt.Sprint("IFINDEX=", d.Index)}})
	}
}

func (k *Kernel) sysTunAt(devices, class *inode, d *tunDev) {
	link := func(to string) *inode { return k.dynLink(func(*Kernel, *Process) string { return to }) }
	k.sysPut(devices, d.name, k.sysNetDev(d.w, d.Index, map[string]*inode{"subsystem": link("../../../../class/net")}))
	k.sysPut(class, d.name, link("../../devices/virtual/net/"+d.name))
}
