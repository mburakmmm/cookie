// Narrow ARM64 system-register / barrier primitives for the shim.
// All are NOSPLIT|NOFRAME leaf functions (ABI0) usable from trap context.

#include "textflag.h"

// func ReadCNTVCT() uint64
TEXT ·ReadCNTVCT(SB),NOSPLIT|NOFRAME,$0-8
	ISB	$15
	MRS	CNTVCT_EL0, R0
	MOVD	R0, ret+0(FP)
	RET

// func ReadCNTFRQ() uint64
TEXT ·ReadCNTFRQ(SB),NOSPLIT|NOFRAME,$0-8
	MRS	CNTFRQ_EL0, R0
	MOVD	R0, ret+0(FP)
	RET

// func ReadIDAA64ISAR0() uint64
TEXT ·ReadIDAA64ISAR0(SB),NOSPLIT|NOFRAME,$0-8
	MRS	ID_AA64ISAR0_EL1, R0
	MOVD	R0, ret+0(FP)
	RET

// func ReadIDAA64ISAR1() uint64
TEXT ·ReadIDAA64ISAR1(SB),NOSPLIT|NOFRAME,$0-8
	MRS	ID_AA64ISAR1_EL1, R0
	MOVD	R0, ret+0(FP)
	RET

// func ReadIDAA64PFR0() uint64
TEXT ·ReadIDAA64PFR0(SB),NOSPLIT|NOFRAME,$0-8
	MRS	ID_AA64PFR0_EL1, R0
	MOVD	R0, ret+0(FP)
	RET

// func ReadMIDR() uint64
TEXT ·ReadMIDR(SB),NOSPLIT|NOFRAME,$0-8
	MRS	MIDR_EL1, R0
	MOVD	R0, ret+0(FP)
	RET

// func ReadTTBR0() uint64
TEXT ·ReadTTBR0(SB),NOSPLIT|NOFRAME,$0-8
	MRS	TTBR0_EL1, R0
	MOVD	R0, ret+0(FP)
	RET

// func RNDR() (v uint64, ok bool)
// FEAT_RNG: on failure NZCV = 0b0100 (Z set) and the result is 0.
TEXT ·RNDR(SB),NOSPLIT|NOFRAME,$0-9
	MRS	RNDR, R0
	CSET	NE, R1
	MOVD	R0, v+0(FP)
	MOVB	R1, ok+8(FP)
	RET

// func SetTPIDREL1(v uint64)
TEXT ·SetTPIDREL1(SB),NOSPLIT|NOFRAME,$0-8
	MOVD	v+0(FP), R0
	MSR	R0, TPIDR_EL1
	RET

// func ReadTPIDREL1() uint64
TEXT ·ReadTPIDREL1(SB),NOSPLIT|NOFRAME,$0-8
	MRS	TPIDR_EL1, R0
	MOVD	R0, ret+0(FP)
	RET

// func TLBIVA(va uint64)  -- invalidate one VA (all ASIDs, last level not assumed), inner shareable.
TEXT ·TLBIVA(SB),NOSPLIT|NOFRAME,$0-8
	MOVD	va+0(FP), R0
	DSB	$0xa	// ishst
	LSR	$12, R0, R0
	TLBI	VAAE1IS, R0
	DSB	$0xb	// ish
	ISB	$15
	RET

// func TLBIAll()
TEXT ·TLBIAll(SB),NOSPLIT|NOFRAME,$0-0
	DSB	$0xa
	TLBI	VMALLE1IS
	DSB	$0xb
	ISB	$15
	RET

// func PTEStoreBarrier() -- make a new valid descriptor visible to the walker.
TEXT ·PTEStoreBarrier(SB),NOSPLIT|NOFRAME,$0-0
	DSB	$0xa
	ISB	$15
	RET

// func UDiv(a, b uint64) uint64   (b != 0 guaranteed by caller; hardware returns 0 for b == 0)
TEXT ·UDiv(SB),NOSPLIT|NOFRAME,$0-24
	MOVD	a+0(FP), R0
	MOVD	b+8(FP), R1
	UDIV	R1, R0, R2
	MOVD	R2, ret+16(FP)
	RET

// func ZeroPage(va uintptr)  -- 4 KiB, 16-byte aligned.
TEXT ·ZeroPage(SB),NOSPLIT|NOFRAME,$0-8
	MOVD	va+0(FP), R0
	ADD	$4096, R0, R1
loop:
	STP.P	(ZR, ZR), 16(R0)
	CMP	R1, R0
	BLO	loop
	RET

// func CopyPage(dst, src uintptr)
TEXT ·CopyPage(SB),NOSPLIT|NOFRAME,$0-16
	MOVD	dst+0(FP), R0
	MOVD	src+8(FP), R1
	ADD	$4096, R0, R3
cloop:
	LDP.P	16(R1), (R4, R5)
	STP.P	(R4, R5), 16(R0)
	CMP	R3, R0
	BLO	cloop
	RET

// func PSCICall(fn, a1, a2, a3 uint64, smc bool) uint64
TEXT ·PSCICall(SB),NOSPLIT|NOFRAME,$0-48
	MOVD	fn+0(FP), R0
	MOVD	a1+8(FP), R1
	MOVD	a2+16(FP), R2
	MOVD	a3+24(FP), R3
	MOVBU	smc+32(FP), R4
	CBNZ	R4, dosmc
	HVC	$0
	B	done
dosmc:
	SMC	$0
done:
	MOVD	R0, ret+40(FP)
	RET

// func Halt()  -- park this CPU forever (interrupts stay masked).
TEXT ·Halt(SB),NOSPLIT|NOFRAME,$0-0
hl:
	WFI
	B	hl

// ---- GICv3 CPU interface (system-register access, ICC_SRE_EL1.SRE=1) ----

// func ReadICCSRE() uint64
TEXT ·ReadICCSRE(SB),NOSPLIT|NOFRAME,$0-8
	MRS	ICC_SRE_EL1, R0
	MOVD	R0, ret+0(FP)
	RET

// func WriteICCSRE(v uint64)
TEXT ·WriteICCSRE(SB),NOSPLIT|NOFRAME,$0-8
	MOVD	v+0(FP), R0
	MSR	R0, ICC_SRE_EL1
	ISB	$15
	RET

// func GICCPUIfEnable()  -- PMR=0xff (all priorities), BPR1=0, Group 1 on.
TEXT ·GICCPUIfEnable(SB),NOSPLIT|NOFRAME,$0-0
	MOVD	$0xff, R0
	MSR	R0, ICC_PMR_EL1
	MSR	ZR, ICC_BPR1_EL1
	MOVD	$1, R0
	MSR	R0, ICC_IGRPEN1_EL1
	ISB	$15
	RET

// func GICAck() uint32  -- ICC_IAR1_EL1 (1023 = spurious / none pending)
TEXT ·GICAck(SB),NOSPLIT|NOFRAME,$0-4
	MRS	ICC_IAR1_EL1, R0
	DSB	$15
	MOVW	R0, ret+0(FP)
	RET

// func GICEOI(intid uint32)  -- ICC_EOIR1_EL1 (EOImode 0: drop + deactivate)
TEXT ·GICEOI(SB),NOSPLIT|NOFRAME,$0-4
	MOVWU	intid+0(FP), R0
	MSR	R0, ICC_EOIR1_EL1
	ISB	$15
	RET

// ---- EL1 virtual timer ----

// func TimerArm(cval uint64)  -- CNTV_CVAL_EL0 = cval, CNTV_CTL_EL0 = ENABLE
TEXT ·TimerArm(SB),NOSPLIT|NOFRAME,$0-8
	MOVD	cval+0(FP), R0
	MSR	R0, CNTV_CVAL_EL0
	MOVD	$1, R1
	MSR	R1, CNTV_CTL_EL0
	ISB	$15
	RET

// func TimerDisarm()  -- CNTV_CTL_EL0 = IMASK (output deasserted)
TEXT ·TimerDisarm(SB),NOSPLIT|NOFRAME,$0-0
	MOVD	$2, R0
	MSR	R0, CNTV_CTL_EL0
	ISB	$15
	RET

// func WFI()  -- wait for interrupt; wakes on a pending IRQ even when
// PSTATE.I masks it (the interrupt stays pending for the caller to ack).
TEXT ·WFI(SB),NOSPLIT|NOFRAME,$0-0
	DSB	$15
	WFI
	RET

// func ReadMPIDR() uint64
TEXT ·ReadMPIDR(SB),NOSPLIT|NOFRAME,$0-8
	MRS	MPIDR_EL1, R0
	MOVD	R0, ret+0(FP)
	RET

// func DSBSY()
TEXT ·DSBSY(SB),NOSPLIT|NOFRAME,$0-0
	DSB	$15
	RET

// ---- SMP primitives ----

// func SpinLock(p *uint32) uint64  -- acquire (LDAXR/STXR), WFE while
// contended; returns how many times the lock was observed held.
TEXT ·SpinLock(SB),NOSPLIT|NOFRAME,$0-16
	MOVD	p+0(FP), R0
	MOVW	$1, R2
	MOVD	ZR, R4
	SEVL
spin:
	WFE
retry:
	LDAXRW	(R0), R1
	CBNZW	R1, held
	STXRW	R2, (R0), R3
	CBNZW	R3, retry
	MOVD	R4, ret+8(FP)
	RET
held:
	ADD	$1, R4
	JMP	spin

// func SpinUnlock(p *uint32)  -- release store; the cleared exclusive
// monitor of waiters generates the wake-up event for their WFE.
TEXT ·SpinUnlock(SB),NOSPLIT|NOFRAME,$0-8
	MOVD	p+0(FP), R0
	STLRW	ZR, (R0)
	RET

// func SendSGI1R(v uint64)  -- ICC_SGI1R_EL1 (Group 1 SGI)
TEXT ·SendSGI1R(SB),NOSPLIT|NOFRAME,$0-8
	MOVD	v+0(FP), R0
	DSB	$0xb	// ish: make prior stores visible before the IPI
	MSR	R0, ICC_SGI1R_EL1
	ISB	$15
	RET

// func ReadMMUConfig() (tcr, mair, sctlr, ttbr1 uint64)
TEXT ·ReadMMUConfig(SB),NOSPLIT|NOFRAME,$0-32
	MRS	TCR_EL1, R0
	MRS	MAIR_EL1, R1
	MRS	SCTLR_EL1, R2
	MRS	TTBR1_EL1, R3
	MOVD	R0, tcr+0(FP)
	MOVD	R1, mair+8(FP)
	MOVD	R2, sctlr+16(FP)
	MOVD	R3, ttbr1+24(FP)
	RET

// func DCCleanRange(va, size uint64)  -- clean to PoC (for MMU-off readers)
TEXT ·DCCleanRange(SB),NOSPLIT|NOFRAME,$0-16
	MOVD	va+0(FP), R0
	MOVD	size+8(FP), R1
	ADD	R0, R1, R1
	MRS	CTR_EL0, R2
	UBFX	$16, R2, $4, R2
	MOVD	$4, R3
	LSL	R2, R3, R3
	SUB	$1, R3, R4
	BIC	R4, R0, R0
dcloop:
	CMP	R1, R0
	BHS	dcdone
	DC	CVAC, R0
	ADD	R3, R0, R0
	B	dcloop
dcdone:
	DSB	$15
	RET

// func IRQSave() uint64  -- returns DAIF and masks IRQs (runtime-domain use:
// lets EL1t code hold bigLock without taking an interrupt on this CPU).
TEXT ·IRQSave(SB),NOSPLIT|NOFRAME,$0-8
	MRS	DAIF, R0
	MSR	$2, DAIFSet
	MOVD	R0, ret+0(FP)
	RET

// func IRQRestore(daif uint64)
TEXT ·IRQRestore(SB),NOSPLIT|NOFRAME,$0-8
	MOVD	daif+0(FP), R0
	MSR	R0, DAIF
	RET
