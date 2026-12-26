package shim

import (
	"unsafe"

	"cookie/arch/arm64"
)

// ---------------------------------------------------------------------------
// The runtime domain's vDSO (M07.5).
//
// Linux gives every process a vDSO; the stock Go runtime finds it through
// AT_SYSINFO_EHDR and calls __kernel_clock_gettime instead of trapping for
// every nanotime/walltime (M07.5 profile: 2.2 M clock_gettime traps in one
// Alpine boot, ~23 % of all CPU samples). SHIM.md lists the vDSO as an
// optional runtime feature: offered only when it is real.
//
// One self-contained page, like Linux's: a minimal ELF shared object that
// the runtime's parser (runtime/vdso_linux.go) accepts (ELF header,
// PT_LOAD + PT_DYNAMIC, SysV hash, dynsym, dynstr, versym and verdef with
// LINUX_2.6.39), a data block, and the code of vdsoText (entry_arm64.s,
// position independent) copied in. The symbol lies inside the PT_LOAD
// segment, so the runtime's inVDSOPage sees a PC there as vDSO code. The
// page is mapped read-only and executable for EL1 only, at vdsoVA in the
// shim's TTBR1 half (EL0 has no access).
//
// The data block holds the clock constants the shim fixes at boot
// (bootCount, cntFreq, realtimeBase); none of them changes afterwards (no
// clock_settime), so the code needs no sequence lock.
// ---------------------------------------------------------------------------

func vdsoText()
func vdsoTextPC() uintptr
func vdsoCallAt(fn uintptr, id int64, ts *[2]int64) int64
func vdsoSyncCode(va, n uintptr)

const (
	vdsoVA      = 0xfffff00100000000 // above the per-CPU trap stacks
	vdsoSize    = 0x1000
	vdsoDyn     = 0x100
	vdsoHash    = 0x1c0
	vdsoVersym  = 0x1e0
	vdsoStrtab  = 0x200
	vdsoSymtab  = 0x280
	vdsoVerdef  = 0x2c0
	vdsoDataOff = 0x500
	vdsoCodeOff = 0x600 // vdsoText: data block is 0x100 before
	vdsoCodeMax = 0x200
	vdsoEndMark = 0xd4224680 // brk #0x1234 after vdsoText's last RET
)

const vdsoStrings = "\x00__kernel_clock_gettime\x00linux-vdso.so.1\x00LINUX_2.6.39\x00"

const (
	vdsoStrSym          = 1
	vdsoStrSo   uintptr = vdsoStrSym + uintptr(len("__kernel_clock_gettime")) + 1
	vdsoStrVer  uintptr = vdsoStrSo + uintptr(len("linux-vdso.so.1")) + 1
	vdsoSymName         = "__kernel_clock_gettime"
)

//go:nosplit
func vdsoPut(img, off uintptr, v uint64, size int) {
	for i := 0; i < size; i++ {
		*(*byte)(unsafe.Pointer(img + off + uintptr(i))) = byte(v >> (8 * i))
	}
}

//go:nosplit
func vdsoDynEnt(img uintptr, i uintptr, tag, val uint64) {
	vdsoPut(img, vdsoDyn+i*16, tag, 8)
	vdsoPut(img, vdsoDyn+i*16+8, val, 8)
}

// vdsoVerdefEnt writes Elf64_Verdef i with its one Elf64_Verdaux.
//
//go:nosplit
func vdsoVerdefEnt(img, i uintptr, flags, ndx uint64, name uintptr, hash uint32, next uint64) {
	v := vdsoVerdef + i*28
	vdsoPut(img, v, 1, 2) // vd_version
	vdsoPut(img, v+2, flags, 2)
	vdsoPut(img, v+4, ndx, 2)
	vdsoPut(img, v+6, 1, 2) // vd_cnt
	vdsoPut(img, v+8, uint64(hash), 4)
	vdsoPut(img, v+12, 20, 4) // vd_aux: the verdaux right after
	vdsoPut(img, v+16, next, 4)
	vdsoPut(img, v+20, uint64(name), 4) // vda_name
}

// elfHash is the SysV ELF hash (verdef vd_hash).
//
//go:nosplit
func elfHash(s string) uint32 {
	var h uint32
	for i := 0; i < len(s); i++ {
		h = h<<4 + uint32(s[i])
		g := h & 0xf0000000
		if g != 0 {
			h ^= g >> 24
		}
		h &^= g
	}
	return h
}

// vdsoFill writes the vDSO image into the zeroed page at img; ok=false if
// the code does not fit (its end marker not found).
//
//go:nosplit
func vdsoFill(img uintptr, boot, freq, realBase uint64) bool {
	// ELF header
	vdsoPut(img, 0, 0x464c457f, 4) // \x7fELF
	vdsoPut(img, 4, 2, 1)          // ELFCLASS64
	vdsoPut(img, 5, 1, 1)          // ELFDATA2LSB
	vdsoPut(img, 6, 1, 1)          // EV_CURRENT
	vdsoPut(img, 16, 3, 2)         // ET_DYN
	vdsoPut(img, 18, 183, 2)       // EM_AARCH64
	vdsoPut(img, 20, 1, 4)         // e_version
	vdsoPut(img, 24, vdsoCodeOff, 8)
	vdsoPut(img, 32, 64, 8) // e_phoff
	vdsoPut(img, 52, 64, 2) // e_ehsize
	vdsoPut(img, 54, 56, 2) // e_phentsize
	vdsoPut(img, 56, 2, 2)  // e_phnum
	vdsoPut(img, 58, 64, 2) // e_shentsize
	// PT_LOAD: the whole page at vaddr 0 (load offset = image address)
	vdsoPut(img, 64, 1, 4)
	vdsoPut(img, 68, 5, 4) // R|X
	vdsoPut(img, 64+32, vdsoSize, 8)
	vdsoPut(img, 64+40, vdsoSize, 8)
	vdsoPut(img, 64+48, 0x1000, 8)
	// PT_DYNAMIC
	ph := uintptr(64 + 56)
	vdsoPut(img, ph, 2, 4)
	vdsoPut(img, ph+4, 4, 4) // R
	vdsoPut(img, ph+8, vdsoDyn, 8)
	vdsoPut(img, ph+16, vdsoDyn, 8)
	vdsoPut(img, ph+24, vdsoDyn, 8)
	vdsoPut(img, ph+32, 10*16, 8)
	vdsoPut(img, ph+40, 10*16, 8)
	vdsoPut(img, ph+48, 8, 8)
	// .dynamic
	vdsoDynEnt(img, 0, 4, vdsoHash)
	vdsoDynEnt(img, 1, 5, vdsoStrtab)
	vdsoDynEnt(img, 2, 6, vdsoSymtab)
	vdsoDynEnt(img, 3, 10, uint64(len(vdsoStrings)))
	vdsoDynEnt(img, 4, 11, 24)
	vdsoDynEnt(img, 5, 0x6ffffff0, vdsoVersym) // DT_VERSYM
	vdsoDynEnt(img, 6, 0x6ffffffc, vdsoVerdef) // DT_VERDEF
	vdsoDynEnt(img, 7, 0x6ffffffd, 2)          // DT_VERDEFNUM
	vdsoDynEnt(img, 8, 0, 0)                   // DT_NULL
	// SysV hash: one bucket holding symbol 1, chains end at 0.
	vdsoPut(img, vdsoHash, 1, 4)    // nbucket
	vdsoPut(img, vdsoHash+4, 2, 4)  // nchain = number of symbols
	vdsoPut(img, vdsoHash+8, 1, 4)  // bucket[0]
	vdsoPut(img, vdsoHash+12, 0, 4) // chain[0]
	vdsoPut(img, vdsoHash+16, 0, 4) // chain[1]
	// .gnu.version: symbol 1 has version index 2 (LINUX_2.6.39)
	vdsoPut(img, vdsoVersym+2, 2, 2)
	// .dynstr
	for i := 0; i < len(vdsoStrings); i++ {
		vdsoPut(img, vdsoStrtab+uintptr(i), uint64(vdsoStrings[i]), 1)
	}
	// .dynsym[1]: GLOBAL FUNC in the text (section index 1), at the code
	sym := uintptr(vdsoSymtab + 24)
	vdsoPut(img, sym, vdsoStrSym, 4)
	vdsoPut(img, sym+4, 1<<4|2, 1) // STB_GLOBAL, STT_FUNC
	vdsoPut(img, sym+6, 1, 2)
	vdsoPut(img, sym+8, vdsoCodeOff, 8)
	// .gnu.version_d: the base (soname) and LINUX_2.6.39
	vdsoVerdefEnt(img, 0, 1, 1, vdsoStrSo, elfHash("linux-vdso.so.1"), 28)
	vdsoVerdefEnt(img, 1, 0, 2, vdsoStrVer, elfHash("LINUX_2.6.39"), 0)
	// data block
	vdsoPut(img, vdsoDataOff, boot, 8)
	vdsoPut(img, vdsoDataOff+8, freq, 8)
	vdsoPut(img, vdsoDataOff+16, realBase, 8)
	// code: vdsoText up to and including its end marker
	src := vdsoTextPC()
	for off := uintptr(0); off < vdsoCodeMax; off += 4 {
		w := *(*uint32)(unsafe.Pointer(src + off))
		*(*uint32)(unsafe.Pointer(img + vdsoCodeOff + off)) = w
		if w == vdsoEndMark {
			return true
		}
	}
	return false
}

// vdsoSetup builds the vDSO page and maps it; returns its address for
// AT_SYSINFO_EHDR, or 0 (no vDSO: the runtime then traps for the clock, as
// SHIM.md requires instead of a fake AT_SYSINFO_EHDR).
//
//go:nosplit
func vdsoSetup() uintptr {
	pa := allocFrame()
	if pa == 0 {
		return 0
	}
	if !vdsoFill(p2v(pa), bootCount, cntFreq, realtimeBase) {
		logs("vDSO: code larger than its slot; not offered")
		return 0
	}
	vdsoSyncCode(p2v(pa), vdsoSize)
	if !mapPage(ttbr1Root, vdsoVA, pa, attrNormalRO&^arm64.PTEPXN) {
		return 0
	}
	arm64.ICacheInvalidateAll()
	return vdsoVA
}

// ClockParams are the constants of the shim's clock: nanoseconds since its
// boot are ticksToNs(CNTVCT - boot), CLOCK_REALTIME is that plus realBase.
func ClockParams() (boot, freq, realBase uint64) { return bootCount, cntFreq, realtimeBase }

// MonoNs is the time since the shim's boot.
func MonoNs() uint64 { return monoNs() }
