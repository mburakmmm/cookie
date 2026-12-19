package shim

import "unsafe"

// Context layout (mirror of ctx_arm64.h; verified by layout_test.go).
const (
	ctxX0     = 0
	ctxX30    = 240
	ctxSP     = 248
	ctxELR    = 256
	ctxSPSR   = 264
	ctxTPIDR0 = 272
	ctxFPSR   = 280
	ctxFPCR   = 288
	ctxESR    = 296
	ctxFAR    = 304
	ctxQ0     = 320
	ctxSize   = 832

	kindSP0Sync    = 0
	kindSP0IRQ     = 1
	kindSP0FIQ     = 2
	kindSP0SError  = 3
	kindSPXSync    = 4
	kindLowerSync  = 8  // synchronous exception from EL0 (AArch64)
	kindLowerIRQ   = 9  // IRQ taken while EL0 ran
	kindLowerOther = 10 // FIQ/SError from EL0
	kindLowerA32   = 11 // AArch32 EL0 (never entered): fatal

	emergStackSize = 16384 // 1<<14: entry_arm64.s indexes with a shift
	nestedCtxSlot  = 1024  // 1<<10, >= ctxSize
)

// ctxReg returns x[n] of a saved context.
//
//go:nosplit
func ctxReg(ctx uintptr, n int) uint64 {
	return *(*uint64)(unsafe.Pointer(ctx + uintptr(n&31)*8))
}

//go:nosplit
func ctxSetReg(ctx uintptr, n int, v uint64) {
	*(*uint64)(unsafe.Pointer(ctx + uintptr(n&31)*8)) = v
}

//go:nosplit
func ctxField(ctx uintptr, off uintptr) uint64 { return *(*uint64)(unsafe.Pointer(ctx + off)) }

//go:nosplit
func ctxSetField(ctx uintptr, off uintptr, v uint64) { *(*uint64)(unsafe.Pointer(ctx + off)) = v }

// Implemented in entry_arm64.s.
func vectors()
func bootEntry()
func commonEntry()
func restoreCtx()

// nestedCtxs receives, per CPU slot, the state of a fatal nested or lower-EL
// exception; emergencyStacks are the per-CPU stacks of that fatal path.
var (
	nestedCtxs      [maxCPUs][nestedCtxSlot / 8]uint64
	emergencyStacks [maxCPUs * emergStackSize]byte
)

// Anchors keeps the asm entry points reachable for the linker so that
// cmd/mkimage can resolve them from the ELF symbol table. Called from the
// kernel's normal Go code.
func Anchors() [2]func() { return [2]func(){vectors, bootEntry} }
