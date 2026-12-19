// Saved execution context of one shim thread (Go runtime M) or of a nested
// exception. Mirrored by shim/ctx.go (checked by shim/layout_test.go).
#define CTX_X0     0
#define CTX_X30    240
#define CTX_SP     248
#define CTX_ELR    256
#define CTX_SPSR   264
#define CTX_TPIDR0 272
#define CTX_FPSR   280
#define CTX_FPCR   288
#define CTX_ESR    296
#define CTX_FAR    304
#define CTX_Q0     320
#define CTX_SIZE   832

// Exception kinds passed to trapDispatch.
#define KIND_SP0_SYNC   0
#define KIND_SP0_IRQ    1
#define KIND_SP0_FIQ    2
#define KIND_SP0_SERROR 3
#define KIND_SPX_SYNC   4
#define KIND_SPX_IRQ    5
#define KIND_SPX_FIQ    6
#define KIND_SPX_SERROR 7
#define KIND_LOWER_SYNC  8
#define KIND_LOWER_IRQ   9
#define KIND_LOWER_OTHER 10
#define KIND_LOWER_A32   11

// Bootinfo fields consumed by bootEntry (see arch/arm64/boot/bootinfo.h).
#define BI_ELF_ENTRY    128
#define BI_OUT_SP       384
#define BI_OUT_TRAP_SP  392

#define EMERG_STACK_SIZE 16384
