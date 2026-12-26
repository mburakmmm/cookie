package shim

import "unsafe"

const (
	vdsoSymName = "__vdso_clock_gettime"
	vdsoVersion = "LINUX_2.6"
	elfMachine  = 62                 // EM_X86_64
	vdsoEndMark = 0x51c0d1c01c000b0f // ud2 and six bytes after vdsoText's last RET
)

// vdsoCopyCode copies vdsoText to dst up to its end marker, whose UD2 fills
// the rest; false: it does not fit.
//
//go:nosplit
func vdsoCopyCode(dst uintptr) bool {
	src := vdsoTextPC()
	for off := uintptr(0); off < vdsoCodeMax-8; off++ {
		if *(*uint64)(unsafe.Pointer(src + off)) == vdsoEndMark {
			return true
		}
		*(*byte)(unsafe.Pointer(dst + off)) = *(*byte)(unsafe.Pointer(src + off))
	}
	return false
}
