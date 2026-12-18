// Narrow ARM64 system-register / barrier primitives for the shim.
// All are NOSPLIT|NOFRAME leaf functions (ABI0) usable from trap context.

#include "textflag.h"

// func ReadCNTVCT() uint64
TEXT ·ReadCNTVCT(SB),NOSPLIT|NOFRAME,$0-8
	ISB	$15
	MRS	CNTVCT_EL0, R0
	MOVD	R0, ret+0(FP)
	RET

// func ReadCNTFRQ() uint64
TEXT ·ReadCNTFRQ(SB),NOSPLIT|NOFRAME,$0-8
	MRS	CNTFRQ_EL0, R0
	MOVD	R0, ret+0(FP)
	RET

// func ReadIDAA64ISAR0() uint64
TEXT ·ReadIDAA64ISAR0(SB),NOSPLIT|NOFRAME,$0-8
	MRS	ID_AA64ISAR0_EL1, R0
	MOVD	R0, ret+0(FP)
	RET

// func ReadIDAA64ISAR1() uint64
TEXT ·ReadIDAA64ISAR1(SB),NOSPLIT|NOFRAME,$0-8
	MRS	ID_AA64ISAR1_EL1, R0
	MOVD	R0, ret+0(FP)
	RET

// func ReadIDAA64PFR0() uint64
TEXT ·ReadIDAA64PFR0(SB),NOSPLIT|NOFRAME,$0-8
	MRS	ID_AA64PFR0_EL1, R0
	MOVD	R0, ret+0(FP)
	RET

// func ReadMIDR() uint64
TEXT ·ReadMIDR(SB),NOSPLIT|NOFRAME,$0-8
	MRS	MIDR_EL1, R0
	MOVD	R0, ret+0(FP)
	RET

// func ReadTTBR0() uint64
TEXT ·ReadTTBR0(SB),NOSPLIT|NOFRAME,$0-8
	MRS	TTBR0_EL1, R0
	MOVD	R0, ret+0(FP)
	RET

// func RNDR() (v uint64, ok bool)
// FEAT_RNG: on failure NZCV = 0b0100 (Z set) and the result is 0.
TEXT ·RNDR(SB),NOSPLIT|NOFRAME,$0-9
	MRS	RNDR, R0
	CSET	NE, R1
	MOVD	R0, v+0(FP)
	MOVB	R1, ok+8(FP)
	RET

// func SetTPIDREL1(v uint64)
TEXT ·SetTPIDREL1(SB),NOSPLIT|NOFRAME,$0-8
	MOVD	v+0(FP), R0
	MSR	R0, TPIDR_EL1
	RET

// func ReadTPIDREL1() uint64
TEXT ·ReadTPIDREL1(SB),NOSPLIT|NOFRAME,$0-8
	MRS	TPIDR_EL1, R0
	MOVD	R0, ret+0(FP)
	RET

// func TLBIVA(va uint64)  -- invalidate one VA (all ASIDs, last level not assumed), inner shareable.
TEXT ·TLBIVA(SB),NOSPLIT|NOFRAME,$0-8
	MOVD	va+0(FP), R0
	DSB	$0xa	// ishst
	LSR	$12, R0, R0
	TLBI	VAAE1IS, R0
	DSB	$0xb	// ish
	ISB	$15
	RET

// func TLBIAll()
TEXT ·TLBIAll(SB),NOSPLIT|NOFRAME,$0-0
	DSB	$0xa
	TLBI	VMALLE1IS
	DSB	$0xb
	ISB	$15
	RET

// func PTEStoreBarrier() -- make a new valid descriptor visible to the walker.
TEXT ·PTEStoreBarrier(SB),NOSPLIT|NOFRAME,$0-0
	DSB	$0xa
	ISB	$15
	RET

// func UDiv(a, b uint64) uint64   (b != 0 guaranteed by caller; hardware returns 0 for b == 0)
TEXT ·UDiv(SB),NOSPLIT|NOFRAME,$0-24
	MOVD	a+0(FP), R0
	MOVD	b+8(FP), R1
	UDIV	R1, R0, R2
	MOVD	R2, ret+16(FP)
	RET

// func ZeroPage(va uintptr)  -- 4 KiB, 16-byte aligned.
TEXT ·ZeroPage(SB),NOSPLIT|NOFRAME,$0-8
	MOVD	va+0(FP), R0
	ADD	$4096, R0, R1
loop:
	STP.P	(ZR, ZR), 16(R0)
	CMP	R1, R0
	BLO	loop
	RET

// func CopyPage(dst, src uintptr)
TEXT ·CopyPage(SB),NOSPLIT|NOFRAME,$0-16
	MOVD	dst+0(FP), R0
	MOVD	src+8(FP), R1
	ADD	$4096, R0, R3
cloop:
	LDP.P	16(R1), (R4, R5)
	STP.P	(R4, R5), 16(R0)
	CMP	R3, R0
	BLO	cloop
	RET

// func PSCICall(fn, a1, a2, a3 uint64, smc bool) uint64
TEXT ·PSCICall(SB),NOSPLIT|NOFRAME,$0-48
	MOVD	fn+0(FP), R0
	MOVD	a1+8(FP), R1
	MOVD	a2+16(FP), R2
	MOVD	a3+24(FP), R3
	MOVBU	smc+32(FP), R4
	CBNZ	R4, dosmc
	HVC	$0
	B	done
dosmc:
	SMC	$0
done:
	MOVD	R0, ret+40(FP)
	RET

// func Halt()  -- park this CPU forever (interrupts stay masked).
TEXT ·Halt(SB),NOSPLIT|NOFRAME,$0-0
hl:
	WFI
	B	hl
