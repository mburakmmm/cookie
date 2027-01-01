#include "textflag.h"

// walk is what the tests step through and put a breakpoint into: 6 instructions.
TEXT ·walk(SB),NOSPLIT|NOFRAME,$0
	ADD	$1, R0, R0
	ADD	$2, R0, R0
	EOR	R1, R1, R1
	ADD	$4, R0, R0
	MOVD	R0, R2
	RET

TEXT ·trapme(SB),NOSPLIT|NOFRAME,$0
	BRK	$0
	RET

// handler counts, and keeps the number.
TEXT ·handler(SB),NOSPLIT|NOFRAME,$0
	MOVD	$·got(SB), R9
	MOVD	R0, 0(R9)
	MOVD	8(R9), R10
	ADD	$1, R10, R10
	MOVD	R10, 8(R9)
	MOVWU	8(R1), R10
	MOVD	R10, 16(R9)
	RET

TEXT ·callWalk(SB),NOSPLIT,$16
	MOVD	$0, R0
	BL	·walk(SB)
	RET

TEXT ·addrs(SB),NOSPLIT,$0-32
	MOVD	$·handler(SB), R0
	MOVD	R0, h+0(FP)
	MOVD	ZR, r+8(FP)
	MOVD	$·walk(SB), R0
	MOVD	R0, w+16(FP)
	MOVD	$·trapme(SB), R0
	MOVD	R0, t+24(FP)
	RET

// threadOf makes a thread that ends with 5.
TEXT ·threadOf(SB),NOSPLIT,$0-16
	MOVD	flags+0(FP), R0
	MOVD	stack+8(FP), R1
	MOVD	ZR, R2
	MOVD	ZR, R3
	MOVD	ZR, R4
	MOVD	$220, R8
	SVC
	CBNZ	R0, done
	MOVD	$5, R0
	MOVD	$93, R8
	SVC
done:
	RET
