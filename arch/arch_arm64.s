// Narrow ARM64 system-register / barrier primitives for the shim.
// All are NOSPLIT|NOFRAME leaf functions (ABI0) usable from trap context.

#include "textflag.h"

// func Counter() uint64
TEXT ·Counter(SB),NOSPLIT|NOFRAME,$0-8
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

// func Root() uint64
TEXT ·Root(SB),NOSPLIT|NOFRAME,$0-8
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

// func SetThread(v uint64)
TEXT ·SetThread(SB),NOSPLIT|NOFRAME,$0-8
	MOVD	v+0(FP), R0
	MSR	R0, TPIDR_EL1
	RET

// func Thread() uint64
TEXT ·Thread(SB),NOSPLIT|NOFRAME,$0-8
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

// func IRQPending() bool  -- ISR_EL1.I: an interrupt waits, masked or not.
TEXT ·IRQPending(SB),NOSPLIT|NOFRAME,$0-1
	YIELD
	MRS	ISR_EL1, R0
	UBFX	$7, R0, $1, R0
	MOVB	R0, ret+0(FP)
	RET

// func ReadMPIDR() uint64
TEXT ·ReadMPIDR(SB),NOSPLIT|NOFRAME,$0-8
	MRS	MPIDR_EL1, R0
	MOVD	R0, ret+0(FP)
	RET

// func Barrier()
TEXT ·Barrier(SB),NOSPLIT|NOFRAME,$0-0
	DSB	$15
	RET

// ---- SMP primitives ----

// func SpinLock(p *uint32) uint64  -- acquire (LDAXR/STXR); returns how
// many times the lock was observed held. Only then it waits: the LDAXR has
// armed the exclusive monitor, so the release ends the WFE. YIELD is for
// QEMU with one thread for all vCPUs, where WFE does not end the waiter's
// turn (100 ms). Neither may be on the way to a free lock: with one thread
// both leave QEMU's translated code, at every system call and interrupt.
TEXT ·SpinLock(SB),NOSPLIT|NOFRAME,$0-16
	MOVD	p+0(FP), R0
	MOVW	$1, R2
	MOVD	ZR, R4
retry:
	LDAXRW	(R0), R1
	CBNZW	R1, held
	STXRW	R2, (R0), R3
	CBNZW	R3, retry
	MOVD	R4, ret+8(FP)
	RET
held:
	ADD	$1, R4
	WFE
	YIELD
	JMP	retry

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

// func CleanCode(va, size uint64)  -- clean to PoC (for MMU-off readers)
TEXT ·CleanCode(SB),NOSPLIT|NOFRAME,$0-16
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

// ---------------------------------------------------------------------------
// M03: address spaces, PAN and user copies.
// ---------------------------------------------------------------------------

// func SetRoot(v uint64)  -- v = table PA | ASID<<48
TEXT ·SetRoot(SB),NOSPLIT|NOFRAME,$0-8
	MOVD	v+0(FP), R0
	MSR	R0, TTBR0_EL1
	ISB	$15
	RET

// func TLBIASID(asid uint64)  -- every entry of one ASID, inner shareable.
TEXT ·TLBIASID(SB),NOSPLIT|NOFRAME,$0-8
	MOVD	asid+0(FP), R0
	LSL	$48, R0, R0
	DSB	$0xa
	TLBI	ASIDE1IS, R0
	DSB	$0xb
	ISB	$15
	RET

// func TLBIVAASID(va, asid uint64)  -- one VA of one ASID, inner shareable.
TEXT ·TLBIVAASID(SB),NOSPLIT|NOFRAME,$0-16
	MOVD	va+0(FP), R0
	MOVD	asid+8(FP), R1
	LSR	$12, R0, R0
	ORR	R1<<48, R0, R0
	DSB	$0xa
	TLBI	VAE1IS, R0
	DSB	$0xb
	ISB	$15
	RET

// func ReadIDAA64MMFR1() uint64
TEXT ·ReadIDAA64MMFR1(SB),NOSPLIT|NOFRAME,$0-8
	MRS	ID_AA64MMFR1_EL1, R0
	MOVD	R0, ret+0(FP)
	RET

// func EnablePAN()  -- SCTLR_EL1.SPAN=0 (PAN set on every exception to EL1)
// and PSTATE.PAN=1 now. Only on CPUs with FEAT_PAN.
TEXT ·EnablePAN(SB),NOSPLIT|NOFRAME,$0-0
	MRS	SCTLR_EL1, R0
	AND	$~(1<<23), R0, R0
	MSR	R0, SCTLR_EL1
	WORD	$0xd500419f	// msr pan, #1
	ISB	$15
	RET

// func CopyFromUser(dst, src, n uintptr) (left uintptr)
// LDTR loads with EL0's permissions under the current TTBR0, so a kernel or
// unmapped address faults. The shim redirects such a fault: in the blocks and
// words here to ·copyFromBytes, which starts again where the registers say
// and finds the exact byte; there, at an LDTRB, to ·copyUserFault, which
// returns the bytes not copied.
TEXT ·CopyFromUser(SB),NOSPLIT|NOFRAME,$0-32
	MOVD	dst+0(FP), R0
	MOVD	src+8(FP), R1
	MOVD	n+16(FP), R2
	CMP	$64, R2
	BLO	words
blocks:
	WORD	$0xf8400823	// ldtr x3, [x1, #0]
	WORD	$0xf8408824	// ldtr x4, [x1, #8]
	WORD	$0xf8410825	// ldtr x5, [x1, #16]
	WORD	$0xf8418826	// ldtr x6, [x1, #24]
	WORD	$0xf8420827	// ldtr x7, [x1, #32]
	WORD	$0xf8428828	// ldtr x8, [x1, #40]
	WORD	$0xf8430829	// ldtr x9, [x1, #48]
	WORD	$0xf843882a	// ldtr x10, [x1, #56]
	STP	(R3, R4), 0(R0)
	STP	(R5, R6), 16(R0)
	STP	(R7, R8), 32(R0)
	STP	(R9, R10), 48(R0)
	ADD	$64, R0
	ADD	$64, R1
	SUB	$64, R2
	CMP	$64, R2
	BHS	blocks
words:
	CMP	$8, R2
	BLO	rest
	WORD	$0xf8400823	// ldtr x3, [x1]
	MOVD	R3, (R0)
	ADD	$8, R0
	ADD	$8, R1
	SUB	$8, R2
	B	words
rest:
	B	·copyFromBytes(SB)

TEXT ·copyFromBytes(SB),NOSPLIT|NOFRAME,$0-32
	CBZ	R2, done
loop:
	WORD	$0x38400823	// ldtrb w3, [x1]
	MOVB	R3, (R0)
	ADD	$1, R0
	ADD	$1, R1
	SUB	$1, R2
	CBNZ	R2, loop
done:
	MOVD	R2, left+24(FP)
	RET

// func CopyToUser(dst, src, n uintptr) (left uintptr)  -- STTR, see above.
TEXT ·CopyToUser(SB),NOSPLIT|NOFRAME,$0-32
	MOVD	dst+0(FP), R0
	MOVD	src+8(FP), R1
	MOVD	n+16(FP), R2
	CMP	$64, R2
	BLO	words
blocks:
	LDP	0(R1), (R3, R4)
	LDP	16(R1), (R5, R6)
	LDP	32(R1), (R7, R8)
	LDP	48(R1), (R9, R10)
	WORD	$0xf8000803	// sttr x3, [x0, #0]
	WORD	$0xf8008804	// sttr x4, [x0, #8]
	WORD	$0xf8010805	// sttr x5, [x0, #16]
	WORD	$0xf8018806	// sttr x6, [x0, #24]
	WORD	$0xf8020807	// sttr x7, [x0, #32]
	WORD	$0xf8028808	// sttr x8, [x0, #40]
	WORD	$0xf8030809	// sttr x9, [x0, #48]
	WORD	$0xf803880a	// sttr x10, [x0, #56]
	ADD	$64, R0
	ADD	$64, R1
	SUB	$64, R2
	CMP	$64, R2
	BHS	blocks
words:
	CMP	$8, R2
	BLO	rest
	MOVD	(R1), R3
	WORD	$0xf8000803	// sttr x3, [x0]
	ADD	$8, R0
	ADD	$8, R1
	SUB	$8, R2
	B	words
rest:
	B	·copyToBytes(SB)

TEXT ·copyToBytes(SB),NOSPLIT|NOFRAME,$0-32
	CBZ	R2, done
loop:
	MOVBU	(R1), R3
	WORD	$0x38000803	// sttrb w3, [x0]
	ADD	$1, R0
	ADD	$1, R1
	SUB	$1, R2
	CBNZ	R2, loop
done:
	MOVD	R2, left+24(FP)
	RET

// copyUserFault: fault fixup shared by both copies (same NOFRAME $0-32
// frame, so left+24(FP) addresses the interrupted copy's result).
TEXT ·copyUserFault(SB),NOSPLIT|NOFRAME,$0-32
	MOVD	R2, left+24(FP)
	RET

// func CopyUserPCs() (from, to, fromBytes, toBytes, fault uintptr)
TEXT ·CopyUserPCs(SB),NOSPLIT|NOFRAME,$0-40
	MOVD	$·CopyFromUser(SB), R0
	MOVD	R0, from+0(FP)
	MOVD	$·CopyToUser(SB), R0
	MOVD	R0, to+8(FP)
	MOVD	$·copyFromBytes(SB), R0
	MOVD	R0, fromBytes+16(FP)
	MOVD	$·copyToBytes(SB), R0
	MOVD	R0, toBytes+24(FP)
	MOVD	$·copyUserFault(SB), R0
	MOVD	R0, fault+32(FP)
	RET

// func SyncCode()  -- IC IALLUIS after new code was written.
TEXT ·SyncCode(SB),NOSPLIT|NOFRAME,$0-0
	DSB	$0xb
	WORD	$0xd508711f	// ic ialluis
	DSB	$0xb
	ISB	$15
	RET

// func EnableEL0Access()  -- what Linux grants EL0: virtual counter and
// CNTFRQ (CNTKCTL_EL1.EL0VCTEN), CTR_EL0 (SCTLR.UCT), DC ZVA (SCTLR.DZE),
// EL0 cache maintenance by VA (SCTLR.UCI).
TEXT ·EnableEL0Access(SB),NOSPLIT|NOFRAME,$0-0
	MRS	CNTKCTL_EL1, R0
	ORR	$2, R0, R0
	MSR	R0, CNTKCTL_EL1
	MRS	SCTLR_EL1, R0
	ORR	$(1<<15), R0, R0
	ORR	$(1<<14), R0, R0
	ORR	$(1<<26), R0, R0
	MSR	R0, SCTLR_EL1
	MSR	ZR, OSLAR_EL1	// debug exceptions may come (SetMDSCR)
	MSR	ZR, MDSCR_EL1
	ISB	$15
	RET

// func SetMDSCR(v uint64)  -- bit 0: PSTATE.SS at EL0 counts (software step).
TEXT ·SetMDSCR(SB),NOSPLIT|NOFRAME,$0-8
	MOVD	v+0(FP), R0
	MSR	R0, MDSCR_EL1
	ISB	$15
	RET

// func MMIORead32(va uintptr) uint32  -- one 32-bit device load.
TEXT ·MMIORead32(SB),NOSPLIT|NOFRAME,$0-12
	MOVD	va+0(FP), R0
	MOVWU	(R0), R1
	DMB	$0x9	// ld: the load completes before later accesses
	MOVW	R1, ret+8(FP)
	RET

// func MMIOWrite32(va uintptr, v uint32)  -- one 32-bit device store after
// all earlier memory accesses (descriptor rings) are visible.
TEXT ·MMIOWrite32(SB),NOSPLIT|NOFRAME,$0-12
	MOVD	va+0(FP), R0
	MOVWU	v+8(FP), R1
	DSB	$0xe	// st
	MOVW	R1, (R0)
	RET

// The 16- and 8-bit forms, for PCI configuration space and registers whose
// access size matters.
// func MMIORead16(va uintptr) uint16
TEXT ·MMIORead16(SB),NOSPLIT|NOFRAME,$0-10
	MOVD	va+0(FP), R0
	MOVHU	(R0), R1
	DMB	$0x9	// ld
	MOVH	R1, ret+8(FP)
	RET

// func MMIOWrite16(va uintptr, v uint16)
TEXT ·MMIOWrite16(SB),NOSPLIT|NOFRAME,$0-10
	MOVD	va+0(FP), R0
	MOVHU	v+8(FP), R1
	DSB	$0xe	// st
	MOVH	R1, (R0)
	RET

// func MMIORead8(va uintptr) uint8
TEXT ·MMIORead8(SB),NOSPLIT|NOFRAME,$0-9
	MOVD	va+0(FP), R0
	MOVBU	(R0), R1
	DMB	$0x9	// ld
	MOVB	R1, ret+8(FP)
	RET

// func MMIOWrite8(va uintptr, v uint8)
TEXT ·MMIOWrite8(SB),NOSPLIT|NOFRAME,$0-9
	MOVD	va+0(FP), R0
	MOVBU	v+8(FP), R1
	DSB	$0xe	// st
	MOVB	R1, (R0)
	RET

// func PTimerArm(cval uint64)  -- CNTP_CVAL_EL0 = cval, CNTP_CTL_EL0 = ENABLE
// (the EL1 physical timer: used only by the shim's sampling profiler)
TEXT ·PTimerArm(SB),NOSPLIT|NOFRAME,$0-8
	MOVD	cval+0(FP), R0
	MSR	R0, CNTP_CVAL_EL0
	MOVD	$1, R1
	MSR	R1, CNTP_CTL_EL0
	ISB	$15
	RET

// func ReadCNTPCT() uint64
TEXT ·ReadCNTPCT(SB),NOSPLIT|NOFRAME,$0-8
	ISB	$15
	MRS	CNTPCT_EL0, R0
	MOVD	R0, ret+0(FP)
	RET

// func EFICall(ttbr0, stack, fnp, a0, a1, a2, a3, a4 uint64) uint64
//
// Calls the UEFI runtime service whose pointer is at PA fnp (an entry of
// EFI_RUNTIME_SERVICES, read under the new root; 0 there: returns
// EFI_UNSUPPORTED without calling) (physical mode, UEFI 2.10 §2.3.6 AArch64
// convention) with every exception masked (DAIF), TTBR0 = ttbr0 (the EFI
// identity root, ASID 0: its lower half maps only firmware runtime memory,
// the argument buffer and the stack; its upper half is the runtime
// domain's, so this code stays mapped) and SP = stack (the 16-byte
// aligned top of an identity-mapped stack). The runtime root has ASID 0 too,
// and tables (without entries) for the low addresses of the boot stub: a CPU
// may hold those in its walk cache, so they are dropped before the first
// access through the EFI root. (QEMU's TCG has no such cache.) The firmware preserves
// x19-x29 (g is x28) and SP. On return TTBR0, SP and DAIF are restored and
// this CPU's ASID-0 TLB entries dropped (the runtime root maps nothing
// non-global, so only the EFI root's entries go). Returns the EFI_STATUS.
TEXT ·EFICall(SB),NOSPLIT|NOFRAME,$0-72
	MOVD	ttbr0+0(FP), R8
	MOVD	stack+8(FP), R9
	MOVD	fnp+16(FP), R10
	MOVD	a0+24(FP), R14 // FP is SP-relative here: read every argument first
	MOVD	a1+32(FP), R1
	MOVD	a2+40(FP), R2
	MOVD	a3+48(FP), R3
	MOVD	a4+56(FP), R4
	MRS	DAIF, R11
	MSR	$15, DAIFSet
	MRS	TTBR0_EL1, R12
	MSR	R8, TTBR0_EL1 // first: the stack is mapped only by the EFI root
	ISB	$15
	MOVD	ZR, R5
	TLBI	ASIDE1, R5 // no table of the runtime root is walked for it
	DSB	$0x7
	ISB	$15
	MOVD	RSP, R13
	SUB	$64, R9, R9
	MOVD	R9, RSP
	STP	(R11, R12), 0(RSP)
	STP	(R13, R30), 16(RSP)
	STP	(g, R29), 32(RSP)
	MOVD	(R10), R10
	MOVD	$0x8000000000000003, R0
	CBZ	R10, efi_ret
	MOVD	R14, R0
	CALL	(R10)
efi_ret:
	LDP	0(RSP), (R11, R12)
	LDP	16(RSP), (R13, R30)
	LDP	32(RSP), (g, R29)
	MSR	R12, TTBR0_EL1
	ISB	$15
	MOVD	ZR, R9
	DSB	$0x6
	TLBI	ASIDE1, R9
	DSB	$0x7
	ISB	$15
	MOVD	R13, RSP
	MSR	R11, DAIF
	MOVD	R0, ret+64(FP)
	RET
