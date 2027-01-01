package arch

// Page table entries (4-level paging, 4 KiB pages) as the shim uses them;
// the names are the same on every architecture (pte_arm64.go).
const (
	PTEValid    = 1 << 0
	pteWrite    = 1 << 1
	pteUser     = 1 << 2
	pteNoCache  = 1<<3 | 1<<4 // PWT, PCD: UC with the PAT the CPU starts with
	pteCombine  = 1 << 3      // PWT alone: write combining, set by SetPAT
	pteAccessed = 1 << 5      // set from the start, as arm64's AF
	pteDirty    = 1 << 6
	pteLarge    = 1 << 7
	pteGlobal   = 1 << 8 // kept over a change of CR3
	pteNX       = 1 << 63
	PTEAddrMask = 0x000ffffffffff000

	PageShift = 12
	PageSize  = 1 << PageShift

	pteBase = PTEValid | pteAccessed

	// The runtime domain's pages and the kernel's own: ring 0 only, global.
	PTERuntimeRW = pteBase | pteWrite | pteDirty | pteGlobal | pteNX
	PTERuntimeRO = pteBase | pteGlobal | pteNX
	PTERuntimeRX = pteBase | pteGlobal
	PTEDevice    = pteBase | pteWrite | pteDirty | pteGlobal | pteNX | pteNoCache

	// PTEFramebuffer: writes are gathered, reads are not cached.
	PTEFramebuffer = pteBase | pteWrite | pteDirty | pteGlobal | pteNX | pteCombine

	// The same in a root of its own (the firmware's identity mapping): not
	// global.
	PTELocalRW     = PTERuntimeRW &^ pteGlobal
	PTELocalRO     = PTERuntimeRO &^ pteGlobal
	PTELocalDevice = PTEDevice &^ pteGlobal
	PTEFirmwareRX  = PTERuntimeRX &^ pteGlobal
	// PTEFirmwareRWX: the firmware's code where it does not say which of its
	// pages are code and which are data (no memory attributes table, or no
	// permissions in it). Only ever in the firmware's own root.
	PTEFirmwareRWX = PTEFirmwareRX | pteWrite | pteDirty

	// PTENone is a process's page that it may not touch (PROT_NONE). The
	// kernel could: it asks the VMAs first (userCopy).
	PTENone = pteBase | pteNX
)

// PTEUser is the attributes of a user page. The kernel never executes it
// (SMEP, where the CPU has it).
//
//go:nosplit
func PTEUser(write, exec bool) uint64 {
	a := uint64(pteBase | pteUser | pteNX)
	if write {
		a |= pteWrite | pteDirty
	}
	if exec {
		a &^= pteNX
	}
	return a
}

// TablePTE points to the next level's table at pa. Permissions are the last
// level's alone.
//
//go:nosplit
func TablePTE(pa uintptr) uint64 { return uint64(pa) | pteBase | pteWrite | pteUser }

// PTEBlock: a valid descriptor above the last level maps memory itself.
//
//go:nosplit
func PTEBlock(d uint64) bool { return d&pteLarge != 0 }

//go:nosplit
func PTEWritable(d uint64) bool { return d&pteWrite != 0 }

// PTEKernelWX: writable, and the kernel could execute it. A user page is
// SMEP's matter.
//
//go:nosplit
func PTEKernelWX(d uint64) bool { return d&(pteWrite|pteNX|pteUser) == pteWrite }

// PTEUserWritable: present, for user mode, and writable.
//
//go:nosplit
func PTEUserWritable(d uint64) bool {
	return d&(PTEValid|pteUser|pteWrite) == PTEValid|pteUser|pteWrite
}

// PTEUserExec: a user page that its process may execute.
//
//go:nosplit
func PTEUserExec(d uint64) bool { return d&(pteUser|pteNX) == pteUser }

// SetPAT makes the memory type of PWT alone (entry 1; write-through at reset,
// used by nothing here) write combining. Every CPU, before the first such
// mapping is used.
//
//go:nosplit
func SetPAT() { WriteMSR(MSRPAT, ReadMSR(MSRPAT)&^0xff00|1<<8) }

// BlockPTE maps the 2 MiB at pa for the kernel's own use, from the level
// above the last.
//
//go:nosplit
func BlockPTE(pa uintptr) uint64 { return uint64(pa) | PTERuntimeRW | pteLarge }
