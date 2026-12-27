// Command picture is an init that fills the display with one colour, waits,
// and exits: a kernel that has lost its init ends. For scripts/test-m14.sh.
package main

import (
	"encoding/binary"
	"fmt"
	"os"
	"syscall"
	"time"
	"unsafe"
)

var le = binary.LittleEndian

func main() {
	os.Mkdir("/dev", 0755)
	syscall.Mount("dev", "/dev", "devtmpfs", 0, "")
	fd, err := syscall.Open("/dev/dri/card0", syscall.O_RDWR, 0)
	if err != nil {
		fmt.Println("picture:", err)
		return
	}
	call := func(nr uintptr, b []byte) {
		if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), 3<<30|uintptr(len(b))<<16|'d'<<8|nr, uintptr(unsafe.Pointer(&b[0]))); e != 0 {
			fmt.Printf("picture: call %#x: %v\n", nr, e)
			os.Exit(1)
		}
	}
	ptr := func(b []byte) uint64 { return uint64(uintptr(unsafe.Pointer(&b[0]))) }
	res, crtc, conn, enc := make([]byte, 64), make([]byte, 4), make([]byte, 4), make([]byte, 4)
	le.PutUint64(res[8:], ptr(crtc))
	le.PutUint64(res[16:], ptr(conn))
	le.PutUint64(res[24:], ptr(enc))
	for i := range 3 {
		le.PutUint32(res[36+4*i:], 1)
	}
	call(0xa0, res)
	c, modes := make([]byte, 80), make([]byte, 68*64)
	le.PutUint64(c[8:], ptr(modes))
	le.PutUint32(c[32:], 64)
	copy(c[48:], conn)
	call(0xa7, c) // the first mode is the preferred one
	w, h := uint32(le.Uint16(modes[4:])), uint32(le.Uint16(modes[14:]))
	d := make([]byte, 32)
	le.PutUint32(d, h)
	le.PutUint32(d[4:], w)
	le.PutUint32(d[8:], 32)
	call(0xb2, d)
	m := make([]byte, 16)
	copy(m, d[16:20])
	call(0xb3, m)
	mem, err := syscall.Mmap(fd, int64(le.Uint64(m[8:])), int(le.Uint64(d[24:])), syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	if err != nil {
		fmt.Println("picture:", err)
		return
	}
	for i := 0; i+4 <= len(mem); i += 4 {
		le.PutUint32(mem[i:], 0x3366cc)
	}
	f := make([]byte, 28)
	for i, v := range []uint32{0, w, h, le.Uint32(d[20:]), 32, 24, le.Uint32(d[16:])} {
		le.PutUint32(f[4*i:], v)
	}
	call(0xae, f)
	s := make([]byte, 104)
	le.PutUint64(s, ptr(conn))
	le.PutUint32(s[8:], 1)
	copy(s[12:], crtc)
	copy(s[16:], f[:4])
	le.PutUint32(s[32:], 1)
	copy(s[36:], modes[:68])
	call(0xa2, s)
	fmt.Println("picture: shown; this line is not on the screen now")
	time.Sleep(8 * time.Second)
	os.Exit(3)
}
