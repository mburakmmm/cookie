package linux

import (
	"fmt"
	"math"
	"slices"
	"time"
)

// Cameras: /dev/videoN with the interface of Linux's V4L2, for capture of
// whole frames into buffers that the program maps (V4L2_MEMORY_MMAP). The
// layouts are those of 64-bit programs.
//
// A driver says what its camera can do and hands over frames; nothing is
// taken from the camera, and its light stays off, until a program that has
// it open starts the stream. One program at a time has the buffers.

// CameraSize is a size of a format.
type CameraSize struct {
	W, H      uint32
	Bytes     uint32   // of a frame at most
	Default   uint32   // time between frames, in units of 100 ns
	Intervals []uint32 // those there are
}

type CameraFormat struct {
	FourCC, Name string
	Compressed   bool
	Line         uint32 // bytes for a pixel; 0: compressed
	Sizes        []CameraSize
}

// CameraControl is a setting. Get and Set may wait.
type CameraControl struct {
	ID                      uint32 // V4L2_CID
	Name                    string
	Kind                    uint32 // V4L2_CTRL_TYPE: 1 number, 2 yes or no, 3 menu
	Min, Max, Step, Default int32
	Menu                    []string
	Get                     func() (int32, error)
	Set                     func(int32) error
}

type Camera struct {
	Driver, Name, Bus string
	Path              []string // of the device it is on, below /sys/devices
	Formats           []CameraFormat
	Controls          []*CameraControl
	// Start has the camera send frames until Stop; they may wait. frame does
	// not keep what it gets.
	Start func(format, size int, interval uint32, frame func([]byte)) error
	Stop  func()
}

const (
	videoMajor   = 81
	videoBuffers = 32
	videoMemory  = 256 << 20 // of one program

	videoCapture, videoMmap = 1, 1 // buffer type and memory
	videoCaps               = 1 | 1<<24 | 1<<26
	videoMapped             = 1 << 0
	videoQueued, videoDone  = 1 << 1, 1 << 2
	videoMono               = 0x2000 // the clock of the time in a buffer
)

type videoDev struct {
	k      *Kernel
	d      Camera
	n      int
	path   []string
	gone   bool
	owner  *videoFile
	files  map[*videoFile]bool
	format int
	size   int
	every  uint32
	on     bool
	run    int         // which stream: frames of one before are dropped
	jobs   chan func() // what waits for the camera, one after the other
	seq    uint32
	bufs   []videoBuf
	mem    *shmObj
	queue  []int // waiting for a frame
	full   []int // with one
}

type videoBuf struct {
	flags uint32
	used  uint32
	seq   uint32
	at    time.Duration
}

type videoFile struct {
	v *videoDev
	f *openFile
}

// AddCamera makes a camera known; remove takes it away.
func (k *Kernel) AddCamera(d Camera) (remove func()) {
	k.mu.Lock()
	defer k.mu.Unlock()
	v := &videoDev{k: k, d: d, files: map[*videoFile]bool{}, jobs: make(chan func(), 16)}
	v.every = d.Formats[0].Sizes[0].Default
	for v.n < len(k.videos) && k.videos[v.n] != nil {
		v.n++
	}
	if v.n == len(k.videos) {
		k.videos = append(k.videos, nil)
	}
	k.videos[v.n] = v
	if k.devTm != nil {
		k.videoNode(k.devTm.root, v)
	}
	name := fmt.Sprintf("video%d", v.n)
	v.path = append(slices.Clip(d.Path), "video4linux", name)
	k.sysAdd(&SysDevice{Path: v.path, Class: "video4linux", Attrs: map[string]string{"dev": fmt.Sprintf("%d:%d", videoMajor, v.n), "name": d.Name, "index": "0"},
		Env: []string{fmt.Sprintf("MAJOR=%d", videoMajor), fmt.Sprintf("MINOR=%d", v.n), "DEVNAME=" + name}})
	k.anyChangedLocked()
	go func() {
		for f := range v.jobs {
			f()
		}
	}()
	fmt.Fprintf(k.log, "[linux] camera: %s as %s\n", d.Name, name)
	return v.remove
}

func (k *Kernel) videoNode(root *inode, v *videoDev) {
	i := k.fs.newInode(sIFCHR|0600, 0, 0)
	i.rdev = videoMajor<<8 | uint32(v.n)
	k.fs.link(root, fmt.Sprintf("video%d", v.n), i)
}

func (v *videoDev) remove() {
	k := v.k
	k.mu.Lock()
	defer k.mu.Unlock()
	if v.gone {
		return
	}
	v.gone = true
	k.videos[v.n] = nil
	name := fmt.Sprintf("video%d", v.n)
	if k.devTm != nil && k.devTm.root.ents[name] != nil {
		k.fs.unlink(k.devTm.root, name)
	}
	k.sysRemove(v.path)
	v.stop()
	close(v.jobs)
	k.anyChangedLocked()
}

func (k *Kernel) openVideo(f *openFile, minor int) (chardev, int64) {
	if minor >= len(k.videos) || k.videos[minor] == nil {
		return nil, -ENODEV
	}
	x := &videoFile{v: k.videos[minor], f: f}
	x.v.files[x] = true
	return x, 0
}

// ask does what waits for the camera, away from the kernel's lock.
func (v *videoDev) ask(t *Thread, f func() error) int64 {
	if v.gone {
		return -ENODEV
	}
	if len(v.jobs) >= cap(v.jobs)/2 { // (the rest is for stop)
		return -EBUSY
	}
	done, err := make(chan struct{}), error(nil)
	v.jobs <- func() { err = f(); close(done) }
	if woken, _ := v.k.blockLocked(t, done, -1); !woken {
		return -EINTR
	}
	if err != nil {
		fmt.Fprintf(v.k.log, "[linux] video%d: %v\n", v.n, err)
		return -EIO
	}
	return 0
}

// stop ends the stream; the buffers are the program's again.
func (v *videoDev) stop() {
	if v.on {
		v.on = false
		v.run++
		v.jobs <- v.d.Stop
	}
	v.queue, v.full = nil, nil
	for i := range v.bufs {
		v.bufs[i].flags &= videoMapped
	}
}

func (v *videoDev) free() {
	if v.mem != nil { // (a mapping keeps the frames)
		v.mem.release()
	}
	v.mem, v.bufs = nil, nil
}

// frame puts what the camera sent into the next buffer. Without one it is lost.
func (v *videoDev) frame(run int, b []byte) {
	v.k.mu.Lock()
	defer v.k.mu.Unlock()
	if !v.on || v.run != run {
		return
	}
	seq := v.seq
	v.seq++
	if len(v.queue) == 0 {
		return
	}
	n := v.queue[0]
	b = b[:min(len(b), int(v.shape().Bytes))]
	if v.mem.write(int64(n)*int64(v.stride()), b) != 0 {
		return
	}
	v.queue = v.queue[1:]
	x := &v.bufs[n]
	x.flags = x.flags&^videoQueued | videoDone
	x.used, x.seq, x.at = uint32(len(b)), seq, time.Since(bootTime)
	v.full = append(v.full, n)
	if v.owner != nil {
		v.k.fileChangedLocked(v.owner.f)
	}
}

func (v *videoDev) shape() *CameraSize { return &v.d.Formats[v.format].Sizes[v.size] }

func (v *videoDev) stride() uint64 {
	return (uint64(v.shape().Bytes) + pageSize - 1) &^ (pageSize - 1)
}

func (x *videoFile) closeFile(k *Kernel) {
	v := x.v
	delete(v.files, x)
	if v.owner == x {
		if !v.gone {
			v.stop()
		}
		v.free()
		v.owner = nil
	}
}

func (x *videoFile) seekable() bool { return false }
func (x *videoFile) read(k *Kernel, t *Thread, f *openFile, buf, n uint64) int64 {
	return -EINVAL
}
func (x *videoFile) write(k *Kernel, t *Thread, f *openFile, buf, n uint64) int64 {
	return -EINVAL
}

func (x *videoFile) ready() uint32 {
	v := x.v
	switch {
	case v.gone:
		return epollErr | 0x10 // and EPOLLHUP
	case v.owner != x || !v.on || len(v.queue)+len(v.full) == 0:
		return epollErr
	case len(v.full) > 0:
		return epollIn | 0x40
	}
	return 0
}

func (x *videoFile) mapFor(off, n uint64) (*shmObj, uint64, int64) {
	v := x.v
	if v.mem == nil || v.owner != x || off%v.stride() != 0 || off/v.stride() >= uint64(len(v.bufs)) || n > v.stride() {
		return nil, 0, -EINVAL
	}
	v.bufs[off/v.stride()].flags |= videoMapped
	return v.mem, off, 0
}

func fourCC(s string) uint32 { return le32([]byte(s)) }

// near is the format, size and time between frames closest to what is wanted.
func (v *videoDev) near(b []byte) (format, size int) {
	want := le32(b[16:])
	format = max(slices.IndexFunc(v.d.Formats, func(f CameraFormat) bool { return fourCC(f.FourCC) == want }), 0)
	w, h, best := int64(le32(b[8:])), int64(le32(b[12:])), int64(math.MaxInt64)
	for i, s := range v.d.Formats[format].Sizes { // as uvcvideo: the least area that is not in both
		both := min(w, int64(s.W)) * min(h, int64(s.H))
		if d := w*h + int64(s.W)*int64(s.H) - 2*both; d < best {
			size, best = i, d
		}
	}
	return
}

func (v *videoDev) putFormat(b []byte, format, size int) {
	f := &v.d.Formats[format]
	s := &f.Sizes[size]
	clear(b[8:])
	put32(b[8:], s.W)
	put32(b[12:], s.H)
	put32(b[16:], fourCC(f.FourCC))
	put32(b[20:], 1) // progressive
	put32(b[24:], f.Line*s.W)
	put32(b[28:], s.Bytes)
	put32(b[32:], 8) // sRGB
	put32(b[36:], 0xfeedcafe)
}

func (v *videoDev) putBuf(b []byte, n int) {
	x := &v.bufs[n]
	clear(b)
	put32(b, uint32(n))
	put32(b[4:], videoCapture)
	put32(b[8:], x.used)
	put32(b[12:], x.flags|videoMono)
	if x.flags&videoDone != 0 {
		put32(b[16:], 1)
		put64(b[24:], uint64(x.at/time.Second))
		put64(b[32:], uint64(x.at%time.Second/time.Microsecond))
		put32(b[56:], x.seq)
	}
	put32(b[60:], videoMmap)
	put64(b[64:], uint64(n)*v.stride())
	put32(b[72:], v.shape().Bytes)
}

func (v *videoDev) control(id uint32) *CameraControl {
	for _, c := range v.d.Controls {
		if c.ID == id {
			return c
		}
	}
	return nil
}

func (v *videoDev) set(t *Thread, c *CameraControl, val int32) int64 {
	if c.Kind == 3 && (val < c.Min || val > c.Max) {
		return -ERANGE
	}
	step := max(int64(c.Step), 1)
	n := min(max(int64(val), int64(c.Min)), int64(c.Max))
	n = min(int64(c.Min)+(n-int64(c.Min)+step/2)/step*step, int64(c.Max))
	return v.ask(t, func() error { return c.Set(int32(n)) })
}

func (v *videoDev) get(t *Thread, c *CameraControl) (val int32, r int64) {
	r = v.ask(t, func() (err error) { val, err = c.Get(); return })
	return
}

func (x *videoFile) ioctl(k *Kernel, t *Thread, f *openFile, cmd uint32, arg uint64) int64 {
	v := x.v
	if cmd>>8&0xff != 'V' {
		return -ENOTTY
	}
	if v.gone {
		return -ENODEV
	}
	b := make([]byte, cmd>>16&0x3fff)
	if cmd>>30&1 != 0 && k.copyInLocked(t.p, arg, b) != nil {
		return -EFAULT
	}
	r := x.do(t, cmd, b, arg)
	if r == 0 && cmd>>31 != 0 && k.copyOutLocked(t.p, arg, b) != nil {
		return -EFAULT
	}
	return r
}

// do is an ioctl whose structure is in b, as it is to be given back.
func (x *videoFile) do(t *Thread, cmd uint32, b []byte, arg uint64) int64 {
	v, k := x.v, x.v.k
	free := func() int64 { // whether this program may change how the camera is set
		if v.owner != nil && v.owner != x || v.on || len(v.bufs) > 0 {
			return -EBUSY
		}
		return 0
	}
	capture := func() bool { return le32(b) == videoCapture }
	size := func(cc, w, h uint32) *CameraSize {
		for _, f := range v.d.Formats {
			for i, s := range f.Sizes {
				if fourCC(f.FourCC) == cc && s.W == w && s.H == h {
					return &f.Sizes[i]
				}
			}
		}
		return nil
	}
	fraction := func(b []byte, every uint32) { // of a second, in lowest terms
		n, d := every, uint32(10000000)
		for a, c := n, d; ; a, c = c, a%c {
			if c == 0 {
				put32(b, n/a)
				put32(b[4:], d/a)
				return
			}
		}
	}
	switch cmd {
	case 0x80685600: // QUERYCAP
		putString(b[:16], v.d.Driver)
		putString(b[16:48], v.d.Name)
		putString(b[48:80], v.d.Bus)
		put32(b[80:], 6<<16|12<<8)
		put32(b[84:], videoCaps|1<<31)
		put32(b[88:], videoCaps)
	case 0xc0405602: // ENUM_FMT
		n := le32(b)
		if le32(b[4:]) != videoCapture || n >= uint32(len(v.d.Formats)) {
			return -EINVAL
		}
		clear(b[8:])
		if v.d.Formats[n].Compressed {
			put32(b[8:], 1)
		}
		putString(b[12:44], v.d.Formats[n].Name)
		put32(b[44:], fourCC(v.d.Formats[n].FourCC))
	case 0xc0d05604: // G_FMT
		if !capture() {
			return -EINVAL
		}
		v.putFormat(b, v.format, v.size)
	case 0xc0d05605, 0xc0d05640: // S_FMT, TRY_FMT
		if !capture() {
			return -EINVAL
		}
		format, n := v.near(b)
		if cmd == 0xc0d05605 {
			if e := free(); e != 0 {
				return e
			}
			v.format, v.size = format, n
			v.every = v.shape().Default
		}
		v.putFormat(b, format, n)
	case 0xc02c564a: // ENUM_FRAMESIZES
		i := slices.IndexFunc(v.d.Formats, func(f CameraFormat) bool { return fourCC(f.FourCC) == le32(b[4:]) })
		if i < 0 || le32(b) >= uint32(len(v.d.Formats[i].Sizes)) {
			return -EINVAL
		}
		s := v.d.Formats[i].Sizes[le32(b)]
		clear(b[8:])
		put32(b[8:], 1)
		put32(b[12:], s.W)
		put32(b[16:], s.H)
	case 0xc034564b: // ENUM_FRAMEINTERVALS
		s := size(le32(b[4:]), le32(b[8:]), le32(b[12:]))
		if s == nil || le32(b) >= uint32(len(s.Intervals)) {
			return -EINVAL
		}
		clear(b[16:])
		put32(b[16:], 1)
		fraction(b[20:], s.Intervals[le32(b)])
	case 0xc0cc5615, 0xc0cc5616: // G_PARM, S_PARM
		if !capture() {
			return -EINVAL
		}
		if cmd == 0xc0cc5616 {
			if v.on || v.owner != nil && v.owner != x {
				return -EBUSY
			}
			want := int64(v.shape().Default)
			if n, d := int64(le32(b[12:])), int64(le32(b[16:])); n != 0 && d != 0 {
				want = n * 10000000 / d
			}
			best := int64(math.MaxInt64)
			for _, i := range v.shape().Intervals {
				if d := max(want-int64(i), int64(i)-want); d < best {
					v.every, best = i, d
				}
			}
		}
		clear(b[4:])
		put32(b[4:], 0x1000) // the time can be chosen
		fraction(b[12:], v.every)
	case 0xc0145608: // REQBUFS
		n := le32(b)
		if le32(b[4:]) != videoCapture || le32(b[8:]) != videoMmap {
			return -EINVAL
		}
		if v.owner != nil && v.owner != x {
			return -EBUSY
		}
		if v.on || v.mem != nil && v.mem.refs > 1 {
			return -EBUSY
		}
		v.stop()
		v.free()
		v.owner = nil
		n = min(n, videoBuffers, uint32(videoMemory/v.stride()))
		if n > 0 {
			o := newShm(uint64(n) * v.stride())
			o.refs = 1
			for pg := int64(0); pg < int64(o.size/pageSize); pg++ {
				if pa, _ := o.frame(pg); pa == 0 {
					o.release()
					return -ENOMEM
				}
			}
			v.mem, v.bufs, v.owner = o, make([]videoBuf, n), x
		}
		put32(b, n)
		put32(b[12:], 1) // MMAP is what there is
		put32(b[16:], 0)
	case 0xc0585609: // QUERYBUF
		if le32(b[4:]) != videoCapture || le32(b) >= uint32(len(v.bufs)) {
			return -EINVAL
		}
		v.putBuf(b, int(le32(b)))
	case 0xc058560f: // QBUF
		n := le32(b)
		if v.owner != nil && v.owner != x {
			return -EBUSY
		}
		if le32(b[4:]) != videoCapture || le32(b[60:]) != videoMmap || n >= uint32(len(v.bufs)) || v.bufs[n].flags&(videoQueued|videoDone) != 0 {
			return -EINVAL
		}
		v.bufs[n].flags |= videoQueued
		v.queue = append(v.queue, int(n))
		v.putBuf(b, int(n))
	case 0xc0585611: // DQBUF
		if le32(b[4:]) != videoCapture {
			return -EINVAL
		}
		if v.owner != nil && v.owner != x {
			return -EBUSY
		}
		for len(v.full) == 0 {
			if v.gone {
				return -ENODEV
			}
			if !v.on || v.owner != x {
				return -EINVAL
			}
			if x.f.flags&oNonblock != 0 {
				return -EAGAIN
			}
			if woken, _ := k.blockLocked(t, k.fdChange, -1); !woken {
				return k.restartOrEINTR(t, true)
			}
		}
		n := v.full[0]
		v.full = v.full[1:]
		v.putBuf(b, n)
		put32(b[12:], le32(b[12:])&^videoDone)
		v.bufs[n].flags &= videoMapped
	case 0x40045612: // STREAMON
		if !capture() {
			return -EINVAL
		}
		if v.owner != nil && v.owner != x {
			return -EBUSY
		}
		if len(v.bufs) == 0 {
			return -EINVAL
		}
		if v.on {
			return 0
		}
		v.on, v.seq = true, 0
		v.run++
		run, format, n, every := v.run, v.format, v.size, v.every
		r := v.ask(t, func() error { return v.d.Start(format, n, every, func(b []byte) { v.frame(run, b) }) })
		if r != 0 && v.run == run && !v.gone { // (after an error too: it may have begun)
			v.stop()
		}
		return r
	case 0x40045613: // STREAMOFF
		if !capture() {
			return -EINVAL
		}
		if v.owner != nil && v.owner != x {
			return -EBUSY
		}
		v.stop()
		k.anyChangedLocked()
	case 0xc050561a: // ENUMINPUT
		if le32(b) != 0 {
			return -EINVAL
		}
		clear(b)
		putString(b[4:36], "Camera 1")
		put32(b[36:], 2)
	case 0x80045626, 0x80045643: // G_INPUT, G_PRIORITY
		put32(b, map[uint32]uint32{0x80045643: 2}[cmd])
	case 0xc0045627: // S_INPUT
		if le32(b) != 0 {
			return -EINVAL
		}
	case 0xc0445624: // QUERYCTRL
		id := le32(b)
		var c *CameraControl
		if id>>31 != 0 { // the next one
			for _, o := range v.d.Controls {
				if o.ID > id&0xfffffff && (c == nil || o.ID < c.ID) {
					c = o
				}
			}
		} else {
			c = v.control(id)
		}
		if c == nil {
			return -EINVAL
		}
		clear(b)
		put32(b, c.ID)
		put32(b[4:], c.Kind)
		putString(b[8:40], c.Name)
		for i, n := range []int32{c.Min, c.Max, c.Step, c.Default} {
			put32(b[40+4*i:], uint32(n))
		}
	case 0xc02c5625: // QUERYMENU
		c, n := v.control(le32(b)), le32(b[4:])
		if c == nil || c.Kind != 3 || n >= uint32(len(c.Menu)) {
			return -EINVAL
		}
		clear(b[8:])
		putString(b[8:40], c.Menu[n])
	case 0xc008561b, 0xc008561c: // G_CTRL, S_CTRL
		c := v.control(le32(b))
		if c == nil {
			return -EINVAL
		}
		if cmd == 0xc008561c {
			return v.set(t, c, int32(le32(b[4:])))
		}
		n, r := v.get(t, c)
		put32(b[4:], uint32(n))
		return r
	case 0xc0205647, 0xc0205648, 0xc0205649: // G_EXT_CTRLS, S_EXT_CTRLS, TRY_EXT_CTRLS
		return x.controls(t, cmd, b, arg)
	default:
		return -ENOTTY
	}
	return 0
}

// controls is several of them at once. error_idx says at which it failed.
func (x *videoFile) controls(t *Thread, cmd uint32, b []byte, arg uint64) (r int64) {
	v, k := x.v, x.v.k
	which, n, at := le32(b), le32(b[4:]), le64(b[24:])
	if n > 1024 {
		return -EINVAL
	}
	if which == 0x0f000000 && cmd != 0xc0205647 { // the defaults can only be read
		return -EINVAL
	}
	l := make([]byte, 20*n)
	if k.copyInLocked(t.p, at, l) != nil {
		return -EFAULT
	}
	bad := func(i int, r int64) int64 {
		put32(b[8:], uint32(i))
		if k.copyOutLocked(t.p, arg, b) != nil {
			return -EFAULT
		}
		return r
	}
	for i := 0; i < len(l); i += 20 { // first whether they are there
		if c := v.control(le32(l[i:])); c == nil || which != 0 && which != 0x0f000000 && c.ID&0xfff0000 != which {
			return bad(int(n), -EINVAL)
		}
	}
	for i := 0; i < len(l); i += 20 {
		c, val := v.control(le32(l[i:])), int32(0)
		switch {
		case which == 0x0f000000:
			val = c.Default
		case cmd == 0xc0205647:
			val, r = v.get(t, c)
		case cmd == 0xc0205648:
			val = int32(le32(l[i+12:]))
			r = v.set(t, c, val)
		default:
			if val = int32(le32(l[i+12:])); val < c.Min || val > c.Max {
				r = -ERANGE
			}
		}
		if r != 0 {
			return bad(i/20, r)
		}
		put64(l[i+12:], uint64(uint32(val)))
	}
	if k.copyOutLocked(t.p, at, l) != nil {
		return -EFAULT
	}
	put32(b[8:], n)
	return 0
}
