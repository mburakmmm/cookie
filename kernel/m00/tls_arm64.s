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
