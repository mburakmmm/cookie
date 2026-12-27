// Does an 80-bit store across a page boundary reach the second page?
// Two pages of a file are mapped in swapped order, so that neighbours in
// the address space are not neighbours in memory.
package main

import (
	"fmt"
	"os"
	"syscall"
	"unsafe"
)

func fstt(p unsafe.Pointer, v *float64)
func fldt(p unsafe.Pointer) float64

func main() {
	const P = 4096
	name := [...]byte{'x', 0}
	fd, _, e := syscall.RawSyscall(319, uintptr(unsafe.Pointer(&name)), 0, 0) // memfd_create
	if e != 0 {
		panic(e)
	}
	syscall.Ftruncate(int(fd), 8*P)
	all, _, _ := syscall.Syscall6(syscall.SYS_MMAP, 0, 8*P, 3, syscall.MAP_SHARED, fd, 0)
	at, _, _ := syscall.Syscall6(syscall.SYS_MMAP, 0, 2*P, 3, syscall.MAP_SHARED, fd, 0)
	m := func(va, off uintptr) {
		if _, _, e := syscall.Syscall6(syscall.SYS_MMAP, va, P, 3, syscall.MAP_SHARED|syscall.MAP_FIXED, fd, off); e != 0 {
			panic(e)
		}
	}
	m(at, 2*P)     // first page:  page 2 of the file
	m(at+P, 6*P)   // second page: page 6
	f := unsafe.Slice((*byte)(*(*unsafe.Pointer)(unsafe.Pointer(&all))), 8*P)
	bad := 0
	for k := uintptr(1); k <= 10; k++ { // k bytes in the first page
		clear(f)
		v := 0.1
		fstt(unsafe.Add(*(*unsafe.Pointer)(unsafe.Pointer(&at)), P-k), &v)
		var w [10]byte
		copy(w[:k], f[3*P-k:3*P])
		copy(w[k:], f[6*P:])
		r := fldt(unsafe.Pointer(&w))
		stray := -1
		for i, b := range f {
			if b != 0 && !(i >= 3*P-int(k) && i < 3*P) && !(i >= 6*P && i < 6*P+10-int(k)) {
				stray = i
				break
			}
		}
		ok := r == v && stray < 0
		if !ok {
			bad++
		}
		fmt.Printf("X87 split %2d+%d ok=%v bytes=%x stray at file page %d+%d\n", k, 10-k, ok, w, stray/P, stray%P)
	}
	fmt.Println("X87 RESULT bad =", bad)
	if os.Getpid() == 1 {
		syscall.Reboot(syscall.LINUX_REBOOT_CMD_POWER_OFF)
	}
}
