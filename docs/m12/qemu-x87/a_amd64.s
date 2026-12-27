#include "textflag.h"
// func fstt(p unsafe.Pointer, v *float64)
TEXT ·fstt(SB),NOSPLIT,$0-16
	MOVQ	p+0(FP), AX
	MOVQ	v+8(FP), BX
	FMOVD	(BX), F0
	BYTE $0xDB; BYTE $0x38	// fstpt (%rax)
	RET
// func fldt(p unsafe.Pointer) float64
TEXT ·fldt(SB),NOSPLIT,$0-16
	MOVQ	p+0(FP), AX
	BYTE $0xDB; BYTE $0x28	// fldt (%rax)
	FMOVDP	F0, ret+8(FP)
	RET
