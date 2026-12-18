#include "textflag.h"

// Test-only accessors for the per-thread TLS register (EL0 view of the
// runtime domain's TPIDR_EL0; the Go runtime does not use it without cgo).

// func readTPIDR() uint64
TEXT ·readTPIDR(SB),NOSPLIT|NOFRAME,$0-8
	MRS	TPIDR_EL0, R0
	MOVD	R0, ret+0(FP)
	RET

// func writeTPIDR(v uint64)
TEXT ·writeTPIDR(SB),NOSPLIT|NOFRAME,$0-8
	MOVD	v+0(FP), R0
	MSR	R0, TPIDR_EL0
	RET

// func fpSpin(seed uint64, rounds int) uint64
// Keeps live values in V8-V15 (callee-saved) and V16-V31 across a long
// computation; any register corruption by a context switch changes the result.
TEXT ·fpSpin(SB),NOSPLIT,$0-24
	MOVD	seed+0(FP), R0
	MOVD	rounds+8(FP), R1
	VMOV	R0, V8.D[0]
	VMOV	R0, V8.D[1]
	VMOV	V8.B16, V9.B16
	VMOV	V8.B16, V16.B16
	VMOV	V8.B16, V31.B16
	MOVD	$0x9e3779b97f4a7c15, R2
	VMOV	R2, V10.D[0]
	VMOV	R2, V10.D[1]
loop:
	VADD	V10.D2, V8.D2, V8.D2
	VEOR	V8.B16, V9.B16, V9.B16
	VADD	V9.D2, V16.D2, V16.D2
	VEOR	V16.B16, V31.B16, V31.B16
	SUB	$1, R1
	CBNZ	R1, loop
	VEOR	V31.B16, V9.B16, V9.B16
	VMOV	V9.D[0], R0
	VMOV	V9.D[1], R3
	EOR	R3, R0, R0
	MOVD	R0, ret+16(FP)
	RET

// func regSpin(seed uint64, rounds int) uint64
// Loads seed+k into R2..R17 and R19..R26, spins, then folds them: any
// general-purpose register corruption by a trap or signal frame changes
// the result (R18 platform, R27 REGTMP, R28 g, R29/R30 are left alone).
TEXT ·regSpin(SB),NOSPLIT,$0-24
	MOVD	seed+0(FP), R0
	MOVD	rounds+8(FP), R1
	ADD	$2, R0, R2
	ADD	$3, R0, R3
	ADD	$4, R0, R4
	ADD	$5, R0, R5
	ADD	$6, R0, R6
	ADD	$7, R0, R7
	ADD	$8, R0, R8
	ADD	$9, R0, R9
	ADD	$10, R0, R10
	ADD	$11, R0, R11
	ADD	$12, R0, R12
	ADD	$13, R0, R13
	ADD	$14, R0, R14
	ADD	$15, R0, R15
	ADD	$16, R0, R16
	ADD	$17, R0, R17
	ADD	$19, R0, R19
	ADD	$20, R0, R20
	ADD	$21, R0, R21
	ADD	$22, R0, R22
	ADD	$23, R0, R23
	ADD	$24, R0, R24
	ADD	$25, R0, R25
	ADD	$26, R0, R26
rloop:
	SUB	$1, R1
	CBNZ	R1, rloop
	MOVD	ZR, R0
	EOR	R2, R0
	EOR	R3, R0
	EOR	R4, R0
	EOR	R5, R0
	EOR	R6, R0
	EOR	R7, R0
	EOR	R8, R0
	EOR	R9, R0
	EOR	R10, R0
	EOR	R11, R0
	EOR	R12, R0
	EOR	R13, R0
	EOR	R14, R0
	EOR	R15, R0
	EOR	R16, R0
	EOR	R17, R0
	EOR	R19, R0
	EOR	R20, R0
	EOR	R21, R0
	EOR	R22, R0
	EOR	R23, R0
	EOR	R24, R0
	EOR	R25, R0
	EOR	R26, R0
	MOVD	R0, ret+16(FP)
	RET

// func udf()  -- executes a permanently undefined instruction (SIGILL test).
TEXT ·udf(SB),NOSPLIT|NOFRAME,$0-0
	WORD	$0
	RET
