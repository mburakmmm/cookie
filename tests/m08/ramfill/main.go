// Ramfill holds the given number of MiB, each word with its own value, and
// reads all of it again (scripts/m08ram.py).
package main

import (
	"fmt"
	"os"
	"strconv"
	"syscall"
	"unsafe"
)

func main() {
	n, _ := strconv.Atoi(os.Args[1])
	b, err := syscall.Mmap(-1, 0, n<<20, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_PRIVATE|syscall.MAP_ANON)
	if err != nil {
		fmt.Println("E mmap", err)
		os.Exit(1)
	}
	w := unsafe.Slice((*uint64)(unsafe.Pointer(&b[0])), len(b)/8)
	for i := range w {
		w[i] = uint64(i) * 0x9e3779b97f4a7c15
	}
	var s syscall.Sysinfo_t
	syscall.Sysinfo(&s)
	fmt.Println("E left", uint64(s.Freeram)*uint64(s.Unit)>>10)
	bad := 0
	for i := range w {
		if w[i] != uint64(i)*0x9e3779b97f4a7c15 {
			bad++
		}
	}
	fmt.Println("E same", n-bad)
}
