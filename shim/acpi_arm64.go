package shim

// The machines on arm64 so far describe themselves with a device tree.

func DSDT() []byte { return nil }

func MapRegisters(pa, size uintptr) (va uintptr, ok bool) { return 0, false }

func LineOpen(gsi uint32, level, low bool) *uint32 { return nil }

func LineDone() {}
