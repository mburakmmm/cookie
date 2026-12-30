// Narrow x86-64 system-register, port and barrier primitives for the shim.
// All are NOSPLIT|NOFRAME leaf functions (ABI0) usable from trap context.
// They use no register an ABI0 function may not change.

#include "textflag.h"

// func Counter() uint64
TEXT ·Counter(SB),NOSPLIT|NOFRAME,$0-8
	LFENCE
	RDTSC
	SHLQ	$32, DX
	ORQ	DX, AX
	MOVQ	AX, ret+0(FP)
	RET

// func RNDR() (v uint64, ok bool)
TEXT ·RNDR(SB),NOSPLIT|NOFRAME,$0-9
	CMPB	·rdseed(SB), $0
	JEQ	rand
	RDSEEDQ	AX
	JMP	done
rand:
	RDRANDQ	AX
done:
	SETCS	ok+8(FP)
	MOVQ	AX, v+0(FP)
	RET

// func PTEStoreBarrier()  -- a not-present entry is never cached and stores
// are seen in order: the page walk after this store finds it.
TEXT ·PTEStoreBarrier(SB),NOSPLIT|NOFRAME,$0-0
	RET

// func UDiv(a, b uint64) uint64  -- 0 for b == 0, as arm64.
TEXT ·UDiv(SB),NOSPLIT|NOFRAME,$0-24
	MOVQ	a+0(FP), AX
	MOVQ	b+8(FP), CX
	XORL	DX, DX
	TESTQ	CX, CX
	JZ	zero
	DIVQ	CX
	MOVQ	AX, ret+16(FP)
	RET
zero:
	MOVQ	CX, ret+16(FP)
	RET

// func ZeroPage(va uintptr)
TEXT ·ZeroPage(SB),NOSPLIT|NOFRAME,$0-8
	MOVQ	va+0(FP), DI
	MOVL	$512, CX
	XORL	AX, AX
	CLD
	REP; STOSQ
	RET

// func CopyPage(dst, src uintptr)
TEXT ·CopyPage(SB),NOSPLIT|NOFRAME,$0-16
	MOVQ	dst+0(FP), DI
	MOVQ	src+8(FP), SI
	MOVL	$512, CX
	CLD
	REP; MOVSQ
	RET

// func Halt()  -- park this CPU forever.
TEXT ·Halt(SB),NOSPLIT|NOFRAME,$0-0
	CLI
hl:
	HLT
	JMP	hl

// func Barrier()
TEXT ·Barrier(SB),NOSPLIT|NOFRAME,$0-0
	MFENCE
	RET

// Device registers are mapped uncached: accesses are in program order, and
// stores of normal memory before them are visible to the device.
// func MMIORead32(va uintptr) uint32
TEXT ·MMIORead32(SB),NOSPLIT|NOFRAME,$0-12
	MOVQ	va+0(FP), AX
	MOVL	(AX), AX
	MOVL	AX, ret+8(FP)
	RET

// func MMIOWrite32(va uintptr, v uint32)
TEXT ·MMIOWrite32(SB),NOSPLIT|NOFRAME,$0-12
	MOVQ	va+0(FP), AX
	MOVL	v+8(FP), CX
	MOVL	CX, (AX)
	RET

// func MMIORead16(va uintptr) uint16
TEXT ·MMIORead16(SB),NOSPLIT|NOFRAME,$0-10
	MOVQ	va+0(FP), AX
	MOVW	(AX), AX
	MOVW	AX, ret+8(FP)
	RET

// func MMIOWrite16(va uintptr, v uint16)
TEXT ·MMIOWrite16(SB),NOSPLIT|NOFRAME,$0-10
	MOVQ	va+0(FP), AX
	MOVW	v+8(FP), CX
	MOVW	CX, (AX)
	RET

// func MMIORead8(va uintptr) uint8
TEXT ·MMIORead8(SB),NOSPLIT|NOFRAME,$0-9
	MOVQ	va+0(FP), AX
	MOVB	(AX), AX
	MOVB	AX, ret+8(FP)
	RET

// func MMIOWrite8(va uintptr, v uint8)
TEXT ·MMIOWrite8(SB),NOSPLIT|NOFRAME,$0-9
	MOVQ	va+0(FP), AX
	MOVB	v+8(FP), CX
	MOVB	CX, (AX)
	RET

// func In8(port uint16) uint8
TEXT ·In8(SB),NOSPLIT|NOFRAME,$0-9
	MOVW	port+0(FP), DX
	INB
	MOVB	AX, ret+8(FP)
	RET

// func In16(port uint16) uint16
TEXT ·In16(SB),NOSPLIT|NOFRAME,$0-10
	MOVW	port+0(FP), DX
	INW
	MOVW	AX, ret+8(FP)
	RET

// func In32(port uint16) uint32
TEXT ·In32(SB),NOSPLIT|NOFRAME,$0-12
	MOVW	port+0(FP), DX
	INL
	MOVL	AX, ret+8(FP)
	RET

// func Out8(port uint16, v uint8)
TEXT ·Out8(SB),NOSPLIT|NOFRAME,$0-3
	MOVW	port+0(FP), DX
	MOVB	v+2(FP), AX
	OUTB
	RET

// func Out16(port uint16, v uint16)
TEXT ·Out16(SB),NOSPLIT|NOFRAME,$0-4
	MOVW	port+0(FP), DX
	MOVW	v+2(FP), AX
	OUTW
	RET

// func Out32(port uint16, v uint32)
TEXT ·Out32(SB),NOSPLIT|NOFRAME,$0-8
	MOVW	port+0(FP), DX
	MOVL	v+4(FP), AX
	OUTL
	RET

// func ReadCR0() uint64
TEXT ·ReadCR0(SB),NOSPLIT|NOFRAME,$0-8
	MOVQ	CR0, AX
	MOVQ	AX, ret+0(FP)
	RET

// func WriteCR0(v uint64)
TEXT ·WriteCR0(SB),NOSPLIT|NOFRAME,$0-8
	MOVQ	v+0(FP), AX
	MOVQ	AX, CR0
	RET

// func ReadCR3() uint64
TEXT ·ReadCR3(SB),NOSPLIT|NOFRAME,$0-8
	MOVQ	CR3, AX
	MOVQ	AX, ret+0(FP)
	RET

// func WriteCR3(v uint64)  -- every entry that is not global goes.
TEXT ·WriteCR3(SB),NOSPLIT|NOFRAME,$0-8
	MOVQ	v+0(FP), AX
	MOVQ	AX, CR3
	RET

// func ReadCR4() uint64
TEXT ·ReadCR4(SB),NOSPLIT|NOFRAME,$0-8
	MOVQ	CR4, AX
	MOVQ	AX, ret+0(FP)
	RET

// func WriteCR4(v uint64)
TEXT ·WriteCR4(SB),NOSPLIT|NOFRAME,$0-8
	MOVQ	v+0(FP), AX
	MOVQ	AX, CR4
	RET

// func ReadMSR(msr uint32) uint64
TEXT ·ReadMSR(SB),NOSPLIT|NOFRAME,$0-16
	MOVL	msr+0(FP), CX
	RDMSR
	SHLQ	$32, DX
	ORQ	DX, AX
	MOVQ	AX, ret+8(FP)
	RET

// func WriteMSR(msr uint32, v uint64)
TEXT ·WriteMSR(SB),NOSPLIT|NOFRAME,$0-16
	MOVL	msr+0(FP), CX
	MOVQ	v+8(FP), AX
	MOVQ	AX, DX
	SHRQ	$32, DX
	WRMSR
	RET

// func SetXCR0(v uint64)
TEXT ·SetXCR0(SB),NOSPLIT|NOFRAME,$0-8
	XORL	CX, CX
	MOVQ	v+0(FP), AX
	MOVQ	AX, DX
	SHRQ	$32, DX
	BYTE	$0x0f; BYTE $0x01; BYTE $0xd1	// xsetbv
	RET

// func CPUID(leaf, sub uint32) (a, b, c, d uint32)
TEXT ·CPUID(SB),NOSPLIT|NOFRAME,$0-24
	MOVL	leaf+0(FP), AX
	MOVL	sub+4(FP), CX
	CPUID
	MOVL	AX, a+8(FP)
	MOVL	BX, b+12(FP)
	MOVL	CX, c+16(FP)
	MOVL	DX, d+20(FP)
	RET

// func LoadGDT(base uintptr, limit uint16)
TEXT ·LoadGDT(SB),NOSPLIT,$16-10
	MOVW	limit+8(FP), AX
	MOVW	AX, 6(SP)
	MOVQ	base+0(FP), AX
	MOVQ	AX, 8(SP)
	LGDT	6(SP)
	RET

// func LoadIDT(base uintptr, limit uint16)
TEXT ·LoadIDT(SB),NOSPLIT,$16-10
	MOVW	limit+8(FP), AX
	MOVW	AX, 6(SP)
	MOVQ	base+0(FP), AX
	MOVQ	AX, 8(SP)
	LIDT	6(SP)
	RET

// func LoadTR(sel uint16)
TEXT ·LoadTR(SB),NOSPLIT|NOFRAME,$0-2
	MOVW	sel+0(FP), BX
	MOVL	$0x18, AX
	MOVW	AX, DS
	MOVW	AX, ES
	MOVW	AX, SS
	PUSHQ	$0x10
	MOVQ	$·loadTRtail(SB), AX
	PUSHQ	AX
	RETFQ

TEXT ·loadTRtail(SB),NOSPLIT|NOFRAME,$0-0
	LTR	BX
	RET

// func INVLPG(va uintptr)
TEXT ·INVLPG(SB),NOSPLIT|NOFRAME,$0-8
	MOVQ	va+0(FP), AX
	INVLPG	(AX)
	RET

// func WFI()  -- STI takes effect after the next instruction: an interrupt
// that is already pending ends the HLT. 28(GS): cpuBlock.idle.
TEXT ·WFI(SB),NOSPLIT|NOFRAME,$0-0
	MOVL	$1, 28(GS)
	STI
	HLT
	CLI
	MOVL	$0, 28(GS)
	RET

// func IRQWindow()  -- WFI that does not wait: takes what is pending now.
// (STI holds interrupts off for one more instruction.)
TEXT ·IRQWindow(SB),NOSPLIT|NOFRAME,$0-0
	MOVL	$1, 28(GS)
	STI
	PAUSE
	CLI
	MOVL	$0, 28(GS)
	RET

// func SetThread(v uint64)  -- 0(GS): cpuBlock.thread
TEXT ·SetThread(SB),NOSPLIT|NOFRAME,$0-8
	MOVQ	v+0(FP), AX
	MOVQ	AX, 0(GS)
	RET

// func Thread() uint64
TEXT ·Thread(SB),NOSPLIT|NOFRAME,$0-8
	MOVQ	0(GS), AX
	MOVQ	AX, ret+0(FP)
	RET

// func Pause()
TEXT ·Pause(SB),NOSPLIT|NOFRAME,$0-0
	PAUSE
	RET

// func TrySpinLock(p *uint32) bool
TEXT ·TrySpinLock(SB),NOSPLIT|NOFRAME,$0-9
	MOVQ	p+0(FP), DX
	CMPL	(DX), $0
	JNE	held
	MOVL	$1, AX
	XCHGL	AX, (DX)
	TESTL	AX, AX
	JNZ	held
	MOVB	$1, ret+8(FP)
	RET
held:
	MOVB	$0, ret+8(FP)
	RET

// func SpinUnlock(p *uint32)
TEXT ·SpinUnlock(SB),NOSPLIT|NOFRAME,$0-8
	MOVQ	p+0(FP), DX
	MOVL	$0, (DX)
	RET

// func IRQSave() uint64
TEXT ·IRQSave(SB),NOSPLIT|NOFRAME,$0-8
	PUSHFQ
	POPQ	AX
	CLI
	MOVQ	AX, ret+0(FP)
	RET

// func IRQRestore(flags uint64)
TEXT ·IRQRestore(SB),NOSPLIT|NOFRAME,$0-8
	MOVQ	flags+0(FP), AX
	TESTL	$0x200, AX
	JZ	off
	STI
off:
	RET

// func CopyFromUser(dst, src, n uintptr) (left uintptr)
// The processes' pages are user pages: with SMAP only an access with
// RFLAGS.AC set reaches them. The caller has checked that src is in the
// lower half. A fault of the string instruction (CopyUserPCs) continues at
// copyUserFault with CX = the bytes not copied.
TEXT ·CopyFromUser(SB),NOSPLIT|NOFRAME,$0-32
	MOVQ	dst+0(FP), DI
	MOVQ	src+8(FP), SI
	MOVQ	n+16(FP), CX
	CLD
	CMPB	·smap(SB), $0
	JEQ	copy
	STAC
copy:
	JMP	·copyFromMov(SB)

// func CopyToUser(dst, src, n uintptr) (left uintptr)
TEXT ·CopyToUser(SB),NOSPLIT|NOFRAME,$0-32
	MOVQ	dst+0(FP), DI
	MOVQ	src+8(FP), SI
	MOVQ	n+16(FP), CX
	CLD
	CMPB	·smap(SB), $0
	JEQ	copy
	STAC
copy:
	JMP	·copyToMov(SB)

TEXT ·copyFromMov(SB),NOSPLIT|NOFRAME,$0-32
	REP; MOVSB
	JMP	·copyUserFault(SB)

TEXT ·copyToMov(SB),NOSPLIT|NOFRAME,$0-32
	REP; MOVSB
	JMP	·copyUserFault(SB)

// copyUserFault: the end of both copies, and where a fault in them goes.
TEXT ·copyUserFault(SB),NOSPLIT|NOFRAME,$0-32
	CMPB	·smap(SB), $0
	JEQ	out
	CLAC
out:
	MOVQ	CX, left+24(FP)
	RET

// func CopyUserPCs() (fromMov, toMov, fault uintptr)
TEXT ·CopyUserPCs(SB),NOSPLIT|NOFRAME,$0-24
	MOVQ	$·copyFromMov(SB), AX
	MOVQ	AX, fromMov+0(FP)
	MOVQ	$·copyToMov(SB), AX
	MOVQ	AX, toMov+8(FP)
	MOVQ	$·copyUserFault(SB), AX
	MOVQ	AX, fault+16(FP)
	RET

// func EFICall(cr3, stack, fnp, a0, a1, a2, a3, a4 uint64) uint64
//
// Calls the UEFI runtime service whose pointer is at PA fnp (an entry of
// EFI_RUNTIME_SERVICES, read under the new root; 0 there: returns
// EFI_UNSUPPORTED without calling) with the Microsoft x64 convention
// (UEFI 2.10 §2.3.4), interrupts off, CR3 = cr3 (the EFI identity root: its
// lower half maps only firmware runtime memory, the argument buffer and the
// stack; its upper half is the runtime domain's, so this code stays mapped)
// and SP = stack (the 16-byte aligned top of an identity-mapped stack). The
// firmware preserves RBX, RBP, RDI, RSI, R12-R15 and XMM6-15. Returns the
// EFI_STATUS. What brings the caller back is on the EFI stack (EFIFrame below
// its top), so that efiAbort can use it when the firmware faulted.
TEXT ·EFICall(SB),NOSPLIT|NOFRAME,$0-72
	MOVQ	cr3+0(FP), AX
	MOVQ	stack+8(FP), BX
	MOVQ	fnp+16(FP), R10
	MOVQ	a0+24(FP), CX
	MOVQ	a1+32(FP), DX
	MOVQ	a2+40(FP), R8
	MOVQ	a3+48(FP), R9
	MOVQ	a4+56(FP), R11
	PUSHFQ
	POPQ	R12
	CLI
	CLD
	MOVQ	CR3, R13
	MOVQ	SP, DI
	MOVQ	AX, CR3 // first: only the EFI root maps the stack
	SUBQ	$80, BX // EFIFrame
	MOVQ	BX, SP
	MOVQ	R11, 32(SP)
	MOVQ	DI, 40(SP)
	MOVQ	R13, 48(SP)
	MOVQ	R12, 56(SP)
	MOVQ	BP, 64(SP)
	MOVQ	R14, 72(SP)
	MOVQ	(R10), R10
	MOVQ	$0x8000000000000003, AX
	TESTQ	R10, R10
	JZ	efi_ret
	CALL	R10
efi_ret:
	JMP	·efiReturn(SB)

// efiAbort: SP is what it was at the call, everything else is the firmware's.
TEXT ·efiAbort(SB),NOSPLIT|NOFRAME,$0-72
	CLD
	MOVQ	$0x8000000000000015, AX // EFI_ABORTED
	JMP	·efiReturn(SB)

// efiReturn: the end of both, with the status in AX.
TEXT ·efiReturn(SB),NOSPLIT|NOFRAME,$0-72
	MOVQ	40(SP), DI
	MOVQ	48(SP), R13
	MOVQ	56(SP), R12
	MOVQ	64(SP), BP
	MOVQ	72(SP), R14
	MOVQ	DI, SP
	MOVQ	R13, CR3
	TESTL	$0x200, R12
	JZ	off
	STI
off:
	MOVQ	AX, ret+64(FP)
	RET

// func EFIAbortPC() uintptr
TEXT ·EFIAbortPC(SB),NOSPLIT|NOFRAME,$0-8
	MOVQ	$·efiAbort(SB), AX
	MOVQ	AX, ret+0(FP)
	RET

// func CPUIndex() int  -- 32(GS): cpuBlock.cpu
TEXT ·CPUIndex(SB),NOSPLIT|NOFRAME,$0-8
	MOVQ	32(GS), AX
	MOVQ	AX, ret+0(FP)
	RET
