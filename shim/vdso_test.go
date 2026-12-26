package shim

import (
	"encoding/binary"
	"syscall"
	"testing"
	"unsafe"

	"cookie/arch"
)

// vdsoPage builds the image in executable memory, as the shim maps it.
func vdsoPage(t *testing.T, boot, freq, real uint64) uintptr {
	t.Helper()
	mem, err := syscall.Mmap(-1, 0, vdsoSize, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_ANON|syscall.MAP_PRIVATE)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { syscall.Munmap(mem) })
	img := uintptr(unsafe.Pointer(&mem[0]))
	if !vdsoFill(img, boot, freq, real) {
		t.Fatal("vDSO code does not fit its slot")
	}
	if err := syscall.Mprotect(mem, syscall.PROT_READ|syscall.PROT_EXEC); err != nil {
		t.Skipf("no executable anonymous memory on this host: %v", err)
	}
	return img
}

// TestVDSOClock runs the copied vDSO code on the host CPU (its
// counter is readable by programs on macOS and Linux) and checks it
// against the syscall's arithmetic (ticksToNs) at the same instants.
func TestVDSOClock(t *testing.T) {
	saved := [3]uint64{cntFreq, bootCount, realtimeBase}
	defer func() { cntFreq, bootCount, realtimeBase = saved[0], saved[1], saved[2] }()
	cntFreq = testFreq()
	bootCount = arch.Counter() - 12345*cntFreq // "booted" 12345 s ago
	realtimeBase = 1797000000 * 1000000000
	img := vdsoPage(t, bootCount, cntFreq, realtimeBase)
	for _, id := range []int64{0, 1, 4, 5, 6, 7} {
		var ts [2]int64
		lo := ticksToNs(arch.Counter() - bootCount)
		if r := vdsoCallAt(img+vdsoCodeOff, id, &ts); r != 0 {
			t.Fatalf("clock %d: result %d", id, r)
		}
		hi := ticksToNs(arch.Counter() - bootCount)
		if id == 0 || id == 5 {
			lo, hi = lo+realtimeBase, hi+realtimeBase
		}
		got := uint64(ts[0])*1000000000 + uint64(ts[1])
		if ts[1] < 0 || ts[1] >= 1000000000 || got < lo || got > hi {
			t.Fatalf("clock %d: %d.%09d not in [%d, %d]", id, ts[0], ts[1], lo, hi)
		}
	}
}

// TestVDSOImage parses the image the way runtime/vdso_linux.go does
// (including the version lookup) and checks that the clock's
// symbol resolves to the copied code inside PT_LOAD.
func TestVDSOImage(t *testing.T) {
	hash1 := map[string]uint32{"LINUX_2.6.39": 0x75fcb89, "LINUX_2.6": 0x3ae75f6}[vdsoVersion] // runtime vdsoLinuxVersion
	if elfHash(vdsoVersion) != hash1 {
		t.Fatalf("elfHash = %#x", elfHash(vdsoVersion))
	}
	var buf [vdsoSize / 8]uint64
	base := uintptr(unsafe.Pointer(&buf))
	if !vdsoFill(base, 1, 2, 3) {
		t.Fatal("vDSO code does not fit its slot")
	}
	img := unsafe.Slice((*byte)(unsafe.Pointer(base)), vdsoSize)
	le := binary.LittleEndian
	if string(img[:4]) != "\x7fELF" || img[4] != 2 || le.Uint16(img[18:]) != elfMachine {
		t.Fatal("bad ELF header")
	}
	var load, start, end uintptr
	var dyn uint64
	found := false
	for i := 0; i < int(le.Uint16(img[56:])); i++ {
		ph := img[int(le.Uint64(img[32:]))+i*56:]
		switch le.Uint32(ph) {
		case 1:
			if !found {
				found = true
				load = base + uintptr(le.Uint64(ph[8:])-le.Uint64(ph[16:]))
				start, end = load, load+uintptr(le.Uint64(ph[40:]))
			}
		case 2:
			dyn = le.Uint64(ph[8:])
		}
	}
	if !found || dyn == 0 {
		t.Fatal("no PT_LOAD / PT_DYNAMIC")
	}
	var strtab, symtab, hash, versym, verdef uintptr
	for d := img[dyn:]; le.Uint64(d) != 0; d = d[16:] {
		v := load + uintptr(le.Uint64(d[8:]))
		switch le.Uint64(d) {
		case 4:
			hash = v
		case 5:
			strtab = v
		case 6:
			symtab = v
		case 0x6ffffff0:
			versym = v
		case 0x6ffffffc:
			verdef = v
		}
	}
	if strtab == 0 || symtab == 0 || hash == 0 || versym == 0 || verdef == 0 {
		t.Fatal("missing dynamic entries")
	}
	u16 := func(p uintptr) uint16 { return *(*uint16)(unsafe.Pointer(p)) }
	u32 := func(p uintptr) uint32 { return *(*uint32)(unsafe.Pointer(p)) }
	cstr := func(off uint32) string {
		var b []byte
		for p := strtab + uintptr(off); *(*byte)(unsafe.Pointer(p)) != 0; p++ {
			b = append(b, *(*byte)(unsafe.Pointer(p)))
		}
		return string(b)
	}
	// vdsoFindVersion
	version := int32(-1)
	for def := verdef; ; def += uintptr(u32(def + 16)) {
		if u16(def+2)&1 == 0 && u32(def+8) == hash1 && cstr(u32(def+uintptr(u32(def+12)))) == vdsoVersion {
			version = int32(u16(def+4) & 0x7fff)
		}
		if u32(def+16) == 0 {
			break
		}
	}
	if version <= 0 {
		t.Fatal(vdsoVersion + " not found")
	}
	// vdsoParseSymbols (SysV hash)
	nbucket := u32(hash)
	chain := hash + 8 + uintptr(nbucket)*4
	var addr uintptr
	for b := uint32(0); b < nbucket; b++ {
		for s := u32(hash + 8 + uintptr(b)*4); s != 0; s = u32(chain + uintptr(s)*4) {
			sym := symtab + uintptr(s)*24
			info := *(*byte)(unsafe.Pointer(sym + 4))
			if info&0xf != 2 || info>>4 != 1 || u16(sym+6) == 0 || int32(u16(versym+uintptr(s)*2)&0x7fff) != version {
				continue
			}
			if cstr(u32(sym)) == vdsoSymName {
				addr = load + uintptr(*(*uint64)(unsafe.Pointer(sym + 8)))
			}
		}
	}
	if addr != base+vdsoCodeOff || addr < start || addr >= end {
		t.Fatalf("symbol resolves to %#x, want %#x inside [%#x, %#x)", addr, base+vdsoCodeOff, start, end)
	}
	if *(*uint64)(unsafe.Pointer(base + vdsoDataOff + 8)) != 2 {
		t.Fatal("data block")
	}
}
