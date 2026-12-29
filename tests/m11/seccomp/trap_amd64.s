#include "textflag.h"

// handler keeps the first 32 bytes of the siginfo and has the call return 77.
TEXT ·handler(SB),NOSPLIT|NOFRAME,$0
	LEAQ	·got(SB), R9
	MOVQ	0(SI), AX
	MOVQ	AX, 0(R9)
	MOVQ	8(SI), AX
	MOVQ	AX, 8(R9)
	MOVQ	16(SI), AX
	MOVQ	AX, 16(R9)
	MOVQ	24(SI), AX
	MOVQ	AX, 24(R9)
	MOVQ	144(DX), AX
	MOVQ	AX, 32(R9)
	MOVQ	$77, 144(DX)
	RET

TEXT restorer<>(SB),NOSPLIT|NOFRAME,$0
	MOVQ	$15, AX
	SYSCALL

TEXT ·quiet(SB),NOSPLIT|NOFRAME,$0
	RET

TEXT ·addrs(SB),NOSPLIT,$0-24
	LEAQ	·handler(SB), AX
	MOVQ	AX, h+0(FP)
	LEAQ	restorer<>(SB), AX
	MOVQ	AX, r+8(FP)
	LEAQ	·quiet(SB), AX
	MOVQ	AX, q+16(FP)
	RET
