package shim

import (
	"bufio"
	"os"
	"strconv"
	"strings"
	"testing"
	"unsafe"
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

// The stub (boot.S), the entry asm (entry_arm64.s) and the Go shim must agree
// on the handoff and context layouts.
func TestBootinfoLayout(t *testing.T) {
	h := defines(t, "../arch/arm64/boot/bootinfo.h")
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
	}
	for k, v := range want {
		if got, ok := h[k]; !ok || got != v {
			t.Errorf("%s: header=%#x (present=%v) go=%#x", k, got, ok, v)
		}
	}
	if biSegs+biMaxSegs*biSegSize > biIdentStart {
		t.Error("segment array overlaps following fields")
	}
	c := defines(t, "ctx_arm64.h")
	for k, v := range map[string]uint64{"BI_ELF_ENTRY": biELFEntry, "BI_OUT_SP": biOutSP, "BI_OUT_TRAP_SP": biOutTrapSP} {
		if c[k] != v {
			t.Errorf("ctx_arm64.h %s=%#x, bootinfo %#x", k, c[k], v)
		}
	}
}

func TestContextLayout(t *testing.T) {
	c := defines(t, "ctx_arm64.h")
	want := map[string]uint64{
		"CTX_X0": ctxX0, "CTX_X30": ctxX30, "CTX_SP": ctxSP, "CTX_ELR": ctxELR, "CTX_SPSR": ctxSPSR,
		"CTX_TPIDR0": ctxTPIDR0, "CTX_FPSR": ctxFPSR, "CTX_FPCR": ctxFPCR, "CTX_ESR": ctxESR,
		"CTX_FAR": ctxFAR, "CTX_Q0": ctxQ0, "CTX_SIZE": ctxSize,
		"KIND_SP0_SYNC": kindSP0Sync, "KIND_SP0_IRQ": kindSP0IRQ, "KIND_SP0_FIQ": kindSP0FIQ,
		"KIND_SP0_SERROR": kindSP0SError, "KIND_SPX_SYNC": kindSPXSync, "KIND_LOWER_SYNC": kindLowerSync, "KIND_LOWER_IRQ": kindLowerIRQ, "KIND_LOWER_OTHER": kindLowerOther, "KIND_LOWER_A32": kindLowerA32,
		"EMERG_STACK_SIZE": emergStackSize,
	}
	for k, v := range want {
		if got, ok := c[k]; !ok || got != v {
			t.Errorf("%s: header=%#x go=%#x", k, got, v)
		}
	}
	if ctxQ0+32*16 != ctxSize || ctxQ0%16 != 0 {
		t.Error("vector register area")
	}
	var th0 thread
	if unsafe.Offsetof(th0.ctx) != 0 || unsafe.Sizeof(th0.ctx) != ctxSize {
		t.Error("thread.ctx must be the first field and ctxSize long (TPIDR_EL1 contract)")
	}
	if uintptr(len(finalStack)) != 16384 {
		t.Error("finalSwitch assumes a 16 KiB final stack")
	}
}

// TestSigframeLayout pins the rt_sigframe offsets to the Linux/arm64 uapi
// layout (siginfo 128 B; ucontext: uc_flags, uc_link, stack_t 24 B, sigset
// padded to 1024 bits, 16-byte aligned sigcontext; fpsimd_context 528 B).
func TestSigframeLayout(t *testing.T) {
	type stackT struct {
		sp    uint64
		flags int32
		_     int32
		size  uint64
	}
	type ucontext struct {
		flags, link uint64
		stack       stackT
		sigmask     uint64
		_           [120]byte
		_           [8]byte // __aligned__(16) mcontext
		mc          [mcReserved]byte
	}
	var uc ucontext
	if unsafe.Offsetof(uc.stack) != ucStack || unsafe.Offsetof(uc.sigmask) != ucSigmask || unsafe.Offsetof(uc.mc) != ucMcontext {
		t.Fatalf("ucontext offsets: stack=%d sigmask=%d mcontext=%d", unsafe.Offsetof(uc.stack), unsafe.Offsetof(uc.sigmask), unsafe.Offsetof(uc.mc))
	}
	if mcRegs+31*8 != mcSP || mcSP+8 != mcPC || mcPC+8 != mcPstate || (mcPstate+8+15)&^15 != mcReserved {
		t.Fatal("sigcontext register block layout")
	}
	if sfUC != 128 || sfReserved != 592 || fpsimdSize != 16+32*16 || esrSize != 16 {
		t.Fatal("rt_sigframe / record sizes")
	}
	if sfReserved+fpsimdSize+esrSize+termSize > sfReserved+reservedLen {
		t.Fatal("records exceed __reserved")
	}
}
