#include "textflag.h"

// Test-only assembly: registers a trap or a context switch must keep.

// func readTPIDR() uint64  -- the thread's second TLS word (the first is
// g's; the runtime uses no other without cgo): the FS base leads to it.
TEXT ·readTPIDR(SB),NOSPLIT|NOFRAME,$0-8
	MOVQ	0(FS), AX
	MOVQ	AX, ret+0(FP)
	RET

// func writeTPIDR(v uint64)
TEXT ·writeTPIDR(SB),NOSPLIT|NOFRAME,$0-8
	MOVQ	v+0(FP), AX
	MOVQ	AX, 0(FS)
	RET

// func fpSpin(seed uint64, rounds int) uint64
// Keeps live values in X4-X14, and in the upper halves of Y8-Y10 where there
// is AVX, across a long computation; any register corruption by a context
// switch changes the result.
TEXT ·fpSpin(SB),NOSPLIT,$0-24
	MOVQ	seed+0(FP), AX
	MOVQ	rounds+8(FP), CX
	MOVQ	AX, X4
	PUNPCKLQDQ	X4, X4
	MOVOU	X4, X5
	MOVOU	X4, X6
	MOVOU	X4, X14
	MOVQ	$0x9e3779b97f4a7c15, DX
	MOVQ	DX, X7
	PUNPCKLQDQ	X7, X7
	CMPB	·hasAVX(SB), $0
	JNE	avx
loop:
	PADDQ	X7, X4
	PXOR	X4, X5
	PADDQ	X5, X6
	PXOR	X6, X14
	DECQ	CX
	JNZ	loop
fold:
	PXOR	X14, X5
	MOVQ	X5, AX
	PSRLDQ	$8, X5
	MOVQ	X5, DX
	XORQ	DX, AX
	MOVQ	AX, ret+16(FP)
	RET
avx:
	VINSERTF128	$1, X4, Y7, Y8	// upper: the seed, lower: the constant
	VINSERTF128	$1, X7, Y4, Y9
aloop:
	PADDQ	X7, X4
	PXOR	X4, X5
	PADDQ	X5, X6
	PXOR	X6, X14
	VXORPS	Y8, Y9, Y10
	VPERM2F128	$1, Y9, Y9, Y8	// halves exchanged
	VPERM2F128	$1, Y10, Y10, Y9
	DECQ	CX
	JNZ	aloop
	VEXTRACTF128	$1, Y9, X11
	VEXTRACTF128	$1, Y8, X12
	VZEROUPPER
	PXOR	X11, X5
	PXOR	X12, X5
	JMP	fold

// func regSpin(seed uint64, rounds int) uint64
// Loads seed+2.. into the general registers, spins, then folds them: any
// corruption by a trap or signal frame changes the result (R14 is g, BP the
// frame pointer; AX and CX are seed and counter).
TEXT ·regSpin(SB),NOSPLIT,$0-24
	MOVQ	seed+0(FP), AX
	MOVQ	rounds+8(FP), CX
	LEAQ	2(AX), BX
	LEAQ	3(AX), DX
	LEAQ	4(AX), SI
	LEAQ	5(AX), DI
	LEAQ	6(AX), R8
	LEAQ	7(AX), R9
	LEAQ	8(AX), R10
	LEAQ	9(AX), R11
	LEAQ	10(AX), R12
	LEAQ	11(AX), R13
	LEAQ	12(AX), R15
rloop:
	DECQ	CX
	JNZ	rloop
	MOVQ	BX, AX
	XORQ	DX, AX
	XORQ	SI, AX
	XORQ	DI, AX
	XORQ	R8, AX
	XORQ	R9, AX
	XORQ	R10, AX
	XORQ	R11, AX
	XORQ	R12, AX
	XORQ	R13, AX
	XORQ	R15, AX
	MOVQ	AX, ret+16(FP)
	RET

// func udf()  -- executes an undefined instruction (SIGILL test).
TEXT ·udf(SB),NOSPLIT|NOFRAME,$0-0
	UD2
	RET
