/*
 * Cookie EFI stub (M08): the Image is also a PE32+ EFI application
 * (header in boot.S, sizes patched by cmd/mkimage), so UEFI firmware (or
 * any UEFI boot manager) can start it directly from the ESP.
 *
 * efi_entry (x0 = ImageHandle, x1 = SystemTable; UEFI 2.10 §2.3.6 AArch64
 * calling convention, MMU on, identity mapped):
 *   1. LoadedImage protocol: load options (UCS-2) -> ASCII command line.
 *   2. The FDT from the configuration table (EFI_DTB_TABLE_GUID).
 *      2b. Without load options (the firmware started the default program
 *      of a medium): \COOKIE\LIVE.CGZ of the same volume, if it is there,
 *      is the initramfs of a live system; it goes after the handoff block.
 *   3. AllocatePages (AllocateAddress) at the start of the largest free
 *      range (2 MiB aligned) for a copy of the whole image, the FDT, the command line
 *      and the EFI handoff block; copy them.
 *   4. GetMemoryMap + ExitBootServices (retried once if the map changed).
 *   5. The largest run of memory that is free after ExitBootServices
 *      (loader, boot-services and conventional memory) around the copy
 *      becomes the kernel's RAM (2 MiB aligned); runtime-services
 *      regions are never inside it and are recorded for later calls.
 *   6. Clean the copy to the point of coherency, MMU and caches off, and
 *      enter the normal boot path (stub_start) of the copy as the Linux
 *      arm64 boot protocol does: x0 = FDT, plus x1 = command line,
 *      x2 = EFI handoff (bootinfo.h).
 * Firmware maps the loaded image W^X (EDK2 does, whatever the section
 * flags say), so every variable lives on the stack (sp + 96 .. 208) and
 * everything written goes to the pages allocated in step 3.
 * Failure before ExitBootServices returns EFI_LOAD_ERROR to the firmware
 * with a message on ConOut; after it, there is no way back (spins).
 */

#define EFI_LOAD_ERROR  0x8000000000000001

/* EFI_SYSTEM_TABLE */
#define ST_CONOUT       64
#define ST_RUNTIME      88
#define ST_BOOT         96
#define ST_NTABLES      104
#define ST_TABLES       112
/* EFI_BOOT_SERVICES */
#define BS_ALLOC_PAGES  40
#define BS_GET_MMAP     56
#define BS_ALLOC_POOL   64
#define BS_HANDLE_PROTO 152
#define BS_EXIT_BOOT    232
/* EFI_LOADED_IMAGE_PROTOCOL */
#define LI_DEVICE       24
#define LI_OPTS_SIZE    48
#define LI_OPTS         56
/* EFI_SIMPLE_FILE_SYSTEM_PROTOCOL, EFI_FILE_PROTOCOL */
#define FS_OPEN_VOLUME  8
#define FILE_OPEN       8
#define FILE_READ       32
#define FILE_GETPOS     48
#define FILE_SETPOS     56
/* EFI_MEMORY_DESCRIPTOR */
#define MD_TYPE         0
#define MD_START        8
#define MD_PAGES        24
#define MD_ATTR         32
#define EFI_MEMORY_RUNTIME_BIT 63

#define MMAP_BUF        (64 * 1024)
#define CMDLINE_MAX     4096
#define HANDOFF_SIZE    EFI_HANDOFF_SIZE

	.section .efi, "awx"
	.balign 16
	.globl efi_entry
efi_entry:
	stp	x29, x30, [sp, #-208]!
	mov	x29, sp
	stp	x19, x20, [sp, #16]
	stp	x21, x22, [sp, #32]
	stp	x23, x24, [sp, #48]
	stp	x25, x26, [sp, #64]
	stp	x27, x28, [sp, #80]
	mov	x19, x0                 /* ImageHandle */
	mov	x20, x1                 /* SystemTable */
	ldr	x21, [x20, #ST_BOOT]    /* BootServices */
	adr	x0, u_hello
	bl	efi_puts

	/* 1. LoadedImage -> x22 */
	mov	x0, x19
	adr	x1, guid_loaded_image
	add	x2, sp, #96
	ldr	x9, [x21, #BS_HANDLE_PROTO]
	blr	x9
	adr	x1, u_err_li
	cbnz	x0, efi_fail
	add	x9, sp, #96
	ldr	x22, [x9]

	/* 2. FDT -> x23 (PA), x24 (totalsize) */
	ldr	x9, [x20, #ST_NTABLES]
	ldr	x10, [x20, #ST_TABLES]
	adr	x11, guid_dtb
	ldp	x12, x13, [x11]
	adr	x11, guid_mat
	ldp	x16, x17, [x11]
	mov	x23, #0
	str	xzr, [sp, #144]         /* memory attributes table (0: none) */
1:	cbz	x9, 2f
	ldp	x14, x15, [x10]
	cmp	x14, x16
	ccmp	x15, x17, #0, eq
	b.ne	4f
	ldr	x11, [x10, #16]
	str	x11, [sp, #144]
4:	cmp	x14, x12
	ccmp	x15, x13, #0, eq
	b.ne	3f
	ldr	x23, [x10, #16]
3:	add	x10, x10, #24
	sub	x9, x9, #1
	b	1b
2:	adr	x1, u_err_dtb
	cbz	x23, efi_fail
	ldr	w24, [x23, #4]
	rev	w24, w24                /* fdt totalsize (big-endian) */
	add	x24, x24, #4095
	and	x24, x24, #~4095

	/* 2b. The live system: file -> [sp, #160] (0: none), size -> [sp, #168] */
	str	xzr, [sp, #160]
	str	xzr, [sp, #168]
	ldr	w9, [x22, #LI_OPTS_SIZE]
	ldr	x10, [x22, #LI_OPTS]
	cbz	w9, 1f
	cbz	x10, 1f
	ldrh	w10, [x10]
	cbnz	w10, 3f
1:	ldr	x0, [x22, #LI_DEVICE]
	adr	x1, guid_file_system
	add	x2, sp, #176
	ldr	x9, [x21, #BS_HANDLE_PROTO]
	blr	x9
	cbnz	x0, 3f
	ldr	x0, [sp, #176]
	add	x1, sp, #176
	ldr	x9, [x0, #FS_OPEN_VOLUME]
	blr	x9
	cbnz	x0, 3f
	ldr	x0, [sp, #176]
	add	x1, sp, #160
	adr	x2, u_live
	mov	x3, #1                  /* EFI_FILE_MODE_READ */
	mov	x4, #0
	ldr	x9, [x0, #FILE_OPEN]
	blr	x9
	cbz	x0, 2f
	str	xzr, [sp, #160]
	b	3f
2:	adr	x0, u_loading
	bl	efi_puts
	ldr	x0, [sp, #160]
	mov	x1, #-1                 /* to the end of the file */
	ldr	x9, [x0, #FILE_SETPOS]
	blr	x9
	adr	x1, u_err_live
	cbnz	x0, efi_fail
	ldr	x0, [sp, #160]
	add	x1, sp, #168
	ldr	x9, [x0, #FILE_GETPOS]
	blr	x9
	adr	x1, u_err_live
	cbnz	x0, efi_fail
	ldr	x0, [sp, #160]
	mov	x1, #0
	ldr	x9, [x0, #FILE_SETPOS]
	blr	x9
	adr	x1, u_err_live
	cbnz	x0, efi_fail
3:
	/* 3. Sizes: image (Image header image_size), FDT, cmdline, handoff. */
	adr	x9, _head
	ldr	x25, [x9, #16]          /* image_size, page aligned by mkimage */
	add	x26, x25, x24
	add	x26, x26, #(CMDLINE_MAX + HANDOFF_SIZE)  /* x26 = bytes needed */
	str	x26, [sp, #184]         /* where the live system begins */
	ldr	x9, [sp, #168]
	add	x26, x26, x9
	add	x26, x26, #4095
	and	x26, x26, #~4095
	/* memory map buffer (pool) */
	mov	x0, #2
	mov	x1, #MMAP_BUF
	add	x2, sp, #104
	ldr	x9, [x21, #BS_ALLOC_POOL]
	blr	x9
	adr	x1, u_err_alloc
	cbnz	x0, efi_fail

	/* The copy goes to the 2 MiB-aligned start of the largest free
	 * (conventional) range that holds it: the boot allocator grows
	 * upward from the image, so the RAM above it must be large. (The
	 * lowest fitting range is not enough: after the boot manager has
	 * loaded an image from a disk, it can be a fragment of a few MiB.) */
	add	x0, sp, #112
	mov	x9, #MMAP_BUF
	str	x9, [x0]
	add	x9, sp, #104
	ldr	x1, [x9]
	add	x2, sp, #120
	add	x3, sp, #128
	add	x4, sp, #136
	ldr	x9, [x21, #BS_GET_MMAP]
	blr	x9
	adr	x1, u_err_mmap
	cbnz	x0, efi_fail
	add	x9, sp, #104
	ldr	x9, [x9]                /* map */
	add	x10, sp, #112
	ldr	x10, [x10]
	add	x10, x9, x10            /* map end */
	add	x11, sp, #128
	ldr	x11, [x11]              /* descriptor size */
	mov	x27, #-1                /* best start */
	mov	x16, #0                 /* its usable size */
	mov	x15, #0x1fffff
1:	cmp	x9, x10
	b.hs	2f
	ldr	w12, [x9, #MD_TYPE]
	cmp	w12, #7                 /* EfiConventionalMemory */
	b.ne	3f
	ldr	x12, [x9, #MD_START]
	ldr	x13, [x9, #MD_PAGES]
	add	x13, x12, x13, lsl #12  /* end */
	add	x12, x12, x15
	bic	x12, x12, x15           /* aligned start */
	add	x14, x12, x26
	cmp	x14, x13
	b.hi	3f
	sub	x14, x13, x12           /* usable size from the aligned start */
	cmp	x14, x16
	b.ls	3f
	mov	x16, x14
	mov	x27, x12
3:	add	x9, x9, x11
	b	1b
2:	adr	x1, u_err_alloc
	cmn	x27, #1
	b.eq	efi_fail
	add	x9, sp, #96
	str	x27, [x9]
	mov	x0, #2                  /* AllocateAddress */
	mov	x1, #2                  /* EfiLoaderData */
	lsr	x2, x26, #12
	add	x3, sp, #96
	ldr	x9, [x21, #BS_ALLOC_PAGES]
	blr	x9
	adr	x1, u_err_alloc
	cbnz	x0, efi_fail            /* x27 = dest (2 MiB aligned) */

	/* copy image -> dest, FDT -> dest + image_size */
	mov	x0, x27
	adr	x1, _head
	mov	x2, x25
	bl	efi_memcpy
	add	x0, x27, x25
	mov	x1, x23
	ldr	w2, [x23, #4]
	rev	w2, w2
	bl	efi_memcpy
	ldr	x0, [sp, #160]
	cbz	x0, 4f
	ldr	x2, [sp, #184]
	add	x2, x27, x2
	str	x2, [sp, #176]          /* its address */
	ldr	x9, [sp, #168]
	str	x9, [sp, #192]
	add	x1, sp, #192
	ldr	x9, [x0, #FILE_READ]
	blr	x9
	adr	x1, u_err_live
	cbnz	x0, efi_fail
	ldp	x9, x10, [sp, #184]     /* x10 = bytes read */
	ldr	x9, [sp, #168]
	cmp	x9, x10
	b.ne	efi_fail
4:
	/* cmdline: ASCII of the UCS-2 load options, at dest + image + fdt */
	add	x28, x27, x25
	add	x28, x28, x24           /* x28 = cmdline */
	ldr	w9, [x22, #LI_OPTS_SIZE]
	ldr	x10, [x22, #LI_OPTS]
	lsr	x9, x9, #1              /* UCS-2 units */
	mov	x11, #(CMDLINE_MAX - 1)
	cmp	x9, x11
	csel	x9, x9, x11, lo
	mov	x12, x28
	cbz	x10, 5f
4:	cbz	x9, 5f
	ldrh	w13, [x10], #2
	cbz	w13, 5f
	cmp	w13, #0x7f
	mov	w14, #'?'
	csel	w13, w13, w14, ls       /* non-ASCII -> '?' */
	strb	w13, [x12], #1
	sub	x9, x9, #1
	b	4b
5:	strb	wzr, [x12]
	sub	x9, x12, x28
	cbnz	x9, 6f
	mov	x28, #0                 /* no command line */
6:
	/* 4. GetMemoryMap + ExitBootServices, one retry. */
	mov	x26, #2                 /* attempts (x26 reused) */
7:	add	x9, sp, #112
	mov	x10, #MMAP_BUF
	str	x10, [x9]
	add	x0, sp, #112
	add	x9, sp, #104
	ldr	x1, [x9]
	add	x2, sp, #120
	add	x3, sp, #128
	add	x4, sp, #136
	ldr	x9, [x21, #BS_GET_MMAP]
	blr	x9
	adr	x1, u_err_mmap
	cbnz	x0, efi_fail
	mov	x0, x19
	add	x9, sp, #120
	ldr	x1, [x9]
	ldr	x9, [x21, #BS_EXIT_BOOT]
	blr	x9
	cbz	x0, 8f
	subs	x26, x26, #1
	b.ne	7b
	adr	x1, u_err_exit
	b	efi_fail
8:	/* Boot services are gone: no more firmware calls except runtime. */
	msr	daifset, #0xf

	/* 5. Handoff block at dest + image + fdt + CMDLINE_MAX. */
	/* (x19-x28 survive firmware calls: x25 = image size, x24 = FDT size) */
	add	x24, x27, x24
	add	x24, x24, x25
	add	x24, x24, #CMDLINE_MAX  /* x24 = handoff */
	adr	x9, efi_magic
	ldr	x9, [x9]
	str	x9, [x24, #0]
	str	x20, [x24, #8]          /* SystemTable */
	ldr	x9, [x20, #ST_RUNTIME]
	str	x9, [x24, #40]          /* RuntimeServices */
	stp	xzr, xzr, [x24, #80]
	ldr	x9, [sp, #160]
	cbz	x9, 9f
	ldr	x9, [sp, #176]
	ldr	x10, [sp, #168]
	stp	x9, x10, [x24, #80]     /* the live system: address, size */
9:	add	x9, sp, #128
	ldr	x12, [x9]               /* x12 = descriptor size */
	str	x12, [x24, #32]
	add	x9, sp, #104
	ldr	x13, [x9]               /* x13 = map */
	add	x9, sp, #112
	ldr	x14, [x9]
	add	x14, x13, x14           /* x14 = map end */

	/* RAM run around dest: extend [lo, hi) over adjacent usable
	 * descriptors until nothing changes (the map need not be sorted). */
	mov	x15, x27                /* lo */
	add	x16, x27, #0x200000     /* hi: at least the first block */
9:	mov	x17, #0                 /* changed */
	mov	x9, x13
10:	cmp	x9, x14
	b.hs	12f
	ldr	w10, [x9, #MD_TYPE]
	cmp	w10, #7
	b.eq	11f
	sub	w11, w10, #1
	cmp	w11, #3                 /* types 1..4: loader / boot services */
	b.hi	13f
11:	ldr	x10, [x9, #MD_START]
	ldr	x11, [x9, #MD_PAGES]
	add	x11, x10, x11, lsl #12  /* desc end */
	/* overlaps or touches [lo, hi)? */
	cmp	x10, x16
	b.hi	13f
	cmp	x11, x15
	b.lo	13f
	cmp	x10, x15
	b.hs	14f
	mov	x15, x10
	mov	x17, #1
14:	cmp	x11, x16
	b.ls	13f
	mov	x16, x11
	mov	x17, #1
13:	add	x9, x9, x12
	b	10b
12:	cbnz	x17, 9b
	/* [dest, dest+2M) lies in our own LoaderData allocation (the image
	 * alone is larger than 2 MiB). */
	mov	x9, #0x1fffff
	add	x15, x15, x9
	and	x15, x15, #~0x1fffff    /* lo aligned up */
	and	x16, x16, #~0x1fffff    /* hi aligned down */
	str	x15, [x24, #16]
	str	x16, [x24, #24]
	/* the copy must fit: its end <= hi */
	bl	efi_end
	cmp	x9, x16
	b.hi	efi_dead

	/* All memory that is free now and can be cached. */
	add	x10, x24, #EFI_HO_RAM
	mov	x17, #0
	mov	x9, x13
15:	cmp	x9, x14
	b.hs	18f
	ldr	w0, [x9, #MD_TYPE]
	cmp	w0, #7
	b.eq	16f
	sub	w0, w0, #1
	cmp	w0, #3                  /* types 1..4, as above */
	b.hi	17f
16:	ldr	x0, [x9, #MD_ATTR]
	tbz	x0, #3, 17f             /* EFI_MEMORY_WB */
	cmp	x17, #EFI_RAM_MAX
	b.hs	18f
	ldr	x0, [x9, #MD_START]
	ldr	x1, [x9, #MD_PAGES]
	add	x1, x0, x1, lsl #12
	stp	x0, x1, [x10], #16
	add	x17, x17, #1
17:	add	x9, x9, x12
	b	15b
18:	str	x17, [x24, #EFI_HO_NRAM]

	/* Runtime descriptors (EFI_MEMORY_RUNTIME) for later runtime calls. */
	add	x10, x24, #EFI_HO_DESC  /* descriptors start */
	add	x11, x24, #EFI_HO_RAM
	mov	x17, #0
	mov	x9, x13
15:	cmp	x9, x14
	b.hs	17f
	ldr	x0, [x9, #MD_ATTR]
	tbz	x0, #EFI_MEMORY_RUNTIME_BIT, 16f
	add	x1, x10, x12
	cmp	x1, x11
	b.hi	efi_dead                /* more runtime regions than fit */
	mov	x2, #0
18:	cmp	x2, x12
	b.hs	19f
	ldrb	w3, [x9, x2]
	strb	w3, [x10, x2]
	add	x2, x2, #1
	b	18b
19:	add	x10, x10, x12
	add	x17, x17, #1
16:	add	x9, x9, x12
	b	15b
17:	str	x17, [x24, #48]         /* runtime descriptor count */
	add	x9, x24, #EFI_HO_DESC
	str	x9, [x24, #56]

	/* Memory attributes table (UEFI 2.10 §4.6.4): copied, since it may
	 * live in boot-services memory the kernel reuses. Header 16 bytes
	 * (version, entries, descriptor size, flags), then the entries. No
	 * table, or one that does not fit: recorded as absent. */
	str	xzr, [x24, #64]
	str	xzr, [x24, #72]
	ldr	x0, [sp, #144]
	cbz	x0, 21f
	ldr	w1, [x0, #4]            /* entries */
	ldr	w2, [x0, #8]            /* descriptor size */
	cmp	w2, #40
	b.lo	21f
	umull	x3, w1, w2
	add	x3, x3, #16             /* bytes */
	add	x10, x10, #15
	and	x10, x10, #~15
	add	x4, x10, x3
	cmp	x4, x11
	b.hi	21f
	str	x10, [x24, #64]
	str	x3, [x24, #72]
	mov	x2, #0
20:	cmp	x2, x3
	b.hs	21f
	ldrb	w4, [x0, x2]
	strb	w4, [x10, x2]
	add	x2, x2, #1
	b	20b
21:

	/* 6. Clean the copy to PoC, then MMU and caches off. */
	bl	efi_end
	mov	x1, x9
	mrs	x9, ctr_el0
	ubfx	x9, x9, #16, #4         /* DminLine (log2 words) */
	mov	x10, #4
	lsl	x10, x10, x9            /* line size */
	sub	x11, x10, #1
	bic	x0, x27, x11
20:	dc	civac, x0
	add	x0, x0, x10
	cmp	x0, x1
	b.lo	20b
	dsb	sy
	mrs	x9, CurrentEL
	lsr	x9, x9, #2
	cmp	x9, #2
	b.eq	21f
	mrs	x9, sctlr_el1
	bic	x9, x9, #1              /* M */
	bic	x9, x9, #(1 << 2)       /* C */
	bic	x9, x9, #(1 << 12)      /* I */
	msr	sctlr_el1, x9
	b	22f
21:	mrs	x9, sctlr_el2
	bic	x9, x9, #1
	bic	x9, x9, #(1 << 2)
	bic	x9, x9, #(1 << 12)
	msr	sctlr_el2, x9
22:	isb
	ic	iallu
	dsb	sy
	isb
	add	x0, x27, x25            /* FDT copy */
	mov	x1, x28                 /* command line or 0 */
	mov	x2, x24                 /* handoff */
	adr	x9, stub_start
	adr	x10, _head
	sub	x9, x9, x10
	add	x9, x27, x9
	br	x9

/* x9 = end of the copy (clobbers x10): the live system or the handoff. */
efi_end:
	ldp	x9, x10, [x24, #80]
	add	x10, x9, x10
	cbnz	x9, 1f
	add	x10, x24, #HANDOFF_SIZE
1:	mov	x9, x10
	ret

efi_dead:
	wfe
	b	efi_dead

/* x1 = UCS-2 message: print it and return EFI_LOAD_ERROR. */
efi_fail:
	mov	x0, x1
	bl	efi_puts
	ldr	x0, =EFI_LOAD_ERROR
	ldp	x19, x20, [sp, #16]
	ldp	x21, x22, [sp, #32]
	ldp	x23, x24, [sp, #48]
	ldp	x25, x26, [sp, #64]
	ldp	x27, x28, [sp, #80]
	ldp	x29, x30, [sp], #208
	ret

/* x0 = UCS-2 string: ConOut->OutputString (x20 = SystemTable). */
efi_puts:
	stp	x29, x30, [sp, #-16]!
	mov	x1, x0
	ldr	x0, [x20, #ST_CONOUT]
	ldr	x9, [x0, #8]
	blr	x9
	ldp	x29, x30, [sp], #16
	ret

/* memcpy(x0 dst, x1 src, x2 n), bytes; dst and src do not overlap. */
efi_memcpy:
	cbz	x2, 2f
1:	ldrb	w3, [x1], #1
	strb	w3, [x0], #1
	subs	x2, x2, #1
	b.ne	1b
2:	ret

	.ltorg
	.balign 8
efi_magic:	.ascii "COOKEFI1"
guid_loaded_image: /* 5B1B31A1-9562-11d2-8E3F-00A0C969723B */
	.byte 0xa1,0x31,0x1b,0x5b, 0x62,0x95, 0xd2,0x11, 0x8e,0x3f,0x00,0xa0,0xc9,0x69,0x72,0x3b
guid_dtb:          /* B1B621D5-F19C-41A5-830B-D9152C69AAE0 */
	.byte 0xd5,0x21,0xb6,0xb1, 0x9c,0xf1, 0xa5,0x41, 0x83,0x0b,0xd9,0x15,0x2c,0x69,0xaa,0xe0
guid_mat:          /* DCFA911D-26EB-469F-A220-38B7DC461220 (EFI_MEMORY_ATTRIBUTES_TABLE) */
	.byte 0x1d,0x91,0xfa,0xdc, 0xeb,0x26, 0x9f,0x46, 0xa2,0x20,0x38,0xb7,0xdc,0x46,0x12,0x20
guid_file_system:  /* 964E5B22-6459-11D2-8E39-00A0C969723B (EFI_SIMPLE_FILE_SYSTEM_PROTOCOL) */
	.byte 0x22,0x5b,0x4e,0x96, 0x59,0x64, 0xd2,0x11, 0x8e,0x39,0x00,0xa0,0xc9,0x69,0x72,0x3b
	.balign 2
u_live:		.short '\\','C','O','O','K','I','E','\\','L','I','V','E','.','C','G','Z',0
u_loading:	.short 'L','o','a','d','i','n','g',' ','t','h','e',' ','l','i','v','e',' ','s','y','s','t','e','m','\r','\n',0
u_err_live:	.short 'L','I','V','E','.','C','G','Z',' ','c','a','n','n','o','t',' ','b','e',' ','r','e','a','d','\r','\n',0
u_hello:	.short 'C','o','o','k','i','e',' ','E','F','I',' ','s','t','u','b','\r','\n',0
u_err_li:	.short 'n','o',' ','L','o','a','d','e','d','I','m','a','g','e','\r','\n',0
u_err_dtb:	.short 'n','o',' ','d','e','v','i','c','e','t','r','e','e','\r','\n',0
u_err_alloc:	.short 'o','u','t',' ','o','f',' ','m','e','m','o','r','y','\r','\n',0
u_err_mmap:	.short 'G','e','t','M','e','m','o','r','y','M','a','p',' ','f','a','i','l','e','d','\r','\n',0
u_err_exit:	.short 'E','x','i','t','B','o','o','t','S','e','r','v','i','c','e','s',' ','f','a','i','l','e','d','\r','\n',0
