package shim

import (
	"testing"
	"unsafe"
)

// The entry code (entry_amd64.s, by ctx_amd64.h) and the Go shim must agree
// on the context and on the per-CPU block.
func TestContextLayout(t *testing.T) {
	c := defines(t, "ctx_amd64.h")
	var b cpuBlock
	want := map[string]uint64{
		"CTX_AX": ctxAX, "CTX_BX": ctxBX, "CTX_CX": ctxCX, "CTX_DX": ctxDX, "CTX_SI": ctxSI, "CTX_DI": ctxDI,
		"CTX_BP": ctxBP, "CTX_R8": ctxR8, "CTX_R9": ctxR9, "CTX_R10": ctxR10, "CTX_R11": ctxR11, "CTX_R12": ctxR12,
		"CTX_R13": ctxR13, "CTX_R14": ctxR14, "CTX_R15": ctxR15, "CTX_SP": ctxSP, "CTX_PC": ctxPC, "CTX_FLAGS": ctxFlags,
		"CTX_TLS": ctxTLS, "CTX_GSBASE": ctxGSBase, "CTX_ERR": ctxErr, "CTX_CR2": ctxCR2, "CTX_VEC": ctxVec,
		"CTX_ORIGAX": ctxOrigAX, "CTX_RING": ctxRing, "CTX_FX": ctxFX, "CTX_SIZE": ctxSize,
		"KIND_SYNC": kindSync, "KIND_IRQ": kindIRQ, "KIND_NESTED": kindNested, "KIND_USER": kindUserSync,
		"EMERG_STACK_SIZE": emergStackSize,
		"PC_THREAD":        uint64(unsafe.Offsetof(b.thread)), "PC_STACK": uint64(unsafe.Offsetof(b.stack)),
		"PC_SCRATCH": uint64(unsafe.Offsetof(b.scratch)), "PC_INTRAP": uint64(unsafe.Offsetof(b.inTrap)),
		"PC_IDLE": uint64(unsafe.Offsetof(b.idle)), "PC_CPU": uint64(unsafe.Offsetof(b.cpu)),
		"PC_PENDING": uint64(unsafe.Offsetof(b.pending)), "PC_FLUSH": uint64(unsafe.Offsetof(b.flush)),
		"PC_SMAP": uint64(unsafe.Offsetof(b.smap)), "PC_FS": uint64(unsafe.Offsetof(b.fs)),
		"PC_GSUSER": uint64(unsafe.Offsetof(b.gsUser)), "PC_NESTED": uint64(unsafe.Offsetof(b.nested)),
		"PC_EMERG": uint64(unsafe.Offsetof(b.emerg)), "PC_TLS": uint64(unsafe.Offsetof(b.tls)),
		"PC_SIZE": uint64(unsafe.Sizeof(b)),
	}
	for k, v := range want {
		if got, ok := c[k]; !ok || got != v {
			t.Errorf("%s: header=%#x (present=%v) go=%#x", k, got, ok, v)
		}
	}
	if kindUserIRQ != kindUserSync+kindIRQ {
		t.Error("KIND_USER is added to the kind")
	}
	var th thread
	if unsafe.Offsetof(th.ctx) != 0 || unsafe.Sizeof(th.ctx) != ctxSize {
		t.Errorf("thread: ctx at %d, %d bytes", unsafe.Offsetof(th.ctx), unsafe.Sizeof(th.ctx))
	}
	// x87 and SSE state, the header and AVX's upper halves from the next
	// multiple of 64, wherever in a cache line the context begins.
	if (ctxFX+63)&^63+512+64+256 > ctxSize || fxSize != 512+64+256 {
		t.Errorf("XSAVE area: %d bytes from %d", fxSize, ctxFX)
	}
}

// TestSigframeLayout: the frame as Linux/x86-64 lays it out.
func TestSigframeLayout(t *testing.T) {
	var f struct {
		pretcode    uint64
		flags, link uint64
		stack       [3]uint64
		mc          [256]byte
		mask        uint64
		info        [128]byte
	}
	if unsafe.Offsetof(f.flags) != sfUC || unsafe.Offsetof(f.stack) != sfUC+ucStack || unsafe.Offsetof(f.mc) != sfUC+ucMC ||
		unsafe.Offsetof(f.mask) != sfUC+ucSigmask || unsafe.Offsetof(f.info) != sfInfo || unsafe.Sizeof(f) != sfSize {
		t.Fatal("rt_sigframe layout")
	}
	for sp := uint64(0x10000); sp < 0x10040; sp++ {
		for _, alt := range []bool{false, true} {
			fp, frame := framePlace(sp, alt)
			if fp%64 != 0 || frame%16 != 8 || frame+sfSize > fp || fp+fxSize+4 > sp || !alt && fp+fxSize+4 > sp-128 {
				t.Fatalf("sp=%#x alt=%v: state %#x, frame %#x", sp, alt, fp, frame)
			}
		}
	}
}
