package shim

import "cookie/arch"

// efiAbort ends the runtime service in which the exception ctx happened: its
// call returns EFI_ABORTED, and there is no other (the state of the firmware
// is unknown). ctx is in the firmware, on its stack, with interrupts off.
//
//go:nosplit
func efiAbort(ctx uintptr) {
	efi.ok, efi.why = false, efiFaulted
	efi.vec, efi.at, efi.addr = ctxField(ctx, ctxVec), ctxField(ctx, ctxPC), ctxField(ctx, ctxCR2)
	logHex("EFI: a runtime service faulted and is not called again; pc=", efi.at)
	ctxSetField(ctx, ctxSP, uint64(efi.stack-arch.EFIFrame))
	ctxSetField(ctx, ctxPC, uint64(arch.EFIAbortPC()))
}
