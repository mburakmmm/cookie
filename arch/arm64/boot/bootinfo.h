/*
 * Cookie boot handoff contract (stub -> shim). Shared by boot.S and
 * shim/entry_arm64.s. Go mirror: shim/bootinfo.go (checked by
 * shim/bootinfo_layout_test.go). All fields are little-endian u64.
 */
#define BI_MAGIC_VALUE   0x4942454b4f4f43   /* "COOKEBI" */
#define BI_VERSION_VALUE 1

#define BI_MAGIC          0
#define BI_VERSION        8
#define BI_DTB_PA         16
#define BI_DTB_SIZE       24
#define BI_MEM_BASE       32
#define BI_MEM_SIZE       40
#define BI_UART_PA        48
#define BI_IMAGE_START    56
#define BI_IMAGE_END      64
#define BI_ALLOC_START    72
#define BI_ALLOC_NEXT     80
#define BI_TTBR0          88
#define BI_TTBR1          96
#define BI_PHYS_OFF       104
#define BI_ELF_PA         112
#define BI_ELF_SIZE       120
#define BI_ELF_ENTRY      128
#define BI_ELF_PHDR       136
#define BI_ELF_PHNUM      144
#define BI_NSEG           152
#define BI_SEGS           160   /* 8 x {va_start, va_end, p_flags} */
#define BI_SEG_SIZE       24
#define BI_MAX_SEGS       8
#define BI_IDENT_START    352
#define BI_IDENT_END      360
#define BI_BOOT_STACK_LO  368
#define BI_BOOT_STACK_HI  376
#define BI_OUT_SP         384   /* written by shim: runtime initial SP (SP_EL0) */
#define BI_OUT_TRAP_SP    392   /* written by shim: per-CPU trap stack top (SP_EL1) */
#define BI_VECTORS_VA     400
#define BI_BOOT_ENTRY_VA  408
#define BI_CURRENT_EL     416
#define BI_SECONDARY_PA   424   /* PA of secondary_entry (PSCI CPU_ON target) */
#define BI_CMDLINE_PA     432   /* EFI stub: NUL-terminated command line PA (0: FDT /chosen/bootargs) */
#define BI_EFI_PA         440   /* EFI stub: handoff block PA (0: not booted through UEFI) */
#define BI_SIZE           512

#define PHYS_OFF          0xffff000000000000

/* EFI handoff block (efi.S -> boot.S -> shim/efirt.go), at BI_EFI_PA:
 *   [0] magic "COOKEFI1"  [8] SystemTable PA  [16] RAM lo  [24] RAM hi
 *   [32] memory descriptor size  [40] RuntimeServices PA
 *   [48] runtime descriptor count  [56] runtime descriptors PA
 *   [64] memory attributes table copy PA (0: none)  [72] its size
 *   [80] initramfs of a live system PA (0: none; after this block)  [88] its size
 *   [EFI_HO_DESC ...] runtime descriptors, then the table copy. */
#define EFI_HANDOFF_SIZE 16384
#define EFI_HO_DESC      128

