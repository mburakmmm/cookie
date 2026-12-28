// Command abi checks the kernel's display (DRM/KMS) and input (evdev)
// interfaces with raw system calls. It is the init of a small system and
// prints the same lines on Cookie and on Linux 6.12; a host script sends
// the key presses and pointer moves (scripts/m10abi.sh).
package main

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

var le = binary.LittleEndian

func ioc(fd int, cmd uintptr, b []byte) string {
	_, e := iocN(fd, cmd, b)
	return e
}

func iocN(fd int, cmd uintptr, b []byte) (int, string) {
	var p unsafe.Pointer
	if len(b) > 0 {
		p = unsafe.Pointer(&b[0])
	}
	n, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), cmd, uintptr(p))
	if e != 0 {
		return -1, name(e)
	}
	return int(n), "ok"
}

func name(err error) string {
	var e syscall.Errno
	if err == nil {
		return "ok"
	}
	if errors.As(err, &e) {
		for n, s := range map[syscall.Errno]string{syscall.EINVAL: "EINVAL", syscall.EACCES: "EACCES", syscall.ENOENT: "ENOENT", syscall.EBUSY: "EBUSY", syscall.ENOTTY: "ENOTTY",
			syscall.EOPNOTSUPP: "EOPNOTSUPP", syscall.ENOSPC: "ENOSPC", syscall.ENXIO: "ENXIO", syscall.EAGAIN: "EAGAIN", syscall.ENODEV: "ENODEV", syscall.EFAULT: "EFAULT", syscall.ENOSYS: "ENOSYS", syscall.EPERM: "EPERM"} {
			if n == e {
				return s
			}
		}
	}
	return err.Error()
}

func drm(nr, size, dir uintptr) uintptr { return dir<<30 | size<<16 | 'd'<<8 | nr }
func rw(nr, size uintptr) uintptr       { return drm(nr, size, 3) }

func words(b []byte) (s []uint32) {
	for i := 0; i+4 <= len(b); i += 4 {
		s = append(s, le.Uint32(b[i:]))
	}
	return
}

func ptr(b []byte) uint64 { return uint64(uintptr(unsafe.Pointer(&b[0]))) }

func open(p string, fl int) int {
	fd, err := syscall.Open(p, fl, 0)
	if err != nil {
		fmt.Println("open", p, name(err))
		return -1
	}
	return fd
}

func display() {
	fd := open("/dev/dri/card0", syscall.O_RDWR|syscall.O_CLOEXEC)
	if fd < 0 {
		return
	}
	var st syscall.Stat_t
	syscall.Fstat(fd, &st)
	fmt.Printf("card0 mode=%o rdev=%x\n", st.Mode, st.Rdev)
	v := make([]byte, 64)
	nm := make([]byte, 32)
	le.PutUint64(v[16:], 32)
	le.PutUint64(v[24:], ptr(nm))
	fmt.Println("version", ioc(fd, rw(0, 64), v), string(nm[:le.Uint64(v[16:])]))
	for _, c := range []uint64{1, 3, 4, 6, 8, 9, 0x12, 0x15, 0x99} {
		b := make([]byte, 16)
		le.PutUint64(b, c)
		r := ioc(fd, rw(0x0c, 16), b)
		fmt.Println("cap", c, r, le.Uint64(b[8:]))
	}
	fmt.Println("unknown type", ioc(fd, 0xc0104599, make([]byte, 16)))
	fmt.Println("unknown nr", ioc(fd, rw(0xf0, 16), make([]byte, 16)))
	fmt.Println("version efault", ioc(fd, rw(0, 64), nil))

	res := make([]byte, 64)
	fmt.Println("resources", ioc(fd, rw(0xa0, 64), res), words(res[32:]))
	crtc, conn, enc := make([]byte, 4), make([]byte, 4), make([]byte, 4)
	le.PutUint64(res[8:], ptr(crtc))
	le.PutUint64(res[16:], ptr(conn))
	le.PutUint64(res[24:], ptr(enc))
	fmt.Println("resources 2", ioc(fd, rw(0xa0, 64), res), words(res[32:48]))
	ci, co, en := le.Uint32(crtc), le.Uint32(conn), le.Uint32(enc)

	c := make([]byte, 80)
	le.PutUint32(c[48:], co)
	fmt.Println("connector", ioc(fd, rw(0xa7, 80), c), "encoders", le.Uint32(c[40:]), "modes>0", le.Uint32(c[32:]) > 0, "type", le.Uint32(c[52:]), le.Uint32(c[56:]), "status", le.Uint32(c[60:]))
	nmodes := int(le.Uint32(c[32:]))
	modes, encs := make([]byte, 68*nmodes), make([]byte, 4)
	c = make([]byte, 80)
	le.PutUint32(c[48:], co)
	le.PutUint32(c[32:], uint32(nmodes))
	le.PutUint32(c[40:], 1)
	le.PutUint64(c[0:], ptr(encs))
	le.PutUint64(c[8:], ptr(modes))
	fmt.Println("connector 2", ioc(fd, rw(0xa7, 80), c), "encoder is the resource's", le.Uint32(encs) == en)
	mode := []byte(nil)
	for i := 0; i < nmodes; i++ {
		m := modes[68*i:][:68]
		if le.Uint32(m[32:])&8 != 0 && mode == nil {
			mode = m
		}
	}
	w, h := int(le.Uint16(mode[4:])), int(le.Uint16(mode[14:]))
	fmt.Println("preferred", w, h, strings.TrimRight(string(mode[36:]), "\x00"))
	bad := make([]byte, 80)
	le.PutUint32(bad[48:], 9999)
	fmt.Println("connector unknown", ioc(fd, rw(0xa7, 80), bad))
	e := make([]byte, 20)
	le.PutUint32(e, en)
	fmt.Println("encoder", ioc(fd, rw(0xa6, 20), e), "type", le.Uint32(e[4:]), "possible", le.Uint32(e[12:]))

	dumb := func(w, h, bpp int) (r string, handle, pitch uint32, size uint64) {
		b := make([]byte, 32)
		le.PutUint32(b, uint32(h))
		le.PutUint32(b[4:], uint32(w))
		le.PutUint32(b[8:], uint32(bpp))
		r = ioc(fd, rw(0xb2, 32), b)
		return r, le.Uint32(b[16:]), le.Uint32(b[20:]), le.Uint64(b[24:])
	}
	r, _, _, _ := dumb(100, 100, 16)
	fmt.Println("dumb 16 bpp", r)
	r, _, _, _ = dumb(0, 100, 32)
	fmt.Println("dumb 0 wide", r)
	var fbs [2]uint32
	var maps [2][]byte
	var handles [2]uint32
	addfb := func(w, h, pitch, bpp, depth, handle uint32) (string, uint32) {
		b := make([]byte, 28)
		for i, v := range []uint32{0, w, h, pitch, bpp, depth, handle} {
			le.PutUint32(b[4*i:], v)
		}
		r := ioc(fd, rw(0xae, 28), b)
		return r, le.Uint32(b)
	}
	for i := range fbs {
		r, hd, pitch, size := dumb(w, h, 32)
		m := make([]byte, 16)
		le.PutUint32(m, hd)
		mr := ioc(fd, rw(0xb3, 16), m)
		mem, err := syscall.Mmap(fd, int64(le.Uint64(m[8:])), int(size), syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
		fmt.Println("dumb", r, "pitch", pitch, "size", size, "map", mr, name(err))
		maps[i], handles[i] = mem, hd
		if i == 0 {
			_, err = syscall.Mmap(fd, int64(le.Uint64(m[8:])), int(size), syscall.PROT_READ, syscall.MAP_PRIVATE)
			fmt.Println("map private", name(err))
			_, err = syscall.Mmap(fd, int64(le.Uint64(m[8:])), int(size)+4096, syscall.PROT_READ, syscall.MAP_SHARED)
			fmt.Println("map too long", name(err))
			_, err = syscall.Mmap(fd, 0, 4096, syscall.PROT_READ, syscall.MAP_SHARED)
			fmt.Println("map offset 0", name(err))
			for _, a := range [][6]uint32{{uint32(w), uint32(h), pitch, 32, 24, 999}, {uint32(w), uint32(h), pitch - 4, 32, 24, hd}, {0, uint32(h), pitch, 32, 24, hd}} {
				r, _ = addfb(a[0], a[1], a[2], a[3], a[4], a[5])
				fmt.Println("addfb bad", r)
			}
		}
		r, fbs[i] = addfb(uint32(w), uint32(h), pitch, 32, 24, hd)
		fmt.Println("addfb", r)
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			le.PutUint32(maps[0][4*(y*w+x):], uint32(x*255/w)<<16|uint32(y*255/h)<<8|0x40)
			le.PutUint32(maps[1][4*(y*w+x):], 0x203040)
		}
	}
	flip := func(fb uint32, flags uint32, user uint64) string {
		b := make([]byte, 24)
		le.PutUint32(b, ci)
		le.PutUint32(b[4:], fb)
		le.PutUint32(b[8:], flags)
		le.PutUint64(b[16:], user)
		return ioc(fd, rw(0xb0, 24), b)
	}
	set := func(fd int, fb, x, y uint32, mode []byte, conns ...uint32) string {
		b := make([]byte, 104)
		cs := make([]byte, 4*len(conns)+4)
		for i, v := range conns {
			le.PutUint32(cs[4*i:], v)
		}
		le.PutUint64(b, ptr(cs))
		le.PutUint32(b[8:], uint32(len(conns)))
		le.PutUint32(b[12:], ci)
		le.PutUint32(b[16:], fb)
		le.PutUint32(b[20:], x)
		le.PutUint32(b[24:], y)
		if mode != nil {
			le.PutUint32(b[32:], 1)
			copy(b[36:], mode)
		}
		return ioc(fd, rw(0xa2, 104), b)
	}
	fmt.Println("setcrtc no fb", set(fd, 9999, 0, 0, mode, co))
	fmt.Println("setcrtc beyond", set(fd, fbs[0], 1, 0, mode, co))
	fmt.Println("setcrtc no connector", set(fd, fbs[0], 0, 0, mode))
	fmt.Println("setcrtc bad connector", set(fd, fbs[0], 0, 0, mode, 9999))
	fmt.Println("setcrtc", set(fd, fbs[0], 0, 0, mode, co))
	g := make([]byte, 104)
	le.PutUint32(g[12:], ci)
	fmt.Println("getcrtc", ioc(fd, rw(0xa1, 104), g), le.Uint32(g[16:]) == fbs[0], le.Uint32(g[32:]), le.Uint16(g[40:]), le.Uint16(g[50:]))
	fmt.Println("SCREEN gradient")
	time.Sleep(1500 * time.Millisecond)

	fmt.Println("flip bad flags", flip(fbs[1], 0x40, 0), "bad fb", flip(9999, 1, 0))
	fmt.Println("flip", flip(fbs[1], 1, 0x1122334455667788))
	ev := make([]byte, 1024)
	n, err := syscall.Read(fd, ev)
	fmt.Println("event", n, name(err), le.Uint32(ev), le.Uint32(ev[4:]), fmt.Sprintf("%x", le.Uint64(ev[8:])), le.Uint32(ev[28:]) == ci)
	var tp syscall.Timespec
	syscall.Syscall(syscall.SYS_CLOCK_GETTIME, 1, uintptr(unsafe.Pointer(&tp)), 0)
	d := tp.Nano()/1000 - int64(le.Uint32(ev[16:]))*1e6 - int64(le.Uint32(ev[20:]))
	fmt.Println("event clock is monotonic", d >= -1000 && d < 2e6)
	syscall.SetNonblock(fd, true)
	_, err = syscall.Read(fd, ev)
	fmt.Println("no event", name(err))
	fmt.Println("SCREEN plain")
	time.Sleep(1500 * time.Millisecond)

	dirty := func(fb uint32, clips ...uint16) string {
		b := make([]byte, 24)
		cb := make([]byte, 2*len(clips)+8)
		for i, v := range clips {
			le.PutUint16(cb[2*i:], v)
		}
		le.PutUint32(b, fb)
		if len(clips) > 0 {
			le.PutUint32(b[12:], uint32(len(clips)/4))
			le.PutUint64(b[16:], ptr(cb))
		}
		return ioc(fd, rw(0xb1, 24), b)
	}
	for y := 100; y < 200; y++ {
		for x := 100; x < 300; x++ {
			le.PutUint32(maps[1][4*(y*w+x):], 0xffcc00)
		}
	}
	fmt.Println("dirty", dirty(fbs[1], 100, 100, 300, 200), "whole", dirty(fbs[1]), "bad", dirty(9999))
	fmt.Println("SCREEN box")
	time.Sleep(1500 * time.Millisecond)

	// A second client: no master, no way to change the screen.
	fd2 := open("/dev/dri/card0", syscall.O_RDWR|syscall.O_CLOEXEC)
	fmt.Println("second setcrtc", set(fd2, fbs[0], 0, 0, mode, co), "set master", ioc(fd2, drm(0x1e, 0, 0), nil), "drop", ioc(fd2, drm(0x1f, 0, 0), nil))
	b := make([]byte, 4)
	le.PutUint32(b, fbs[0])
	fmt.Println("second rmfb", ioc(fd2, rw(0xaf, 4), b))
	fmt.Println("drop master", ioc(fd, drm(0x1f, 0, 0), nil), "again", ioc(fd, drm(0x1f, 0, 0), nil), "setcrtc", set(fd, fbs[0], 0, 0, mode, co))
	fmt.Println("second becomes master", ioc(fd2, drm(0x1e, 0, 0), nil), "first", ioc(fd, drm(0x1e, 0, 0), nil))
	syscall.Close(fd2)
	fmt.Println("first again", ioc(fd, drm(0x1e, 0, 0), nil))

	le.PutUint32(b, handles[0])
	fmt.Println("destroy dumb", ioc(fd, rw(0xb4, 4), b), "again", ioc(fd, rw(0xb4, 4), b))
	maps[0][0] = 7 // the mapping and the framebuffer keep the memory
	fmt.Println("flip to it", flip(fbs[0], 0, 0))
	time.Sleep(200 * time.Millisecond)
	le.PutUint32(b, fbs[0])
	fmt.Println("rmfb shown", ioc(fd, rw(0xaf, 4), b), "again", ioc(fd, rw(0xaf, 4), b))
	le.PutUint32(g[12:], ci)
	fmt.Println("getcrtc off", ioc(fd, rw(0xa1, 104), g), le.Uint32(g[16:]), le.Uint32(g[32:]))
	fmt.Println("flip while off", flip(fbs[1], 0, 0))
	fmt.Println("setcrtc on", set(fd, fbs[1], 0, 0, mode, co), "off", set(fd, 0, 0, 0, nil))
	fmt.Println("unmap", name(syscall.Munmap(maps[0])), name(syscall.Munmap(maps[1])), "close", name(syscall.Close(fd)))
	// Many buffers come and go: nothing stays behind.
	free := memFree()
	for i := 0; i < 60; i++ {
		fd = open("/dev/dri/card0", syscall.O_RDWR|syscall.O_CLOEXEC)
		_, hd, pitch, _ := dumb(1280, 800, 32)
		addfb(1280, 800, pitch, 32, 24, hd)
		syscall.Close(fd)
	}
	time.Sleep(300 * time.Millisecond)
	fmt.Println("60 buffers of 4 MB leave memory as it was", free-memFree() < 40<<10)
}

func memFree() int {
	b, _ := os.ReadFile("/proc/meminfo")
	for _, l := range strings.Split(string(b), "\n") {
		var n int
		if _, err := fmt.Sscanf(l, "MemFree: %d kB", &n); err == nil {
			return n
		}
	}
	return 0
}

func ev(nr, size, dir uintptr) uintptr { return dir<<30 | size<<16 | 'E'<<8 | nr }

type event struct {
	at        int64
	typ, code uint16
	val       int32
}

func input() {
	es, _ := os.ReadDir("/dev/input")
	var fds []int
	var names []string
	for _, e := range es {
		if !strings.HasPrefix(e.Name(), "event") {
			continue
		}
		fd, err := syscall.Open("/dev/input/"+e.Name(), syscall.O_RDWR|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
		if err != nil {
			fmt.Println(e.Name(), name(err))
			continue
		}
		b := make([]byte, 256)
		n, r := iocN(fd, ev(6, 256, 2), b)
		s := "?"
		if n > 0 {
			s = string(b[:n-1])
		}
		if !strings.Contains(s, "QEMU") {
			syscall.Close(fd) // (Linux's gpio-keys)
			continue
		}
		var st syscall.Stat_t
		syscall.Fstat(fd, &st)
		fds, names = append(fds, fd), append(names, s)
		fmt.Printf("%q name=%s mode=%o major=%d\n", s, r, st.Mode, st.Rdev>>8)
	}
	idx := make([]int, len(fds))
	for i := range idx {
		idx[i] = i
	}
	sort.Slice(idx, func(a, b int) bool { return names[idx[a]] < names[idx[b]] })
	for _, i := range idx {
		fd := fds[i]
		fmt.Println("--", names[i])
		b := make([]byte, 256)
		fmt.Print("version ", ioc(fd, 0x80044501, b), " ", le.Uint32(b))
		fmt.Println(" id", ioc(fd, 0x80084502, b), fmt.Sprintf("%x", b[:8]))
		for _, q := range []struct {
			n    string
			nr   uintptr
			size uintptr
		}{{"short name", 6, 5}, {"uniq", 8, 64}, {"prop", 9, 64}, {"types", 0x20, 64}, {"keys", 0x21, 256}, {"rel", 0x22, 64}, {"abs", 0x23, 64}, {"msc", 0x24, 64}, {"led", 0x31, 64}, {"rep", 0x34, 64}, {"key state", 0x18, 256}, {"led state", 0x19, 8}, {"abs x", 0x40, 24}, {"abs y", 0x41, 24}, {"short", 0x21, 3}} {
			clear(b)
			n, r := iocN(fd, ev(q.nr, q.size, 2), b)
			fmt.Printf("%s %s %d %x\n", q.n, r, n, strings.TrimRight(string(b), "\x00"))
		}
		clear(b)
		fmt.Println("repeat", ioc(fd, 0x80084503, b), words(b[:8]), "bad ioctl", ioc(fd, 0x80044555, b), "tty", ioc(fd, 0x5401, b))
	}
	read := func(fd int, wait time.Duration) (out []event) {
		b := make([]byte, 24*64)
		for end := time.Now().Add(wait); time.Now().Before(end); {
			n, err := syscall.Read(fd, b)
			if err != nil {
				time.Sleep(5 * time.Millisecond)
				continue
			}
			for o := 0; o < n; o += 24 {
				out = append(out, event{int64(le.Uint64(b[o:]))*1e6 + int64(le.Uint64(b[o+8:])), le.Uint16(b[o+16:]), le.Uint16(b[o+18:]), int32(le.Uint32(b[o+20:]))})
			}
		}
		return
	}
	for _, i := range idx {
		fd := fds[i]
		fmt.Println("==", names[i])
		b := make([]byte, 4)
		le.PutUint32(b, 1)
		fmt.Println("clock monotonic", ioc(fd, 0x400445a0, b))
		le.PutUint32(b, 5)
		fmt.Println("clock bad", ioc(fd, 0x400445a0, b))
		_, err := syscall.Read(fd, make([]byte, 10))
		_, err2 := syscall.Read(fd, make([]byte, 24))
		fmt.Println("short read", name(err), "empty", name(err2))
		fd2, _ := syscall.Open(fmt.Sprintf("/proc/self/fd/%d", fd), syscall.O_RDWR|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
		fmt.Println("INPUT", names[i])
		var held []event
		evs := read(fd, 2500*time.Millisecond)
		reps := 0
		for _, e := range evs {
			if e.typ == 1 && e.val == 2 { // timing decides how many
				reps++
			} else {
				held = append(held, e)
			}
		}
		for _, e := range held {
			if e.typ == 0 && e.val == 1 {
				continue // the reports of the repeats
			}
			fmt.Println("event", e.typ, e.code, e.val)
		}
		slots(fd)
		fmt.Println("repeated", reps > 5, "same for a second reader", len(read(fd2, 20*time.Millisecond)) == len(evs))
		_, _, e1 := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd2), 0x40044590, 1)
		_, _, e2 := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), 0x40044590, 1)
		_, _, e3 := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), 0x40044590, 0)
		fmt.Println("grab", e1 == 0, "second", e2 == syscall.EBUSY, "not mine", e3 == syscall.EINVAL)
		fmt.Println("GRABBED", names[i])
		got2 := make(chan int)
		go func() { got2 <- len(read(fd2, 1500*time.Millisecond)) }()
		n1 := len(read(fd, 1500*time.Millisecond))
		fmt.Println("grabbed: first", n1, "second gets them", <-got2 > 0)
		_, _, e1 = syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd2), 0x40044591, 0)
		_, err = syscall.Read(fd2, make([]byte, 24))
		fmt.Println("revoke", e1 == 0, "then", name(err), ioc(fd2, 0x80044501, make([]byte, 4)))
		syscall.Close(fd2)
	}
}

// slots: where the fingers of a touch device are (EVIOCGMTSLOTS).
func slots(fd int) {
	for _, axis := range []uint32{0x39, 0x35, 0x36, 0x30, 0x2f, 0} {
		for _, n := range []uintptr{4 + 4*20, 4 + 4*2, 4, 2} {
			b := bytes.Repeat([]byte{0xee}, 128)
			le.PutUint32(b, axis)
			r, e := iocN(fd, 2<<30|n<<16|'E'<<8|0x0a, b)
			fmt.Printf("slots %#x %d: %d %s %x\n", axis, n, r, e, b[4:92])
		}
	}
	b := make([]byte, 24)
	for _, axis := range []uintptr{0x2f, 0x35, 0x39} {
		fmt.Printf("axis %#x: %s %x\n", axis, ioc(fd, 2<<30|24<<16|'E'<<8|(0x40+axis), b), b)
	}
}

// self: a program starts itself again through /proc/self/exe, as the
// desktop's session manager does: as another user, and when its file has
// been replaced or removed (an upgrade).
func self() {
	fmt.Println("== self")
	const wb = "/proc/sys/vm/dirty_writeback_centisecs"
	for _, v := range []string{"0", "250\n", "-1", "x", "500"} {
		_, e := func() (int, error) {
			f, e := os.OpenFile(wb, os.O_WRONLY, 0)
			if e != nil {
				return 0, e
			}
			defer f.Close()
			return f.Write([]byte(v))
		}()
		b, _ := os.ReadFile(wb)
		fmt.Printf("writeback %q: %v, %q\n", v, e, b)
	}
	// Every devtmpfs is the same one.
	os.Mkdir("/dev/dir", 0o755)
	os.Mkdir("/dev2", 0o755)
	fmt.Println("devtmpfs again:", syscall.Mount("dev", "/dev2", "devtmpfs", 0, ""))
	_, err0 := os.Stat("/dev2/dir")
	var a, b0 syscall.Stat_t
	syscall.Stat("/dev", &a)
	syscall.Stat("/dev2", &b0)
	fmt.Println("the same:", err0, a.Dev == b0.Dev, a.Ino == b0.Ino, syscall.Unmount("/dev2", 0), os.Remove("/dev/dir"))
	run := func(what, path string, uid uint32) {
		c := exec.Command(path, "-again")
		c.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: uid, Gid: uid}}
		out, err := c.CombinedOutput()
		if err != nil { // (it has the process number)
			err = errors.Unwrap(err)
		}
		fmt.Printf("%s: %v %s\n", what, err, strings.TrimSpace(string(out)))
	}
	run("as root", "/proc/self/exe", 0)
	run("as another user", "/proc/self/exe", 990)
	b, err := os.ReadFile("/proc/self/exe")
	if err == nil {
		err = os.WriteFile("/copy", b, 0o755)
	}
	fmt.Println("copy:", err)
	c := exec.Command("/copy", "-wait")
	in, _ := c.StdinPipe()
	fmt.Println("start:", c.Start())
	time.Sleep(200 * time.Millisecond) // (it has begun)
	fmt.Println("remove:", os.Remove("/copy"))
	link := fmt.Sprintf("/proc/%d/exe", c.Process.Pid)
	l, err := os.Readlink(link)
	fmt.Println("link:", l, err)
	run("a removed one", link, 0)
	run("another user's", link, 990) // (its own rights do not reach into root's process)
	in.Close()
	c.Wait()
	// Go tried its pidfds with a child that sends no signal, and waited for
	// it with __WCLONE: no zombie may be left.
	l2, _ := filepath.Glob("/proc/[0-9]*/stat")
	for _, p := range l2 {
		if b, _ := os.ReadFile(p); strings.Contains(string(b), ") Z ") {
			fmt.Println("a zombie is left")
		}
	}
}

func main() {
	if len(os.Args) > 1 {
		if os.Args[1] == "-wait" {
			os.Stdin.Read(make([]byte, 1))
			return
		}
		l, err := os.Readlink("/proc/self/exe")
		fmt.Println("again: uid", os.Getuid(), strings.TrimPrefix(l, "/sbin"), err) // (the initramfs has it elsewhere)
		return
	}
	os.Mkdir("/dev", 0755)
	os.Mkdir("/proc", 0755)
	syscall.Mount("dev", "/dev", "devtmpfs", 0, "")
	syscall.Mount("proc", "/proc", "proc", 0, "")
	if order, err := os.ReadFile("/mods/order"); err == nil { // the reference kernel
		for _, m := range strings.Fields(string(order)) {
			if b, err := os.ReadFile("/mods/" + m); err != nil {
				fmt.Println(m, err)
			} else if _, _, e := syscall.Syscall(syscall.SYS_INIT_MODULE, uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)), uintptr(unsafe.Pointer(&[]byte{0}[0]))); e != 0 {
				fmt.Println(m, e)
			}
		}
		time.Sleep(time.Second)
	}
	fmt.Println("\n== START")
	self()
	splice()
	disk()
	display()
	input()
	fmt.Println("== END")
	syscall.Sync()
	syscall.Reboot(0x4321fedc)
}
