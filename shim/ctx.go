package shim

import "unsafe"

//go:nosplit
func ctxField(ctx uintptr, off uintptr) uint64 { return *(*uint64)(unsafe.Pointer(ctx + off)) }

//go:nosplit
func ctxSetField(ctx uintptr, off uintptr, v uint64) { *(*uint64)(unsafe.Pointer(ctx + off)) = v }

// Implemented in entry_<arch>.s.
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
