package shim

import (
	"bufio"
	"os"
	"runtime"
	"strconv"
	"strings"
	"testing"
)

func defines(t *testing.T, path string) map[string]uint64 {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	m := map[string]uint64{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fs := strings.Fields(sc.Text())
		if len(fs) >= 3 && fs[0] == "#define" {
			if v, err := strconv.ParseUint(fs[2], 0, 64); err == nil {
				m[fs[1]] = v
			}
		}
	}
	return m
}

// The stub (boot.S), the entry asm (entry_<arch>.s) and the Go shim must agree
// on the handoff and context layouts.
func TestBootinfoLayout(t *testing.T) {
	h := defines(t, "../arch/boot/bootinfo.h")
	want := map[string]uint64{
		"BI_MAGIC_VALUE": biMagicValue, "BI_VERSION_VALUE": biVersionValue,
		"BI_MAGIC": biMagic, "BI_VERSION": biVersion, "BI_DTB_PA": biDTBPA, "BI_DTB_SIZE": biDTBSize,
		"BI_MEM_BASE": biMemBase, "BI_MEM_SIZE": biMemSize, "BI_UART_PA": biUARTPA,
		"BI_IMAGE_START": biImageStart, "BI_IMAGE_END": biImageEnd, "BI_ALLOC_START": biAllocStart,
		"BI_ALLOC_NEXT": biAllocNext, "BI_TTBR0": biTTBR0, "BI_TTBR1": biTTBR1, "BI_PHYS_OFF": biPhysOff,
		"BI_ELF_PA": biELFPA, "BI_ELF_SIZE": biELFSize, "BI_ELF_ENTRY": biELFEntry, "BI_ELF_PHDR": biELFPhdr,
		"BI_ELF_PHNUM": biELFPhnum, "BI_NSEG": biNSeg, "BI_SEGS": biSegs, "BI_SEG_SIZE": biSegSize,
		"BI_MAX_SEGS": biMaxSegs, "BI_IDENT_START": biIdentStart, "BI_IDENT_END": biIdentEnd,
		"BI_BOOT_STACK_LO": biBootStackLo, "BI_BOOT_STACK_HI": biBootStackHi, "BI_OUT_SP": biOutSP,
		"BI_OUT_TRAP_SP": biOutTrapSP, "BI_VECTORS_VA": biVectorsVA, "BI_BOOT_ENTRY_VA": biBootEntryVA,
		"BI_CURRENT_EL": biCurrentEL, "BI_SECONDARY_PA": biSecondaryPA, "BI_SIZE": biSize,
		"BI_CMDLINE_PA": biCmdlinePA, "BI_EFI_PA": biEFIPA,
		"EFI_HO_NRAM": efiHoNRAM, "EFI_HO_RAM": efiHoRAM, "EFI_RAM_MAX": efiRAMMax,
		"EFI_HO_FB": efiHoFB, "EFI_HO_FB_SIZE": efiHoFBSize, "EFI_HO_FB_GEO": efiHoFBGeo, "EFI_HO_FB_FMT": efiHoFBFmt,
	}
	for k, v := range want {
		if got, ok := h[k]; !ok || got != v {
			t.Errorf("%s: header=%#x (present=%v) go=%#x", k, got, ok, v)
		}
	}
	if biSegs+biMaxSegs*biSegSize > biIdentStart {
		t.Error("segment array overlaps following fields")
	}
	c := defines(t, "ctx_"+runtime.GOARCH+".h")
	for k, v := range map[string]uint64{"BI_ELF_ENTRY": biELFEntry, "BI_OUT_SP": biOutSP, "BI_OUT_TRAP_SP": biOutTrapSP} {
		if got, ok := c[k]; ok && got != v {
			t.Errorf("ctx.h %s=%#x, bootinfo %#x", k, got, v)
		}
	}
}
