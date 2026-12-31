package shim

import (
	"runtime"
	"testing"
	"unsafe"

	"cookie/arch"
)

// Host tests for the VMA manager and mmap/munmap/madvise argument semantics.
// A zeroed host buffer stands in for the TTBR0 root table (physOff = buffer,
// rtRoot = PA 0), so no page is ever present and no TLB maintenance runs.
var fakeRoot [4096]byte

func resetVM(t *testing.T) {
	t.Helper()
	for i := range fakeRoot {
		fakeRoot[i] = 0
	}
	physOff = uintptr(unsafe.Pointer(&fakeRoot[0]))
	rtRoot = 0
	nvma = 0
}

type fakeCtx [ctxSize / 8]uint64

func (c *fakeCtx) ptr() uintptr { return uintptr(unsafe.Pointer(c)) }

func call(f func(uintptr), args ...uint64) int64 {
	var c fakeCtx
	for i, a := range args {
		c[testArgs[i]/8] = a
	}
	f(c.ptr())
	return int64(c[0])
}

func TestVMAAddCarveMerge(t *testing.T) {
	resetVM(t)
	const a = 0x100000000
	if !vmaAdd(a, a+0x10000, protRead|protWrite, vmaAnon) {
		t.Fatal("add")
	}
	if !vmaAdd(a+0x10000, a+0x20000, protRead|protWrite, vmaAnon) || nvma != 1 {
		t.Fatalf("adjacent equal VMAs must merge, nvma=%d", nvma)
	}
	if !vmaCarve(a+0x4000, a+0x8000) || nvma != 2 {
		t.Fatalf("carve middle must split, nvma=%d", nvma)
	}
	if v := vmaAt(0); v.start != a || v.end != a+0x4000 {
		t.Fatalf("head %#x-%#x", v.start, v.end)
	}
	if v := vmaAt(1); v.start != a+0x8000 || v.end != a+0x20000 {
		t.Fatalf("tail %#x-%#x", v.start, v.end)
	}
	if findVMA(a+0x5000) != -1 || findVMA(a+0x8000) != 1 || findVMA(a) != 0 {
		t.Fatal("findVMA")
	}
	if !vmaAdd(a+0x4000, a+0x8000, protRead, vmaAnon) || nvma != 3 {
		t.Fatal("different prot must not merge")
	}
	if !vmaCarve(a, a+0x20000) || nvma != 0 {
		t.Fatalf("full carve, nvma=%d", nvma)
	}
}

func TestFindFreeTopDown(t *testing.T) {
	resetVM(t)
	n := uintptr(0x200000)
	p := findFree(n)
	if p != mmapTop-n {
		t.Fatalf("first placement %#x", p)
	}
	vmaAdd(p, p+n, protRead, vmaAnon)
	q := findFree(n)
	if q != p-n {
		t.Fatalf("second placement %#x want %#x", q, p-n)
	}
	if rangeFree(p, p+1) || !rangeFree(q, q+n) || rangeFree(0, 0x1000) || rangeFree(userVALimit-0x1000, userVALimit+0x1000) {
		t.Fatal("rangeFree")
	}
}

func TestMmapSemantics(t *testing.T) {
	resetVM(t)
	const (
		rw   = protRead | protWrite
		anon = mapPrivate | mapAnonymous
	)
	neg := func(e int) int64 { return int64(-e) }
	if r := call(sysMmapImpl, 0, 0, rw, anon, ^uint64(0), 0); r != neg(EINVAL) {
		t.Fatalf("len 0: %d", r)
	}
	if r := call(sysMmapImpl, 0x10001000+1, 4096, rw, anon|mapFixed, ^uint64(0), 0); r != neg(EINVAL) {
		t.Fatalf("unaligned fixed: %d", r)
	}
	if r := call(sysMmapImpl, 0, 4096, rw, mapAnonymous, ^uint64(0), 0); r != neg(EINVAL) {
		t.Fatalf("no MAP_PRIVATE/SHARED: %d", r)
	}
	if r := call(sysMmapImpl, 0, 4096, rw, mapPrivate, 7, 0); r != neg(EBADF) {
		t.Fatalf("file mapping of closed fd: %d", r)
	}
	if r := call(sysMmapImpl, 0, 4096, protRead|protExec, anon, ^uint64(0), 0); r != neg(EPERM) {
		t.Fatalf("PROT_EXEC policy: %d", r)
	}
	// A hint in the process half (e.g. the Go runtime's arena hints) is
	// ignored: runtime mmaps always land in the runtime-domain window.
	if r := call(sysMmapImpl, 0xc000000000, 1<<20, 0, anon, ^uint64(0), 0); uint64(r) < rtVABase || r < 0 && r > -4096 {
		t.Fatalf("hint below the runtime window must be ignored: %#x", r)
	}
	hint := uint64(rtVABase + 0xc000000000)
	if r := call(sysMmapImpl, hint, 1<<26, 0, anon, ^uint64(0), 0); r != int64(hint) {
		t.Fatalf("free hint must be honoured: %#x", r)
	}
	// Same hint again: occupied, so a different address is chosen.
	if r := call(sysMmapImpl, hint, 1<<20, rw, anon, ^uint64(0), 0); uint64(r) == hint || r < 0 && r > -4096 {
		t.Fatalf("occupied hint: %#x", r)
	}
	// MAP_FIXED inside the PROT_NONE reservation commits a RW sub-range.
	if r := call(sysMmapImpl, hint+0x100000, 0x100000, rw, anon|mapFixed, ^uint64(0), 0); r != int64(hint+0x100000) {
		t.Fatalf("fixed commit: %#x", r)
	}
	i := findVMA(uintptr(hint + 0x100000))
	if i < 0 || vmaAt(i).prot != rw || findVMA(uintptr(hint)) < 0 || vmaAt(findVMA(uintptr(hint))).prot != 0 {
		t.Fatal("fixed commit VMA split")
	}
	if r := call(sysMunmapImpl, hint+1, 4096); r != neg(EINVAL) {
		t.Fatalf("unaligned munmap: %d", r)
	}
	if r := call(sysMunmapImpl, hint, 1<<26); r != 0 || findVMA(uintptr(hint+0x100000)) >= 0 {
		t.Fatalf("munmap: %d", r)
	}
	if r := call(sysMadviseImpl, hint, 4096, madvDontneed); r != neg(ENOMEM) {
		t.Fatalf("madvise on unmapped range: %d", r)
	}
	if r := call(sysMadviseImpl, hint, 4096, madvHugepage); r != neg(EINVAL) {
		t.Fatalf("MADV_HUGEPAGE without THP: %d", r)
	}
	if r := call(sysMadviseImpl, hint, 4096, 9999); r != neg(EINVAL) {
		t.Fatalf("unknown advice: %d", r)
	}
}

// TestKernelWX: the kernel never gets memory that is writable and executable.
func TestKernelWX(t *testing.T) {
	for i, a := range []uint64{arch.PTERuntimeRW, arch.PTERuntimeRO, arch.PTERuntimeRX, arch.PTEDevice, arch.PTELocalRW, arch.PTEFirmwareRX, arch.PTENone, arch.PTEUser(true, true)} {
		if arch.PTEKernelWX(a) {
			t.Errorf("%d: %#x", i, a)
		}
	}
	bad := uint64(arch.PTERuntimeRX | (arch.PTERuntimeRW &^ arch.PTERuntimeRO))
	if runtime.GOARCH == "arm64" { // (a cleared bit makes it writable)
		bad = arch.PTERuntimeRX &^ (arch.PTERuntimeRO &^ arch.PTERuntimeRW)
	}
	if !arch.PTEKernelWX(bad) || mapPage(1<<40, 0, 0, bad) {
		t.Errorf("%#x is taken", bad)
	}
}
