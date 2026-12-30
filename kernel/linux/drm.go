package linux

import (
	"fmt"
	"time"
)

// /dev/dri/card0: Linux's DRM/KMS interface for one display with one CRTC,
// encoder and connector, "dumb" (CPU drawn) buffers and page flips, over a
// device that copies rectangles (virtio-gpu 2D). Legacy mode setting only:
// no atomic commits, no universal planes, no PRIME and no rendering; those
// return the error Linux gives for a driver without them.
//
// The device is slow and k.mu is not held while it works: every command
// goes through one queue (ops) in order, so a buffer's destruction always
// comes after its last use, and its frames are freed after that.

// Display is the driver below (virtio.GPU).
type Display interface {
	Display() (w, h, scanout int, err error)
	Create(id uint32, format, w, h int, frames []uintptr) error
	Destroy(id uint32) error
	Scanout(scanout int, id uint32, x, y, w, h int) error
	Update(id uint32, x, y, w, h, stride int) error
	Post(id uint32, x, y, w, h, stride int) bool // Update without waiting; false: not sent
}

// DisplayInfo is what the driver says of itself; a Display without an Info
// method is virtio-gpu.
type DisplayInfo struct {
	Name, Date, Desc string
	Major, Minor     uint32
	Fixed            bool // one size, which cannot change; what is attached to it is unknown
}

const (
	drmMajor     = 226
	drmCrtc      = 36 // object ids, apart from each other and from fb ids
	drmEncoder   = 37
	drmConnector = 38
	drmFirstFB   = 64

	drmMaxSize  = 8192
	drmMaxBytes = 40 << 20 // virtio.GPUMaxPages pages
	drmMaxObjs  = 64       // buffers and framebuffers of one open file

	drmFlipEvent    = 1
	drmConnVirtual  = 15
	drmEncVirtual   = 5
	drmFormatXRGB   = 0x34325258 // XR24
	drmFormatARGB   = 0x34325241 // AR24
	drmModeTypePref = 1 << 3
	drmModeTypeDrv  = 1 << 6
	drmModeLen      = 68
)

type drmDev struct {
	k        *Kernel
	d        Display
	info     DisplayInfo
	scanout  int
	w, h     int // the size the display prefers
	files    map[*drmFile]bool
	master   *drmFile
	fbs      map[uint32]*drmFB
	nextFB   uint32
	nextGEM  uint64
	cur      *drmFB // on the screen
	mode     drmMode
	x, y     int
	flipping bool
	seq      uint32
	ops      []func()
	busy     bool // the worker runs one
	kick     chan struct{}
	flips    uint64
}

type drmMode struct {
	clock                    uint32
	h                        [5]uint16 // display, sync start, sync end, total, skew
	v                        [5]uint16 // ..., scan
	vrefresh, flags, modeTyp uint32
	name                     string
}

type drmGEM struct {
	id     uint64
	o      *shmObj
	frames []uintptr
	refs   int // handles and framebuffers
}

type drmFB struct {
	id            uint32
	w, h, pitch   int
	format        uint32
	gem           *drmGEM
	owner         *drmFile
	refs          int // the owner's, the CRTC's and one per queued command
	created, dead bool
}

type drmEvent struct {
	b [32]byte
}

// drmFile is one open of card0.
type drmFile struct {
	d         *drmDev
	f         *openFile
	wasMaster bool
	authed    bool
	magic     uint32
	handles   map[uint32]*drmGEM
	next      uint32
	events    []drmEvent
	pending   int // flip events on their way
}

// AttachDisplay registers the display as /dev/dri/card0.
func (k *Kernel) AttachDisplay(d Display) error {
	w, h, s, err := d.Display()
	if err != nil {
		return err
	}
	dd := &drmDev{k: k, d: d, scanout: s, w: w, h: h, files: map[*drmFile]bool{}, fbs: map[uint32]*drmFB{}, nextFB: drmFirstFB, kick: make(chan struct{}, 1)}
	dd.info = DisplayInfo{Name: "virtio_gpu", Date: "0", Desc: "virtio GPU", Minor: 1}
	if i, ok := d.(interface{ Info() DisplayInfo }); ok {
		dd.info = i.Info()
	}
	k.mu.Lock()
	k.drm = dd
	k.mu.Unlock()
	go dd.worker()
	fmt.Fprintf(k.log, "[linux] card0: %dx%d\n", w, h)
	return nil
}

// SetConsoleScreen: the console is drawn on a screen; draw lets it, or not.
func (k *Kernel) SetConsoleScreen(draw func(text bool)) {
	k.mu.Lock()
	k.consoleScreen = draw
	k.mu.Unlock()
}

// HasDisplay: there is a card0.
func (k *Kernel) HasDisplay() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.drm != nil
}

func (d *drmDev) worker() {
	for range d.kick {
		for {
			d.k.mu.Lock()
			d.busy = len(d.ops) > 0
			if !d.busy {
				d.k.mu.Unlock()
				break
			}
			op := d.ops[0]
			d.ops = d.ops[1:]
			d.k.mu.Unlock()
			op()
		}
	}
}

func (d *drmDev) queueLocked(op func()) {
	d.ops = append(d.ops, op)
	select {
	case d.kick <- struct{}{}:
	default:
	}
}

// doLocked queues op and waits for it with k.mu released.
func (d *drmDev) doLocked(op func() error) int64 {
	done := make(chan error, 1)
	d.queueLocked(func() { done <- op() })
	d.k.mu.Unlock()
	err := <-done
	d.k.mu.Lock()
	if err != nil {
		fmt.Fprintf(d.k.log, "[linux] card0: %v\n", err)
		return -EIO
	}
	return 0
}

func (d *drmDev) open(f *openFile) (chardev, int64) {
	df := &drmFile{d: d, f: f, handles: map[uint32]*drmGEM{}, next: 1}
	d.files[df] = true
	if d.master == nil { // the first client is the master, as on Linux
		d.master, df.wasMaster, df.authed = df, true, true
	}
	return df, 0
}

func (df *drmFile) closeFile(k *Kernel) {
	d := df.d
	delete(d.files, df)
	for _, fb := range d.fbs {
		if fb.owner == df {
			d.rmFB(fb)
		}
	}
	for _, g := range df.handles {
		d.putGEM(g)
	}
	df.handles, df.events = nil, nil
	if d.master == df {
		d.master = nil
	}
}

func (d *drmDev) putGEM(g *drmGEM) {
	if g.refs--; g.refs == 0 {
		g.o.release()
	}
}

func (d *drmDev) putFB(fb *drmFB) {
	if fb.refs--; fb.refs > 0 {
		return
	}
	d.queueLocked(func() {
		var err error
		if fb.created {
			err = d.d.Destroy(fb.id)
		}
		d.k.mu.Lock()
		defer d.k.mu.Unlock()
		if err != nil {
			// The device may still read the frames: they are given up.
			fmt.Fprintf(d.k.log, "[linux] card0: fb %d: %v\n", fb.id, err)
			return
		}
		d.putGEM(fb.gem)
	})
}

// rmFB takes fb from its owner; if it is on the screen, the screen goes off.
func (d *drmDev) rmFB(fb *drmFB) {
	delete(d.fbs, fb.id)
	fb.dead = true
	if d.cur == fb {
		d.cur = nil // (the CRTC keeps its mode, as after Linux's atomic RMFB)
		d.queueLocked(func() { d.d.Scanout(d.scanout, 0, 0, 0, 0, 0) })
		d.putFB(fb)
	}
	d.putFB(fb)
}

// modes: the preferred size of the display and common smaller ones.
func (d *drmDev) modes() []drmMode {
	out := []drmMode{mkMode(d.w, d.h, true)}
	if d.info.Fixed {
		return out
	}
	for _, m := range [][2]int{{1920, 1200}, {1920, 1080}, {1680, 1050}, {1600, 900}, {1440, 900}, {1280, 1024}, {1280, 800}, {1280, 720}, {1024, 768}, {800, 600}, {640, 480}} {
		if m != [2]int{d.w, d.h} && m[0] <= max(d.w, 1920) && m[1] <= max(d.h, 1200) {
			out = append(out, mkMode(m[0], m[1], false))
		}
	}
	return out
}

// mkMode fills in reduced-blanking timings at 60 Hz (the device has none).
func mkMode(w, h int, pref bool) drmMode {
	m := drmMode{h: [5]uint16{uint16(w), uint16(w + 48), uint16(w + 80), uint16(w + 160), 0},
		v: [5]uint16{uint16(h), uint16(h + 3), uint16(h + 9), uint16(h + 30), 0}, vrefresh: 60, flags: 1 | 8, // PHSYNC NVSYNC
		modeTyp: drmModeTypeDrv, name: fmt.Sprintf("%dx%d", w, h)}
	m.clock = uint32((w + 160) * (h + 30) * 60 / 1000)
	if pref {
		m.modeTyp |= drmModeTypePref
	}
	return m
}

func (m drmMode) put(b []byte) {
	put32(b, m.clock)
	for i := range m.h {
		put16(b[4+2*i:], m.h[i])
		put16(b[14+2*i:], m.v[i])
	}
	put32(b[24:], m.vrefresh)
	put32(b[28:], m.flags)
	put32(b[32:], m.modeTyp)
	clear(b[36:68])
	copy(b[36:67], m.name)
}

func getMode(b []byte) (m drmMode) {
	m.clock = le32(b)
	for i := range m.h {
		m.h[i], m.v[i] = uint16(b[4+2*i])|uint16(b[5+2*i])<<8, uint16(b[14+2*i])|uint16(b[15+2*i])<<8
	}
	m.vrefresh, m.flags, m.modeTyp = le32(b[24:]), le32(b[28:]), le32(b[32:])
	for _, c := range b[36:67] {
		if c == 0 {
			break
		}
		m.name += string(rune(c))
	}
	return m
}

func (df *drmFile) seekable() bool { return false }
func (df *drmFile) ready() uint32 {
	if len(df.events) > 0 {
		return epollIn
	}
	return 0
}
func (df *drmFile) write(k *Kernel, t *Thread, f *openFile, buf, n uint64) int64 { return -EINVAL }

func (df *drmFile) read(k *Kernel, t *Thread, f *openFile, buf, n uint64) int64 {
	for len(df.events) == 0 {
		if f.flags&oNonblock != 0 {
			return -EAGAIN
		}
		if woken, _ := k.blockLocked(t, k.fdChange, -1); !woken {
			return k.restartOrEINTR(t, true)
		}
	}
	done := uint64(0)
	for len(df.events) > 0 && n-done >= 32 {
		if k.copyOutLocked(t.p, buf+done, df.events[0].b[:]) != nil {
			if done == 0 {
				return -EFAULT
			}
			break
		}
		df.events = df.events[1:]
		done += 32
	}
	return int64(done)
}

// mapFor finds the buffer an mmap offset names (MODE_MAP_DUMB).
func (df *drmFile) mapFor(off, n uint64) (*shmObj, int64) {
	for _, g := range df.handles {
		if g.id<<32 == off {
			if n > g.o.size {
				return nil, -EINVAL
			}
			return g.o, 0
		}
	}
	return nil, -EINVAL
}

// Sizes of the ioctl structures by number; the caller's may be shorter
// (missing fields read as zero) or longer (the rest is left alone).
var drmSizes = map[uint32]int{
	0x00: 64, 0x01: 16, 0x02: 4, 0x07: 16, 0x09: 8, 0x0c: 16, 0x0d: 16, 0x11: 4, 0x1e: 0, 0x1f: 0,
	0xa0: 64, 0xa1: 104, 0xa2: 104, 0xa3: 28, 0xa4: 32, 0xa5: 32, 0xa6: 20, 0xa7: 80, 0xad: 28, 0xae: 28, 0xaf: 4,
	0xb0: 24, 0xb1: 24, 0xb2: 32, 0xb3: 16, 0xb4: 4, 0xb5: 16, 0xb8: 104, 0xb9: 32, 0xbb: 36, 0xd0: 8,
}

func (df *drmFile) ioctl(k *Kernel, t *Thread, f *openFile, cmd uint32, arg uint64) int64 {
	nr := cmd & 0xff
	size, ok := drmSizes[nr]
	if cmd>>8&0xff != 'd' {
		return -ENOTTY
	}
	if !ok {
		return -EINVAL // what drm_ioctl returns for a number no one handles
	}
	b := make([]byte, size)
	user := min(int(cmd>>16&0x3fff), size)
	if cmd>>30&1 != 0 && user > 0 && k.copyInLocked(t.p, arg, b[:user]) != nil {
		return -EFAULT
	}
	r := df.call(k, t, nr, b)
	if cmd>>31 != 0 && user > 0 && k.copyOutLocked(t.p, arg, b[:user]) != nil && r == 0 {
		return -EFAULT
	}
	return r
}

// putIDs writes ids to a user array if it is long enough, as the
// DRM "ask twice" calls do; the count always becomes the real one.
func putIDs(k *Kernel, t *Thread, b []byte, countAt, ptrAt int, ids ...uint32) int64 {
	n := int(le32(b[countAt:]))
	put32(b[countAt:], uint32(len(ids)))
	if n < len(ids) || len(ids) == 0 {
		return 0
	}
	out := make([]byte, 4*len(ids))
	for i, id := range ids {
		put32(out[4*i:], id)
	}
	if k.copyOutLocked(t.p, le64(b[ptrAt:]), out) != nil {
		return -EFAULT
	}
	return 0
}

func (df *drmFile) call(k *Kernel, t *Thread, nr uint32, b []byte) int64 {
	d := df.d
	switch nr { // the calls that change the screen are the master's
	case 0xa2, 0xa3, 0xa5, 0xb0, 0xb1, 0xbb, 0x11:
		if d.master != df {
			return -EACCES
		}
	}
	switch nr {
	case 0x00: // VERSION
		put32(b, d.info.Major)
		put32(b[4:], d.info.Minor)
		put32(b[8:], 0)
		for i, s := range []string{d.info.Name, d.info.Date, d.info.Desc} {
			at := 16 + 16*i
			n := le64(b[at:])
			put64(b[at:], uint64(len(s)))
			if p := le64(b[at+8:]); p != 0 && n > 0 && k.copyOutLocked(t.p, p, []byte(s)[:min(n, uint64(len(s)))]) != nil {
				return -EFAULT
			}
		}
		return 0
	case 0x01: // GET_UNIQUE: none set
		put64(b, 0)
		return 0
	case 0x02: // GET_MAGIC
		if df.magic == 0 {
			d.nextGEM++
			df.magic = uint32(d.nextGEM)
		}
		put32(b, df.magic)
		return 0
	case 0x11: // AUTH_MAGIC
		for o := range d.files {
			if m := le32(b); m != 0 && o.magic == m {
				o.authed, o.magic = true, 0
				return 0
			}
		}
		return -EINVAL
	case 0x07: // SET_VERSION
		if d.master != df || !t.cred.can(capSysAdmin) {
			return -EACCES
		}
		maj, min, dmaj, dmin := int32(le32(b)), int32(le32(b[4:])), int32(le32(b[8:])), int32(le32(b[12:]))
		put32(b, 1)
		put32(b[4:], 4)
		put32(b[8:], d.info.Major)
		put32(b[12:], d.info.Minor)
		if maj != -1 && (maj != 1 || min < 0 || min > 4) || dmaj != -1 && (dmaj != int32(d.info.Major) || dmin < 0 || dmin > int32(d.info.Minor)) {
			return -EINVAL
		}
		return 0
	case 0x0c: // GET_CAP
		v := uint64(0)
		switch le64(b) {
		case 1, 6, 0x12: // DUMB_BUFFER, TIMESTAMP_MONOTONIC, CRTC_IN_VBLANK_EVENT
			v = 1
		case 8, 9: // CURSOR_WIDTH, CURSOR_HEIGHT
			v = 64
		case 2, 3, 4, 5, 7, 0x10, 0x11, 0x13, 0x14, 0x15: // none of these
		default:
			return -EINVAL
		}
		put64(b[8:], v)
		return 0
	case 0x0d: // SET_CLIENT_CAP: universal planes, atomic...
		return -EOPNOTSUPP
	case 0x1e: // SET_MASTER
		switch {
		case !t.cred.can(capSysAdmin) && !df.wasMaster:
			return -EACCES
		case d.master == df:
			return 0
		case d.master != nil:
			return -EBUSY
		}
		d.master, df.wasMaster, df.authed = df, true, true
		return 0
	case 0x1f: // DROP_MASTER
		if !t.cred.can(capSysAdmin) && !df.wasMaster {
			return -EACCES
		}
		if d.master != df {
			return -EINVAL
		}
		d.master = nil
		return 0
	case 0xa0: // GETRESOURCES
		var fbs []uint32
		for id, fb := range d.fbs {
			if fb.owner == df {
				fbs = append(fbs, id)
			}
		}
		put32(b[48:], 32)
		put32(b[52:], drmMaxSize)
		put32(b[56:], 32)
		put32(b[60:], drmMaxSize)
		for i, ids := range [][]uint32{fbs, {drmCrtc}, {drmConnector}, {drmEncoder}} {
			if r := putIDs(k, t, b, 32+4*i, 8*i, ids...); r != 0 {
				return r
			}
		}
		return 0
	case 0xa1: // GETCRTC
		if le32(b[12:]) != drmCrtc {
			return -ENOENT
		}
		clear(b[16:])
		if d.cur != nil {
			put32(b[16:], d.cur.id)
			put32(b[20:], uint32(d.x))
			put32(b[24:], uint32(d.y))
		}
		if d.mode.h[0] != 0 {
			put32(b[32:], 1)
			d.mode.put(b[36:])
		}
		return 0
	case 0xa2:
		return df.setCrtc(k, t, b)
	case 0xa3, 0xbb: // CURSOR, CURSOR2: the cursor is drawn by the client
		return -ENXIO
	case 0xa4, 0xa5: // GETGAMMA, SETGAMMA: gamma_size 0
		return -EINVAL
	case 0xa6: // GETENCODER
		if le32(b) != drmEncoder {
			return -ENOENT
		}
		put32(b[4:], drmEncVirtual)
		if d.info.Fixed {
			put32(b[4:], 0) // NONE
		}
		put32(b[8:], 0)
		if d.mode.h[0] != 0 {
			put32(b[8:], drmCrtc)
		}
		put32(b[12:], 1)
		put32(b[16:], 0)
		return 0
	case 0xa7:
		return df.getConnector(k, t, b)
	case 0xad: // GETFB
		fb := d.fbs[le32(b)]
		if fb == nil {
			return -ENOENT
		}
		depth := uint32(24)
		if fb.format == drmFormatARGB {
			depth = 32
		}
		for i, v := range []uint32{uint32(fb.w), uint32(fb.h), uint32(fb.pitch), 32, depth, 0} {
			put32(b[4+4*i:], v)
		}
		if d.master == df || t.cred.can(capSysAdmin) {
			h := uint32(0)
			for n, g := range df.handles {
				if g == fb.gem {
					h = n
				}
			}
			if h == 0 {
				if h = df.handle(fb.gem); h == 0 {
					return -ENOMEM
				}
				fb.gem.refs++
			}
			put32(b[24:], h)
		}
		return 0
	case 0xae: // ADDFB: id, w, h, pitch, bpp, depth, handle
		format := uint32(drmFormatXRGB)
		switch bpp, depth := le32(b[16:]), le32(b[20:]); {
		case bpp == 32 && depth == 24:
		case bpp == 32 && depth == 32:
			format = drmFormatARGB
		default:
			return -EINVAL
		}
		id, r := df.addFB(int64(le32(b[4:])), int64(le32(b[8:])), int64(le32(b[12:])), format, le32(b[24:]))
		put32(b, id)
		return r
	case 0xb8: // ADDFB2
		if le32(b[16:]) != 0 { // flags: interlaced, modifiers
			return -EINVAL
		}
		for i := 1; i < 4; i++ {
			if le32(b[20+4*i:])|le32(b[36+4*i:])|le32(b[52+4*i:]) != 0 {
				return -EINVAL
			}
		}
		if fm := le32(b[12:]); le32(b[52:]) != 0 || fm != drmFormatXRGB && fm != drmFormatARGB {
			return -EINVAL // (offsets: the device needs the whole buffer)
		}
		id, r := df.addFB(int64(le32(b[4:])), int64(le32(b[8:])), int64(le32(b[36:])), le32(b[12:]), le32(b[20:]))
		put32(b, id)
		return r
	case 0xaf, 0xd0: // RMFB, CLOSEFB
		fb := d.fbs[le32(b)]
		if fb == nil || fb.owner != df {
			return -ENOENT
		}
		if nr == 0xd0 {
			if le32(b[4:]) != 0 {
				return -EINVAL
			}
			// The picture stays until something else is shown.
			delete(d.fbs, fb.id)
			d.putFB(fb)
			return 0
		}
		d.rmFB(fb)
		return 0
	case 0xb0:
		return df.pageFlip(b)
	case 0xb1:
		return df.dirtyFB(k, t, b)
	case 0xb2: // CREATE_DUMB: height, width, bpp, flags, handle, pitch, size
		h, w, bpp := uint64(le32(b)), uint64(le32(b[4:])), le32(b[8:])
		if h == 0 || w == 0 || bpp != 32 || le32(b[12:]) != 0 || w > drmMaxSize || h > drmMaxSize {
			return -EINVAL
		}
		size := (w*4*h + pageSize - 1) &^ (pageSize - 1)
		if size > drmMaxBytes {
			return -ENOMEM
		}
		g := &drmGEM{o: newShm(size), refs: 1}
		g.o.refs = 1
		for p := uint64(0); p < size/pageSize; p++ {
			pa, _ := g.o.frame(int64(p))
			if pa == 0 {
				g.o.release()
				return -ENOMEM
			}
			g.frames = append(g.frames, pa)
		}
		n := df.handle(g)
		if n == 0 {
			g.o.release()
			return -ENOMEM
		}
		d.nextGEM++
		g.id = d.nextGEM
		put32(b[16:], n)
		put32(b[20:], uint32(w*4))
		put64(b[24:], size)
		return 0
	case 0xb3: // MAP_DUMB
		g := df.handles[le32(b)]
		if g == nil {
			return -ENOENT
		}
		put64(b[8:], g.id<<32)
		return 0
	case 0xb4, 0x09: // DESTROY_DUMB, GEM_CLOSE
		h := le32(b)
		g := df.handles[h]
		if g == nil {
			return -EINVAL
		}
		delete(df.handles, h)
		d.putGEM(g)
		return 0
	case 0xb5: // GETPLANERESOURCES: only primary planes, not shown without the cap
		return putIDs(k, t, b, 8, 0)
	case 0xb9: // OBJ_GETPROPERTIES
		switch id := le32(b[20:]); id {
		case drmCrtc, drmConnector:
			return putIDs(k, t, b, 16, 0)
		case drmEncoder:
			return -EINVAL // it has no property list
		}
		return -ENOENT
	}
	return -EINVAL
}

// handle gives g a number in this open file (0: too many).
func (df *drmFile) handle(g *drmGEM) uint32 {
	if len(df.handles) >= drmMaxObjs {
		return 0
	}
	for df.handles[df.next] != nil || df.next == 0 {
		df.next++
	}
	n := df.next
	df.next++
	df.handles[n] = g
	return n
}

func (df *drmFile) getConnector(k *Kernel, t *Thread, b []byte) int64 {
	d := df.d
	if le32(b[48:]) != 0 && le32(b[48:]) != drmConnector || le32(b[44:]) == 0 && le32(b[48:]) == 0 {
		return -ENOENT
	}
	// ptrs: encoders 0, modes 8, props 16, values 24; counts: modes 32,
	// props 36, encoders 40; encoder 44, connector 48, type 52, type id 56,
	// connection 60, mm 64 68, subpixel 72.
	if le32(b[48:]) != drmConnector {
		return -ENOENT
	}
	modes := d.modes()
	if n := int(le32(b[32:])); n >= len(modes) {
		out := make([]byte, drmModeLen*len(modes))
		for i, m := range modes {
			m.put(out[drmModeLen*i:])
		}
		if k.copyOutLocked(t.p, le64(b[8:]), out) != nil {
			return -EFAULT
		}
	}
	put32(b[32:], uint32(len(modes)))
	put32(b[36:], 0)
	if r := putIDs(k, t, b, 40, 0, drmEncoder); r != 0 {
		return r
	}
	enc := uint32(0)
	if d.mode.h[0] != 0 {
		enc = drmEncoder
	}
	typ := uint32(drmConnVirtual)
	if d.info.Fixed {
		typ = 0 // Unknown
	}
	for i, v := range []uint32{enc, drmConnector, typ, 1, 1, 0, 0, 1, 0} {
		put32(b[44+4*i:], v)
	}
	return 0
}

func (df *drmFile) addFB(w, h, pitch int64, format, handle uint32) (uint32, int64) {
	d := df.d
	if w < 32 || h < 32 || w > drmMaxSize || h > drmMaxSize || pitch < w*4 || pitch%4 != 0 || pitch > 4*drmMaxSize {
		return 0, -EINVAL
	}
	g := df.handles[handle]
	if g == nil {
		return 0, -EINVAL // (Linux's virtio_gpu: not ENOENT)
	}
	if uint64(pitch*h) > g.o.size {
		return 0, -EINVAL
	}
	n := 0
	for _, fb := range d.fbs {
		if fb.owner == df {
			n++
		}
	}
	if n >= drmMaxObjs {
		return 0, -ENOMEM
	}
	fb := &drmFB{id: d.nextFB, w: int(w), h: int(h), pitch: int(pitch), format: format, gem: g, owner: df, refs: 2}
	d.nextFB++
	g.refs++
	vf := 2 // B8G8R8X8
	if format == drmFormatARGB {
		vf = 1
	}
	// The device's row length is its resource's width: the pitch.
	r := d.doLocked(func() error {
		err := d.d.Create(fb.id, vf, fb.pitch/4, fb.h, g.frames)
		fb.created = err == nil
		return err
	})
	if r == 0 && !d.files[df] { // closed meanwhile (another thread)
		r = -EBADF
	}
	if r != 0 {
		fb.refs = 1
		d.putFB(fb)
		return 0, r
	}
	d.fbs[fb.id] = fb
	d.putFB(fb)
	return fb.id, 0
}

func (df *drmFile) setCrtc(k *Kernel, t *Thread, b []byte) int64 {
	d := df.d
	if le32(b[12:]) != drmCrtc {
		return -ENOENT
	}
	n, id, x, y := le32(b[8:]), le32(b[16:]), le32(b[20:]), le32(b[24:])
	if le32(b[32:]) == 0 { // no mode: off
		if n != 0 {
			return -EINVAL
		}
		d.mode = drmMode{}
		if old := d.cur; old != nil {
			d.cur = nil
			r := d.doLocked(func() error { return d.d.Scanout(d.scanout, 0, 0, 0, 0, 0) })
			d.putFB(old)
			return r
		}
		return 0
	}
	fb := d.fbs[id]
	if id == 0xffffffff {
		fb = d.cur
	}
	if fb == nil {
		return -ENOENT
	}
	m := getMode(b[36:])
	w, h := uint32(m.h[0]), uint32(m.v[0])
	if w < 32 || h < 32 || m.h[3] < m.h[0] || m.v[3] < m.v[0] || m.clock == 0 {
		return -EINVAL
	}
	if x > uint32(fb.w) || y > uint32(fb.h) || w > uint32(fb.w)-x || h > uint32(fb.h)-y {
		return -ENOSPC
	}
	if n != 1 || d.info.Fixed && (int(w) != d.w || int(h) != d.h) {
		return -EINVAL
	}
	var c [4]byte
	if k.copyInLocked(t.p, le64(b), c[:]) != nil {
		return -EFAULT
	}
	if le32(c[:]) != drmConnector {
		return -ENOENT
	}
	fb.refs += 2 // the CRTC's and this call's
	if d.cur != nil {
		d.putFB(d.cur)
	}
	d.cur, d.mode, d.x, d.y = fb, m, int(x), int(y)
	r := d.doLocked(func() error { return d.show(fb, int(x), int(y), int(w), int(h)) })
	d.putFB(fb)
	return r
}

// show (worker): the buffer's contents, then the switch to it.
func (d *drmDev) show(fb *drmFB, x, y, w, h int) error {
	if err := d.d.Update(fb.id, x, y, w, h, fb.pitch); err != nil {
		return err
	}
	if err := d.d.Scanout(d.scanout, fb.id, x, y, w, h); err != nil {
		return err
	}
	return d.d.Update(fb.id, x, y, w, h, fb.pitch) // (a flush counts only for what is shown)
}

func (df *drmFile) pageFlip(b []byte) int64 {
	d := df.d
	flags, user := le32(b[8:]), le64(b[16:])
	if flags&^drmFlipEvent != 0 || le32(b[12:]) != 0 {
		return -EINVAL
	}
	if le32(b) != drmCrtc {
		return -ENOENT
	}
	if d.cur == nil {
		return -EBUSY // the display is off
	}
	fb := d.fbs[le32(b[4:])]
	if fb == nil {
		return -ENOENT
	}
	w, h := int(d.mode.h[0]), int(d.mode.v[0])
	if d.x+w > fb.w || d.y+h > fb.h {
		return -ENOSPC
	}
	if fb.format != d.cur.format {
		return -EINVAL
	}
	if d.flipping {
		return -EBUSY
	}
	if len(df.events)+df.pending >= 128 { // 4096 bytes of unread events
		return -ENOMEM
	}
	fb.refs += 2
	old, x, y := d.cur, d.x, d.y
	d.cur, d.flipping = fb, true
	if flags&drmFlipEvent != 0 {
		df.pending++
	}
	d.queueLocked(func() {
		err := d.d.Update(fb.id, x, y, w, h, fb.pitch)
		if err == nil && old != fb {
			if err = d.d.Scanout(d.scanout, fb.id, x, y, w, h); err == nil {
				err = d.d.Update(fb.id, x, y, w, h, fb.pitch)
			}
		}
		d.k.mu.Lock()
		defer d.k.mu.Unlock()
		if err != nil {
			fmt.Fprintf(d.k.log, "[linux] card0: flip: %v\n", err)
		}
		d.flipping = false
		d.flips++
		d.seq++
		if flags&drmFlipEvent != 0 {
			df.pending--
			if d.files[df] { // still open; a failed flip completes too, as on Linux
				var e drmEvent
				now := time.Since(bootTime)
				put32(e.b[0:], 2) // DRM_EVENT_FLIP_COMPLETE
				put32(e.b[4:], 32)
				put64(e.b[8:], user)
				put32(e.b[16:], uint32(now/time.Second))
				put32(e.b[20:], uint32(now%time.Second/time.Microsecond))
				put32(e.b[24:], d.seq)
				put32(e.b[28:], drmCrtc)
				df.events = append(df.events, e)
				d.k.fileChangedLocked(df.f)
			}
		}
		d.putFB(old)
		d.putFB(fb)
	})
	return 0
}

func (df *drmFile) dirtyFB(k *Kernel, t *Thread, b []byte) int64 {
	d := df.d
	fb := d.fbs[le32(b)]
	if fb == nil {
		return -ENOENT
	}
	flags, n, ptr := le32(b[4:]), le32(b[12:]), le64(b[16:])
	if flags > 2 || n > 256 || (n == 0) != (ptr == 0) || flags == 1 && n%2 != 0 {
		return -EINVAL
	}
	clips := make([]byte, 8*n)
	if n > 0 && k.copyInLocked(t.p, ptr, clips) != nil {
		return -EFAULT
	}
	if fb != d.cur {
		return 0 // nothing to show; the contents are taken when it is
	}
	// The union of the rectangles, inside what is visible.
	u16 := func(i int) int { return int(clips[i]) | int(clips[i+1])<<8 }
	x1, y1, x2, y2 := fb.w, fb.h, 0, 0
	if n == 0 {
		x1, y1, x2, y2 = 0, 0, fb.w, fb.h
	}
	for i := 0; i < len(clips); i += 8 {
		x1, y1, x2, y2 = min(x1, u16(i)), min(y1, u16(i+2)), max(x2, u16(i+4)), max(y2, u16(i+6))
	}
	x1, y1 = max(x1, d.x), max(y1, d.y)
	x2, y2 = min(x2, d.x+int(d.mode.h[0])), min(y2, d.y+int(d.mode.v[0]))
	if x2 <= x1 || y2 <= y1 {
		return 0
	}
	// Nothing before it in the queue: straight to the device, which takes
	// the picture a little later, as on Linux.
	if len(d.ops) == 0 && !d.busy && d.d.Post(fb.id, x1, y1, x2-x1, y2-y1, fb.pitch) {
		return 0
	}
	fb.refs++
	r := d.doLocked(func() error { return d.d.Update(fb.id, x1, y1, x2-x1, y2-y1, fb.pitch) })
	d.putFB(fb)
	return r
}
