// Package arch holds the narrow primitives of the CPU architecture (system
// registers, barriers, TLB maintenance, page descriptors) used by the Cookie
// shim: arch_<arch>.{go,s}, pte_<arch>.go. Everything here is trap-context safe: leaf assembly or nosplit Go
// without allocation, runtime calls or write barriers.
package arch

// Implemented in arch_arm64.s.
func Counter() uint64
func ReadCNTFRQ() uint64
func ReadIDAA64ISAR0() uint64
func ReadIDAA64ISAR1() uint64
func ReadIDAA64PFR0() uint64
func ReadMIDR() uint64
func Root() uint64
func RNDR() (v uint64, ok bool)
func SetThread(v uint64)
func Thread() uint64
func TLBIVA(va uint64)
func TLBIAll()
func PTEStoreBarrier()
func UDiv(a, b uint64) uint64
func ZeroPage(va uintptr)
func IRQPending() bool
func CopyPage(dst, src uintptr)
func PSCICall(fn, a1, a2, a3 uint64, smc bool) uint64
func EFICall(ttbr0, stack, fnp, a0, a1, a2, a3, a4 uint64) uint64
func Halt()

// Stage-1 descriptor bits (4 KiB granule).
const (
	PTEValid    = 1 << 0
	PTETable    = 1 << 1 // table (levels 0-2) / page (level 3)
	PTEAttrIdx1 = 1 << 2 // MAIR index 1: Normal WB
	PTEAPRO     = 1 << 7 // AP[2]: read-only
	PTESHInner  = 3 << 8
	PTEAF       = 1 << 10
	PTEPXN      = 1 << 53
	PTEUXN      = 1 << 54
	PTEAddrMask = 0x0000fffffffff000

	PageShift = 12
	PageSize  = 1 << PageShift
)

// ESR_EL1 exception classes used by the shim.
const (
	ECUnknown   = 0x00
	ECSVC64     = 0x15
	ECIAbortCur = 0x21
	ECPCAlign   = 0x22
	ECDAbortCur = 0x25
	ECSPAlign   = 0x26
	ECBRK       = 0x3c
)

// HWCAP bits (Linux arm64 UAPI asm/hwcap.h) that the shim derives from
// ID registers. Only features that are actually usable in the runtime
// domain are advertised; the set is intentionally a verified subset.
const (
	HWCAP_FP      = 1 << 0
	HWCAP_ASIMD   = 1 << 1
	HWCAP_AES     = 1 << 3
	HWCAP_PMULL   = 1 << 4
	HWCAP_SHA1    = 1 << 5
	HWCAP_SHA2    = 1 << 6
	HWCAP_CRC32   = 1 << 7
	HWCAP_ATOMICS = 1 << 8
	HWCAP_CPUID   = 1 << 11
	HWCAP_SHA3    = 1 << 17
	HWCAP_SHA512  = 1 << 21
	HWCAP_DIT     = 1 << 24
	HWCAP_SB      = 1 << 29
)

// HWCAPFromID derives AT_HWCAP from the ID registers. Pure function (host-testable).
//
//go:nosplit
func HWCAPFromID(isar0, isar1, pfr0 uint64) uint64 {
	var h uint64
	if f(pfr0, 16) != 0xf {
		h |= HWCAP_FP
	}
	if f(pfr0, 20) != 0xf {
		h |= HWCAP_ASIMD
	}
	if aes := f(isar0, 4); aes >= 1 {
		h |= HWCAP_AES
		if aes >= 2 {
			h |= HWCAP_PMULL
		}
	}
	if f(isar0, 8) >= 1 {
		h |= HWCAP_SHA1
	}
	if sha2 := f(isar0, 12); sha2 >= 1 {
		h |= HWCAP_SHA2
		if sha2 >= 2 {
			h |= HWCAP_SHA512
		}
	}
	if f(isar0, 16) >= 1 {
		h |= HWCAP_CRC32
	}
	if f(isar0, 20) >= 2 {
		h |= HWCAP_ATOMICS
	}
	if f(isar0, 32) >= 1 {
		h |= HWCAP_SHA3
	}
	if f(pfr0, 48) >= 1 {
		h |= HWCAP_DIT
	}
	if f(isar1, 36) >= 1 {
		h |= HWCAP_SB
	}
	// The runtime domain executes at EL1, where MRS of ID registers is
	// architecturally permitted (no trap/emulation needed).
	h |= HWCAP_CPUID
	return h
}

//go:nosplit
func f(r uint64, shift uint) uint64 { return (r >> shift) & 0xf }

// HasRNDR reports FEAT_RNG (ID_AA64ISAR0_EL1.RNDR, bits [63:60]).
//
//go:nosplit
func HasRNDR(isar0 uint64) bool { return (isar0>>60)&0xf >= 1 }

// GICv3 CPU interface and EL1 virtual timer (arch_arm64.s). Trap-context safe.
func ReadICCSRE() uint64
func WriteICCSRE(v uint64)
func GICCPUIfEnable()
func GICAck() uint32
func GICEOI(intid uint32)
func TimerArm(cval uint64)
func TimerDisarm()

// PTimerArm programs the EL1 physical timer (sampling profiler).
func PTimerArm(cval uint64)

// ReadCNTPCT reads the physical counter.
func ReadCNTPCT() uint64
func WFI()
func ReadMPIDR() uint64
func Barrier()

// GICSpurious is the INTID ICC_IAR1_EL1 returns when nothing is pending.
const GICSpurious = 1023

// SMP primitives (arch_arm64.s).
func SpinLock(p *uint32) uint64

// M03: address spaces, PAN, user copies (arch_arm64.s).
func SetRoot(v uint64)
func SyncCode()
func MMIORead32(va uintptr) uint32
func MMIOWrite32(va uintptr, v uint32)
func MMIORead16(va uintptr) uint16
func MMIOWrite16(va uintptr, v uint16)
func MMIOWrite8(va uintptr, v uint8)
func MMIORead8(va uintptr) uint8
func TLBIASID(asid uint64)
func TLBIVAASID(va, asid uint64)
func ReadIDAA64MMFR1() uint64
func EnablePAN()
func EnableEL0Access()
func SetMDSCR(v uint64)
func CopyFromUser(dst, src, n uintptr) (left uintptr)
func CopyToUser(dst, src, n uintptr) (left uintptr)
func copyUserFault(dst, src, n uintptr) (left uintptr) // fault fixup target only, never called
func CopyUserPCs() (from, to, fromBytes, toBytes, fault uintptr)

// User (EL0) stage-1 descriptor bits.
const (
	PTEAPUser = 1 << 6  // AP[1]: EL0 access
	PTENG     = 1 << 11 // not global: tagged with the ASID
)

// LDTRB/STTRB encodings with the base register field masked (fault fixup
// recognises only these instructions inside the copy routines).
const (
	InsnLDTRBMask = 0xffe00c00
	InsnLDTRB     = 0x38400800
	InsnSTTRB     = 0x38000800
	InsnLDTR      = 0xf8400800
	InsnSTTR      = 0xf8000800
)

// IRQSave masks IRQs and returns the previous DAIF; IRQRestore restores it.
func IRQSave() uint64
func IRQRestore(daif uint64)
func SpinUnlock(p *uint32)
func SendSGI1R(v uint64)
func ReadMMUConfig() (tcr, mair, sctlr, ttbr1 uint64)
func CleanCode(va, size uint64)
