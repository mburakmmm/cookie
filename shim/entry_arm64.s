// Cookie Shim exception entry (ARM64). See docs/adr/0001-el1t-runtime-domain.md.
//
// The stock Go runtime runs at EL1t (EL1 using SP_EL0). Exceptions from it
// arrive at the "current EL, SP0" vector group and execute on SP_EL1, a
// dedicated per-CPU trap stack, so the goroutine stack (Go's arm64 frames
// store below SP) is never touched. Registers are saved into the current
// thread context addressed by TPIDR_EL1; the Go dispatcher (nosplit, no
// allocation, verified by cmd/shimcheck) may switch TPIDR_EL1 to another
// thread before the common restore path executes ERET.
//
// Exceptions from EL0 (M03 user processes) arrive at the "lower EL, AArch64"
// group, also on SP_EL1, with TPIDR_EL1 = the user task's context, and use
// the same save/restore path. AArch32 EL0 is never entered: fatal.
//
// Exceptions taken while already on SP_EL1 ("current EL, SPx") are nested
// faults inside the shim: they switch to this CPU's emergency stack and
// nested-context slot (indexed by MPIDR Aff0) and are fatal.

#include "textflag.h"
#include "ctx_arm64.h"

// Vector table: 16 entries of 0x80 bytes, 2 KiB aligned (VBAR_EL1). Each
// entry is a single branch to a per-vector stub so no register or SP state
// changes inside the table itself.
TEXT ·vectors(SB),NOSPLIT|NOFRAME,$0
	PCALIGN	$2048
	JMP	·vec_sp0Sync(SB)	// 0x000
	PCALIGN	$128
	JMP	·vec_sp0IRQ(SB)	// 0x080
	PCALIGN	$128
	JMP	·vec_sp0FIQ(SB)	// 0x100
	PCALIGN	$128
	JMP	·vec_sp0SError(SB)	// 0x180
	PCALIGN	$128
	JMP	·vec_spxSync(SB)	// 0x200
	PCALIGN	$128
	JMP	·vec_spxIRQ(SB)	// 0x280
	PCALIGN	$128
	JMP	·vec_spxFIQ(SB)	// 0x300
	PCALIGN	$128
	JMP	·vec_spxSError(SB)	// 0x380
	PCALIGN	$128
	JMP	·vec_lower0(SB)	// 0x400
	PCALIGN	$128
	JMP	·vec_lower1(SB)	// 0x480
	PCALIGN	$128
	JMP	·vec_lower2(SB)	// 0x500
	PCALIGN	$128
	JMP	·vec_lower3(SB)	// 0x580
	PCALIGN	$128
	JMP	·vec_lower4(SB)	// 0x600
	PCALIGN	$128
	JMP	·vec_lower5(SB)	// 0x680
	PCALIGN	$128
	JMP	·vec_lower6(SB)	// 0x700
	PCALIGN	$128
	JMP	·vec_lower7(SB)	// 0x780

TEXT ·vec_sp0Sync(SB),NOSPLIT|NOFRAME,$0
	SUB	$16, RSP
	STP	(R0, R1), (RSP)
	MOVD	$KIND_SP0_SYNC, R0
	MRS	TPIDR_EL1, R1
	JMP	·commonEntry(SB)

TEXT ·vec_sp0IRQ(SB),NOSPLIT|NOFRAME,$0
	SUB	$16, RSP
	STP	(R0, R1), (RSP)
	MOVD	$KIND_SP0_IRQ, R0
	MRS	TPIDR_EL1, R1
	JMP	·commonEntry(SB)

TEXT ·vec_sp0FIQ(SB),NOSPLIT|NOFRAME,$0
	SUB	$16, RSP
	STP	(R0, R1), (RSP)
	MOVD	$KIND_SP0_FIQ, R0
	MRS	TPIDR_EL1, R1
	JMP	·commonEntry(SB)

TEXT ·vec_sp0SError(SB),NOSPLIT|NOFRAME,$0
	SUB	$16, RSP
	STP	(R0, R1), (RSP)
	MOVD	$KIND_SP0_SERROR, R0
	MRS	TPIDR_EL1, R1
	JMP	·commonEntry(SB)

TEXT ·vec_spxSync(SB),NOSPLIT|NOFRAME,$0
	MSR	R0, TPIDRRO_EL0
	MSR	R1, TPIDR_EL1	// fatal path: the thread pointer is not used again
	MRS	MPIDR_EL1, R0
	AND	$7, R0	// Aff0 = CPU slot (QEMU virt GICv3: unique for <= 8 CPUs)
	MOVD	$·emergencyStacks+EMERG_STACK_SIZE(SB), R1
	ADD	R0<<14, R1, R1	// + slot * EMERG_STACK_SIZE
	MOVD	R1, RSP
	MOVD	$·nestedCtxs(SB), R1
	ADD	R0<<10, R1, R1	// + slot * NESTED_CTX_SLOT
	SUB	$16, RSP
	MRS	TPIDRRO_EL0, R0
	MOVD	R0, (RSP)
	MRS	TPIDR_EL1, R0
	MOVD	R0, 8(RSP)
	MOVD	$KIND_SPX_SYNC, R0
	JMP	·commonEntry(SB)

TEXT ·vec_spxIRQ(SB),NOSPLIT|NOFRAME,$0
	MSR	R0, TPIDRRO_EL0
	MSR	R1, TPIDR_EL1	// fatal path: the thread pointer is not used again
	MRS	MPIDR_EL1, R0
	AND	$7, R0	// Aff0 = CPU slot (QEMU virt GICv3: unique for <= 8 CPUs)
	MOVD	$·emergencyStacks+EMERG_STACK_SIZE(SB), R1
	ADD	R0<<14, R1, R1	// + slot * EMERG_STACK_SIZE
	MOVD	R1, RSP
	MOVD	$·nestedCtxs(SB), R1
	ADD	R0<<10, R1, R1	// + slot * NESTED_CTX_SLOT
	SUB	$16, RSP
	MRS	TPIDRRO_EL0, R0
	MOVD	R0, (RSP)
	MRS	TPIDR_EL1, R0
	MOVD	R0, 8(RSP)
	MOVD	$KIND_SPX_IRQ, R0
	JMP	·commonEntry(SB)

TEXT ·vec_spxFIQ(SB),NOSPLIT|NOFRAME,$0
	MSR	R0, TPIDRRO_EL0
	MSR	R1, TPIDR_EL1	// fatal path: the thread pointer is not used again
	MRS	MPIDR_EL1, R0
	AND	$7, R0	// Aff0 = CPU slot (QEMU virt GICv3: unique for <= 8 CPUs)
	MOVD	$·emergencyStacks+EMERG_STACK_SIZE(SB), R1
	ADD	R0<<14, R1, R1	// + slot * EMERG_STACK_SIZE
	MOVD	R1, RSP
	MOVD	$·nestedCtxs(SB), R1
	ADD	R0<<10, R1, R1	// + slot * NESTED_CTX_SLOT
	SUB	$16, RSP
	MRS	TPIDRRO_EL0, R0
	MOVD	R0, (RSP)
	MRS	TPIDR_EL1, R0
	MOVD	R0, 8(RSP)
	MOVD	$KIND_SPX_FIQ, R0
	JMP	·commonEntry(SB)

TEXT ·vec_spxSError(SB),NOSPLIT|NOFRAME,$0
	MSR	R0, TPIDRRO_EL0
	MSR	R1, TPIDR_EL1	// fatal path: the thread pointer is not used again
	MRS	MPIDR_EL1, R0
	AND	$7, R0	// Aff0 = CPU slot (QEMU virt GICv3: unique for <= 8 CPUs)
	MOVD	$·emergencyStacks+EMERG_STACK_SIZE(SB), R1
	ADD	R0<<14, R1, R1	// + slot * EMERG_STACK_SIZE
	MOVD	R1, RSP
	MOVD	$·nestedCtxs(SB), R1
	ADD	R0<<10, R1, R1	// + slot * NESTED_CTX_SLOT
	SUB	$16, RSP
	MRS	TPIDRRO_EL0, R0
	MOVD	R0, (RSP)
	MRS	TPIDR_EL1, R0
	MOVD	R0, 8(RSP)
	MOVD	$KIND_SPX_SERROR, R0
	JMP	·commonEntry(SB)

TEXT ·vec_lower0(SB),NOSPLIT|NOFRAME,$0
	SUB	$16, RSP
	STP	(R0, R1), (RSP)
	MOVD	$KIND_LOWER_SYNC, R0
	MRS	TPIDR_EL1, R1
	JMP	·commonEntry(SB)

TEXT ·vec_lower1(SB),NOSPLIT|NOFRAME,$0
	SUB	$16, RSP
	STP	(R0, R1), (RSP)
	MOVD	$KIND_LOWER_IRQ, R0
	MRS	TPIDR_EL1, R1
	JMP	·commonEntry(SB)

TEXT ·vec_lower2(SB),NOSPLIT|NOFRAME,$0
	SUB	$16, RSP
	STP	(R0, R1), (RSP)
	MOVD	$KIND_LOWER_OTHER, R0
	MRS	TPIDR_EL1, R1
	JMP	·commonEntry(SB)

TEXT ·vec_lower3(SB),NOSPLIT|NOFRAME,$0
	SUB	$16, RSP
	STP	(R0, R1), (RSP)
	MOVD	$KIND_LOWER_OTHER, R0
	MRS	TPIDR_EL1, R1
	JMP	·commonEntry(SB)

TEXT ·vec_lower4(SB),NOSPLIT|NOFRAME,$0
	MSR	R0, TPIDRRO_EL0
	MSR	R1, TPIDR_EL1	// fatal path: the thread pointer is not used again
	MRS	MPIDR_EL1, R0
	AND	$7, R0	// Aff0 = CPU slot (QEMU virt GICv3: unique for <= 8 CPUs)
	MOVD	$·emergencyStacks+EMERG_STACK_SIZE(SB), R1
	ADD	R0<<14, R1, R1	// + slot * EMERG_STACK_SIZE
	MOVD	R1, RSP
	MOVD	$·nestedCtxs(SB), R1
	ADD	R0<<10, R1, R1	// + slot * NESTED_CTX_SLOT
	SUB	$16, RSP
	MRS	TPIDRRO_EL0, R0
	MOVD	R0, (RSP)
	MRS	TPIDR_EL1, R0
	MOVD	R0, 8(RSP)
	MOVD	$KIND_LOWER_A32, R0
	JMP	·commonEntry(SB)

TEXT ·vec_lower5(SB),NOSPLIT|NOFRAME,$0
	MSR	R0, TPIDRRO_EL0
	MSR	R1, TPIDR_EL1	// fatal path: the thread pointer is not used again
	MRS	MPIDR_EL1, R0
	AND	$7, R0	// Aff0 = CPU slot (QEMU virt GICv3: unique for <= 8 CPUs)
	MOVD	$·emergencyStacks+EMERG_STACK_SIZE(SB), R1
	ADD	R0<<14, R1, R1	// + slot * EMERG_STACK_SIZE
	MOVD	R1, RSP
	MOVD	$·nestedCtxs(SB), R1
	ADD	R0<<10, R1, R1	// + slot * NESTED_CTX_SLOT
	SUB	$16, RSP
	MRS	TPIDRRO_EL0, R0
	MOVD	R0, (RSP)
	MRS	TPIDR_EL1, R0
	MOVD	R0, 8(RSP)
	MOVD	$KIND_LOWER_A32, R0
	JMP	·commonEntry(SB)

TEXT ·vec_lower6(SB),NOSPLIT|NOFRAME,$0
	MSR	R0, TPIDRRO_EL0
	MSR	R1, TPIDR_EL1	// fatal path: the thread pointer is not used again
	MRS	MPIDR_EL1, R0
	AND	$7, R0	// Aff0 = CPU slot (QEMU virt GICv3: unique for <= 8 CPUs)
	MOVD	$·emergencyStacks+EMERG_STACK_SIZE(SB), R1
	ADD	R0<<14, R1, R1	// + slot * EMERG_STACK_SIZE
	MOVD	R1, RSP
	MOVD	$·nestedCtxs(SB), R1
	ADD	R0<<10, R1, R1	// + slot * NESTED_CTX_SLOT
	SUB	$16, RSP
	MRS	TPIDRRO_EL0, R0
	MOVD	R0, (RSP)
	MRS	TPIDR_EL1, R0
	MOVD	R0, 8(RSP)
	MOVD	$KIND_LOWER_A32, R0
	JMP	·commonEntry(SB)

TEXT ·vec_lower7(SB),NOSPLIT|NOFRAME,$0
	MSR	R0, TPIDRRO_EL0
	MSR	R1, TPIDR_EL1	// fatal path: the thread pointer is not used again
	MRS	MPIDR_EL1, R0
	AND	$7, R0	// Aff0 = CPU slot (QEMU virt GICv3: unique for <= 8 CPUs)
	MOVD	$·emergencyStacks+EMERG_STACK_SIZE(SB), R1
	ADD	R0<<14, R1, R1	// + slot * EMERG_STACK_SIZE
	MOVD	R1, RSP
	MOVD	$·nestedCtxs(SB), R1
	ADD	R0<<10, R1, R1	// + slot * NESTED_CTX_SLOT
	SUB	$16, RSP
	MRS	TPIDRRO_EL0, R0
	MOVD	R0, (RSP)
	MRS	TPIDR_EL1, R0
	MOVD	R0, 8(RSP)
	MOVD	$KIND_LOWER_A32, R0
	JMP	·commonEntry(SB)

// commonEntry: R0 = kind, R1 = context base, interrupted R0/R1 at (RSP).
TEXT ·commonEntry(SB),NOSPLIT|NOFRAME,$0
	STP	(R2, R3), 16(R1)
	STP	(R4, R5), 32(R1)
	STP	(R6, R7), 48(R1)
	STP	(R8, R9), 64(R1)
	STP	(R10, R11), 80(R1)
	STP	(R12, R13), 96(R1)
	STP	(R14, R15), 112(R1)
	STP	(R16, R17), 128(R1)
	STP	(R18_PLATFORM, R19), 144(R1)
	STP	(R20, R21), 160(R1)
	STP	(R22, R23), 176(R1)
	STP	(R24, R25), 192(R1)
	STP	(R26, R27), 208(R1)
	STP	(g, R29), 224(R1)
	MOVD	R30, CTX_X30(R1)
	LDP	(RSP), (R2, R3)
	STP	(R2, R3), CTX_X0(R1)
	ADD	$16, RSP
	MRS	SP_EL0, R2
	MRS	ELR_EL1, R3
	STP	(R2, R3), CTX_SP(R1)
	MRS	SPSR_EL1, R2
	MRS	TPIDR_EL0, R3
	STP	(R2, R3), CTX_SPSR(R1)
	MRS	FPSR, R2
	MRS	FPCR, R3
	STP	(R2, R3), CTX_FPSR(R1)
	MRS	ESR_EL1, R2
	MRS	FAR_EL1, R3
	STP	(R2, R3), CTX_ESR(R1)
	ADD	$CTX_Q0, R1, R2
	VST1.P	[V0.D2, V1.D2, V2.D2, V3.D2], 64(R2)
	VST1.P	[V4.D2, V5.D2, V6.D2, V7.D2], 64(R2)
	VST1.P	[V8.D2, V9.D2, V10.D2, V11.D2], 64(R2)
	VST1.P	[V12.D2, V13.D2, V14.D2, V15.D2], 64(R2)
	VST1.P	[V16.D2, V17.D2, V18.D2, V19.D2], 64(R2)
	VST1.P	[V20.D2, V21.D2, V22.D2, V23.D2], 64(R2)
	VST1.P	[V24.D2, V25.D2, V26.D2, V27.D2], 64(R2)
	VST1.P	[V28.D2, V29.D2, V30.D2, V31.D2], 64(R2)
	SUB	$32, RSP
	MOVD	R0, 8(RSP)
	MOVD	R1, 16(RSP)
	CALL	·trapDispatch(SB)
	ADD	$32, RSP
	JMP	·restoreCtx(SB)

// restoreCtx resumes the thread whose context TPIDR_EL1 designates.
TEXT ·restoreCtx(SB),NOSPLIT|NOFRAME,$0
	MRS	TPIDR_EL1, R1
	ADD	$CTX_Q0, R1, R2
	VLD1.P	64(R2), [V0.D2, V1.D2, V2.D2, V3.D2]
	VLD1.P	64(R2), [V4.D2, V5.D2, V6.D2, V7.D2]
	VLD1.P	64(R2), [V8.D2, V9.D2, V10.D2, V11.D2]
	VLD1.P	64(R2), [V12.D2, V13.D2, V14.D2, V15.D2]
	VLD1.P	64(R2), [V16.D2, V17.D2, V18.D2, V19.D2]
	VLD1.P	64(R2), [V20.D2, V21.D2, V22.D2, V23.D2]
	VLD1.P	64(R2), [V24.D2, V25.D2, V26.D2, V27.D2]
	VLD1.P	64(R2), [V28.D2, V29.D2, V30.D2, V31.D2]
	LDP	CTX_FPSR(R1), (R2, R3)
	MSR	R2, FPSR
	MSR	R3, FPCR
	LDP	CTX_SP(R1), (R2, R3)
	MSR	R2, SP_EL0
	MSR	R3, ELR_EL1
	LDP	CTX_SPSR(R1), (R2, R3)
	MSR	R2, SPSR_EL1
	MSR	R3, TPIDR_EL0
	LDP	16(R1), (R2, R3)
	LDP	32(R1), (R4, R5)
	LDP	48(R1), (R6, R7)
	LDP	64(R1), (R8, R9)
	LDP	80(R1), (R10, R11)
	LDP	96(R1), (R12, R13)
	LDP	112(R1), (R14, R15)
	LDP	128(R1), (R16, R17)
	LDP	144(R1), (R18_PLATFORM, R19)
	LDP	160(R1), (R20, R21)
	LDP	176(R1), (R22, R23)
	LDP	192(R1), (R24, R25)
	LDP	208(R1), (R26, R27)
	LDP	224(R1), (g, R29)
	MOVD	CTX_X30(R1), R30
	LDP	CTX_X0(R1), (R0, R1)
	CLREX			// never let a stale exclusive monitor leak across threads
	ERET

// bootEntry is called by the boot stub with the MMU on, running on the boot
// stack (physmap), R0 = bootinfo VA. It installs the shim vectors, runs the
// nosplit bootInit, then enters the stock Go ELF entry point at EL1t.
TEXT ·bootEntry(SB),NOSPLIT|NOFRAME,$0
	MOVD	R0, R19
	MOVD	$·vectors(SB), R1
	MSR	R1, VBAR_EL1
	ISB	$15
	MOVD	ZR, g
	SUB	$32, RSP
	MOVD	R19, 8(RSP)
	CALL	·bootInit(SB)
	MOVD	16(RSP), R0
	ADD	$32, RSP
	CBNZ	R0, bootfail
	MOVD	BI_OUT_SP(R19), R1
	MSR	R1, SP_EL0
	MOVD	BI_ELF_ENTRY(R19), R2
	MSR	R2, ELR_EL1
	MOVD	·runtimeSPSRv(SB), R3	// EL1t; D, A, F masked; IRQ unmasked; PAN if FEAT_PAN (M03)
	MSR	R3, SPSR_EL1
	MOVD	BI_OUT_TRAP_SP(R19), R4
	MOVD	R4, RSP
	MOVD	ZR, R0
	MOVD	ZR, R1
	MOVD	ZR, R2
	MOVD	ZR, R3
	MOVD	ZR, R4
	MOVD	ZR, R5
	MOVD	ZR, R6
	MOVD	ZR, R7
	MOVD	ZR, R8
	MOVD	ZR, R9
	MOVD	ZR, R10
	MOVD	ZR, R11
	MOVD	ZR, R12
	MOVD	ZR, R13
	MOVD	ZR, R14
	MOVD	ZR, R15
	MOVD	ZR, R16
	MOVD	ZR, R17
	MOVD	ZR, R18_PLATFORM
	MOVD	ZR, R19
	MOVD	ZR, R20
	MOVD	ZR, R21
	MOVD	ZR, R22
	MOVD	ZR, R23
	MOVD	ZR, R24
	MOVD	ZR, R25
	MOVD	ZR, R26
	MOVD	ZR, R27
	MOVD	ZR, g
	MOVD	ZR, R29
	MOVD	ZR, R30
	ERET
bootfail:
	WFI
	JMP	bootfail

// finalSwitch abandons the current (possibly deep) stack, switches to the
// dedicated final stack and runs finalMain. Never returns. The indirect call
// is deliberate: the stack is reset, so the caller's nosplit depth does not
// accumulate (cmd/shimcheck allowlists exactly this edge).
TEXT ·finalSwitch(SB),NOSPLIT|NOFRAME,$0
	MOVD	$·finalStack+16384(SB), R0
	MOVD	R0, RSP
	MOVD	$·finalMain(SB), R1
	CALL	(R1)
finalhang:
	WFI
	JMP	finalhang

// secondaryEntry: boot.S secondary_entry branches here with the MMU on,
// RSP = this CPU's trap-stack top and R0 = CPU index. secondaryMain returns
// once a thread has been scheduled onto this CPU; restoreCtx resumes it.
TEXT ·secondaryEntry(SB),NOSPLIT|NOFRAME,$0
	MOVD	$·vectors(SB), R1
	MSR	R1, VBAR_EL1
	ISB	$15
	MOVD	ZR, g
	SUB	$16, RSP
	MOVD	R0, 8(RSP)
	CALL	·secondaryMain(SB)
	ADD	$16, RSP
	JMP	·restoreCtx(SB)

// func secondaryEntryPC() uintptr  -- ABI0 address of secondaryEntry
TEXT ·secondaryEntryPC(SB),NOSPLIT|NOFRAME,$0-8
	MOVD	$·secondaryEntry(SB), R0
	MOVD	R0, ret+0(FP)
	RET

// sigreturnTramp is the return address of a signal handler installed without
// SA_RESTORER (Linux uses the vDSO __kernel_rt_sigreturn for this).
TEXT ·sigreturnTramp(SB),NOSPLIT|NOFRAME,$0
	MOVD	$139, R8	// rt_sigreturn
	SVC
	WORD	$0	// unreachable: udf #0

// func sigreturnTrampPC() uintptr
TEXT ·sigreturnTrampPC(SB),NOSPLIT|NOFRAME,$0-8
	MOVD	$·sigreturnTramp(SB), R0
	MOVD	R0, ret+0(FP)
	RET

// vdsoText is the code of the vDSO's __kernel_clock_gettime (vdso.go): it
// is copied into the vDSO page and runs there, so it is position
// independent (no literal pool, no symbol references) and finds its data
// block at a fixed distance before itself. The stock runtime calls it with
// the C ABI: R0 = clockid, R1 = *timespec, result in R0; it uses R0-R9 and
// no stack. The clocks the shim computes from the virtual counter alone
// (sysClockGettimeImpl: REALTIME[_COARSE], MONOTONIC[_RAW|_COARSE],
// BOOTTIME) are read here with exactly its arithmetic (ticksToNs); any
// other id makes the real clock_gettime call. The BRK after the last RET
// marks the end of the code for the copy and is never executed.
TEXT ·vdsoText(SB),NOSPLIT|NOFRAME,$0-0
vstart:
	CMP	$7, R0
	BHI	fallback	// unsigned: also every negative (CPU-clock) id
	CMP	$2, R0
	BEQ	fallback	// CLOCK_PROCESS_CPUTIME_ID
	CMP	$3, R0
	BEQ	fallback	// CLOCK_THREAD_CPUTIME_ID
	ADR	vstart, R9
	SUB	$0x100, R9, R9	// data: bootCount, cntFreq, realtimeBase (vdsoDataOff)
	ISB	$15
	MRS	CNTVCT_EL0, R2
	MOVD	0(R9), R3
	SUB	R3, R2, R2		// ticks since boot
	MOVD	8(R9), R3		// counter frequency
	UDIV	R3, R2, R4		// s = ticks / freq
	MSUB	R3, R2, R4, R5		// r = ticks - s*freq
	MOVD	$0xca00, R6
	MOVK	$(0x3b9a<<16), R6	// 1e9
	MUL	R6, R5, R5
	UDIV	R3, R5, R5		// r*1e9 / freq
	MADD	R6, R5, R4, R2		// ns = s*1e9 + r*1e9/freq
	CBZ	R0, realtime
	CMP	$5, R0
	BNE	store
realtime:
	MOVD	16(R9), R3
	ADD	R3, R2, R2
store:
	UDIV	R6, R2, R3		// tv_sec
	MSUB	R6, R2, R3, R4		// tv_nsec
	MOVD	R3, 0(R1)
	MOVD	R4, 8(R1)
	MOVD	$0, R0
	RET
fallback:
	MOVD	$113, R8		// clock_gettime
	SVC
	RET
	WORD	$0xd4224680		// brk #0x1234: end marker

// func vdsoTextPC() uintptr
TEXT ·vdsoTextPC(SB),NOSPLIT|NOFRAME,$0-8
	MOVD	$·vdsoText(SB), R0
	MOVD	R0, ret+0(FP)
	RET

// func vdsoCallAt(fn uintptr, id int64, ts *[2]int64) int64  -- host test:
// calls the copied vDSO code as the runtime does (C ABI)
TEXT ·vdsoCallAt(SB),NOSPLIT,$16-32
	MOVD	fn+0(FP), R10
	MOVD	id+8(FP), R0
	MOVD	ts+16(FP), R1
	CALL	(R10)
	MOVD	R0, ret+24(FP)
	RET

// func vdsoSyncCode(va, n uintptr)  -- make code written through a data
// alias visible to instruction fetch: DC CVAU per line, IC IALLUIS.
TEXT ·vdsoSyncCode(SB),NOSPLIT|NOFRAME,$0-16
	MOVD	va+0(FP), R0
	MOVD	n+8(FP), R1
	ADD	R0, R1, R1
	BIC	$63, R0, R0
sync:
	WORD	$0xd50b7b20		// dc cvau, x0
	ADD	$64, R0, R0
	CMP	R1, R0
	BLO	sync
	DSB	$0xb
	WORD	$0xd508711f		// ic ialluis
	DSB	$0xb
	ISB	$15
	RET
