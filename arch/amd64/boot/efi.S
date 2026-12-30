/*
 * Cookie EFI stub for x86-64 (M12): what arch/arm64/boot/efi.S does, with
 * the Microsoft x64 calling convention (rcx, rdx, r8, r9, then the stack
 * above 32 bytes of shadow space; rbx, rbp, rdi, rsi, r12-r15 survive).
 *
 *   1. LoadedImage: load options (UCS-2) -> ASCII command line; without
 *      any, \COOKIE\LIVE.CGZ of the same volume, if it is there, is the
 *      initramfs of a live system.
 *   2. Configuration tables: ACPI RSDP, memory attributes. The screen: the
 *      first graphics output with a linear framebuffer of 32-bit pixels, in
 *      the mode the firmware left it in.
 *   3. AllocatePages: 4 pages below 1 MiB (starting the other CPUs) and, at
 *      the start of the largest free range (2 MiB aligned), the image's
 *      copy, command line, handoff block, live system and the stub's arena
 *      (its page tables and the loaded kernel). Everything the stub writes
 *      before it leaves the firmware's page tables lies in the arena: the
 *      firmware's own tables are in memory that is free afterwards.
 *      EfiLoaderCode, because the copy is executed on the firmware's page
 *      tables, and firmware that maps data NX leaves that type executable.
 *   4. GetMemoryMap + ExitBootServices (retried once if the map changed).
 *   5. The run of memory free after that around the copy becomes the
 *      kernel's RAM; runtime regions are recorded.
 *   6. stub_start of the copy.
 * Variables live on the stack (the loaded image may be mapped W^X).
 * Failure before ExitBootServices returns EFI_LOAD_ERROR with a message.
 *
 * r12 SystemTable, r13 ImageHandle, r14 LoadedImage, rbx BootServices,
 * r15 the copy, rdi image size.
 */

#define ST_CONOUT       64
#define ST_RUNTIME      88
#define ST_BOOT         96
#define ST_NTABLES      104
#define ST_TABLES       112
#define BS_ALLOC_PAGES  40
#define BS_GET_MMAP     56
#define BS_ALLOC_POOL   64
#define BS_HANDLE_PROTO 152
#define BS_EXIT_BOOT    232
#define BS_LOCATE_HANDLES 312
#define GOP_MODE        24
#define GM_INFO         8
#define GM_FB           24
#define GM_FB_SIZE      32
#define GI_WIDTH        4       /* and the height after it */
#define GI_FORMAT       12
#define GI_STRIDE       32
#define LI_DEVICE       24
#define LI_OPTS_SIZE    48
#define LI_OPTS         56
#define FS_OPEN_VOLUME  8
#define FILE_OPEN       8
#define FILE_READ       32
#define FILE_GETPOS     48
#define FILE_SETPOS     56
#define MD_TYPE         0
#define MD_START        8
#define MD_PAGES        24
#define MD_ATTR         32

#define MMAP_BUF        (64 * 1024)
#define CMDLINE_MAX     4096
#define ARENA_SIZE      (32 << 20)

/* Locals (above the arguments of calls). */
#define L_TMP     64
#define L_MMAP    72
#define L_MMSIZE  80
#define L_KEY     88
#define L_DSZ     96
#define L_DVER    104
#define L_MAT     112
#define L_FILE    120
#define L_LIVESZ  128
#define L_LIVE    136   /* offset of the live system in the copy, then its address */
#define L_ARENA   144   /* offset of the arena, then its end */
#define L_RSDP    152
#define L_TRAMP   160
#define L_TOTAL   168
#define L_TRIES   176
#define L_CMDLINE 184
#define L_GOPS    192
#define L_GOPBUF  200
#define L_FB      208
#define L_FBSZ    216
#define L_FBGEO   224
#define L_FBFMT   232
#define FRAME     264   /* + 7 saved registers: 16-byte aligned */

	.section .efi, "awx"
	.balign 16
	.globl efi_entry
efi_entry:
	push	rbp
	push	rbx
	push	rdi
	push	rsi
	push	r12
	push	r13
	push	r14
	push	r15
	sub	rsp, FRAME
	mov	r13, rcx
	mov	r12, rdx
	mov	rbx, [rdx + ST_BOOT]
	xor	eax, eax
	mov	[rsp + L_MAT], rax
	mov	[rsp + L_FILE], rax
	mov	[rsp + L_LIVESZ], rax
	mov	[rsp + L_RSDP], rax
	mov	[rsp + L_FB], rax
	mov	[rsp + L_FBSZ], rax
	mov	[rsp + L_FBGEO], rax
	mov	[rsp + L_FBFMT], rax
	lea	rdx, [rip + u_hello]
	call	efi_puts

	/* 1. LoadedImage */
	mov	rcx, r13
	lea	rdx, [rip + guid_loaded_image]
	lea	r8, [rsp + L_TMP]
	call	[rbx + BS_HANDLE_PROTO]
	lea	rdx, [rip + u_err_li]
	test	rax, rax
	jnz	efi_fail
	mov	r14, [rsp + L_TMP]

	/* 2. Configuration tables: {GUID, pointer} */
	mov	rcx, [r12 + ST_NTABLES]
	mov	rdx, [r12 + ST_TABLES]
	xor	r8d, r8d                /* the RSDP of ACPI 1.0 */
1:	test	rcx, rcx
	jz	5f
	mov	rax, [rdx]
	mov	r9, [rdx + 8]
	cmp	rax, [rip + guid_acpi20]
	jne	2f
	cmp	r9, [rip + guid_acpi20 + 8]
	jne	2f
	mov	r10, [rdx + 16]
	mov	[rsp + L_RSDP], r10
2:	cmp	rax, [rip + guid_acpi10]
	jne	3f
	cmp	r9, [rip + guid_acpi10 + 8]
	jne	3f
	mov	r8, [rdx + 16]
3:	cmp	rax, [rip + guid_mat]
	jne	4f
	cmp	r9, [rip + guid_mat + 8]
	jne	4f
	mov	r10, [rdx + 16]
	mov	[rsp + L_MAT], r10
4:	add	rdx, 24
	dec	rcx
	jmp	1b
5:	cmp	qword ptr [rsp + L_RSDP], 0
	jne	6f
	mov	[rsp + L_RSDP], r8
6:	lea	rdx, [rip + u_err_acpi]
	cmp	qword ptr [rsp + L_RSDP], 0
	je	efi_fail

	/* The live system: only without load options. */
	mov	eax, [r14 + LI_OPTS_SIZE]
	mov	rcx, [r14 + LI_OPTS]
	test	eax, eax
	jz	1f
	test	rcx, rcx
	jz	1f
	cmp	word ptr [rcx], 0
	jne	3f
1:	mov	rcx, [r14 + LI_DEVICE]
	lea	rdx, [rip + guid_file_system]
	lea	r8, [rsp + L_TMP]
	call	[rbx + BS_HANDLE_PROTO]
	test	rax, rax
	jnz	3f
	mov	rcx, [rsp + L_TMP]
	lea	rdx, [rsp + L_TMP]
	call	[rcx + FS_OPEN_VOLUME]
	test	rax, rax
	jnz	3f
	mov	rcx, [rsp + L_TMP]
	lea	rdx, [rsp + L_FILE]
	lea	r8, [rip + u_live]
	mov	r9d, 1                  /* EFI_FILE_MODE_READ */
	mov	qword ptr [rsp + 32], 0
	call	[rcx + FILE_OPEN]
	test	rax, rax
	jz	2f
	mov	qword ptr [rsp + L_FILE], 0
	jmp	3f
2:	lea	rdx, [rip + u_loading]
	call	efi_puts
	mov	rcx, [rsp + L_FILE]
	mov	rdx, -1                 /* to the end of the file */
	call	[rcx + FILE_SETPOS]
	lea	rdx, [rip + u_err_live]
	test	rax, rax
	jnz	efi_fail
	mov	rcx, [rsp + L_FILE]
	lea	rdx, [rsp + L_LIVESZ]
	call	[rcx + FILE_GETPOS]
	lea	rdx, [rip + u_err_live]
	test	rax, rax
	jnz	efi_fail
	mov	rcx, [rsp + L_FILE]
	xor	edx, edx
	call	[rcx + FILE_SETPOS]
	lea	rdx, [rip + u_err_live]
	test	rax, rax
	jnz	efi_fail
3:
	/* The screen (nothing is printed between here and the exit). */
	mov	ecx, 2                  /* ByProtocol */
	lea	rdx, [rip + guid_gop]
	xor	r8d, r8d
	lea	r9, [rsp + L_GOPS]
	lea	rax, [rsp + L_GOPBUF]
	mov	[rsp + 32], rax
	call	[rbx + BS_LOCATE_HANDLES]
	test	rax, rax
	jnz	3f
	mov	rsi, [rsp + L_GOPBUF]
1:	cmp	qword ptr [rsp + L_GOPS], 0
	je	3f
	dec	qword ptr [rsp + L_GOPS]
	mov	rcx, [rsi]
	add	rsi, 8
	lea	rdx, [rip + guid_gop]
	lea	r8, [rsp + L_TMP]
	call	[rbx + BS_HANDLE_PROTO]
	test	rax, rax
	jnz	1b
	mov	rcx, [rsp + L_TMP]
	mov	rcx, [rcx + GOP_MODE]
	test	rcx, rcx
	jz	1b
	mov	rdx, [rcx + GM_INFO]
	test	rdx, rdx
	jz	1b
	mov	r8, [rcx + GM_FB]
	test	r8, r8
	jz	1b
	mov	eax, [rdx + GI_FORMAT]
	cmp	eax, 1                  /* else a bit mask, or no framebuffer */
	ja	1b
	mov	[rsp + L_FB], r8
	mov	r8, [rcx + GM_FB_SIZE]
	mov	[rsp + L_FBSZ], r8
	mov	r8, [rdx + GI_WIDTH]
	mov	[rsp + L_FBGEO], r8
	shl	rax, 32
	mov	ecx, [rdx + GI_STRIDE]
	or	rax, rcx
	mov	[rsp + L_FBFMT], rax
3:
	/* 3. Sizes: image, command line, handoff block, live system, arena. */
	mov	rdi, [rip + _head + 16]
	lea	rax, [rdi + CMDLINE_MAX + EFI_HANDOFF_SIZE]
	mov	[rsp + L_LIVE], rax
	add	rax, [rsp + L_LIVESZ]
	add	rax, 4095
	and	rax, -4096
	add	rax, rdi
	add	rax, ARENA_SIZE
	mov	[rsp + L_TOTAL], rax

	mov	ecx, 2                  /* EfiLoaderData */
	mov	edx, MMAP_BUF
	lea	r8, [rsp + L_MMAP]
	call	[rbx + BS_ALLOC_POOL]
	lea	rdx, [rip + u_err_alloc]
	test	rax, rax
	jnz	efi_fail
	mov	qword ptr [rsp + L_TRAMP], 0xfffff
	mov	ecx, 1                  /* AllocateMaxAddress */
	mov	edx, 1                  /* EfiLoaderCode */
	mov	r8d, 4
	lea	r9, [rsp + L_TRAMP]
	call	[rbx + BS_ALLOC_PAGES]
	test	rax, rax
	jz	1f
	mov	qword ptr [rsp + L_TRAMP], 0    /* the kernel then runs on one CPU */
1:
	call	efi_mmap
	lea	rdx, [rip + u_err_mmap]
	test	rax, rax
	jnz	efi_fail
	mov	rcx, [rsp + L_MMAP]
	mov	r8, [rsp + L_MMSIZE]
	add	r8, rcx                 /* end of the map */
	mov	r15, -1                 /* best start */
	xor	r9d, r9d                /* its usable size */
1:	cmp	rcx, r8
	jae	3f
	cmp	dword ptr [rcx + MD_TYPE], 7    /* EfiConventionalMemory */
	jne	2f
	mov	rax, [rcx + MD_START]
	mov	rdx, [rcx + MD_PAGES]
	shl	rdx, 12
	add	rdx, rax                /* end */
	add	rax, 0x1fffff
	and	rax, -0x200000
	jz	2f                      /* (never address 0) */
	sub	rdx, rax
	jbe	2f
	cmp	rdx, [rsp + L_TOTAL]
	jb	2f
	cmp	rdx, r9
	jbe	2f
	mov	r9, rdx
	mov	r15, rax
2:	add	rcx, [rsp + L_DSZ]
	jmp	1b
3:	lea	rdx, [rip + u_err_alloc]
	cmp	r15, -1
	je	efi_fail
	mov	[rsp + L_TMP], r15
	mov	ecx, 2                  /* AllocateAddress */
	mov	edx, 1                  /* EfiLoaderCode */
	mov	r8, [rsp + L_TOTAL]
	shr	r8, 12
	lea	r9, [rsp + L_TMP]
	call	[rbx + BS_ALLOC_PAGES]
	lea	rdx, [rip + u_err_alloc]
	test	rax, rax
	jnz	efi_fail

	/* The copy. */
	push	rdi
	mov	rcx, rdi
	mov	rdi, r15
	lea	rsi, [rip + _head]
	rep movsb
	pop	rdi
	/* The live system. */
	mov	rax, [rsp + L_LIVE]
	add	rax, r15
	mov	[rsp + L_LIVE], rax
	mov	rcx, [rsp + L_FILE]
	test	rcx, rcx
	jz	4f
	mov	rdx, [rsp + L_LIVESZ]
	mov	[rsp + L_TMP], rdx
	lea	rdx, [rsp + L_TMP]
	mov	r8, rax
	call	[rcx + FILE_READ]
	lea	rdx, [rip + u_err_live]
	test	rax, rax
	jnz	efi_fail
	mov	rax, [rsp + L_TMP]
	cmp	rax, [rsp + L_LIVESZ]
	jne	efi_fail
4:	/* The command line: ASCII of the UCS-2 load options, after the image. */
	lea	rsi, [r15 + rdi]
	mov	rdx, rsi
	mov	ecx, [r14 + LI_OPTS_SIZE]
	shr	ecx, 1
	mov	eax, CMDLINE_MAX - 1
	cmp	ecx, eax
	cmova	ecx, eax
	mov	r8, [r14 + LI_OPTS]
	test	r8, r8
	jz	7f
5:	test	ecx, ecx
	jz	7f
	movzx	eax, word ptr [r8]
	test	eax, eax
	jz	7f
	cmp	eax, 0x7f
	jbe	6f
	mov	eax, '?'
6:	mov	[rdx], al
	inc	rdx
	add	r8, 2
	dec	ecx
	jmp	5b
7:	mov	byte ptr [rdx], 0
	xor	eax, eax
	cmp	rdx, rsi
	cmove	rsi, rax                /* no command line */
	mov	[rsp + L_CMDLINE], rsi

	/* 4. GetMemoryMap + ExitBootServices, one retry. */
	mov	qword ptr [rsp + L_TRIES], 2
8:	call	efi_mmap
	lea	rdx, [rip + u_err_mmap]
	test	rax, rax
	jnz	efi_fail
	mov	rcx, r13
	mov	rdx, [rsp + L_KEY]
	call	[rbx + BS_EXIT_BOOT]
	test	rax, rax
	jz	9f
	dec	qword ptr [rsp + L_TRIES]
	jnz	8b
	lea	rdx, [rip + u_err_exit]
	jmp	efi_fail
9:	/* No more firmware calls, except runtime services. */
	cli
	cld

	/* 5. The handoff block: rsi. */
	lea	rsi, [r15 + rdi + CMDLINE_MAX]
	mov	rax, [rip + efi_magic]
	mov	[rsi], rax
	mov	[rsi + 8], r12
	mov	rax, [r12 + ST_RUNTIME]
	mov	[rsi + 40], rax
	xor	eax, eax
	mov	[rsi + 80], rax
	mov	[rsi + 88], rax
	mov	rcx, [rsp + L_LIVESZ]
	test	rcx, rcx
	jz	1f
	mov	rax, [rsp + L_LIVE]
	mov	[rsi + 80], rax
	mov	[rsi + 88], rcx
1:	mov	rax, [rsp + L_TRAMP]
	mov	[rsi + EFI_HO_TRAMP], rax
	mov	rax, [rsp + L_RSDP]
	mov	[rsi + EFI_HO_RSDP], rax
	mov	rax, [rsp + L_TOTAL]
	add	rax, r15
	mov	[rsi + EFI_HO_ARENA], rax
	mov	rcx, [rsp + L_FB]
	mov	[rsi + EFI_HO_FB], rcx
	mov	rcx, [rsp + L_FBSZ]
	mov	[rsi + EFI_HO_FB_SIZE], rcx
	mov	rcx, [rsp + L_FBGEO]
	mov	[rsi + EFI_HO_FB_GEO], rcx
	mov	rcx, [rsp + L_FBFMT]
	mov	[rsi + EFI_HO_FB_FMT], rcx
	mov	r9, [rsp + L_DSZ]
	mov	[rsi + 32], r9
	mov	r10, [rsp + L_MMAP]
	mov	r11, [rsp + L_MMSIZE]
	add	r11, r10                /* the map: r10 .. r11 */

	/* RAM around the copy: extend [r8, rbp) over adjacent usable
	 * descriptors until nothing changes (the map need not be sorted). */
	mov	r8, r15
	mov	rbp, rax
2:	xor	r14d, r14d              /* changed */
	mov	rcx, r10
3:	cmp	rcx, r11
	jae	6f
	mov	eax, [rcx + MD_TYPE]
	cmp	eax, 7
	je	4f
	dec	eax
	cmp	eax, 3                  /* types 1..4: loader / boot services */
	ja	5f
4:	mov	rax, [rcx + MD_START]
	mov	rdx, [rcx + MD_PAGES]
	shl	rdx, 12
	add	rdx, rax
	cmp	rax, rbp
	ja	5f
	cmp	rdx, r8
	jb	5f
	cmp	rax, r8
	jae	41f
	mov	r8, rax
	inc	r14d
41:	cmp	rdx, rbp
	jbe	5f
	mov	rbp, rdx
	inc	r14d
5:	add	rcx, r9
	jmp	3b
6:	test	r14d, r14d
	jnz	2b
	add	r8, 0x1fffff
	and	r8, -0x200000
	and	rbp, -0x200000
	mov	[rsi + 16], r8
	mov	[rsi + 24], rbp
	cmp	rbp, [rsi + EFI_HO_ARENA]
	jae	7f
	mov	[rsi + EFI_HO_ARENA], rbp       /* (the last partial 2 MiB) */
7:
	/* All memory that is free now and can be cached. */
	lea	rdx, [rsi + EFI_HO_RAM]
	xor	r14d, r14d
	mov	rcx, r10
1:	cmp	rcx, r11
	jae	4f
	mov	eax, [rcx + MD_TYPE]
	cmp	eax, 7
	je	2f
	dec	eax
	cmp	eax, 3                  /* types 1..4, as above */
	ja	3f
2:	bt	qword ptr [rcx + MD_ATTR], 3    /* EFI_MEMORY_WB */
	jnc	3f
	cmp	r14d, EFI_RAM_MAX
	jae	4f
	mov	rax, [rcx + MD_START]
	mov	[rdx], rax
	mov	r8, [rcx + MD_PAGES]
	shl	r8, 12
	add	rax, r8
	mov	[rdx + 8], rax
	add	rdx, 16
	inc	r14
3:	add	rcx, r9
	jmp	1b
4:	mov	[rsi + EFI_HO_NRAM], r14

	/* Runtime descriptors (EFI_MEMORY_RUNTIME). */
	lea	rdx, [rsi + EFI_HO_DESC]
	lea	r8, [rsi + EFI_HO_RAM]
	xor	r14d, r14d
	mov	rcx, r10
1:	cmp	rcx, r11
	jae	3f
	bt	qword ptr [rcx + MD_ATTR], 63
	jnc	2f
	lea	rax, [rdx + r9]
	cmp	rax, r8
	ja	efi_dead                /* more runtime regions than fit */
	push	rsi
	push	rdi
	push	rcx
	mov	rsi, rcx
	mov	rdi, rdx
	mov	rcx, r9
	rep movsb
	pop	rcx
	pop	rdi
	pop	rsi
	add	rdx, r9
	inc	r14
2:	add	rcx, r9
	jmp	1b
3:	mov	[rsi + 48], r14
	lea	rax, [rsi + EFI_HO_DESC]
	mov	[rsi + 56], rax

	/* Memory attributes table, copied (it may lie in memory the kernel
	 * reuses); none, or one that does not fit: recorded as absent. */
	xor	eax, eax
	mov	[rsi + 64], rax
	mov	[rsi + 72], rax
	mov	rcx, [rsp + L_MAT]
	test	rcx, rcx
	jz	4f
	mov	eax, [rcx + 4]          /* entries */
	mov	r9d, [rcx + 8]          /* entry size */
	cmp	r9d, 40
	jb	4f
	imul	rax, r9
	add	rax, 16
	add	rdx, 15
	and	rdx, -16
	mov	r10, r8
	sub	r10, rdx
	cmp	rax, r10
	ja	4f
	mov	[rsi + 64], rdx
	mov	[rsi + 72], rax
	push	rsi
	push	rdi
	mov	rsi, rcx
	mov	rdi, rdx
	mov	rcx, rax
	rep movsb
	pop	rdi
	pop	rsi
4:
	/* 6. The copy's normal boot path. */
	mov	rdi, [rsp + L_CMDLINE]
	lea	rax, [rip + stub_start]
	lea	rcx, [rip + _head]
	sub	rax, rcx
	add	rax, r15
	jmp	rax

efi_dead:
	hlt
	jmp	efi_dead

/* GetMemoryMap into L_MMAP; rax = status. (The caller's locals: 8 up.) */
efi_mmap:
	mov	qword ptr [rsp + 8 + L_MMSIZE], MMAP_BUF
	lea	rcx, [rsp + 8 + L_MMSIZE]
	mov	rdx, [rsp + 8 + L_MMAP]
	lea	r8, [rsp + 8 + L_KEY]
	lea	r9, [rsp + 8 + L_DSZ]
	lea	rax, [rsp + 8 + L_DVER]
	sub	rsp, 56
	mov	[rsp + 32], rax
	call	[rbx + BS_GET_MMAP]
	add	rsp, 56
	ret

/* rdx = UCS-2 message: print it and return EFI_LOAD_ERROR. */
efi_fail:
	call	efi_puts
	movabs	rax, 0x8000000000000001
	add	rsp, FRAME
	pop	r15
	pop	r14
	pop	r13
	pop	r12
	pop	rsi
	pop	rdi
	pop	rbx
	pop	rbp
	ret

/* rdx = UCS-2 string: ConOut->OutputString. */
efi_puts:
	sub	rsp, 40
	mov	rcx, [r12 + ST_CONOUT]
	call	[rcx + 8]
	add	rsp, 40
	ret

	.balign 8
efi_magic:	.ascii "COOKEFI1"
guid_loaded_image: /* 5B1B31A1-9562-11d2-8E3F-00A0C969723B */
	.byte 0xa1,0x31,0x1b,0x5b, 0x62,0x95, 0xd2,0x11, 0x8e,0x3f,0x00,0xa0,0xc9,0x69,0x72,0x3b
guid_acpi20:       /* 8868E871-E4F1-11D3-BC22-0080C73C8881 */
	.byte 0x71,0xe8,0x68,0x88, 0xf1,0xe4, 0xd3,0x11, 0xbc,0x22,0x00,0x80,0xc7,0x3c,0x88,0x81
guid_acpi10:       /* EB9D2D30-2D88-11D3-9A16-0090273FC14D */
	.byte 0x30,0x2d,0x9d,0xeb, 0x88,0x2d, 0xd3,0x11, 0x9a,0x16,0x00,0x90,0x27,0x3f,0xc1,0x4d
guid_mat:          /* DCFA911D-26EB-469F-A220-38B7DC461220 */
	.byte 0x1d,0x91,0xfa,0xdc, 0xeb,0x26, 0x9f,0x46, 0xa2,0x20,0x38,0xb7,0xdc,0x46,0x12,0x20
guid_gop:          /* 9042A9DE-23DC-4A38-96FB-7ADED080516A */
	.byte 0xde,0xa9,0x42,0x90, 0xdc,0x23, 0x38,0x4a, 0x96,0xfb,0x7a,0xde,0xd0,0x80,0x51,0x6a
guid_file_system:  /* 964E5B22-6459-11D2-8E39-00A0C969723B */
	.byte 0x22,0x5b,0x4e,0x96, 0x59,0x64, 0xd2,0x11, 0x8e,0x39,0x00,0xa0,0xc9,0x69,0x72,0x3b
	.balign 2
u_live:		.short '\\','C','O','O','K','I','E','\\','L','I','V','E','.','C','G','Z',0
u_loading:	.short 'L','o','a','d','i','n','g',' ','t','h','e',' ','l','i','v','e',' ','s','y','s','t','e','m','\r','\n',0
u_err_live:	.short 'L','I','V','E','.','C','G','Z',' ','c','a','n','n','o','t',' ','b','e',' ','r','e','a','d','\r','\n',0
u_hello:	.short 'C','o','o','k','i','e',' ','E','F','I',' ','s','t','u','b','\r','\n',0
u_err_li:	.short 'n','o',' ','L','o','a','d','e','d','I','m','a','g','e','\r','\n',0
u_err_acpi:	.short 'n','o',' ','A','C','P','I',' ','t','a','b','l','e','s','\r','\n',0
u_err_alloc:	.short 'o','u','t',' ','o','f',' ','m','e','m','o','r','y','\r','\n',0
u_err_mmap:	.short 'G','e','t','M','e','m','o','r','y','M','a','p',' ','f','a','i','l','e','d','\r','\n',0
u_err_exit:	.short 'E','x','i','t','B','o','o','t','S','e','r','v','i','c','e','s',' ','f','a','i','l','e','d','\r','\n',0
