package shim

import (
	"unsafe"

	"cookie/arch/arm64"
)

// The initramfs of a live system, which the EFI stub loaded beside the
// kernel (efi.S, bootinfo.h). It lies below the frame allocator's memory
// until ReleaseInitrd gives its frames to it.

const (
	efiHoLive     = 80
	efiHoLiveSize = 88
)

func initrd() (pa, size uintptr) {
	ho := uintptr(bi(biEFIPA))
	if ho == 0 {
		return 0, 0
	}
	return uintptr(*(*uint64)(unsafe.Pointer(p2v(ho + efiHoLive)))), uintptr(*(*uint64)(unsafe.Pointer(p2v(ho + efiHoLiveSize))))
}

// Initrd returns the loaded file, or nil.
func Initrd() []byte {
	pa, n := initrd()
	if pa == 0 || n == 0 {
		return nil
	}
	return unsafe.Slice((*byte)(unsafe.Pointer(p2v(pa))), n)
}

// ReleaseInitrd frees the file's memory: what Initrd returned must not be
// used any more. It returns the number of frames gained.
func ReleaseInitrd() uint64 {
	pa, n := initrd()
	if pa == 0 {
		return 0
	}
	*(*uint64)(unsafe.Pointer(p2v(uintptr(bi(biEFIPA)) + efiHoLive))) = 0
	first := (pa + arm64.PageSize - 1) &^ (arm64.PageSize - 1)
	frames := uint64(0)
	d := apiLock()
	for f := first; f+arm64.PageSize <= pa+n; f += arm64.PageSize {
		framesTotal++
		framesUsed++
		freeFrame(f)
		frames++
	}
	apiUnlock(d)
	return frames
}
