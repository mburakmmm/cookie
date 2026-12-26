#include "textflag.h"

// uvdsoText is the code of the user vDSO (vdso.go): copied into its page,
// position independent, C ABI (R0-R9 only, no stack). Every function ends
// with the BRK marker; the next one starts right after it. The data block
// (the [vvar] page) is the page after the code's: +0 sequence count, +4
// "realtime usable", +8 boot count, +16 frequency, +24 monotonic offset,
// +32 realtime offset (both in ns, added to the time since the shim's boot
// computed exactly as the shim does).

TEXT ·uvdsoText(SB),NOSPLIT|NOFRAME,$0-0
	// int __kernel_clock_gettime(clockid_t, struct timespec *)
	CMP	$7, R0
	BHI	gtslow		// also every negative (CPU-clock) id
	CMP	$2, R0
	BEQ	gtslow
	CMP	$3, R0
	BEQ	gtslow
	MOVD	$0, R7		// R7: realtime?
	CMP	$5, R0
	BEQ	gtreal
	CBNZ	R0, gtread
gtreal:
	MOVD	$1, R7
gtread:
	ADR	gtread, R9
	AND	$~0xfff, R9, R9
	ADD	$0x1000, R9, R9
gtretry:
	LDARW	(R9), R8
	TBNZ	$0, R8, gtretry
	ISB	$15
	MRS	CNTVCT_EL0, R2
	MOVD	8(R9), R3
	SUB	R3, R2, R2
	MOVD	16(R9), R3
	UDIV	R3, R2, R4
	MSUB	R3, R2, R4, R5
	MOVD	$0xca00, R6
	MOVK	$(0x3b9a<<16), R6
	MUL	R6, R5, R5
	UDIV	R3, R5, R5
	MADD	R6, R5, R4, R2
	CBNZ	R7, gtroff
	MOVD	24(R9), R3
	B	gtadd
gtroff:
	MOVWU	4(R9), R3
	CBZW	R3, gtslow
	MOVD	32(R9), R3
gtadd:
	ADD	R3, R2, R2
	DMB	$0x9		// ishld
	MOVWU	(R9), R3
	CMPW	R3, R8
	BNE	gtretry
	UDIV	R6, R2, R3
	MSUB	R6, R2, R3, R4
	MOVD	R3, 0(R1)
	MOVD	R4, 8(R1)
	MOVD	$0, R0
	RET
gtslow:
	MOVD	$113, R8
	SVC
	RET
	WORD	$0xd4224680

	// int __kernel_gettimeofday(struct timeval *, struct timezone *)
	CBNZ	R1, tdslow	// the zone: ask the kernel
	CBZ	R0, tdslow
tdread:
	ADR	tdread, R9
	AND	$~0xfff, R9, R9
	ADD	$0x1000, R9, R9
tdretry:
	LDARW	(R9), R8
	TBNZ	$0, R8, tdretry
	ISB	$15
	MRS	CNTVCT_EL0, R2
	MOVD	8(R9), R3
	SUB	R3, R2, R2
	MOVD	16(R9), R3
	UDIV	R3, R2, R4
	MSUB	R3, R2, R4, R5
	MOVD	$0xca00, R6
	MOVK	$(0x3b9a<<16), R6
	MUL	R6, R5, R5
	UDIV	R3, R5, R5
	MADD	R6, R5, R4, R2
	MOVWU	4(R9), R3
	CBZW	R3, tdslow
	MOVD	32(R9), R3
	ADD	R3, R2, R2
	DMB	$0x9
	MOVWU	(R9), R3
	CMPW	R3, R8
	BNE	tdretry
	UDIV	R6, R2, R3
	MSUB	R6, R2, R3, R4
	MOVD	$1000, R5
	UDIV	R5, R4, R4
	MOVD	R3, 0(R0)
	MOVD	R4, 8(R0)
	MOVD	$0, R0
	RET
tdslow:
	MOVD	$169, R8
	SVC
	RET
	WORD	$0xd4224680

	// int __kernel_clock_getres(clockid_t, struct timespec *)
	MOVD	$114, R8
	SVC
	RET
	WORD	$0xd4224680

	// __kernel_rt_sigreturn: unwinders know a signal frame by exactly
	// these two instructions
	WORD	$0xd2801168	// mov x8, #139
	WORD	$0xd4000001	// svc #0
	WORD	$0xd4224680
	WORD	$0

// func uvdsoTextPC() uintptr
TEXT ·uvdsoTextPC(SB),NOSPLIT|NOFRAME,$0-8
	MOVD	$·uvdsoText(SB), R0
	MOVD	R0, ret+0(FP)
	RET

// func uvdsoCall(fn, a0, a1 uintptr) int64  -- host test: a call as from C
TEXT ·uvdsoCall(SB),NOSPLIT,$16-32
	MOVD	fn+0(FP), R10
	MOVD	a0+8(FP), R0
	MOVD	a1+16(FP), R1
	CALL	(R10)
	MOVD	R0, ret+24(FP)
	RET
