// Command keyboard shows what a PC's own keyboard (PS/2) looks like to
// programs: its description, its keys, lights and rate. scripts/m14kbd.py
// runs it on Cookie and on Linux, types what it asks for, and compares.
package main

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

var le = binary.LittleEndian

func ioctl(fd int, cmd uintptr, b []byte) (int, error) {
	n, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), cmd, uintptr(unsafe.Pointer(&b[0])))
	if e != 0 {
		return 0, e
	}
	return int(n), nil
}

func get(fd int, nr, size uintptr) string {
	b := make([]byte, size)
	n, err := ioctl(fd, 2<<30|size<<16|'E'<<8|nr, b)
	return fmt.Sprintf("%v %d %x", err, n, strings.TrimRight(string(b), "\x00"))
}

func send(fd int, typ, code uint16, v int32) {
	b := make([]byte, 48)
	le.PutUint16(b[16:], typ)
	le.PutUint16(b[18:], code)
	le.PutUint32(b[20:], uint32(v))
	_, err := syscall.Write(fd, b)
	fmt.Println("write", typ, code, v, err)
	time.Sleep(400 * time.Millisecond)
}

// events prints what comes until nothing has for quiet.
func events(fd int, quiet time.Duration) {
	b := make([]byte, 24*64)
	line := ""
	for last := time.Now(); time.Since(last) < quiet; {
		n, err := syscall.Read(fd, b)
		if err != nil {
			time.Sleep(2 * time.Millisecond)
			continue
		}
		last = time.Now()
		for o := 0; o < n; o += 24 {
			t, c, v := le.Uint16(b[o+16:]), le.Uint16(b[o+18:]), int32(le.Uint32(b[o+20:]))
			line += fmt.Sprintf(" %d/%d/%d", t, c, v)
			if t == 0 {
				fmt.Println("event" + line)
				line = ""
			}
		}
	}
}

func main() {
	for _, d := range []string{"dev", "proc"} {
		os.Mkdir("/"+d, 0755)
	}
	syscall.Mount("dev", "/dev", "devtmpfs", 0, "")
	syscall.Mount("proc", "/proc", "proc", 0, "")
	if m, err := os.ReadFile("/mods/evdev.ko"); err == nil { // the reference kernel
		syscall.Syscall(syscall.SYS_INIT_MODULE, uintptr(unsafe.Pointer(&m[0])), uintptr(len(m)), uintptr(unsafe.Pointer(&[]byte{0}[0])))
		time.Sleep(time.Second)
	}
	fmt.Println("\n== START")
	fd := -1
	l, _ := filepath.Glob("/dev/input/event*")
	for _, p := range l {
		f, err := syscall.Open(p, syscall.O_RDWR|syscall.O_NONBLOCK, 0)
		b := make([]byte, 64)
		if err == nil {
			ioctl(f, 2<<30|64<<16|'E'<<8|6, b)
		}
		if strings.HasPrefix(string(b), "AT ") {
			fd = f
			fmt.Printf("name %q\n", strings.TrimRight(string(b), "\x00"))
		}
	}
	if fd < 0 {
		fmt.Println("no keyboard")
	} else {
		// (so that Linux's console does not work the lights)
		_, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), 0x40044590, 1)
		fmt.Println("grab", e)
		test(fd)
	}
	fmt.Println("== END")
	syscall.Sync()
	syscall.Reboot(0x4321fedc)
}

func test(fd int) {
	fmt.Println("id", get(fd, 2, 8))
	fmt.Println("phys", get(fd, 7, 64))
	fmt.Println("uniq", get(fd, 8, 64))
	fmt.Println("prop", get(fd, 9, 8))
	fmt.Println("types", get(fd, 0x20, 8))
	for _, t := range []uintptr{1, 2, 3, 4, 5, 0x11, 0x12, 0x14} {
		fmt.Printf("codes %#x %s\n", t, get(fd, 0x20+t, 96))
	}
	fmt.Println("repeat", get(fd, 3, 8))
	for i := uint32(0); i < 520; i++ {
		b := make([]byte, 8)
		le.PutUint32(b, i)
		if _, err := ioctl(fd, 0x80084504, b); err != nil || le.Uint32(b[4:]) != 0 {
			fmt.Printf("scan %#x key %d %v\n", i, le.Uint32(b[4:]), err)
		}
	}
	fmt.Println("KEYS")
	events(fd, 3*time.Second)
	fmt.Println("state", get(fd, 0x18, 96))
	fmt.Println("LIGHTS")
	for _, c := range []uint16{0, 1, 2, 3} {
		send(fd, 0x11, c, 1)
		fmt.Println("lights", get(fd, 0x19, 8))
	}
	send(fd, 0x11, 1, 0)
	send(fd, 0x11, 1, 0)
	send(fd, 0x11, 0, 0)
	send(fd, 0x11, 2, 0)
	fmt.Println("lights", get(fd, 0x19, 8))
	events(fd, 100*time.Millisecond)
	rate := func(delay, period uint32) uint32 {
		b := make([]byte, 8)
		le.PutUint32(b, delay)
		le.PutUint32(b[4:], period)
		_, err := ioctl(fd, 0x40084503, b)
		time.Sleep(120 * time.Millisecond)
		_, err2 := ioctl(fd, 0x80084503, b)
		fmt.Println("set repeat", delay, period, err, "is", le.Uint32(b), le.Uint32(b[4:]), err2)
		return le.Uint32(b[4:])
	}
	for p := uint32(1); p < 500; { // every rate the keyboard has
		p = rate(250, p) + 1
	}
	for _, r := range [][2]uint32{{500, 100}, {600, 40}, {10, 10}, {5000, 5000}, {1000, 109}, {250, 33}} {
		rate(r[0], r[1])
	}
	events(fd, 100*time.Millisecond)
	fmt.Println("AGAIN")
	events(fd, 2*time.Second)
}
