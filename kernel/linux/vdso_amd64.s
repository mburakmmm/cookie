#include "textflag.h"

// uvdsoText is the code of the user vDSO (vdso.go): copied into its page,
// position independent, C ABI (AX, CX, DX, DI, SI, R8-R11 only, no stack).
// Every function ends with the end mark (vdsoMark); the next one starts
// right after it. The data block (the [vvar] page) is the page after the
// code's: +0 sequence count, +4 "realtime usable", +8 boot count, +16
// frequency, +24 monotonic offset, +32 realtime offset (both in ns, added to
// the time since the shim's boot computed exactly as the shim does).

#define ENDMARK \
	LONG	$0x1c000b0f; \
	LONG	$0x51c0d1c0

// DATA: R9 = the data page. (LEAQ 0(PC), R9: the assembler has no form for it)
#define DATA \
	BYTE $0x4c; BYTE $0x8d; BYTE $0x0d; LONG $0; \
	ANDQ	$~0xfff, R9; \
	ADDQ	$0x1000, R9

// SINCEBOOT: AX = ns since the shim's boot, R11 = 1e9. Changes CX, DX, R10.
#define SINCEBOOT \
	LFENCE; \
	RDTSC; \
	SHLQ	$32, DX; \
	ORQ	DX, AX; \
	SUBQ	8(R9), AX; \
	MOVQ	16(R9), CX; \
	XORL	DX, DX; \
	DIVQ	CX; \
	MOVQ	AX, R10; \
	MOVQ	DX, AX; \
	MOVQ	$1000000000, R11; \
	MULQ	R11; \
	DIVQ	CX; \
	IMULQ	R11, R10; \
	ADDQ	R10, AX

TEXT ·uvdsoText(SB),NOSPLIT|NOFRAME,$0-0
	// int __vdso_clock_gettime(clockid_t, struct timespec *)
	CMPL	DI, $7
	JHI	gtslow		// also every negative (CPU-clock) id
	CMPL	DI, $2
	JEQ	gtslow
	CMPL	DI, $3
	JEQ	gtslow
	DATA
gtretry:
	MOVL	(R9), R8
	TESTL	$1, R8
	JNZ	gtretry
	SINCEBOOT
	TESTL	DI, DI
	JZ	gtreal
	CMPL	DI, $5
	JEQ	gtreal
	ADDQ	24(R9), AX
	JMP	gtcheck
gtreal:
	CMPL	4(R9), $0
	JEQ	gtslow
	ADDQ	32(R9), AX
gtcheck:
	CMPL	(R9), R8	// (loads are seen in order)
	JNE	gtretry
	XORL	DX, DX
	DIVQ	R11
	MOVQ	AX, 0(SI)
	MOVQ	DX, 8(SI)
	XORL	AX, AX
	RET
gtslow:
	MOVL	$228, AX
	SYSCALL
	RET
	ENDMARK

	// int __vdso_gettimeofday(struct timeval *, struct timezone *)
	TESTQ	SI, SI	// the zone: ask the kernel
	JNZ	tdslow
	TESTQ	DI, DI
	JZ	tdslow
	DATA
tdretry:
	MOVL	(R9), R8
	TESTL	$1, R8
	JNZ	tdretry
	SINCEBOOT
	CMPL	4(R9), $0
	JEQ	tdslow
	ADDQ	32(R9), AX
	CMPL	(R9), R8
	JNE	tdretry
	XORL	DX, DX
	DIVQ	R11
	MOVQ	AX, 0(DI)
	MOVQ	DX, AX
	XORL	DX, DX
	MOVL	$1000, CX
	DIVQ	CX
	MOVQ	AX, 8(DI)
	XORL	AX, AX
	RET
tdslow:
	MOVL	$96, AX
	SYSCALL
	RET
	ENDMARK

	// int __vdso_clock_getres(clockid_t, struct timespec *)
	MOVL	$229, AX
	SYSCALL
	RET
	ENDMARK

	// time_t __vdso_time(time_t *)
	MOVL	$201, AX
	SYSCALL
	RET
	ENDMARK

	// long __vdso_getcpu(unsigned *, unsigned *, void *)
	MOVL	$309, AX
	SYSCALL
	RET
	ENDMARK

// func uvdsoTextPC() uintptr
TEXT ·uvdsoTextPC(SB),NOSPLIT|NOFRAME,$0-8
	MOVQ	$·uvdsoText(SB), AX
	MOVQ	AX, ret+0(FP)
	RET

// func uvdsoCall(fn, a0, a1 uintptr) int64  -- host test: a call as from C
TEXT ·uvdsoCall(SB),NOSPLIT,$16-32
	MOVQ	fn+0(FP), AX
	MOVQ	a0+8(FP), DI
	MOVQ	a1+16(FP), SI
	CALL	AX
	MOVQ	AX, ret+24(FP)
	RET
