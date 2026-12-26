package shim

import (
	"testing"
	"unsafe"
)

func TestContextLayout(t *testing.T) {
	c := defines(t, "ctx_arm64.h")
	want := map[string]uint64{
		"CTX_X0": ctxX0, "CTX_X30": ctxX30, "CTX_SP": ctxSP, "CTX_ELR": ctxPC, "CTX_SPSR": ctxFlags,
		"CTX_TPIDR0": ctxTLS, "CTX_FPSR": ctxFPSR, "CTX_FPCR": ctxFPCR, "CTX_ESR": ctxESR,
		"CTX_FAR": ctxFAR, "CTX_Q0": ctxQ0, "CTX_SIZE": ctxSize,
		"KIND_SP0_SYNC": kindSync, "KIND_SP0_IRQ": kindIRQ, "KIND_SP0_FIQ": kindFIQ,
		"KIND_SP0_SERROR": kindSError, "KIND_SPX_SYNC": kindNested, "KIND_LOWER_SYNC": kindUserSync, "KIND_LOWER_IRQ": kindUserIRQ, "KIND_LOWER_OTHER": kindUserOther, "KIND_LOWER_A32": kindBad,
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
