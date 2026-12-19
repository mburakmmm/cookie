// Command gocgo is a dynamically linked Go program (cgo, musl, PT_INTERP
// /lib/ld-musl-aarch64.so.1) built with the stock toolchain: the M05 dynamic
// Go smoke. The same binary runs on Linux unchanged.
package main

/*
#include <stdlib.h>
#include <string.h>
static int c_strlen(const char *s) { return (int)strlen(s); }
*/
import "C"

import (
	"fmt"
	"os"
	"sync"
	"unsafe"
)

func main() {
	cs := C.CString("dynamic go via musl")
	defer C.free(unsafe.Pointer(cs))
	var wg sync.WaitGroup
	sum := make([]int, 4)
	for i := range sum {
		wg.Add(1)
		go func(i int) { defer wg.Done(); sum[i] = int(C.c_strlen(cs)) * (i + 1) }(i)
	}
	wg.Wait()
	fmt.Printf("gocgo: strlen=%d sums=%v args=%v\n", C.c_strlen(cs), sum, os.Args[1:])
}
