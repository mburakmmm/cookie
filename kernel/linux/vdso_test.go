package linux

import (
	"bytes"
	"debug/elf"
	"syscall"
	"testing"
	"unsafe"

	"cookie/arch/arm64"
)

// The image as glibc and musl read it, and its code run on this CPU.
func TestUserVDSO(t *testing.T) {
	img, sr := vdsoImage()
	f, err := elf.NewFile(bytes.NewReader(img[:]))
	if err != nil || len(f.Progs) != 2 || f.Progs[1].Type != elf.PT_DYNAMIC {
		t.Fatal(err)
	}
	if d := img[f.Progs[1].Off:]; elf.DynTag(le64(d)) != elf.DT_SONAME || cString(img[0x218+le64(d[8:]):]) != "linux-vdso.so.1" {
		t.Fatal("soname")
	}
	at := map[string]uintptr{}
	for i, n := range vdsoNames {
		s := img[0x2b0+(i+1)*24:]
		if got := cString(img[0x218+int(le32(s)):]); got != n {
			t.Fatalf("symbol %d is %q", i, got)
		}
		at[n] = uintptr(le64(s[8:]))
	}
	if at["__kernel_rt_sigreturn"] != sr || le32(img[sr:]) != 0xd2801168 || le32(img[sr+4:]) != 0xd4000001 {
		t.Fatal("sigreturn")
	}
	mem, err := syscall.Mmap(-1, 0, 3*16384, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_ANON|syscall.MAP_PRIVATE)
	if err != nil {
		t.Fatal(err)
	}
	defer syscall.Munmap(mem)
	// The code page ends where a 16 KiB host page does: the data page
	// after it stays writable.
	base := 16384 - pageSize
	copy(mem[base:], img[:])
	d := (*[pageSize / 8]uint64)(unsafe.Pointer(&mem[16384]))
	freq := arm64.ReadCNTFRQ()
	boot := arm64.ReadCNTVCT() - 5*freq
	mono, real := int64(-2e9), int64(1797000000e9)
	d[0], d[1], d[2], d[3], d[4] = 1<<32, boot, freq, uint64(mono), uint64(real)
	if err := syscall.Mprotect(mem[:16384], syscall.PROT_READ|syscall.PROT_EXEC); err != nil {
		t.Skipf("no executable memory on this host: %v", err)
	}
	fn := func(n string) uintptr { return uintptr(unsafe.Pointer(&mem[base])) + at[n] }
	now := func() int64 {
		c := arm64.ReadCNTVCT() - boot
		return int64(c/freq*1e9 + c%freq*1e9/freq)
	}
	for clk, off := range map[uintptr]int64{0: real, 5: real, 1: mono, 4: mono, 6: mono, 7: mono} {
		var ts [2]int64
		lo := now() + off
		if r := uvdsoCall(fn("__kernel_clock_gettime"), clk, uintptr(unsafe.Pointer(&ts))); r != 0 {
			t.Fatal(r)
		}
		if got := ts[0]*1e9 + ts[1]; got < lo || got > now()+off || ts[1] >= 1e9 {
			t.Fatalf("clock %d: %v not in [%d, %d]", clk, ts, lo, now()+off)
		}
	}
	var tv [2]int64
	lo := (now() + real) / 1000
	if r := uvdsoCall(fn("__kernel_gettimeofday"), uintptr(unsafe.Pointer(&tv)), 0); r != 0 || tv[0]*1e6+tv[1] < lo || tv[0]*1e6+tv[1] > (now()+real)/1000 {
		t.Fatalf("gettimeofday %d %v", r, tv)
	}
}
