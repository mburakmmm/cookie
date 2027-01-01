#include "textflag.h"

// walk is what the tests step through and put a breakpoint into: 6 instructions.
TEXT ·walk(SB),NOSPLIT|NOFRAME,$0
	ADDQ	$1, AX
	ADDQ	$2, AX
	XORQ	CX, CX
	ADDQ	$4, AX
	MOVQ	AX, DX
	RET

TEXT ·trapme(SB),NOSPLIT|NOFRAME,$0
	BYTE	$0xcc
	RET

// handler counts, and keeps the number.
TEXT ·handler(SB),NOSPLIT|NOFRAME,$0
	LEAQ	·got(SB), R9
	MOVQ	DI, 0(R9)
	INCQ	8(R9)
	MOVL	8(SI), AX
	MOVQ	AX, 16(R9)
	RET

TEXT restorer<>(SB),NOSPLIT|NOFRAME,$0
	MOVQ	$15, AX
	SYSCALL

TEXT ·callWalk(SB),NOSPLIT,$16
	MOVQ	$0, AX
	CALL	·walk(SB)
	RET

TEXT ·addrs(SB),NOSPLIT,$0-32
	LEAQ	·handler(SB), AX
	MOVQ	AX, h+0(FP)
	LEAQ	restorer<>(SB), AX
	MOVQ	AX, r+8(FP)
	LEAQ	·walk(SB), AX
	MOVQ	AX, w+16(FP)
	LEAQ	·trapme(SB), AX
	MOVQ	AX, t+24(FP)
	RET

// threadOf makes a thread that ends with 5.
TEXT ·threadOf(SB),NOSPLIT,$0-16
	MOVQ	flags+0(FP), DI
	MOVQ	stack+8(FP), SI
	XORQ	DX, DX
	XORQ	R10, R10
	XORQ	R8, R8
	MOVQ	$56, AX
	SYSCALL
	TESTQ	AX, AX
	JNZ	done
	MOVQ	$5, DI
	MOVQ	$60, AX
	SYSCALL
done:
	RET
