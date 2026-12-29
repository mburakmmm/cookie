#include "textflag.h"

// handler keeps the first 32 bytes of the siginfo and has the call return 77.
TEXT ·handler(SB),NOSPLIT|NOFRAME,$0
	MOVD	$·got(SB), R9
	LDP	0(R1), (R10, R11)
	STP	(R10, R11), 0(R9)
	LDP	16(R1), (R10, R11)
	STP	(R10, R11), 16(R9)
	MOVD	184(R2), R10
	MOVD	R10, 32(R9)
	MOVD	$77, R10
	MOVD	R10, 184(R2)
	RET

TEXT ·quiet(SB),NOSPLIT|NOFRAME,$0
	RET

TEXT ·addrs(SB),NOSPLIT,$0-24
	MOVD	$·handler(SB), R0
	MOVD	R0, h+0(FP)
	MOVD	ZR, r+8(FP)
	MOVD	$·quiet(SB), R0
	MOVD	R0, q+16(FP)
	RET
