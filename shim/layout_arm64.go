package shim

// The kernel's address space on arm64. TTBR0 (48-bit) holds the runtime
// domain in its upper half and the current process in the lower one
// (ADR-0004); TTBR1 the direct map of RAM and devices, the trap stacks and
// the vDSO.
const (
	// Placement window for non-fixed mmap (top-down below mmapTop).
	// M03 VA split of TTBR0 (48-bit): the runtime domain (kernel ELF, Go
	// heap, its mmaps and stack) owns the upper half, EL1-only and global;
	// Linux processes own the lower half (ADR-0004).
	rtVABase    = 0x0000800000000000
	mmapTop     = 0x0000ff0000000000
	mmapBottom  = 0x0000900000000000
	userVATop   = rtVABase           // processes: below
	userVALimit = 0x0001000000000000 // end of the runtime-domain window
	mmapMinAddr = rtVABase           // runtime mmaps never land in the process half

	// Runtime-domain main thread stack (grows down, demand paged).
	stackTop  = 0x0000fffffff00000
	stackSize = 8 << 20

	platformName = "aarch64" // AT_PLATFORM
)
