// Package arch holds the narrow primitives of the CPU architecture (system
// registers, barriers, TLB maintenance, page descriptors) used by the Cookie
// shim: arch_<arch>.{go,s}, pte_<arch>.go. Everything here is trap-context safe: leaf assembly or nosplit Go
// without allocation, runtime calls or write barriers.
package arch

// Implemented in arch_amd64.s.

// Counter is the time stamp counter, read after every earlier instruction.
func Counter() uint64

// RNDR returns 64 bits of RDSEED or RDRAND; ok is false when the CPU had
// none ready. Only after SetRNG.
func RNDR() (v uint64, ok bool)
func PTEStoreBarrier()
func UDiv(a, b uint64) uint64
func ZeroPage(va uintptr)
func IRQWindow()
func CopyPage(dst, src uintptr)
func Halt()
func Barrier()
func MMIORead32(va uintptr) uint32
func MMIOWrite32(va uintptr, v uint32)
func MMIORead16(va uintptr) uint16
func MMIOWrite16(va uintptr, v uint16)
func MMIOWrite8(va uintptr, v uint8)
func MMIORead8(va uintptr) uint8

// I/O ports.
func In8(port uint16) uint8
func In16(port uint16) uint16
func In32(port uint16) uint32
func Out8(port uint16, v uint8)
func Out16(port uint16, v uint16)
func Out32(port uint16, v uint32)

// Control and model-specific registers.
func ReadCR0() uint64
func WriteCR0(v uint64)
func ReadCR3() uint64
func WriteCR3(v uint64)
func ReadCR4() uint64
func WriteCR4(v uint64)
func ReadMSR(msr uint32) uint64
func WriteMSR(msr uint32, v uint64)
func SetXCR0(v uint64)
func CPUID(leaf, sub uint32) (a, b, c, d uint32)
func LoadGDT(base uintptr, limit uint16)
func LoadIDT(base uintptr, limit uint16)

// LoadTR loads the task register and, before it, reloads CS, SS, DS and ES
// from the GDT in use. FS and GS, whose bases are set apart, stay null.
func LoadTR(sel uint16)

// INVLPG drops one page, global or not, from this CPU's TLB.
func INVLPG(va uintptr)

// The per-CPU block GS points to (cpuBlock, shim/cpu_amd64.go) begins with
// the current thread and has the idle flag at pcIdle.
func SetThread(v uint64)
func Thread() uint64

// WFI enables interrupts, halts until one has been taken and disables them
// again. The entry code only records it (the idle flag): the caller handles it.
func WFI()
func Pause()

// TrySpinLock takes the lock if it is free.
func TrySpinLock(p *uint32) bool
func SpinUnlock(p *uint32)

// IRQSave masks interrupts and returns the previous RFLAGS; IRQRestore
// restores its interrupt flag.
func IRQSave() uint64
func IRQRestore(flags uint64)

// CopyFromUser and CopyToUser copy n bytes and return how many they did not;
// a fault inside them is redirected by the shim (CopyUserPCs) to an exit
// that returns so. SetSMAP: their accesses need RFLAGS.AC.
func CopyFromUser(dst, src, n uintptr) (left uintptr)
func CopyToUser(dst, src, n uintptr) (left uintptr)
func copyUserFault(dst, src, n uintptr) (left uintptr) // fault fixup target only, never called
func CopyUserPCs() (fromMov, toMov, fault uintptr)

// EFICall calls a UEFI runtime service; see arch_amd64.s.
func EFICall(cr3, stack, fnp, a0, a1, a2, a3, a4 uint64) uint64

// EFIFrame is how far below the top of its stack EFICall keeps what it needs
// to come back; EFIAbortPC is where a fault in the firmware goes on, with the
// stack pointer there: EFICall then returns EFI_ABORTED.
const EFIFrame = 80

func EFIAbortPC() uintptr

var (
	smap   bool // CR4.SMAP is on
	rdseed bool
)

func SetSMAP() { smap = true }

// SetRNG selects the instruction of RNDR.
//
//go:nosplit
func SetRNG(seed bool) { rdseed = seed }

// SetRoot switches the page table root (CR3).
//
//go:nosplit
func SetRoot(v uint64) { WriteCR3(v) }

//go:nosplit
func Root() uint64 { return ReadCR3() }

// Instruction fetch is coherent with data writes, and other CPUs notice a
// change of the code they run at the latest when they change CR3 or return
// from an interrupt: nothing to do.
//
//go:nosplit
func SyncCode() {}

//go:nosplit
func CleanCode(va, size uint64) {}

const (
	CR0MP = 1 << 1
	CR0EM = 1 << 2
	CR0TS = 1 << 3
	CR0NE = 1 << 5
	CR0WP = 1 << 16
	CR0AM = 1 << 18
	CR0NW = 1 << 29
	CR0CD = 1 << 30

	CR4PGE        = 1 << 7
	CR4OSFXSR     = 1 << 9
	CR4OSXMMEXCPT = 1 << 10
	CR4UMIP       = 1 << 11
	CR4OSXSAVE    = 1 << 18
	CR4SMEP       = 1 << 20
	CR4SMAP       = 1 << 21

	MSRAPICBase    = 0x1b
	MSRPAT         = 0x277
	MSRTSCDeadline = 0x6e0
	MSRX2APIC      = 0x800
	MSREFER        = 0xc0000080
	MSRStar        = 0xc0000081
	MSRLStar       = 0xc0000082
	MSRCStar       = 0xc0000083
	MSRSFMask      = 0xc0000084
	MSRFSBase      = 0xc0000100
	MSRGSBase      = 0xc0000101
	MSRKernelGS    = 0xc0000102

	EFERSCE = 1 << 0
)

// CPUIndex is the number of this CPU (cpuBlock.cpu of package shim).
func CPUIndex() int
