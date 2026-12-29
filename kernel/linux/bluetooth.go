package linux

import (
	"encoding/binary"
	"fmt"
	"strings"
)

// Bluetooth controllers as programs see them: AF_BLUETOOTH's raw HCI socket
// bound to the "user channel", which hands the whole controller to one
// program, packet by packet; /sys/class/bluetooth; and /dev/vhci, with which a
// program is a controller itself. The protocols above HCI (L2CAP, pairing,
// input, sound) are that program's: Cookie OS has cookie-bluetooth. The other
// sockets of Linux's family (L2CAP, SCO, RFCOMM...) and the management
// channel are not there, and say so.

const (
	afBluetooth    = 31
	btprotoHCI     = 1
	hciChannelUser = 1

	hciCommand, hciACL, hciSCO, hciEvent, hciISO = 1, 2, 3, 4, 5

	miscMajor, vhciMinor, uhidMinor = 10, 137, 239
	hciQueue                        = 1 << 20 // bytes that wait for the program
	hciMost                         = 4 + 65535
)

// HCI is a controller as its driver describes it.
type HCI struct {
	Path []string             // of the device below /sys/devices
	Send func(p []byte)       // a packet to it, its kind first; may block, called by one goroutine
	Text func(string, ...any) // for the log; may be nil
}

type hciDev struct {
	HCI
	k    *Kernel
	n    int
	user *hciSock
	out  chan []byte
	gone bool
}

func (d *hciDev) name() string { return fmt.Sprintf("hci%d", d.n) }

// AddHCI makes a controller known. take gets what comes from it; remove
// takes it away.
func (k *Kernel) AddHCI(c HCI) (take func(p []byte), remove func()) {
	k.mu.Lock()
	defer k.mu.Unlock()
	d := k.addHCILocked(c)
	return func(p []byte) {
			k.mu.Lock()
			defer k.mu.Unlock()
			d.takeLocked(p)
		}, func() {
			k.mu.Lock()
			defer k.mu.Unlock()
			d.removeLocked()
		}
}

func (k *Kernel) addHCILocked(c HCI) *hciDev {
	d := &hciDev{HCI: c, k: k, out: make(chan []byte, 256)}
	for d.n < len(k.hcis) && k.hcis[d.n] != nil {
		d.n++
	}
	if d.n == len(k.hcis) {
		k.hcis = append(k.hcis, nil)
	}
	k.hcis[d.n] = d
	go func() {
		for p := range d.out {
			d.Send(p)
		}
	}()
	k.sysAdd(&SysDevice{Path: append(append([]string{}, c.Path...), "bluetooth", d.name()), Class: "bluetooth", Env: []string{"DEVTYPE=host"}})
	k.anyChangedLocked()
	fmt.Fprintf(k.log, "[linux] bluetooth: %s\n", d.name())
	return d
}

func (d *hciDev) takeLocked(p []byte) {
	if u := d.user; u != nil && !d.gone {
		if u.held+len(p) > hciQueue {
			return // the program does not keep up
		}
		u.q, u.held = append(u.q, append([]byte{}, p...)), u.held+len(p)
		d.k.anyChangedLocked()
	}
}

func (d *hciDev) removeLocked() {
	if d.gone {
		return
	}
	d.gone = true
	close(d.out)
	d.k.hcis[d.n] = nil
	d.k.sysRemove(append(append([]string{}, d.Path...), "bluetooth", d.name()))
	d.k.anyChangedLocked()
}

// --- the socket ---------------------------------------------------------------------

type hciSock struct {
	k    *Kernel
	d    *hciDev
	q    [][]byte
	held int
}

func (k *Kernel) newBluetooth(typ, proto int) (*hciSock, int64) {
	if proto != btprotoHCI {
		return nil, -EPROTONOSUPPORT
	}
	if typ != sockRaw {
		return nil, -ESOCKTNOSUPPORT
	}
	return &hciSock{k: k}, 0
}

func (h *hciSock) bind(t *Thread, a []byte) int64 {
	if len(a) < 6 || binary.LittleEndian.Uint16(a) != afBluetooth {
		return -EINVAL
	}
	n, channel := int(binary.LittleEndian.Uint16(a[2:])), binary.LittleEndian.Uint16(a[4:])
	switch {
	case channel != hciChannelUser:
		return -EINVAL // (Linux says so of channels it does not have)
	case h.d != nil:
		return -EALREADY
	case !t.cred.can(capNetAdmin):
		return -EPERM // CAP_NET_ADMIN
	case n >= len(h.k.hcis) || h.k.hcis[n] == nil:
		return -ENODEV
	case h.k.hcis[n].user != nil:
		return -EBUSY
	}
	h.d = h.k.hcis[n]
	h.d.user = h
	return 0
}

func (h *hciSock) sockaddr() []byte {
	b := make([]byte, 6)
	binary.LittleEndian.PutUint16(b, afBluetooth)
	if h.d != nil {
		binary.LittleEndian.PutUint16(b[2:], uint16(h.d.n))
		binary.LittleEndian.PutUint16(b[4:], hciChannelUser)
	}
	return b
}

func (h *hciSock) send(t *Thread, b, to []byte) int64 {
	switch {
	case h.d == nil:
		return -EINVAL
	case h.d.gone:
		return -ENODEV
	case len(b) < 4 || len(b) > hciMost:
		return -EINVAL
	case b[0] != hciCommand && b[0] != hciACL && b[0] != hciSCO && b[0] != hciISO:
		return -EINVAL
	}
	select {
	case h.d.out <- append([]byte{}, b...):
		return int64(len(b))
	default:
		return -ENOBUFS
	}
}

func (h *hciSock) recv(k *Kernel, t *Thread, f *openFile, s *socket, n, flags int) ([]byte, []byte, int, int64) {
	if h.d == nil {
		return nil, nil, 0, -EBADFD
	}
	ok, e := k.waitSock(t, f, flags&msgDontwait != 0, s.rcvtimeo, func() bool { return len(h.q) > 0 || h.d.gone })
	if !ok {
		return nil, nil, 0, e
	}
	if len(h.q) == 0 {
		return nil, nil, 0, -EPIPE // (as Linux: the controller is gone)
	}
	p := h.q[0]
	if flags&msgPeek == 0 {
		h.q, h.held = h.q[1:], h.held-len(p)
	}
	return p[:min(n, len(p))], h.sockaddr(), len(p), 0
}

func (h *hciSock) ready() uint32 {
	r := uint32(epollOut)
	if len(h.q) > 0 {
		r |= epollIn
	}
	if h.d != nil && h.d.gone {
		r |= epollErr
	}
	return r
}

func (h *hciSock) close() {
	if h.d != nil && h.d.user == h {
		h.d.user = nil
	}
	h.q = nil
}

// --- /dev/vhci ----------------------------------------------------------------------

// vhci is a controller that a program plays: what it writes comes from the
// controller, what it reads goes to it.
type vhci struct {
	k *Kernel
	f *openFile
	d *hciDev
	q [][]byte
}

func (v *vhci) begin() {
	v.d = v.k.addHCILocked(HCI{Path: []string{"virtual"}, Send: func(p []byte) {
		v.k.mu.Lock()
		defer v.k.mu.Unlock()
		if len(v.q) < 1000 {
			v.q = append(v.q, p)
			v.k.fileChangedLocked(v.f)
		}
	}})
	v.q = append(v.q, []byte{0xff, 0, byte(v.d.n), byte(v.d.n >> 8)})
	v.k.fileChangedLocked(v.f)
}

func (v *vhci) read(k *Kernel, t *Thread, f *openFile, buf, n uint64) int64 {
	if ok, e := k.waitDev(t, f, func() bool { return len(v.q) > 0 }); !ok {
		return e
	}
	p := v.q[0]
	v.q = v.q[1:]
	p = p[:min(uint64(len(p)), n)]
	if k.copyOutLocked(t.p, buf, p) != nil {
		return -EFAULT
	}
	return int64(len(p))
}

func (v *vhci) write(k *Kernel, t *Thread, f *openFile, buf, n uint64) int64 {
	if n < 2 || n > hciMost {
		return -EINVAL
	}
	b := make([]byte, n)
	if k.copyInLocked(t.p, buf, b) != nil {
		return -EFAULT
	}
	switch {
	case b[0] == 0xff: // what kind of controller it is to be: only the usual one
		if v.d != nil {
			return -EBADFD
		}
		if n != 2 || b[1]&^3 != 0 {
			return -EINVAL
		}
		v.begin()
	case b[0] == hciEvent || b[0] == hciACL || b[0] == hciSCO || b[0] == hciISO:
		if v.d == nil {
			return -ENODEV
		}
		v.d.takeLocked(b)
	default:
		return -EINVAL
	}
	return int64(n)
}

func (v *vhci) ready() uint32 {
	r := uint32(epollOut)
	if len(v.q) > 0 {
		r |= epollIn
	}
	return r
}

func (v *vhci) ioctl(k *Kernel, t *Thread, f *openFile, cmd uint32, arg uint64) int64 { return -ENOTTY }
func (v *vhci) seekable() bool                                                        { return false }
func (v *vhci) closeFile(k *Kernel) {
	if v.d != nil {
		v.d.removeLocked()
	}
}

// --- /dev/uhid ----------------------------------------------------------------------

// uhid is an input device that a program plays (linux/uhid.h): it says how
// its reports are made, and gives them.
const (
	uhidDestroy, uhidStart, uhidStop, uhidOpen, uhidClose, uhidOutput = 1, 2, 3, 4, 5, 6
	uhidGetReportReply, uhidCreate2, uhidInput2, uhidSetReportReply   = 10, 11, 12, 14
	uhidSize                                                          = 4380
)

type uhid struct {
	k      *Kernel
	f      *openFile
	handle func([]byte)
	remove func()
	q      [][]byte
}

func (u *uhid) tell(typ uint32, fill func(b []byte)) {
	if len(u.q) >= 32 {
		return // (as many as Linux keeps)
	}
	b := make([]byte, uhidSize)
	put32(b, typ)
	if fill != nil {
		fill(b[4:])
	}
	u.q = append(u.q, b)
	u.k.fileChangedLocked(u.f)
}

func (u *uhid) read(k *Kernel, t *Thread, f *openFile, buf, n uint64) int64 {
	if ok, e := k.waitDev(t, f, func() bool { return len(u.q) > 0 }); !ok {
		return e
	}
	b := u.q[0]
	b = b[:min(n, uint64(len(b)))]
	if k.copyOutLocked(t.p, buf, b) != nil {
		return -EFAULT
	}
	u.q = u.q[1:]
	return int64(len(b))
}

func (u *uhid) write(k *Kernel, t *Thread, f *openFile, buf, n uint64) int64 {
	if n < 4 {
		return -EINVAL
	}
	b := make([]byte, uhidSize)
	if k.copyInLocked(t.p, buf, b[:min(n, uhidSize)]) != nil {
		return -EFAULT
	}
	typ := le32(b)
	b = b[4:]
	switch typ {
	case uhidCreate2:
		if u.handle != nil {
			return -EALREADY
		}
		text := func(at, n int) string { s, _, _ := strings.Cut(string(b[at:at+n]), "\x00"); return oneLine(s) }
		size := int(binary.LittleEndian.Uint16(b[256:]))
		if size == 0 || size > 4096 {
			return -EINVAL
		}
		in := InputDevice{Name: text(0, 128), Phys: text(128, 64), Uniq: text(192, 64),
			ID: [4]uint16{binary.LittleEndian.Uint16(b[258:]), uint16(le32(b[260:])), uint16(le32(b[264:])), uint16(le32(b[268:]))}}
		desc := append([]byte{}, b[276:276+size]...)
		// The input layer takes the kernel's lock itself.
		k.mu.Unlock()
		handle, remove, _, err := k.AddHID(desc, in, func(_ uint8, p []byte) error {
			k.mu.Lock()
			defer k.mu.Unlock()
			if len(p) <= 4096 {
				u.tell(uhidOutput, func(b []byte) {
					copy(b, p)
					binary.LittleEndian.PutUint16(b[4096:], uint16(len(p)))
					b[4098] = 1 // an output report
				})
			}
			return nil
		})
		k.mu.Lock()
		if err != nil {
			return -EINVAL
		}
		if u.handle != nil { // another thread was faster
			go remove()
			return -EALREADY
		}
		u.handle, u.remove = handle, remove
		u.tell(uhidStart, nil)
		u.tell(uhidOpen, nil)
	case uhidInput2:
		if u.handle == nil {
			return -EINVAL
		}
		size := int(binary.LittleEndian.Uint16(b))
		if size > 4096 {
			return -EINVAL
		}
		handle := u.handle
		k.mu.Unlock()
		handle(b[2 : 2+size])
		k.mu.Lock()
	case uhidDestroy:
		if u.handle == nil {
			return -EINVAL
		}
		u.closeFile(k)
		u.tell(uhidClose, nil)
		u.tell(uhidStop, nil)
	case uhidGetReportReply, uhidSetReportReply: // never asked for
	default:
		return -EOPNOTSUPP
	}
	return int64(n)
}

func (u *uhid) ready() uint32 {
	r := uint32(epollOut)
	if len(u.q) > 0 {
		r |= epollIn
	}
	return r
}

func (u *uhid) ioctl(k *Kernel, t *Thread, f *openFile, cmd uint32, arg uint64) int64 { return -ENOTTY }
func (u *uhid) seekable() bool                                                        { return false }
func (u *uhid) closeFile(k *Kernel) {
	if u.remove != nil {
		go u.remove() // (it takes the lock)
	}
	u.handle, u.remove = nil, nil
}
