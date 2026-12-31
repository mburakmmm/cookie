/*
 * Cookie ARM64 boot stub (M00).
 *
 * Boot protocol: Linux arm64 Image (QEMU `-kernel`): entered at EL1 (or EL2)
 * with MMU off, x0 = physical address of the FDT. See docs/m00/BOOT.md.
 *
 * Responsibilities (pre-runtime, no Go code executes here):
 *   1. EL2 -> EL1 drop when needed, FP/SIMD enable, early vectors.
 *   2. Minimal FDT walk: /memory reg and the "arm,pl011" UART reg.
 *   3. Bump frame allocator, stage-1 page tables (4 KiB granule, 48-bit VA):
 *        TTBR1: physmap PHYS_OFF+PA (RAM: Normal RW XN 2 MiB blocks, UART: Device)
 *        TTBR0: identity map of this stub (RO+X, 2 MiB blocks, removed by shim)
 *               + PT_LOAD segments of the stock Go ELF at their link VA.
 *   4. ELF64 validation/loading with bounds, congruence, overlap and W^X checks.
 *      Go code bytes are copied verbatim, never patched.
 *   5. MMU on, then branch to shim·bootEntry (inside the Go ELF) with
 *      x0 = physmap VA of the bootinfo block.
 *
 * Position independent: only PC-relative references (adr/adrp), so the stub
 * runs at whatever 2 MiB-aligned address QEMU loads it.
 */
#include "../../boot/bootinfo.h"

#define PHYS_OFF       0xffff000000000000

#define PAGE_SIZE      4096
#define BLOCK_2M       0x200000

/* Stage-1 descriptor attributes (without the type bits [1:0]). */
#define ATTR_NORMAL_RW_XN  0x0060000000000704   /* AttrIdx1, SH=inner, AF, AP=EL1 RW, PXN|UXN */
#define ATTR_NORMAL_RO_XN  0x0060000000000784   /* AttrIdx1, SH=inner, AF, AP=EL1 RO, PXN|UXN */
#define ATTR_NORMAL_RO_X   0x0040000000000784   /* AttrIdx1, SH=inner, AF, AP=EL1 RO, UXN     */
#define ATTR_DEVICE        0x0060000000000400   /* AttrIdx0 (nGnRnE), AF, PXN|UXN            */

#define MAIR_VALUE     0x000000000044ff00       /* 0: Device-nGnRnE, 1: Normal WB, 2: Normal NC */
#define SCTLR_VALUE    0x30d5181d               /* RES1|M|C|SA|SA0|I|nTWI|nTWE; not WXN: processes may have RWX (shim/wx.go) */

#define PF_X 1
#define PF_W 2
#define PF_R 4

	.section .text.head, "ax"
	.globl _head
_head:
	/* Linux arm64 Image header (Documentation/arch/arm64/booting.rst),
	 * which is also a PE/COFF image (UEFI): code0 begins with the bytes
	 * "MZ" (an instruction that only sets flags), res5 holds the offset
	 * of the PE header. */
	.inst	0xfa405a4d              /* code0: ccmp x18, #0, #0xd, pl ("MZ") */
	b	stub_start              /* code1 */
	.quad	0x80000                 /* text_offset */
	.quad	0                       /* image_size: patched by cmd/mkimage */
	.quad	0x2                     /* flags: LE, 4K pages, 2MiB-aligned base */
	.quad	0, 0, 0                 /* res2..res4 */
	.ascii	"ARM\x64"               /* magic */
	.long	pe_header - _head       /* res5: PE header offset */

	/* Parameters patched by cmd/mkimage (found via the cookie_params symbol). */
	.balign 8
	.globl cookie_params
cookie_params:
	.ascii	"CKPARAMS"
p_elf_offset:	.quad 0
p_elf_size:	.quad 0
p_vectors_va:	.quad 0
p_entry_va:	.quad 0

	/* PE32+ header (PE/COFF spec; UEFI 2.10 §2.1.1): one RWX section from
	 * 0x1000 to the end of the image; SizeOfCode, SizeOfImage and the
	 * section sizes are patched by cmd/mkimage. No base relocations: the
	 * code is position independent. Entry: efi_entry (efi.S). */
	.balign 8
pe_header:
	.ascii	"PE\0\0"
	.short	0xaa64                  /* Machine: ARM64 */
	.short	1                       /* NumberOfSections */
	.long	0, 0, 0                 /* TimeDateStamp, symbol table, symbols */
	.short	pe_opt_end - pe_opt     /* SizeOfOptionalHeader */
	.short	0x0206                  /* EXECUTABLE_IMAGE | LINE_NUMS_STRIPPED | DEBUG_STRIPPED */
pe_opt:
	.short	0x20b                   /* PE32+ */
	.byte	0, 0                    /* linker version */
	.long	0                       /* SizeOfCode (patched) */
	.long	0, 0                    /* SizeOf(Un)InitializedData */
	.long	efi_entry               /* AddressOfEntryPoint (linked at 0: an offset) */
	.long	0x1000                  /* BaseOfCode */
	.quad	0                       /* ImageBase */
	.long	0x1000, 0x1000          /* SectionAlignment, FileAlignment */
	.short	0, 0, 0, 0, 0, 0        /* OS, image, subsystem versions */
	.long	0                       /* Win32VersionValue */
	.long	0                       /* SizeOfImage (patched) */
	.long	0x1000                  /* SizeOfHeaders */
	.long	0                       /* CheckSum */
	.short	10                      /* Subsystem: EFI application */
	.short	0                       /* DllCharacteristics */
	.quad	0, 0, 0, 0              /* stack/heap reserve/commit */
	.long	0                       /* LoaderFlags */
	.long	6                       /* NumberOfRvaAndSizes */
	.quad	0, 0, 0, 0, 0, 0        /* data directories: none */
pe_opt_end:
	.ascii	".text\0\0\0"
	.long	0                       /* VirtualSize (patched) */
	.long	0x1000                  /* VirtualAddress */
	.long	0                       /* SizeOfRawData (patched) */
	.long	0x1000                  /* PointerToRawData */
	.long	0, 0
	.short	0, 0
	.long	0xe0000020              /* CODE | EXECUTE | READ | WRITE */

	.text
stub_start:
	mov	x19, x0                 /* FDT PA */
	adr	x20, _head              /* image start PA */
	adrp	x21, bootinfo
	add	x21, x21, :lo12:bootinfo
	str	x1, [x21, #BI_CMDLINE_PA] /* EFI stub: command line (0: FDT bootargs) */
	str	x2, [x21, #BI_EFI_PA]   /* EFI stub: handoff block (0: none) */
	mov	x23, #0                 /* UART unknown until FDT parsed */

	/* Boot stack (SP_EL1 / SP_EL2 as the current EL selects). */
	adrp	x0, boot_stack_hi
	add	x0, x0, :lo12:boot_stack_hi
	mov	sp, x0

	mrs	x0, CurrentEL
	lsr	x0, x0, #2
	and	x0, x0, #3
	str	x0, [x21, #BI_CURRENT_EL]
	adr	x1, secondary_entry
	str	x1, [x21, #BI_SECONDARY_PA]
	cmp	x0, #2
	b.eq	drop_from_el2
	cmp	x0, #1
	b.ne	halt_silent             /* EL3 / EL0 entry unsupported */
	b	at_el1

drop_from_el2:
	/* UNTESTED in M00 (QEMU virt default enters at EL1). */
	mov	x0, #(1 << 31)          /* HCR_EL2.RW: EL1 is AArch64 */
	msr	hcr_el2, x0
	mrs	x0, cnthctl_el2
	orr	x0, x0, #3              /* EL1PCTEN | EL1PCEN */
	msr	cnthctl_el2, x0
	msr	cntvoff_el2, xzr
	mov	x0, #0x33ff
	msr	cptr_el2, x0            /* no FP/SIMD traps to EL2 */
	ldr	x0, =0x30d00800
	msr	sctlr_el1, x0
	mov	x0, sp
	msr	sp_el1, x0
	mov	x0, #0x3c5              /* EL1h, DAIF masked */
	msr	spsr_el2, x0
	adr	x0, at_el1
	msr	elr_el2, x0
	eret

at_el1:
	/* FP/SIMD accessible at EL1 and EL0 (CPACR_EL1.FPEN = 0b11). */
	mov	x0, #(3 << 20)
	msr	cpacr_el1, x0
	adr	x0, early_vectors
	msr	vbar_el1, x0
	isb

	/* ---- FDT ---- */
	mov	x0, x19
	bl	fdt_parse               /* fills BI_MEM_*, BI_UART_PA, BI_DTB_* ; sets x23 */
	/* Booted by the EFI stub: RAM is the free run it chose (the FDT's
	 * /memory also covers firmware runtime regions). */
	ldr	x0, [x21, #BI_EFI_PA]
	cbz	x0, 1f
	ldr	x1, [x0]
	ldr	x2, =0x314946454b4f4f43  /* "COOKEFI1" */
	cmp	x1, x2
	adr	x0, err_efi
	b.ne	fatal
	ldr	x0, [x21, #BI_EFI_PA]
	ldr	x1, [x0, #16]
	ldr	x2, [x0, #24]
	str	x1, [x21, #BI_MEM_BASE]
	sub	x2, x2, x1
	str	x2, [x21, #BI_MEM_SIZE]
1:
	adr	x0, msg_hello
	bl	puts
	adr	x0, msg_mem
	bl	puts
	ldr	x0, [x21, #BI_MEM_BASE]
	bl	puthex
	adr	x0, msg_plus
	bl	puts
	ldr	x0, [x21, #BI_MEM_SIZE]
	bl	puthex
	bl	putnl

	/* RAM range must be 2 MiB aligned for the block physmap. */
	ldr	x0, [x21, #BI_MEM_BASE]
	ldr	x1, [x21, #BI_MEM_SIZE]
	orr	x2, x0, x1
	tst	x2, #(BLOCK_2M - 1)
	adr	x0, err_memalign
	b.ne	fatal
	ldr	x0, [x21, #BI_MEM_BASE]
	add	x26, x0, x1             /* x26 = RAM end */
	/* Image must be inside RAM. */
	cmp	x20, x0
	adr	x0, err_imgram
	b.lo	fatal

	/* ---- Bump allocator start: after the stub+ELF image and the FDT ---- */
	adr	x0, cookie_params
	ldr	x1, [x0, #8]            /* elf_offset */
	ldr	x2, [x0, #16]           /* elf_size */
	cbz	x2, 1f
	add	x28, x20, x1            /* x28 = ELF PA */
	str	x28, [x21, #BI_ELF_PA]
	str	x2, [x21, #BI_ELF_SIZE]
	add	x3, x28, x2             /* image end */
	b	2f
1:	adr	x0, err_noelf
	b	fatal
2:	add	x3, x3, #(PAGE_SIZE - 1)
	and	x3, x3, #~(PAGE_SIZE - 1)
	str	x20, [x21, #BI_IMAGE_START]
	str	x3, [x21, #BI_IMAGE_END]
	ldr	x4, [x21, #BI_DTB_PA]
	ldr	x5, [x21, #BI_DTB_SIZE]
	add	x5, x4, x5              /* dtb end */
	cmp	x4, x3
	b.lo	3f                      /* FDT below image end: it must also end below image start */
	add	x3, x5, #(PAGE_SIZE - 1)
	and	x3, x3, #~(PAGE_SIZE - 1)
	b	4f
3:	cmp	x5, x20
	adr	x0, err_dtboverlap
	b.hi	fatal
4:	/* EFI stub: the command line and the handoff block follow the FDT;
	 * the handoff block and the live system, if any, are last (efi.S).
	 * Allocate after them. */
	ldr	x4, [x21, #BI_EFI_PA]
	cbz	x4, 5f
	ldp	x5, x6, [x4, #80]
	add	x4, x4, #EFI_HANDOFF_SIZE
	cbz	x5, 6f
	add	x4, x5, x6
	add	x4, x4, #(PAGE_SIZE - 1)
	and	x4, x4, #~(PAGE_SIZE - 1)
6:	cmp	x4, x3
	csel	x3, x4, x3, hi
5:	mov	x22, x3                 /* x22 = bump pointer */
	str	x22, [x21, #BI_ALLOC_START]

	/* ---- Page table roots ---- */
	bl	alloc_page
	mov	x24, x0
	str	x24, [x21, #BI_TTBR0]
	bl	alloc_page
	mov	x25, x0
	str	x25, [x21, #BI_TTBR1]
	ldr	x0, =PHYS_OFF
	str	x0, [x21, #BI_PHYS_OFF]

	/* physmap: RAM as Normal RW XN, 2 MiB blocks. */
	ldr	x27, [x21, #BI_MEM_BASE]
5:	cmp	x27, x26
	b.hs	6f
	mov	x0, x25
	ldr	x1, =PHYS_OFF
	add	x1, x1, x27
	mov	x2, x27
	ldr	x3, =ATTR_NORMAL_RW_XN
	mov	x4, #2
	bl	map
	add	x27, x27, #BLOCK_2M
	b	5b
6:	/* physmap: UART page as Device. */
	ldr	x2, [x21, #BI_UART_PA]
	and	x2, x2, #~(PAGE_SIZE - 1)
	mov	x0, x25
	ldr	x1, =PHYS_OFF
	add	x1, x1, x2
	ldr	x3, =ATTR_DEVICE
	mov	x4, #3
	bl	map

	/* Identity map of the stub (RO+X) so the MMU-enable sequence keeps fetching. */
	and	x27, x20, #~(BLOCK_2M - 1)
	str	x27, [x21, #BI_IDENT_START]
	adrp	x9, _stub_end
	add	x9, x9, :lo12:_stub_end
	mov	x10, #(BLOCK_2M - 1)
	add	x9, x9, x10
	and	x9, x9, #~(BLOCK_2M - 1)
	str	x9, [x21, #BI_IDENT_END]
7:	ldr	x9, [x21, #BI_IDENT_END]
	cmp	x27, x9
	b.hs	8f
	mov	x0, x24
	mov	x1, x27
	mov	x2, x27
	ldr	x3, =ATTR_NORMAL_RO_X
	mov	x4, #2
	bl	map
	add	x27, x27, #BLOCK_2M
	b	7b
8:
	/* ---- Stock Go ELF ---- */
	bl	elf_load
	adr	x0, msg_elfok
	bl	puts
	ldr	x0, [x21, #BI_ELF_ENTRY]
	bl	puthex
	bl	putnl

	/* Shim entry points (resolved by mkimage from the ELF symbol table). */
	adr	x0, cookie_params
	ldr	x1, [x0, #24]
	str	x1, [x21, #BI_VECTORS_VA]
	ldr	x2, [x0, #32]
	str	x2, [x21, #BI_BOOT_ENTRY_VA]
	tst	x1, #0x7ff              /* VBAR_EL1 requires 2 KiB alignment */
	adr	x0, err_vecalign
	b.ne	fatal
	mov	x0, x1
	bl	va_is_exec
	cbz	x0, 9f
	ldr	x0, [x21, #BI_BOOT_ENTRY_VA]
	bl	va_is_exec
	cbz	x0, 9f
	b	10f
9:	adr	x0, err_entryx
	b	fatal
10:
	adrp	x0, boot_stack_lo
	add	x0, x0, :lo12:boot_stack_lo
	str	x0, [x21, #BI_BOOT_STACK_LO]
	adrp	x0, boot_stack_hi
	add	x0, x0, :lo12:boot_stack_hi
	str	x0, [x21, #BI_BOOT_STACK_HI]
	str	x22, [x21, #BI_ALLOC_NEXT]
	ldr	x0, =BI_MAGIC_VALUE
	str	x0, [x21, #BI_MAGIC]
	mov	x0, #BI_VERSION_VALUE
	str	x0, [x21, #BI_VERSION]

	/* ---- Cache maintenance: invalidate D-cache lines covering everything written with MMU off ---- */
	mrs	x0, ctr_el0
	ubfx	x0, x0, #16, #4         /* DminLine (log2 words) */
	mov	x1, #4
	lsl	x1, x1, x0              /* line size in bytes */
	sub	x2, x1, #1
	bic	x0, x20, x2
11:	cmp	x0, x22
	b.hs	12f
	dc	ivac, x0
	add	x0, x0, x1
	b	11b
12:	dsb	sy
	ic	iallu
	dsb	sy
	isb

	/* ---- MMU on ---- */
	ldr	x0, =MAIR_VALUE
	msr	mair_el1, x0
	mrs	x1, id_aa64mmfr0_el1
	and	x1, x1, #0xf            /* PARange */
	cmp	x1, #5
	b.ls	13f
	mov	x1, #5                  /* cap IPS at 48 bits */
13:	ldr	x0, =0xb5103510         /* T0SZ=16 WBWA inner-shareable TG0=4K | T1SZ=16 WBWA IS TG1=4K */
	orr	x0, x0, x1, lsl #32     /* IPS */
	msr	tcr_el1, x0
	msr	ttbr0_el1, x24
	msr	ttbr1_el1, x25
	isb
	tlbi	vmalle1
	dsb	nsh
	isb
	ldr	x0, =SCTLR_VALUE
	msr	sctlr_el1, x0
	isb

	/* Now executing via the identity map. Data/stack move to the physmap. */
	ldr	x9, =PHYS_OFF
	add	x21, x21, x9            /* bootinfo VA */
	add	x23, x23, x9            /* UART VA (Device mapping) */
	mov	x0, sp
	add	x0, x0, x9
	mov	sp, x0
	adr	x0, msg_mmu
	bl	puts

	mov	x0, x21
	ldr	x1, [x21, #BI_BOOT_ENTRY_VA]
	br	x1                      /* shim·bootEntry never returns */

/* ------------------------------------------------------------------
 * Secondary CPUs (M01). PSCI CPU_ON enters here with the MMU off and
 * x0 = PA of this CPU's start block, written and cleaned to PoC by the shim:
 *   [0] TTBR0  [8] TTBR1  [16] TCR  [24] MAIR  [32] SCTLR
 *   [40] trap-stack top VA  [48] shim entry VA  [56] CPU index
 * Runs from the identity map, which the shim keeps until every secondary
 * has reported in. EL2 entry (virtualization=on) drops to EL1h first.
 * ------------------------------------------------------------------ */
	.globl secondary_entry
secondary_entry:
	mov	x19, x0
	mrs	x1, CurrentEL
	lsr	x1, x1, #2
	and	x1, x1, #3
	cmp	x1, #1
	b.eq	sec_el1
	cmp	x1, #2
	b.ne	sec_halt
	mov	x1, #(1 << 31)          /* HCR_EL2.RW */
	msr	hcr_el2, x1
	mrs	x1, cnthctl_el2
	orr	x1, x1, #3
	msr	cnthctl_el2, x1
	msr	cntvoff_el2, xzr
	mov	x1, #0x33ff
	msr	cptr_el2, x1
	ldr	x1, =0x30d00800
	msr	sctlr_el1, x1
	mov	x1, #0x3c5              /* EL1h, DAIF masked */
	msr	spsr_el2, x1
	adr	x1, sec_el1
	msr	elr_el2, x1
	eret
sec_el1:
	mov	x1, #(3 << 20)
	msr	cpacr_el1, x1
	adr	x1, early_vectors
	msr	vbar_el1, x1
	ldr	x1, [x19, #24]
	msr	mair_el1, x1
	ldr	x1, [x19, #16]
	msr	tcr_el1, x1
	ldr	x1, [x19, #0]
	msr	ttbr0_el1, x1
	ldr	x1, [x19, #8]
	msr	ttbr1_el1, x1
	isb
	tlbi	vmalle1
	dsb	nsh
	isb
	ldr	x1, [x19, #32]
	ldr	x2, [x19, #40]
	ldr	x3, [x19, #48]
	ldr	x0, [x19, #56]
	msr	sctlr_el1, x1
	isb
	mov	sp, x2
	br	x3                      /* shim·secondaryEntry, never returns */
sec_halt:
	wfe
	b	sec_halt

/* ------------------------------------------------------------------ */
/* alloc_page: x0 = zeroed 4 KiB frame PA. Clobbers x0-x2. Uses x22/x26. */
alloc_page:
	mov	x0, x22
	add	x1, x22, #PAGE_SIZE
	cmp	x1, x26
	b.hi	1f
	mov	x22, x1
	mov	x2, x0
2:	stp	xzr, xzr, [x2], #16
	cmp	x2, x1
	b.lo	2b
	ret
1:	adr	x0, err_oom
	b	fatal

/*
 * map: x0 = root table PA, x1 = VA, x2 = PA, x3 = attributes, x4 = level (2 or 3).
 * Walks/creates tables with the MMU off (tables addressed by PA). Fails on any
 * existing mapping (overlap) or block where a table is needed.
 * Clobbers x0-x15.
 */
map:
	mov	x15, x30
	mov	x9, x0                  /* current table */
	mov	x10, #0                 /* level */
	mov	x11, x1
	mov	x12, x2
	mov	x13, x3
	mov	x14, x4
1:	/* idx = (va >> (39 - 9*level)) & 511 */
	mov	x5, #9
	mul	x5, x5, x10
	mov	x6, #39
	sub	x6, x6, x5
	lsr	x7, x11, x6
	and	x7, x7, #511
	add	x8, x9, x7, lsl #3      /* &table[idx] */
	cmp	x10, x14
	b.eq	3f
	ldr	x5, [x8]
	cbnz	x5, 2f
	bl	alloc_page
	orr	x5, x0, #3
	str	x5, [x8]
2:	and	x6, x5, #3
	cmp	x6, #3
	adr	x0, err_mapblock
	b.ne	fatal
	and	x9, x5, #0x0000fffffffff000
	add	x10, x10, #1
	b	1b
3:	ldr	x5, [x8]
	adr	x0, err_overlap
	cbnz	x5, fatal
	orr	x5, x12, x13
	cmp	x14, #3
	b.eq	4f
	orr	x5, x5, #1              /* block descriptor */
	b	5f
4:	orr	x5, x5, #3              /* page descriptor */
5:	str	x5, [x8]
	mov	x30, x15
	ret

/* va_is_exec: x0 = VA -> x0 = 1 if inside a loaded PF_X segment, else 0. */
va_is_exec:
	ldr	x1, [x21, #BI_NSEG]
	add	x2, x21, #BI_SEGS
1:	cbz	x1, 3f
	ldp	x3, x4, [x2]
	ldr	x5, [x2, #16]
	add	x2, x2, #BI_SEG_SIZE
	sub	x1, x1, #1
	tst	x5, #PF_X
	b.eq	1b
	cmp	x0, x3
	b.lo	1b
	cmp	x0, x4
	b.hs	1b
	mov	x0, #1
	ret
3:	mov	x0, #0
	ret

/*
 * elf_load: validate and load the ELF at x28 (size in BI_ELF_SIZE) into TTBR0 (x24).
 * Only aligned loads are used (MMU off => Device memory semantics).
 */
elf_load:
	str	x30, [sp, #-16]!
	ldr	x27, [x21, #BI_ELF_SIZE]
	cmp	x27, #64
	adr	x0, err_elfhdr
	b.lo	fatal
	ldr	w1, [x28]
	ldr	w2, =0x464c457f
	cmp	w1, w2
	b.ne	fatal
	ldrb	w1, [x28, #4]           /* EI_CLASS */
	cmp	w1, #2
	b.ne	fatal
	ldrb	w1, [x28, #5]           /* EI_DATA */
	cmp	w1, #1
	b.ne	fatal
	ldrb	w1, [x28, #6]           /* EI_VERSION */
	cmp	w1, #1
	b.ne	fatal
	ldrh	w1, [x28, #16]          /* e_type == ET_EXEC */
	cmp	w1, #2
	b.ne	fatal
	ldrh	w1, [x28, #18]          /* e_machine == EM_AARCH64 */
	cmp	w1, #183
	b.ne	fatal
	ldrh	w1, [x28, #54]          /* e_phentsize */
	cmp	w1, #56
	b.ne	fatal
	ldrh	w14, [x28, #56]         /* e_phnum */
	cbz	w14, fatal
	cmp	w14, #64
	b.hi	fatal
	ldr	x1, [x28, #24]
	str	x1, [x21, #BI_ELF_ENTRY]
	ldr	x13, [x28, #32]         /* e_phoff */
	tst	x13, #7
	b.ne	fatal
	mov	x1, #56
	mul	x1, x1, x14
	cmp	x13, x27
	b.hs	fatal
	sub	x2, x27, x13
	cmp	x1, x2
	b.hi	fatal
	str	x14, [x21, #BI_ELF_PHNUM]
	str	xzr, [x21, #BI_ELF_PHDR]
	str	xzr, [x21, #BI_NSEG]

	add	x12, x28, x13           /* x12 = current phdr */
ph_loop:
	cbz	x14, ph_done
	ldr	w1, [x12]               /* p_type */
	cmp	w1, #3                  /* PT_INTERP */
	adr	x0, err_interp
	b.eq	fatal
	cmp	w1, #7                  /* PT_TLS */
	adr	x0, err_tls
	b.eq	fatal
	cmp	w1, #6                  /* PT_PHDR */
	b.ne	1f
	ldr	x2, [x12, #16]
	str	x2, [x21, #BI_ELF_PHDR]
	b	ph_next
1:	cmp	w1, #1                  /* PT_LOAD */
	b.ne	ph_next
	bl	load_segment
ph_next:
	add	x12, x12, #56
	sub	x14, x14, #1
	b	ph_loop
ph_done:
	ldr	x0, [x21, #BI_NSEG]
	cbz	x0, 2f
	ldr	x0, [x21, #BI_ELF_PHDR]
	cbnz	x0, 3f
	/* No PT_PHDR: derive from the PT_LOAD that maps file offset 0. */
	ldr	x0, [x21, #BI_SEGS]     /* first segment va_start */
	add	x0, x0, x13
	str	x0, [x21, #BI_ELF_PHDR]
3:	/* entry must be executable */
	ldr	x0, [x21, #BI_ELF_ENTRY]
	bl	va_is_exec
	cbz	x0, 2f
	ldr	x30, [sp], #16
	ret
2:	adr	x0, err_elfseg
	b	fatal

/* load_segment: x12 = phdr. Clobbers x0-x11, x15-x18 (preserves x12-x14, x27, x28). */
load_segment:
	mov	x18, x30
	stp	x12, x13, [sp, #-32]!   /* map clobbers x9-x15 */
	str	x14, [sp, #16]
	ldr	w16, [x12, #4]          /* p_flags */
	ldr	x1, [x12, #8]           /* p_offset */
	ldr	x2, [x12, #16]          /* p_vaddr */
	ldr	x3, [x12, #32]          /* p_filesz */
	ldr	x4, [x12, #40]          /* p_memsz */
	adr	x0, err_elfseg
	cbz	x4, fatal
	cmp	x3, x4
	b.hi	fatal
	cmp	x1, x27
	b.hi	fatal
	sub	x5, x27, x1
	cmp	x3, x5
	b.hi	fatal
	eor	x5, x1, x2
	tst	x5, #(PAGE_SIZE - 1)    /* offset/vaddr congruent mod page */
	b.ne	fatal
	adds	x5, x2, x4              /* vaddr + memsz */
	b.cs	fatal
	ldr	x6, =0x0001000000000000 /* kernel runtime domain: upper half of TTBR0 (ADR-0004) */
	cmp	x5, x6
	b.hi	fatal
	ldr	x6, =0x0000800000000000
	cmp	x2, x6
	b.lo	fatal
	and	x6, x16, #(PF_W | PF_X)
	cmp	x6, #(PF_W | PF_X)
	adr	x0, err_wx
	b.eq	fatal
	/* record segment */
	ldr	x6, [x21, #BI_NSEG]
	cmp	x6, #BI_MAX_SEGS
	adr	x0, err_elfseg
	b.hs	fatal
	mov	x7, #BI_SEG_SIZE
	mul	x7, x7, x6
	add	x7, x7, #BI_SEGS
	add	x7, x21, x7
	and	x8, x2, #~(PAGE_SIZE - 1)
	add	x9, x5, #(PAGE_SIZE - 1)
	and	x9, x9, #~(PAGE_SIZE - 1)
	stp	x8, x9, [x7]
	str	x16, [x7, #16]
	add	x6, x6, #1
	str	x6, [x21, #BI_NSEG]
	/* attributes */
	ldr	x17, =ATTR_NORMAL_RO_XN
	tst	x16, #PF_X
	b.eq	1f
	ldr	x17, =ATTR_NORMAL_RO_X
1:	tst	x16, #PF_W
	b.eq	2f
	ldr	x17, =ATTR_NORMAL_RW_XN
2:	/* per page: x8 = va, x9 = end, x2 = vaddr, x3 = filesz, x1 = offset */
	stp	x1, x2, [sp, #-32]!
	stp	x3, x9, [sp, #16]
seg_page:
	ldp	x1, x2, [sp]
	ldp	x3, x9, [sp, #16]
	cmp	x8, x9
	b.hs	seg_done
	bl	alloc_page              /* x0 = zeroed frame */
	mov	x11, x0
	ldp	x1, x2, [sp]
	ldp	x3, x9, [sp, #16]
	/* copy [max(va, vaddr), min(va+4K, vaddr+filesz)) */
	add	x4, x2, x3              /* file end VA */
	cmp	x8, x2
	csel	x5, x8, x2, hs          /* cs = max(va, vaddr) */
	add	x6, x8, #PAGE_SIZE
	cmp	x6, x4
	csel	x6, x6, x4, ls          /* ce = min */
	cmp	x5, x6
	b.hs	4f
	sub	x7, x5, x2              /* offset within segment */
	add	x7, x7, x1
	add	x7, x7, x28             /* src PA */
	sub	x10, x5, x8
	add	x10, x10, x11           /* dst PA */
	sub	x6, x6, x5              /* count */
3:	ldrb	w4, [x7], #1
	strb	w4, [x10], #1
	subs	x6, x6, #1
	b.ne	3b
4:	mov	x0, x24
	mov	x1, x8
	mov	x2, x11
	mov	x3, x17
	mov	x4, #3
	stp	x8, x17, [sp, #-16]!
	bl	map
	ldp	x8, x17, [sp], #16
	add	x8, x8, #PAGE_SIZE
	b	seg_page
seg_done:
	add	sp, sp, #32
	ldp	x12, x13, [sp]
	ldr	x14, [sp, #16]
	add	sp, sp, #32
	mov	x30, x18
	ret

/*
 * fdt_parse: x0 = FDT PA. Root #address-cells/#size-cells must be 2/2 (checked).
 * Records the first device_type="memory" node reg and the first "arm,pl011" reg.
 */
fdt_parse:
	mov	x17, x30
	mov	x15, x0
	str	x15, [x21, #BI_DTB_PA]
	ldr	w1, [x15]
	rev	w1, w1
	ldr	w2, =0xd00dfeed
	cmp	w1, w2
	adr	x0, err_fdt
	b.ne	fatal
	ldr	w1, [x15, #4]
	rev	w1, w1
	str	x1, [x21, #BI_DTB_SIZE]
	ldr	w2, [x15, #8]
	rev	w2, w2
	add	x6, x15, x2             /* p */
	ldr	w3, [x15, #12]
	rev	w3, w3
	add	x8, x15, x3             /* strings */
	ldr	w4, [x15, #36]
	rev	w4, w4
	add	x7, x6, x4              /* struct end */
	mov	x9, #0                  /* depth */
	mov	x10, #0                 /* node flags: 1=memory 2=pl011 */
	mov	x11, #0                 /* node reg ptr */
	mov	x12, #2                 /* root #address-cells (default per spec is 2) */
	mov	x13, #1                 /* root #size-cells (default per spec is 1) */
	mov	x16, #0                 /* found flags */
fdt_loop:
	cmp	x6, x7
	adr	x0, err_fdt
	b.hs	fatal
	ldr	w14, [x6], #4
	rev	w14, w14
	cmp	w14, #1
	b.eq	fdt_begin
	cmp	w14, #2
	b.eq	fdt_end
	cmp	w14, #3
	b.eq	fdt_prop
	cmp	w14, #4
	b.eq	fdt_loop
	cmp	w14, #9
	b.eq	fdt_done
	b	fatal
fdt_begin:
	add	x9, x9, #1
	cmp	x9, #2
	b.ne	1f
	mov	x10, #0
	mov	x11, #0
1:	ldrb	w0, [x6], #1
	cbnz	w0, 1b
	add	x6, x6, #3
	and	x6, x6, #~3
	b	fdt_loop
fdt_end:
	cmp	x9, #2
	b.ne	3f
	cbz	x11, 3f
	cmp	x12, #2
	b.ne	fdt_cells
	cmp	x13, #2
	b.ne	fdt_cells
	tbz	x10, #0, 2f
	tbnz	x16, #0, 2f
	ldp	w0, w1, [x11]
	rev	w0, w0
	rev	w1, w1
	orr	x0, x1, x0, lsl #32
	str	x0, [x21, #BI_MEM_BASE]
	ldp	w0, w1, [x11, #8]
	rev	w0, w0
	rev	w1, w1
	orr	x0, x1, x0, lsl #32
	str	x0, [x21, #BI_MEM_SIZE]
	orr	x16, x16, #1
2:	tbz	x10, #1, 3f
	tbnz	x16, #1, 3f
	ldp	w0, w1, [x11]
	rev	w0, w0
	rev	w1, w1
	orr	x0, x1, x0, lsl #32
	str	x0, [x21, #BI_UART_PA]
	mov	x23, x0
	orr	x16, x16, #2
3:	sub	x9, x9, #1
	b	fdt_loop
fdt_prop:
	ldp	w4, w5, [x6], #8        /* len, nameoff */
	rev	w4, w4
	rev	w5, w5
	mov	x3, x6                  /* value */
	add	x6, x6, x4
	add	x6, x6, #3
	and	x6, x6, #~3
	add	x2, x8, x5              /* name */
	cmp	x9, #1
	b.ne	5f
	adr	x1, s_addrcells
	bl	fdt_streq
	cbz	x0, 4f
	ldr	w12, [x3]
	rev	w12, w12
	b	fdt_loop
4:	adr	x1, s_sizecells
	bl	fdt_streq
	cbz	x0, fdt_loop
	ldr	w13, [x3]
	rev	w13, w13
	b	fdt_loop
5:	cmp	x9, #2
	b.ne	fdt_loop
	adr	x1, s_reg
	bl	fdt_streq
	cbz	x0, 6f
	cmp	x4, #16
	b.lo	fdt_loop
	mov	x11, x3
	b	fdt_loop
6:	adr	x1, s_devtype
	bl	fdt_streq
	cbz	x0, 7f
	mov	x0, x3
	adr	x1, s_memory
	mov	x5, x2
	mov	x2, x0
	bl	fdt_streq
	cbz	x0, fdt_loop
	orr	x10, x10, #1
	b	fdt_loop
7:	adr	x1, s_compatible
	bl	fdt_streq
	cbz	x0, fdt_loop
	/* scan NUL-separated compatible list [x3, x3+x4) */
	add	x5, x3, x4
8:	cmp	x3, x5
	b.hs	fdt_loop
	mov	x2, x3
	adr	x1, s_pl011
	bl	fdt_streq
	cbz	x0, 9f
	orr	x10, x10, #2
	b	fdt_loop
9:	ldrb	w0, [x3], #1
	cbnz	w0, 9b
	b	8b
fdt_done:
	tst	x16, #1
	adr	x0, err_nomem
	b.eq	fatal
	tst	x16, #2
	adr	x0, err_nouart
	b.eq	fatal
	mov	x30, x17
	ret
fdt_cells:
	adr	x0, err_cells
	b	fatal

/* fdt_streq: x2 = candidate (NUL-terminated), x1 = literal. x0 = 1 if equal. Clobbers x0, x1, w18, w0. */
fdt_streq:
	stp	x2, x3, [sp, #-16]!
1:	ldrb	w0, [x2], #1
	ldrb	w18, [x1], #1
	cmp	w0, w18
	b.ne	2f
	cbnz	w0, 1b
	mov	x0, #1
	ldp	x2, x3, [sp], #16
	ret
2:	mov	x0, #0
	ldp	x2, x3, [sp], #16
	ret

/* ---- early console (PL011, polled). x23 = UART base (PA or VA), 0 = none ---- */
putc:
	cbz	x23, 2f
1:	ldr	w1, [x23, #0x18]        /* UARTFR */
	tbnz	w1, #5, 1b              /* TXFF */
	strb	w0, [x23]               /* UARTDR */
2:	ret

puts:
	mov	x3, x30
	mov	x2, x0
1:	ldrb	w0, [x2], #1
	cbz	w0, 2f
	bl	putc
	b	1b
2:	mov	x30, x3
	ret

putnl:
	mov	x3, x30
	mov	x0, #'\n'
	bl	putc
	mov	x30, x3
	ret

puthex:
	mov	x4, x30
	mov	x2, x0
	mov	x5, #60
	mov	x0, #'0'
	bl	putc
	mov	x0, #'x'
	bl	putc
1:	lsr	x0, x2, x5
	and	x0, x0, #0xf
	cmp	x0, #10
	add	x6, x0, #'0'
	add	x7, x0, #('a' - 10)
	csel	x0, x6, x7, lo
	bl	putc
	subs	x5, x5, #4
	b.ge	1b
	mov	x30, x4
	ret

/* fatal: x0 = message. Prints and halts. */
fatal:
	mov	x9, x0
	adr	x0, msg_fatal
	bl	puts
	mov	x0, x9
	bl	puts
	bl	putnl
halt_silent:
	wfi
	b	halt_silent

/* Early vectors: any exception before the shim installs its table is fatal. */
	.balign 2048
early_vectors:
	.rept 16
	.balign 128
	mrs	x9, esr_el1
	mrs	x10, elr_el1
	mrs	x11, far_el1
	b	early_exc
	.endr
early_exc:
	adr	x0, msg_exc
	bl	puts
	mov	x0, x9
	bl	puthex
	mov	x0, #' '
	bl	putc
	mov	x0, x10
	bl	puthex
	mov	x0, #' '
	bl	putc
	mov	x0, x11
	bl	puthex
	bl	putnl
	b	halt_silent

	.section .rodata
msg_hello:	.asciz "cookie-boot: stub entered (FDT ok)\n"
msg_mem:	.asciz "cookie-boot: RAM "
msg_plus:	.asciz " + "
msg_elfok:	.asciz "cookie-boot: Go ELF loaded, entry "
msg_mmu:	.asciz "cookie-boot: MMU on, entering shim\n"
msg_fatal:	.asciz "cookie-boot: FATAL: "
msg_exc:	.asciz "cookie-boot: early exception ESR/ELR/FAR "
err_fdt:	.asciz "invalid FDT"
err_cells:	.asciz "root #address-cells/#size-cells != 2/2"
err_nomem:	.asciz "no /memory node"
err_efi:	.asciz "bad EFI handoff block"
err_nouart:	.asciz "no arm,pl011 node"
err_memalign:	.asciz "RAM base/size not 2MiB aligned"
err_imgram:	.asciz "image not inside RAM"
err_noelf:	.asciz "no embedded ELF (mkimage params missing)"
err_dtboverlap:	.asciz "FDT overlaps image"
err_oom:	.asciz "boot allocator out of memory"
err_mapblock:	.asciz "page table: block where table expected"
err_overlap:	.asciz "page table: overlapping mapping"
err_elfhdr:	.asciz "invalid ELF header (need ELF64 LE EM_AARCH64 ET_EXEC)"
err_elfseg:	.asciz "invalid ELF program header / segment"
err_interp:	.asciz "PT_INTERP: dynamic kernel ELF unsupported"
err_tls:	.asciz "PT_TLS unsupported in kernel runtime domain"
err_wx:		.asciz "W+X segment rejected"
err_vecalign:	.asciz "vectors not 2KiB aligned"
err_entryx:	.asciz "shim entry/vectors not in executable segment"
s_addrcells:	.asciz "#address-cells"
s_sizecells:	.asciz "#size-cells"
s_reg:		.asciz "reg"
s_devtype:	.asciz "device_type"
s_memory:	.asciz "memory"
s_compatible:	.asciz "compatible"
s_pl011:	.asciz "arm,pl011"

	.data
	.balign 16
bootinfo:
	.space	BI_SIZE
	.balign 4096
boot_stack_lo:
	.space	16384
boot_stack_hi:
	.balign 4096
	.globl _stub_end
_stub_end:

#include "efi.S"
