// Saved execution context of one shim thread (Go runtime M, user task) or of
// a nested exception. Mirrored by shim/ctx_amd64.go (checked by
// shim/layout_amd64_test.go).
#define CTX_AX     0
#define CTX_BX     8
#define CTX_CX     16
#define CTX_DX     24
#define CTX_SI     32
#define CTX_DI     40
#define CTX_BP     48
#define CTX_R8     56
#define CTX_R9     64
#define CTX_R10    72
#define CTX_R11    80
#define CTX_R12    88
#define CTX_R13    96
#define CTX_R14    104
#define CTX_R15    112
#define CTX_SP     120
#define CTX_PC     128
#define CTX_FLAGS  136
#define CTX_TLS    144	// FS base
#define CTX_GSBASE 152	// GS base (user tasks)
#define CTX_ERR    160
#define CTX_CR2    168
#define CTX_VEC    176	// vector, VEC_SYSCALL for the SYSCALL instruction
#define CTX_ORIGAX 184	// system call number
#define CTX_RING   192	// 0, or 3 for a user task
#define CTX_FX     200	// the XSAVE area begins at the next multiple of 64
#define CTX_SIZE   1152

#define VEC_SYSCALL 0x100
#define VEC_TLB     0xf1

// Kinds passed to trapDispatch.
#define KIND_SYNC      0
#define KIND_IRQ       1
#define KIND_NESTED    4
#define KIND_USER      8	// added when the trap came from ring 3

// cpuBlock (shim/cpu_amd64.go), at GS:0. WFI and SetThread (package arch)
// use PC_THREAD and PC_IDLE by number.
#define PC_THREAD   0
#define PC_STACK    8	// top of the trap stack below the hardware's frame
#define PC_SCRATCH  16
#define PC_INTRAP   24	// 32 bits: the shim runs on this CPU
#define PC_IDLE     28	// 32 bits: it waits in WFI
#define PC_CPU      32
#define PC_PENDING  40	// 256 bits: vectors taken, not handled yet
#define PC_FLUSH    72	// 32 bits: another CPU waits for this one's TLB
#define PC_SMAP     76	// 32 bits
#define PC_FS       80	// FS base loaded now
#define PC_GSUSER   88	// user GS base loaded now
#define PC_NESTED   96	// context of a fatal nested exception
#define PC_EMERG    104	// top of its stack
#define PC_TLS      128	// two words; the shim's FS base points behind the first
#define PC_SIZE     256

#define MSR_FS_BASE   0xc0000100
#define MSR_GS_BASE   0xc0000101
#define MSR_KERNEL_GS 0xc0000102

#define EMERG_STACK_SIZE 16384
