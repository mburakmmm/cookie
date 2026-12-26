package shim

import "unsafe"

const (
	vdsoSymName = "__kernel_clock_gettime"
	vdsoVersion = "LINUX_2.6.39"
	elfMachine  = 183        // EM_AARCH64
	vdsoEndMark = 0xd4224680 // brk #0x1234 after vdsoText's last RET
)

// vdsoCopyCode copies vdsoText with its end marker to dst; false: it does
// not fit.
//
//go:nosplit
func vdsoCopyCode(dst uintptr) bool {
	src := vdsoTextPC()
	for off := uintptr(0); off < vdsoCodeMax; off += 4 {
		w := *(*uint32)(unsafe.Pointer(src + off))
		*(*uint32)(unsafe.Pointer(dst + off)) = w
		if w == vdsoEndMark {
			return true
		}
	}
	return false
}
