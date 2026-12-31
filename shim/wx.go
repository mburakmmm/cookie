package shim

import "cookie/arch"

// No memory that the kernel can write is memory that it can execute. A
// process may have such pages (programs that compile as they run ask for
// them, and Linux gives them), so the CPU cannot refuse them all by itself
// (arm64's SCTLR_EL1.WXN counts for EL0 too): the shim does, for every
// mapping of its own. mapPage does not make one; wxCheck looks at what the
// boot code left. The firmware's own root is not the kernel's (efirt.go).

// wxCheck looks at every page under root.
//
//go:nosplit
func wxCheck(root uintptr) {
	for va := uintptr(0); va < 1<<48; {
		table, step := root, uintptr(0)
		for level := uintptr(0); step == 0; level++ {
			shift := 39 - 9*level
			d := *pteAt(table, va>>shift)
			if d&arch.PTEValid == 0 || level == 3 || level > 0 && arch.PTEBlock(d) {
				if d&arch.PTEValid != 0 && arch.PTEKernelWX(d) {
					fatalMsg("the kernel has memory that is writable and executable, VA=", uint64(va))
				}
				step = 1 << shift
			}
			table = uintptr(d & arch.PTEAddrMask)
		}
		va += step
	}
}
