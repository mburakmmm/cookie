package arm64

import "testing"

func TestHWCAPFromID(t *testing.T) {
	// ISAR0: AES=2 (PMULL), SHA1=1, SHA2=2 (SHA512), CRC32=1, Atomic=2, SHA3=1, RNDR=1
	isar0 := uint64(2)<<4 | 1<<8 | 2<<12 | 1<<16 | 2<<20 | 1<<32 | 1<<60
	isar1 := uint64(1) << 36 // SB
	pfr0 := uint64(1) << 48  // FP=0, AdvSIMD=0 (implemented), DIT=1
	got := HWCAPFromID(isar0, isar1, pfr0)
	want := uint64(HWCAP_FP | HWCAP_ASIMD | HWCAP_AES | HWCAP_PMULL | HWCAP_SHA1 | HWCAP_SHA2 |
		HWCAP_SHA512 | HWCAP_CRC32 | HWCAP_ATOMICS | HWCAP_SHA3 | HWCAP_DIT | HWCAP_SB | HWCAP_CPUID)
	if got != want {
		t.Fatalf("hwcap %#x want %#x", got, want)
	}
	// FP/AdvSIMD not implemented (0xF), no optional features.
	if got := HWCAPFromID(0, 0, 0xf<<16|0xf<<20); got != HWCAP_CPUID {
		t.Fatalf("minimal hwcap %#x", got)
	}
	// AES=1 without PMULL, SHA2=1 without SHA512, Atomic=1 (not LSE).
	got = HWCAPFromID(1<<4|1<<12|1<<20, 0, 0)
	if got&HWCAP_PMULL != 0 || got&HWCAP_SHA512 != 0 || got&HWCAP_ATOMICS != 0 || got&HWCAP_AES == 0 {
		t.Fatalf("partial hwcap %#x", got)
	}
	if !HasRNDR(isar0) || HasRNDR(0) {
		t.Fatal("RNDR detection")
	}
}
