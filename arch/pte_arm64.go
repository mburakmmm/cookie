package arch

// Stage-1 descriptors as the shim uses them; the names are the same on
// every architecture (pte_amd64.go).
const (
	// The runtime domain's pages and the kernel's own: EL1 only, global.
	PTERuntimeRW = PTEValid | PTETable | PTEAttrIdx1 | PTESHInner | PTEAF | PTEPXN | PTEUXN
	PTERuntimeRO = PTERuntimeRW | PTEAPRO
	PTERuntimeRX = PTERuntimeRO &^ PTEPXN
	PTEDevice    = PTEValid | PTETable | PTEAF | PTEPXN | PTEUXN // AttrIdx0
	// The same in a root of its own (the firmware's identity mapping): not
	// global.
	PTELocalRW     = PTERuntimeRW | PTENG
	PTELocalRO     = PTERuntimeRO | PTENG
	PTELocalDevice = PTEDevice | PTENG
	PTEFirmwareRX  = PTERuntimeRX | PTENG
	PTEFirmwareRWX = 0 // no page of EL1 is writable and executable (shim/wx.go)

	pteUserRO = PTERuntimeRO | PTENG | PTEAPUser // PXN and UXN

	// PTENone is a process's page that it may not touch (PROT_NONE).
	PTENone = PTERuntimeRO | PTENG
)

// PTEUser is the attributes of a user page. The kernel never executes it.
//
//go:nosplit
func PTEUser(write, exec bool) uint64 {
	a := uint64(pteUserRO)
	if write {
		a &^= PTEAPRO
	}
	if exec {
		a &^= PTEUXN
	}
	return a
}

// TablePTE points to the next level's table at pa.
//
//go:nosplit
func TablePTE(pa uintptr) uint64 { return uint64(pa) | PTEValid | PTETable }

// PTEBlock: a valid descriptor above the last level maps memory itself.
//
//go:nosplit
func PTEBlock(d uint64) bool { return d&PTETable == 0 }

//go:nosplit
func PTEWritable(d uint64) bool { return d&PTEAPRO == 0 }

// PTEKernelWX: writable, and the kernel could execute it. EL0's writable
// pages count too: the CPU never executes those at EL1, but they have to be
// PXN all the same.
//
//go:nosplit
func PTEKernelWX(d uint64) bool { return d&(PTEAPRO|PTEPXN) == 0 }

// PTEUserWritable: present, for user mode, and writable.
//
//go:nosplit
func PTEUserWritable(d uint64) bool {
	return d&(PTEValid|PTEAPUser|PTEAPRO) == PTEValid|PTEAPUser
}

// PTEUserExec: a user page that its process may execute.
//
//go:nosplit
func PTEUserExec(d uint64) bool { return d&(PTEAPUser|PTEUXN) == PTEAPUser }

// BlockPTE maps the 2 MiB at pa for the kernel's own use, from the level
// above the last.
//
//go:nosplit
func BlockPTE(pa uintptr) uint64 { return uint64(pa) | PTERuntimeRW&^PTETable }
