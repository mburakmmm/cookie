package shim

// The kernel's address space on x86-64 (4-level paging, one root). The lower
// half is the current process's; the upper half is the same in every root:
//
//	0xffff800000000000  the runtime domain: Go heap, mmaps, main stack
//	0xffffc00000000000  direct map of RAM and devices (boot.S PHYS_OFF)
//	0xfffff00000000000  per-CPU trap stacks, vDSO
//	0xffffffff81000000  the kernel ELF (the Go linker addresses it with
//	                    signed 32 bits)
const (
	rtVABase    = 0xffff800000000000
	mmapBottom  = 0xffff900000000000
	mmapTop     = 0xffffbf0000000000
	userVATop   = 0x00007ffffffff000 // processes: below
	userVALimit = 0xffffffffffffe000 // end of the runtime domain's window; accessOK also asks for a VMA
	mmapMinAddr = rtVABase

	// Runtime-domain main thread stack (grows down, demand paged).
	stackTop  = 0xffffbffffff00000
	stackSize = 8 << 20

	platformName = "x86_64" // AT_PLATFORM
)
