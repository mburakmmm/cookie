package linux

import (
	"bytes"
	"errors"
	"io"
	"testing"
)

// The interface of a camera, call by call, as a program uses it.
func TestVideo(t *testing.T) {
	k := &Kernel{fs: newVFS(), procs: map[int]*Process{}, fdChange: make(chan struct{}), log: io.Discard}
	was, back := userFrame, userFrameBack
	defer func() { userFrame, userFrameBack = was, back }()
	userFrame, userFrameBack = func() uintptr { return testFrame(t) }, func(uintptr) {}
	var send func([]byte)
	starts, stops := 0, 0
	val := int32(5)
	remove := k.AddCamera(Camera{Driver: "uvcvideo", Name: "test", Bus: "usb-1", Path: []string{"x"},
		Formats: []CameraFormat{
			{FourCC: "YUYV", Name: "YUYV 4:2:2", Line: 2, Sizes: []CameraSize{{W: 640, H: 480, Bytes: 614400, Default: 333333, Intervals: []uint32{333333, 666666}}, {W: 64, H: 48, Bytes: 6144, Default: 333333, Intervals: []uint32{333333}}}},
			{FourCC: "MJPG", Name: "Motion-JPEG", Compressed: true, Sizes: []CameraSize{{W: 1280, H: 720, Bytes: 100000, Default: 333333, Intervals: []uint32{333333}}}}},
		Controls: []*CameraControl{{ID: 0x980900, Name: "Brightness", Kind: 1, Min: -10, Max: 10, Step: 2, Get: func() (int32, error) { return val, nil }, Set: func(v int32) error {
			if v == 10 {
				return errors.New("no")
			}
			val = v
			return nil
		}}},
		Start: func(f, s int, every uint32, frame func([]byte)) error { starts++; send = frame; return nil },
		Stop:  func() { stops++ }})
	k.mu.Lock()
	defer k.mu.Unlock()
	th := testVideoThread(k)
	open := func() *videoFile {
		f := &openFile{k: k, flags: oRDWR | oNonblock}
		d, e := k.openVideo(f, 0)
		if e != 0 {
			t.Fatal(e)
		}
		return d.(*videoFile)
	}
	a, b := open(), open()
	do := func(x *videoFile, cmd uint32, want int64, words map[int]uint32) []byte {
		t.Helper()
		m := make([]byte, cmd>>16&0x3fff)
		for at, v := range words {
			put32(m[at:], v)
		}
		if r := x.do(th, cmd, m, 0); r != want {
			t.Fatalf("%#x: %d, not %d", cmd, r, want)
		}
		return m
	}
	const reqbufs, qbuf, dqbuf, on, off, sfmt = 0xc0145608, 0xc058560f, 0xc0585611, 0x40045612, 0x40045613, 0xc0d05605
	m := do(a, sfmt, 0, map[int]uint32{0: 1, 8: 70, 12: 50, 16: fourCC("YUYV")})
	if le32(m[8:]) != 64 || le32(m[12:]) != 48 || le32(m[24:]) != 128 || le32(m[28:]) != 6144 {
		t.Fatal(m[:40])
	}
	do(a, on, -EINVAL, map[int]uint32{0: 1})
	if m = do(a, reqbufs, 0, map[int]uint32{0: 3, 4: 1, 8: 1}); le32(m) != 3 {
		t.Fatal(m)
	}
	do(a, sfmt, -EBUSY, map[int]uint32{0: 1})
	do(b, reqbufs, -EBUSY, map[int]uint32{0: 3, 4: 1, 8: 1})
	do(b, on, -EBUSY, map[int]uint32{0: 1})
	do(a, dqbuf, -EINVAL, map[int]uint32{4: 1, 60: 1})
	for i := range uint32(3) {
		do(a, qbuf, 0, map[int]uint32{0: i, 4: 1, 60: 1})
		do(a, qbuf, -EINVAL, map[int]uint32{0: i, 4: 1, 60: 1})
	}
	do(a, on, 0, map[int]uint32{0: 1})
	do(a, dqbuf, -EAGAIN, map[int]uint32{4: 1, 60: 1})
	if a.ready() != 0 || starts != 1 {
		t.Fatal(a.ready(), starts)
	}
	frame := func(c byte) {
		k.mu.Unlock()
		send(bytes.Repeat([]byte{c}, 6144))
		k.mu.Lock()
	}
	for c := range byte(5) { // two more than there are buffers
		frame(c + 1)
	}
	if a.ready()&epollIn == 0 {
		t.Fatal("not ready")
	}
	for i := range uint32(3) {
		m = do(a, dqbuf, 0, map[int]uint32{4: 1, 60: 1})
		got := a.v.mem.read(int64(le64(m[64:])), 6144)
		if le32(m) != i || le32(m[8:]) != 6144 || le32(m[56:]) != i || !bytes.Equal(got, bytes.Repeat([]byte{byte(i) + 1}, 6144)) {
			t.Fatal(i, m, got[:4])
		}
	}
	do(a, qbuf, 0, map[int]uint32{0: 1, 4: 1, 60: 1})
	frame(9)
	if m = do(a, dqbuf, 0, map[int]uint32{4: 1, 60: 1}); le32(m) != 1 || le32(m[56:]) != 5 {
		t.Fatal("frames lost are counted", m)
	}
	old := send
	do(a, off, 0, map[int]uint32{0: 1})
	k.mu.Unlock()
	old(make([]byte, 10)) // too late: ignored
	k.mu.Lock()
	do(a, dqbuf, -EINVAL, map[int]uint32{4: 1, 60: 1})
	do(a, 0xc008561c, 0, map[int]uint32{0: 0x980900, 4: 4})
	do(a, 0xc008561c, -EIO, map[int]uint32{0: 0x980900, 4: 99})
	if m = do(a, 0xc008561b, 0, map[int]uint32{0: 0x980900}); le32(m[4:]) != 4 {
		t.Fatal(m)
	}
	if m = do(a, 0xc0cc5615, 0, map[int]uint32{0: 1}); le32(m[12:]) != 333333 || le32(m[16:]) != 10000000 {
		t.Fatal(m[:20])
	}
	do(a, on, 0, map[int]uint32{0: 1})
	a.closeFile(k)
	do(b, reqbufs, 0, map[int]uint32{0: 100, 4: 1, 8: 1})
	k.mu.Unlock()
	remove()
	k.mu.Lock()
	if b.ready()&epollErr == 0 || b.ioctl(k, th, b.f, 0x80685600, 0) != -ENODEV {
		t.Fatal("still there")
	}
	b.closeFile(k)
	if _, e := k.openVideo(nil, 0); e != -ENODEV {
		t.Fatal(e)
	}
	for stops < starts {
		k.blockLocked(th, nil, 1e6)
	}
}

func testVideoThread(k *Kernel) *Thread { return &Thread{p: &Process{}, intr: make(chan struct{}, 1)} }
