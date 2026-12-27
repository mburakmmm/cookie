/*
 * Cookie x86-64 boot stub (M12).
 *
 * The image is a PE32+ EFI application: UEFI firmware starts efi_entry
 * (efi.S), which copies the image to the RAM the kernel will own, leaves
 * the boot services and jumps to stub_start of the copy, still on the
 * firmware's page tables (long mode, identity mapped, interrupts off):
 * rdi = command line (0: none), rsi = EFI handoff block (bootinfo.h).
 *
 * Responsibilities (pre-runtime, no Go code executes here), as arm64's:
 *   1. The console (16550 at 0x3f8), an IDT that reports early exceptions.
 *   2. Page tables (one root, 4 levels, 4 KiB pages):
 *        physmap PHYS_OFF+PA (RAM: RW NX, 2 MiB pages)
 *        identity map of this stub (RO+X, 2 MiB pages, removed by the shim)
 *        PT_LOAD segments of the stock Go ELF at their link addresses.
 *   3. ELF64 validation and loading with bounds, congruence, overlap and
 *      W^X checks. Go code bytes are copied verbatim, never patched.
 *   4. The low-memory code other CPUs start with (tramp_start).
 *   5. The new root, then shim·bootEntry (inside the Go ELF) with
 *      rdi = physmap address of the bootinfo block.
 *
 * Position independent: only rip-relative references.
 * Registers of the stub: r12 bootinfo, r13 bump pointer, r14 its limit,
 * r15 page table root, rbx ELF.
 */
#include "../../boot/bootinfo.h"

#define PAGE_SIZE   4096
#define BLOCK_2M    0x200000
#define PHYS_OFF    0xffffc00000000000
#define KERNEL_LOW  0xffffffff80000000    /* the Go ELF's segments: here or above */

#define PTE_P   (1 << 0)
#define PTE_W   (1 << 1)
#define PTE_U   (1 << 2)
#define PTE_A   (1 << 5)
#define PTE_D   (1 << 6)
#define PTE_PS  (1 << 7)
#define PTE_G   (1 << 8)
#define PTE_NX  (1 << 63)
#define ADDR_MASK 0x000ffffffffff000

#define ATTR_RW (PTE_P | PTE_W | PTE_A | PTE_D | PTE_G | PTE_NX)
#define ATTR_RO (PTE_P | PTE_A | PTE_G | PTE_NX)
#define ATTR_RX (PTE_P | PTE_A | PTE_G)

#define PF_X 1
#define PF_W 2

#define COM1 0x3f8

	.intel_syntax noprefix
	.section .text.head, "ax"
	.globl _head
_head:
	/* DOS header. QEMU writes to 0x20..0x23 of an image without a Linux
	 * boot header: left unused. */
	.ascii	"MZ"
	.balign 16
	.quad	0                       /* 0x10: image size, patched by cmd/mkimage */
	.org	0x3c
	.long	pe_header - _head

	/* Parameters patched by cmd/mkimage (found via the cookie_params symbol). */
	.balign 8
	.globl cookie_params
cookie_params:
	.ascii	"CKPARAMS"
p_elf_offset:	.quad 0
p_elf_size:	.quad 0
p_vectors_va:	.quad 0
p_entry_va:	.quad 0

	/* PE32+ header: as arch/arm64/boot/boot.S, for x86-64. */
	.balign 8
pe_header:
	.ascii	"PE\0\0"
	.short	0x8664                  /* Machine: x64 */
	.short	1                       /* NumberOfSections */
	.long	0, 0, 0
	.short	pe_opt_end - pe_opt
	.short	0x0206                  /* EXECUTABLE_IMAGE | LINE_NUMS_STRIPPED | DEBUG_STRIPPED */
pe_opt:
	.short	0x20b                   /* PE32+ */
	.byte	0, 0
	.long	0                       /* SizeOfCode (patched) */
	.long	0, 0
	.long	efi_entry               /* AddressOfEntryPoint (linked at 0: an offset) */
	.long	0x1000                  /* BaseOfCode */
	.quad	0                       /* ImageBase */
	.long	0x1000, 0x1000          /* SectionAlignment, FileAlignment */
	.short	0, 0, 0, 0, 0, 0
	.long	0
	.long	0                       /* SizeOfImage (patched) */
	.long	0x1000                  /* SizeOfHeaders */
	.long	0
	.short	10                      /* Subsystem: EFI application */
	.short	0
	.quad	0, 0, 0, 0
	.long	0
	.long	6                       /* NumberOfRvaAndSizes */
	.quad	0, 0, 0, 0, 0, 0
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
	cli
	cld
	lea	rsp, [rip + boot_stack_hi]
	lea	r12, [rip + bootinfo]
	mov	[r12 + BI_CMDLINE_PA], rdi
	mov	[r12 + BI_EFI_PA], rsi
	mov	qword ptr [r12 + BI_UART_PA], COM1

	/* Console: 115200 8N1, FIFOs on, no interrupts. */
	mov	dx, COM1 + 1
	xor	eax, eax
	out	dx, al
	mov	dx, COM1 + 3
	mov	al, 0x80
	out	dx, al
	mov	dx, COM1
	mov	al, 1
	out	dx, al
	mov	dx, COM1 + 1
	xor	eax, eax
	out	dx, al
	mov	dx, COM1 + 3
	mov	al, 3
	out	dx, al
	mov	dx, COM1 + 2
	mov	al, 7
	out	dx, al
	mov	dx, COM1 + 4
	mov	al, 0x0b                /* DTR, RTS, OUT2 (the interrupt line) */
	out	dx, al

	/* GDT and IDT of the stub. */
	lea	rax, [rip + stub_gdt]
	mov	[rip + stub_gdtr + 2], rax
	lgdt	[rip + stub_gdtr]
	lea	rax, [rip + 1f]
	push	0x10
	push	rax
	retfq
1:	mov	eax, 0x18
	mov	ds, eax
	mov	es, eax
	mov	ss, eax
	xor	eax, eax
	mov	fs, eax
	mov	gs, eax
	call	idt_init

	mov	rax, cr4
	bt	rax, 12                 /* LA57 */
	lea	rdi, [rip + err_la57]
	jc	fatal

	/* RAM: the free run the EFI stub chose. */
	mov	rsi, [r12 + BI_EFI_PA]
	lea	rdi, [rip + err_efi]
	test	rsi, rsi
	jz	fatal
	movabs	rax, 0x314946454b4f4f43  /* "COOKEFI1" */
	cmp	[rsi], rax
	jne	fatal
	mov	rax, [rsi + 16]
	mov	rcx, [rsi + 24]
	mov	[r12 + BI_MEM_BASE], rax
	sub	rcx, rax
	mov	[r12 + BI_MEM_SIZE], rcx
	mov	r14, [rsi + EFI_HO_ARENA]
	lea	rdi, [rip + msg_hello]
	call	puts
	lea	rdi, [rip + msg_mem]
	call	puts
	mov	rdi, [r12 + BI_MEM_BASE]
	call	puthex
	lea	rdi, [rip + msg_plus]
	call	puts
	mov	rdi, [r12 + BI_MEM_SIZE]
	call	puthex
	call	putnl
	mov	rax, [r12 + BI_MEM_BASE]
	or	rax, [r12 + BI_MEM_SIZE]
	test	rax, BLOCK_2M - 1
	lea	rdi, [rip + err_memalign]
	jnz	fatal
	lea	rax, [rip + _head]
	cmp	rax, [r12 + BI_MEM_BASE]
	lea	rdi, [rip + err_imgram]
	jb	fatal

	/* The image, and where to allocate: after it, the handoff block and
	 * the live system, if any (efi.S). */
	mov	rcx, [rip + p_elf_size]
	lea	rdi, [rip + err_noelf]
	test	rcx, rcx
	jz	fatal
	mov	rbx, rax
	mov	[r12 + BI_IMAGE_START], rax
	add	rbx, [rip + p_elf_offset]
	mov	[r12 + BI_ELF_PA], rbx
	mov	[r12 + BI_ELF_SIZE], rcx
	add	rcx, rbx
	add	rcx, PAGE_SIZE - 1
	and	rcx, -PAGE_SIZE
	mov	[r12 + BI_IMAGE_END], rcx
	mov	rsi, [r12 + BI_EFI_PA]
	lea	r13, [rsi + EFI_HANDOFF_SIZE]
	mov	rax, [rsi + 80]
	test	rax, rax
	jz	1f
	mov	r13, rax
	add	r13, [rsi + 88]
	add	r13, PAGE_SIZE - 1
	and	r13, -PAGE_SIZE
1:	lea	rdi, [rip + err_imgram]
	cmp	r13, rcx
	jb	fatal
	mov	[r12 + BI_ALLOC_START], r13

	/* The root and the physmap. */
	call	alloc_page
	mov	r15, rax
	mov	[r12 + BI_TTBR0], rax
	mov	[r12 + BI_TTBR1], rax
	movabs	rax, PHYS_OFF
	mov	[r12 + BI_PHYS_OFF], rax
	mov	rbp, [r12 + BI_MEM_BASE]
2:	mov	rax, [r12 + BI_MEM_BASE]
	add	rax, [r12 + BI_MEM_SIZE]
	cmp	rbp, rax
	jae	3f
	mov	rdi, [r12 + BI_PHYS_OFF]
	add	rdi, rbp
	mov	rsi, rbp
	movabs	rdx, ATTR_RW | PTE_PS
	mov	ecx, 2
	call	map
	add	rbp, BLOCK_2M
	jmp	2b
3:	/* Identity map of the stub: the switch to the new root keeps fetching. */
	lea	rbp, [rip + _head]
	and	rbp, -BLOCK_2M
	mov	[r12 + BI_IDENT_START], rbp
	lea	rax, [rip + _stub_end]
	add	rax, BLOCK_2M - 1
	and	rax, -BLOCK_2M
	mov	[r12 + BI_IDENT_END], rax
4:	cmp	rbp, [r12 + BI_IDENT_END]
	jae	5f
	mov	rdi, rbp
	mov	rsi, rbp
	mov	edx, PTE_P | PTE_A | PTE_PS
	mov	ecx, 2
	call	map
	add	rbp, BLOCK_2M
	jmp	4b
5:
	/* Stock Go ELF. */
	call	elf_load
	lea	rdi, [rip + msg_elfok]
	call	puts
	mov	rdi, [r12 + BI_ELF_ENTRY]
	call	puthex
	call	putnl
	mov	rdi, [rip + p_vectors_va]
	mov	[r12 + BI_VECTORS_VA], rdi
	call	va_is_exec
	mov	rdi, [rip + p_entry_va]
	mov	[r12 + BI_BOOT_ENTRY_VA], rdi
	mov	ebp, eax
	call	va_is_exec
	and	eax, ebp
	lea	rdi, [rip + err_entryx]
	jz	fatal

	call	tramp_setup

	lea	rax, [rip + boot_stack_lo]
	mov	[r12 + BI_BOOT_STACK_LO], rax
	lea	rax, [rip + boot_stack_hi]
	mov	[r12 + BI_BOOT_STACK_HI], rax
	mov	[r12 + BI_ALLOC_NEXT], r13
	movabs	rax, BI_MAGIC_VALUE
	mov	[r12 + BI_MAGIC], rax
	mov	qword ptr [r12 + BI_VERSION], BI_VERSION_VALUE

	/* NX, write protection for ring 0, then the new root. SSE is on: Go
	 * code uses it from the first instruction. */
	mov	eax, 0x80000001
	cpuid
	bt	edx, 20
	lea	rdi, [rip + err_nonx]
	jnc	fatal
	mov	ecx, 0xc0000080         /* EFER.NXE */
	rdmsr
	or	eax, 1 << 11
	wrmsr
	mov	rax, cr0
	and	rax, ~((1 << 2) | (1 << 3) | (1 << 29) | (1 << 30))  /* EM, TS, NW, CD */
	or	rax, (1 << 1) | (1 << 5) | (1 << 16)  /* MP, NE, WP */
	mov	cr0, rax
	mov	rax, cr4
	or	rax, (1 << 9) | (1 << 10)       /* OSFXSR, OSXMMEXCPT */
	and	rax, ~((1 << 7) | (1 << 17))    /* PGE off: nothing global survives; no PCID */
	mov	cr4, rax
	mov	cr3, r15
	or	rax, 1 << 7
	mov	cr4, rax

	/* Executing via the identity map; data and stack move to the physmap. */
	mov	rax, [r12 + BI_PHYS_OFF]
	add	r12, rax
	add	rsp, rax
	lea	rdi, [rip + msg_mmu]
	call	puts
	mov	rdi, r12
	jmp	[r12 + BI_BOOT_ENTRY_VA]        /* shim·bootEntry never returns */

/* ------------------------------------------------------------------ */
/* alloc_page: rax = zeroed 4 KiB frame. Clobbers rcx, rdi. */
alloc_page:
	mov	rdi, r13
	add	r13, PAGE_SIZE
	cmp	r13, r14
	ja	1f
	push	rdi
	mov	ecx, PAGE_SIZE / 8
	xor	eax, eax
	rep stosq
	pop	rax
	ret
1:	lea	rdi, [rip + err_oom]
	jmp	fatal

/*
 * map: rdi = VA, rsi = PA, rdx = entry flags, ecx = level (2: 2 MiB, 3: 4 KiB).
 * Creates the tables on the way; an existing mapping is fatal.
 * Clobbers rax, rcx, rdi, r8-r11.
 */
map:
	push	rbp
	mov	r8, rdi
	mov	r9d, ecx
	mov	r10, r15                /* table */
	mov	r11d, 39                /* shift of this level's index */
	xor	ebp, ebp
1:	mov	rax, r8
	mov	ecx, r11d
	shr	rax, cl
	and	eax, 511
	lea	r10, [r10 + rax * 8]
	cmp	ebp, r9d
	je	3f
	mov	rax, [r10]
	test	eax, PTE_P
	jnz	2f
	call	alloc_page
	or	rax, PTE_P | PTE_W | PTE_U | PTE_A
	mov	[r10], rax
2:	test	eax, PTE_PS
	lea	rdi, [rip + err_mapblock]
	jnz	fatal
	movabs	r10, ADDR_MASK
	and	r10, rax
	sub	r11d, 9
	inc	ebp
	jmp	1b
3:	cmp	qword ptr [r10], 0
	lea	rdi, [rip + err_overlap]
	jne	fatal
	mov	rax, rsi
	or	rax, rdx
	mov	[r10], rax
	pop	rbp
	ret

/* va_is_exec: rdi = VA -> eax = 1 inside a loaded PF_X segment, else 0. Clobbers rcx, rdx. */
va_is_exec:
	mov	rcx, [r12 + BI_NSEG]
	lea	rdx, [r12 + BI_SEGS]
	xor	eax, eax
1:	test	rcx, rcx
	jz	3f
	test	byte ptr [rdx + 16], PF_X
	jz	2f
	cmp	rdi, [rdx]
	jb	2f
	cmp	rdi, [rdx + 8]
	jae	2f
	mov	eax, 1
	ret
2:	add	rdx, BI_SEG_SIZE
	dec	rcx
	jmp	1b
3:	ret

/* elf_load: validate the ELF at rbx (size in BI_ELF_SIZE), load it into r15. */
elf_load:
	push	rbp
	lea	rdi, [rip + err_elfhdr]
	mov	rcx, [r12 + BI_ELF_SIZE]
	cmp	rcx, 64
	jb	fatal
	cmp	dword ptr [rbx], 0x464c457f
	jne	fatal
	cmp	dword ptr [rbx + 4], 0x00010102  /* ELFCLASS64, ELFDATA2LSB, EV_CURRENT; EI_OSABI below */
	je	1f
	cmp	dword ptr [rbx + 4], 0x03010102  /* ELFOSABI_LINUX */
	jne	fatal
1:	cmp	word ptr [rbx + 16], 2           /* ET_EXEC */
	jne	fatal
	cmp	word ptr [rbx + 18], 62          /* EM_X86_64 */
	jne	fatal
	cmp	word ptr [rbx + 54], 56          /* e_phentsize */
	jne	fatal
	movzx	eax, word ptr [rbx + 56]         /* e_phnum */
	test	eax, eax
	jz	fatal
	cmp	eax, 64
	ja	fatal
	mov	[r12 + BI_ELF_PHNUM], rax
	mov	rdx, [rbx + 24]
	mov	[r12 + BI_ELF_ENTRY], rdx
	mov	rdx, [rbx + 32]                  /* e_phoff */
	test	edx, 7
	jnz	fatal
	cmp	rdx, rcx
	jae	fatal
	sub	rcx, rdx
	imul	eax, eax, 56
	cmp	rax, rcx
	ja	fatal
	mov	qword ptr [r12 + BI_ELF_PHDR], 0
	mov	qword ptr [r12 + BI_NSEG], 0
	lea	rbp, [rbx + rdx]                 /* current program header */
	push	[r12 + BI_ELF_PHNUM]
2:	mov	eax, [rbp]
	lea	rdi, [rip + err_interp]
	cmp	eax, 3                           /* PT_INTERP */
	je	fatal
	lea	rdi, [rip + err_tls]
	cmp	eax, 7                           /* PT_TLS */
	je	fatal
	cmp	eax, 6                           /* PT_PHDR */
	jne	3f
	mov	rax, [rbp + 16]
	mov	[r12 + BI_ELF_PHDR], rax
	jmp	4f
3:	cmp	eax, 1                           /* PT_LOAD */
	jne	4f
	call	load_segment
4:	add	rbp, 56
	dec	qword ptr [rsp]
	jnz	2b
	pop	rax
	lea	rdi, [rip + err_elfseg]
	cmp	qword ptr [r12 + BI_NSEG], 0
	je	fatal
	cmp	qword ptr [r12 + BI_ELF_PHDR], 0
	jne	5f
	/* No PT_PHDR: from the segment that maps file offset 0. */
	mov	rax, [r12 + BI_SEGS]
	add	rax, [rbx + 32]
	mov	[r12 + BI_ELF_PHDR], rax
5:	mov	rdi, [r12 + BI_ELF_ENTRY]
	call	va_is_exec
	lea	rdi, [rip + err_elfseg]
	test	eax, eax
	jz	fatal
	pop	rbp
	ret

/*
 * load_segment: rbp = program header. Clobbers everything but rbx, rbp and
 * the stub's registers.
 */
load_segment:
	lea	rdi, [rip + err_elfseg]
	mov	rax, [rbp + 8]                   /* p_offset */
	mov	rsi, [rbp + 16]                  /* p_vaddr */
	mov	rcx, [rbp + 32]                  /* p_filesz */
	mov	rdx, [rbp + 40]                  /* p_memsz */
	test	rdx, rdx
	jz	fatal
	cmp	rcx, rdx
	ja	fatal
	mov	r8, [r12 + BI_ELF_SIZE]
	cmp	rax, r8
	ja	fatal
	sub	r8, rax
	cmp	rcx, r8
	ja	fatal
	xor	rax, rsi
	test	eax, PAGE_SIZE - 1               /* offset and address congruent */
	jnz	fatal
	cmp	rsi, KERNEL_LOW                  /* (sign-extended immediate) */
	jb	fatal
	add	rdx, rsi                         /* end */
	jc	fatal
	cmp	rdx, -2 * PAGE_SIZE
	ja	fatal
	mov	eax, [rbp + 4]
	and	eax, PF_W | PF_X
	cmp	eax, PF_W | PF_X
	lea	rdi, [rip + err_wx]
	je	fatal
	mov	r8, [r12 + BI_NSEG]
	lea	rdi, [rip + err_elfseg]
	cmp	r8, BI_MAX_SEGS
	jae	fatal
	inc	qword ptr [r12 + BI_NSEG]
	imul	r8, r8, BI_SEG_SIZE
	lea	r8, [r12 + r8 + BI_SEGS]
	and	rsi, -PAGE_SIZE
	add	rdx, PAGE_SIZE - 1
	and	rdx, -PAGE_SIZE
	mov	[r8], rsi
	mov	[r8 + 8], rdx
	mov	eax, [rbp + 4]
	mov	[r8 + 16], rax
	push	rdx                              /* [rsp + 16] end */
	push	rsi                              /* [rsp + 8] this page */
	movabs	rcx, ATTR_RO
	mov	edx, ATTR_RX
	test	al, PF_X
	cmovnz	rcx, rdx
	movabs	rdx, ATTR_RW
	test	al, PF_W
	cmovnz	rcx, rdx
	push	rcx                              /* [rsp] flags */
1:	mov	rax, [rsp + 8]
	cmp	rax, [rsp + 16]
	jae	3f
	call	alloc_page
	push	rax
	/* copy [max(page, vaddr), min(page + 4 KiB, vaddr + filesz)) */
	mov	r8, [rsp + 16]                   /* page */
	mov	r9, [rbp + 16]                   /* vaddr */
	mov	rsi, r8
	cmp	rsi, r9
	cmovb	rsi, r9                          /* first address */
	lea	rcx, [r8 + PAGE_SIZE]
	mov	r10, r9
	add	r10, [rbp + 32]
	cmp	rcx, r10
	cmova	rcx, r10                         /* end address */
	sub	rcx, rsi
	jbe	2f
	mov	rdi, rsi
	sub	rdi, r8
	add	rdi, rax                         /* to */
	sub	rsi, r9
	add	rsi, [rbp + 8]
	add	rsi, rbx                         /* from */
	rep movsb
2:	pop	rsi
	mov	rdi, [rsp + 8]
	mov	rdx, [rsp]
	mov	ecx, 3
	call	map
	add	qword ptr [rsp + 8], PAGE_SIZE
	jmp	1b
3:	add	rsp, 24
	ret

/* ------------------------------------------------------------------
 * Other CPUs (started by the shim with INIT and SIPI) begin in real mode at
 * tramp_start's copy in low memory: page 0 the code and, at TRAMP_*, what
 * the shim says about the CPU; pages 1-3 a root, PDPT and PD that map the
 * first 2 MiB to themselves (the shim copies the kernel half of its root
 * into the root: CR3 takes only 32 bits before long mode).
 * ------------------------------------------------------------------ */
#define TRAMP_STACK 0xf00
#define TRAMP_ENTRY 0xf08
#define TRAMP_CPU   0xf10

tramp_setup:
	mov	rax, [r12 + BI_EFI_PA]
	mov	rdx, [rax + EFI_HO_TRAMP]
	test	rdx, rdx
	jz	1f
	mov	rdi, rdx
	xor	eax, eax
	mov	ecx, 4 * PAGE_SIZE / 8
	rep stosq
	mov	rdi, rdx
	lea	rsi, [rip + tramp_start]
	mov	ecx, offset T_END
	rep movsb
	/* Addresses: all below 1 MiB. */
	lea	eax, [edx + T_GDT]
	mov	[rdx + T_GDTR + 2], eax
	lea	eax, [edx + T_64]
	mov	[rdx + T_FAR], eax
	lea	eax, [edx + PAGE_SIZE]
	mov	[rdx + T_CR3], eax
	lea	eax, [edx + 2 * PAGE_SIZE + (PTE_P | PTE_W | PTE_A)]
	mov	[rdx + PAGE_SIZE], rax
	add	eax, PAGE_SIZE
	mov	[rdx + 2 * PAGE_SIZE], rax
	mov	qword ptr [rdx + 3 * PAGE_SIZE], PTE_P | PTE_W | PTE_A | PTE_D | PTE_PS
1:	mov	[r12 + BI_SECONDARY_PA], rdx
	ret

	.balign 16
	.code16
tramp_start:
	cli
	cld
	mov	ax, cs
	mov	ds, ax
	/* (offsets from the page: ds = its address >> 4) */
	.byte	0x0f, 0x01, 0x16        /* lgdt [tramp_gdtr] */
	.short	tramp_gdtr - tramp_start
	mov	eax, (1 << 5) | (1 << 7) | (1 << 9) | (1 << 10)  /* PAE, PGE, OSFXSR, OSXMMEXCPT */
	mov	cr4, eax
	.byte	0x66, 0xa1              /* mov eax, [tramp_cr3] */
	.short	tramp_cr3 - tramp_start
	mov	cr3, eax
	mov	ecx, 0xc0000080
	rdmsr
	or	eax, (1 << 8) | (1 << 11)       /* EFER.LME, NXE */
	wrmsr
	mov	eax, 0x80010033         /* PG, WP, NE, ET, MP, PE: straight to long mode */
	mov	cr0, eax
	.byte	0x66, 0xff, 0x2e        /* ljmp dword [tramp_far] */
	.short	tramp_far - tramp_start
	.balign 8
tramp_gdt:
	.quad	0, 0
	.quad	0x00af9b000000ffff      /* 0x10: ring 0 code, 64-bit */
	.quad	0x00cf93000000ffff      /* 0x18: ring 0 data */
tramp_gdtr:
	.short	tramp_gdtr - tramp_gdt - 1
	.long	0
	.balign 4
tramp_far:
	.long	0
	.short	0x10
	.balign 4
tramp_cr3:
	.long	0
	.code64
tramp64:
	mov	eax, 0x18
	mov	ds, eax
	mov	es, eax
	mov	ss, eax
	xor	eax, eax
	mov	fs, eax
	mov	gs, eax
	mov	rsp, [rip + tramp_start + TRAMP_STACK]
	mov	rdi, [rip + tramp_start + TRAMP_CPU]
	jmp	[rip + tramp_start + TRAMP_ENTRY]       /* shim·secondaryEntry */
tramp_end:
	.set	T_GDT, tramp_gdt - tramp_start
	.set	T_GDTR, tramp_gdtr - tramp_start
	.set	T_FAR, tramp_far - tramp_start
	.set	T_CR3, tramp_cr3 - tramp_start
	.set	T_64, tramp64 - tramp_start
	.set	T_END, tramp_end - tramp_start

/* ---- console (16550, polled) ---- */
putc:	/* dil; clobbers rax, rcx, rdx */
	cmp	byte ptr [rip + uart_gone], 0
	jne	3f
	mov	ecx, 100000             /* no UART: its status never says ready */
1:	mov	edx, COM1 + 5
	in	al, dx
	test	al, 0x20
	jnz	2f
	dec	ecx
	jnz	1b
	mov	byte ptr [rip + uart_gone], 1
2:	mov	edx, COM1
	mov	eax, edi
	out	dx, al
3:	ret

puts:	/* rdi = NUL-terminated; clobbers rax, rcx, rdx, rdi, rsi */
	mov	rsi, rdi
1:	movzx	edi, byte ptr [rsi]
	test	edi, edi
	jz	2f
	call	putc
	inc	rsi
	jmp	1b
2:	ret

putnl:	mov	edi, 10
	jmp	putc

puthex:	/* rdi; clobbers rax, rcx, rdx, rdi, rsi, r8 */
	mov	rsi, rdi
	mov	edi, '0'
	call	putc
	mov	edi, 'x'
	call	putc
	mov	r8d, 16
1:	rol	rsi, 4
	mov	edi, esi
	and	edi, 15
	lea	eax, [edi + 'a' - 10]
	lea	edx, [edi + '0']
	cmp	edi, 10
	cmovb	eax, edx
	mov	edi, eax
	call	putc
	dec	r8d
	jnz	1b
	ret

/* fatal: rdi = message. Prints it and halts. */
fatal:
	push	rdi
	lea	rdi, [rip + msg_fatal]
	call	puts
	pop	rdi
	call	puts
	call	putnl
halt:	cli
	hlt
	jmp	halt

/* Early exceptions: any of them before the shim installs its IDT is fatal. */
idt_init:
	lea	rdi, [rip + stub_idt]
	lea	rax, [rip + early_vectors]
	mov	ecx, 32
1:	mov	[rdi], ax
	mov	word ptr [rdi + 2], 0x10
	mov	word ptr [rdi + 4], 0x8e00
	mov	rdx, rax
	shr	rdx, 16
	mov	[rdi + 6], dx
	shr	rdx, 16
	mov	[rdi + 8], edx
	mov	dword ptr [rdi + 12], 0
	add	rdi, 16
	add	rax, 16
	dec	ecx
	jnz	1b
	lea	rax, [rip + stub_idt]
	mov	[rip + stub_idtr + 2], rax
	lidt	[rip + stub_idtr]
	ret

	.balign 16
early_vectors:
	.set	i, 0
	.rept 32
	.balign 16
	.if (i == 8) || ((i >= 10) && (i <= 14)) || (i == 17) || (i == 21) || (i == 29) || (i == 30)
	.else
	push	0
	.endif
	push	i
	jmp	early_exc
	.set	i, i + 1
	.endr
early_exc:	/* [rsp]: vector, error code, rip, cs, rflags, rsp, ss */
	lea	rdi, [rip + msg_exc]
	call	puts
	xor	ebp, ebp
1:	mov	rdi, [rsp + rbp * 8]
	call	puthex
	mov	edi, ' '
	call	putc
	inc	ebp
	cmp	ebp, 6
	jb	1b
	mov	rdi, cr2
	call	puthex
	call	putnl
	jmp	halt

	.section .rodata
msg_hello:	.asciz "cookie-boot: stub entered (x86-64, UEFI)\n"
msg_mem:	.asciz "cookie-boot: RAM "
msg_plus:	.asciz " + "
msg_elfok:	.asciz "cookie-boot: Go ELF loaded, entry "
msg_mmu:	.asciz "cookie-boot: own page tables, entering shim\n"
msg_fatal:	.asciz "cookie-boot: FATAL: "
msg_exc:	.asciz "cookie-boot: early exception vector/error/rip/cs/rflags/rsp/cr2 "
err_efi:	.asciz "bad EFI handoff block"
err_la57:	.asciz "the firmware uses 5-level paging"
err_nonx:	.asciz "the CPU has no NX"
err_memalign:	.asciz "RAM base/size not 2MiB aligned"
err_imgram:	.asciz "image not inside RAM"
err_noelf:	.asciz "no embedded ELF (mkimage params missing)"
err_oom:	.asciz "boot allocator out of memory"
err_mapblock:	.asciz "page table: block where table expected"
err_overlap:	.asciz "page table: overlapping mapping"
err_elfhdr:	.asciz "invalid ELF header (need ELF64 LE EM_X86_64 ET_EXEC)"
err_elfseg:	.asciz "invalid ELF program header / segment"
err_interp:	.asciz "PT_INTERP: dynamic kernel ELF unsupported"
err_tls:	.asciz "PT_TLS unsupported in kernel runtime domain"
err_wx:		.asciz "W+X segment rejected"
err_entryx:	.asciz "shim entry/vectors not in executable segment"

	.data
uart_gone:	.byte 0                 /* waited for it once in vain */
	.balign 16
stub_gdt:	/* selectors as the shim's (shim/cpu_amd64.go); accessed bits set */
	.quad	0, 0
	.quad	0x00af9b000000ffff      /* 0x10: ring 0 code, 64-bit */
	.quad	0x00cf93000000ffff      /* 0x18: ring 0 data */
stub_gdtr:
	.short	stub_gdtr - stub_gdt - 1
	.quad	0
	.balign 16
stub_idtr:
	.short	32 * 16 - 1
	.quad	0
	.balign 16
stub_idt:
	.space	32 * 16
	.balign 16
bootinfo:
	.space	BI_SIZE
	.balign 4096
boot_stack_lo:
	.space	32768
boot_stack_hi:
	.balign 4096
	.globl _stub_end
_stub_end:

#include "efi.S"
