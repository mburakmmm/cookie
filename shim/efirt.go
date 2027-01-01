package shim

// UEFI runtime services (M08): variable services for the kernel's
// efivarfs, called in physical mode (SetVirtualAddressMap is never
// called, which UEFI 2.10 §8.4 permits: the firmware then runs with
// VA == PA).
//
// The EFI stub (arch/<arch>/boot/efi.S) records the SystemTable, the
// runtime memory descriptors and a copy of the memory attributes table in
// the handoff block (bootinfo.h). efiInit builds a dedicated root
// whose lower half identity-maps only
//   - the runtime regions: code with the attributes table's permissions
//     (RO -> read/execute, XP -> read/write, never both: wx.go),
//     data read/write never-execute, MMIO as Device memory;
//   - an argument buffer and a stack (frames from the boot allocator);
// and whose upper half is copied from the runtime root before each call
// (the calling code and the shim stay mapped). arch.EFICall switches to
// it with every exception masked. Calls are serialised by efiLock; the
// buffers belong to the call holding it.
//
// Firmware without the memory attributes table, or that gives no permissions
// for a code page in it, does not say which of these pages it writes: on
// x86-64 they are mapped read/write/execute then, in this root alone, which is
// used only during a call. arm64 does not do that: runtime services are
// reported unavailable there.
//
// A fault in the firmware ends the call with EFI_ABORTED on x86-64 (PCs' own
// firmware is not to be relied on), and the services are not called again
// (efiAbort). On arm64 it is fatal.
//
// The boot argument cookie.efi=nomat ignores the table, cookie.efi=nx maps no
// firmware code executable, so that the first call faults; both for tests.

import (
	"fmt"
	"sync"
	"sync/atomic"
	"unsafe"

	"cookie/arch"
)

const (
	efiMagic = 0x314946454b4f4f43 // "COOKEFI1"

	// Handoff block offsets (bootinfo.h).
	efiHoSystab   = 8
	efiHoDescSize = 32
	efiHoRuntime  = 40
	efiHoNDesc    = 48
	efiHoDescs    = 56
	efiHoMAT      = 64
	efiHoMATSize  = 72
	efiHoFB       = 120
	efiHoFBSize   = 128
	efiHoFBGeo    = 136
	efiHoFBFmt    = 144
	efiHoNRAM     = 152
	efiHoRAM      = 16384
	efiRAMMax     = 256

	efiMDType  = 0
	efiMDStart = 8
	efiMDPages = 24
	efiMDAttr  = 32

	efiTypeRTCode = 5
	efiTypeRTData = 6
	efiTypeMMIO   = 11
	efiTypeMMIOPt = 12

	efiAttrRP = 0x2000
	efiAttrXP = 0x4000
	efiAttrRO = 0x20000

	// EFI_RUNTIME_SERVICES (UEFI 2.10 §4.5).
	efiRTGetVariable  = 72
	efiRTGetNextName  = 80
	efiRTSetVariable  = 88
	efiRTQueryVarInfo = 128

	// Argument buffer layout.
	efiBufPages  = 16
	efiStkPages  = 16
	efiBufName   = 0    // CHAR16[EFINameMax]
	efiBufGUID   = 2048 // EFI_GUID
	efiBufAttr   = 2064 // UINT32
	efiBufSize   = 2072 // UINTN
	efiBufAux    = 2080 // UINT64 x3 (QueryVariableInfo)
	efiBufData   = 4096
	EFINameMax   = 1024 // CHAR16 units, NUL included
	EFIDataMax   = efiBufPages*arch.PageSize - efiBufData
	efiStatusErr = 1 << 63
)

// Why the services cannot be called, for the kernel log (EFIProblem).
const (
	efiFine = iota
	efiNoHandoff
	efiNoTable
	efiNoRegions
	efiNoMemory
	efiBadRegion
	efiOutside
	efiFaulted
)

// EFI_STATUS values the kernel interprets (UEFI 2.10 Appendix D).
const (
	EFISuccess          = 0
	EFIInvalidParameter = efiStatusErr | 2
	EFIUnsupported      = efiStatusErr | 3
	EFIBufferTooSmall   = efiStatusErr | 5
	EFIDeviceError      = efiStatusErr | 7
	EFIWriteProtected   = efiStatusErr | 8
	EFIOutOfResources   = efiStatusErr | 9
	EFINotFound         = efiStatusErr | 14
	EFIAborted          = efiStatusErr | 21
	EFISecurityViolate  = efiStatusErr | 26
)

var efi struct {
	ok      bool
	systab  uintptr // PA
	rt      uintptr // RuntimeServices PA
	root    uintptr // identity root PA
	buf     uintptr // PA of the argument buffer (identity mapped)
	stack   uintptr // PA of the stack top (identity mapped)
	regions int
	pages   uint64
	why     int    // efiFine...
	at      uint64 // the region, or the PC of the fault
	addr    uint64 // the address that faulted
	vec     uint64 // and the exception
	open    bool   // code pages without permissions of their own: RWX
	nx      bool
}

// efiMu serialises calls (the firmware is not reentrant, and the
// argument buffer and the stack are shared). Normal goroutine context only.
var efiMu sync.Mutex

//go:nosplit
func efiRead64(pa uintptr) uint64 { return *(*uint64)(unsafe.Pointer(p2v(pa))) }

// efiInit runs at the end of platform init, before any frame is freed (the
// buffer and the stack must be physically contiguous). Failures leave
// runtime services unavailable; booting continues.
//
//go:nosplit
func efiInit() {
	ho := uintptr(bi(biEFIPA))
	if ho == 0 {
		return
	}
	if efiRead64(ho) != efiMagic {
		logs("EFI: bad handoff block, runtime services unavailable")
		efi.why = efiNoHandoff
		return
	}
	efi.systab = uintptr(efiRead64(ho + efiHoSystab))
	efi.rt = uintptr(efiRead64(ho + efiHoRuntime))
	dsz := uintptr(efiRead64(ho + efiHoDescSize))
	nd := int(efiRead64(ho + efiHoNDesc))
	descs := uintptr(efiRead64(ho + efiHoDescs))
	mat := uintptr(efiRead64(ho + efiHoMAT))
	logDec("EFI: runtime regions=", uint64(nd))
	if efiOption("cookie.efi=nomat") {
		mat = 0
	}
	efi.nx = efiOption("cookie.efi=nx")
	if mat == 0 {
		if arch.PTEFirmwareRWX == 0 {
			logs("EFI: no memory attributes table, runtime services unavailable")
			efi.why = efiNoTable
			return
		}
		logs("EFI: no memory attributes table: firmware code is mapped writable")
		efi.open = true
	}
	if dsz < 40 || nd == 0 || efi.rt == 0 {
		logs("EFI: no runtime regions, runtime services unavailable")
		efi.why = efiNoRegions
		return
	}
	matN, matSz := 0, uintptr(0)
	if mat != 0 {
		matN = int(*(*uint32)(unsafe.Pointer(p2v(mat + 4))))
		matSz = uintptr(*(*uint32)(unsafe.Pointer(p2v(mat + 8))))
		logDec("EFI: memory attributes entries=", uint64(matN))
	}

	efi.why = efiNoMemory // until all is mapped
	root := allocFrame()
	if root == 0 {
		logs("EFI: out of memory, runtime services unavailable")
		return
	}
	ptFrames++
	efi.root = root // from here on: mapPage gives this root alone pages that are writable and executable
	for i := 0; i < nd; i++ {
		d := descs + uintptr(i)*dsz
		typ := uint32(efiRead64(d + efiMDType))
		start := uintptr(efiRead64(d + efiMDStart))
		pages := uintptr(efiRead64(d + efiMDPages))
		if start&(arch.PageSize-1) != 0 || pages == 0 || start+pages<<arch.PageShift > userVATop ||
			ramOverlaps(start, start+pages<<arch.PageShift) {
			logHex("EFI: unusable runtime region at ", uint64(start))
			efi.why, efi.at = efiBadRegion, uint64(start)
			return
		}
		for pg := uintptr(0); pg < pages; pg++ {
			pa := start + pg<<arch.PageShift
			var attr uint64
			switch typ {
			case efiTypeMMIO, efiTypeMMIOPt:
				attr = arch.PTELocalDevice
			case efiTypeRTCode:
				attr = efiCodeAttr(mat+16, matN, matSz, pa)
			default:
				attr = arch.PTELocalRW
			}
			if attr == 0 {
				continue // read-protected (RP) page: left unmapped
			}
			if !mapPage(root, pa, pa, attr) {
				logHex("EFI: cannot map runtime page ", uint64(pa))
				efi.at = uint64(pa)
				return
			}
			efi.pages++
		}
		efi.regions++
	}
	// Argument buffer and stack: contiguous frames from the bump allocator.
	first := allocFrame()
	prev := first
	for i := 1; i < efiBufPages+efiStkPages; i++ {
		pa := allocFrame()
		if pa != prev+arch.PageSize {
			logs("EFI: no contiguous buffer, runtime services unavailable")
			return
		}
		prev = pa
	}
	for i := uintptr(0); i < efiBufPages+efiStkPages; i++ {
		pa := first + i<<arch.PageShift
		if !mapPage(root, pa, pa, arch.PTELocalRW) {
			logs("EFI: cannot map the argument buffer")
			return
		}
	}
	efi.buf = first
	efi.stack = first + (efiBufPages+efiStkPages)<<arch.PageShift
	// The services table must be runtime memory (EFICall reads it under
	// the EFI root).
	if !efiMapped(descs, dsz, nd, efi.rt, efiRTQueryVarInfo+8) {
		logs("EFI: RuntimeServices outside runtime memory, unavailable")
		efi.why, efi.at = efiOutside, uint64(efi.rt)
		return
	}
	efi.ok, efi.why = true, efiFine
	logDec("EFI: runtime services identity-mapped, pages=", efi.pages)
}

// efiCodeAttr returns the identity-mapping attributes of a runtime code
// page from the memory attributes table (0: leave unmapped).
//
//go:nosplit
func efiCodeAttr(ents uintptr, n int, sz uintptr, pa uintptr) uint64 {
	if efi.nx {
		return arch.PTELocalRW
	}
	if efi.open {
		return arch.PTEFirmwareRWX
	}
	for i := 0; i < n; i++ {
		e := ents + uintptr(i)*sz
		start := uintptr(efiRead64(e + efiMDStart))
		end := start + uintptr(efiRead64(e+efiMDPages))<<arch.PageShift
		if pa < start || pa >= end {
			continue
		}
		a := efiRead64(e + efiMDAttr)
		switch {
		case a&efiAttrRP != 0:
			return 0
		case a&efiAttrRO != 0 && a&efiAttrXP == 0:
			return arch.PTEFirmwareRX // read/execute
		case a&efiAttrRO != 0:
			return arch.PTELocalRO
		case a&efiAttrXP == 0 && arch.PTEFirmwareRWX != 0:
			return arch.PTEFirmwareRWX // no permissions given
		default:
			return arch.PTELocalRW // XP, or neither (no RWX on arm64)
		}
	}
	return arch.PTELocalRW // not described: data, never executed
}

// efiMapped reports whether [pa, pa+n) lies inside one runtime region.
//
//go:nosplit
func efiMapped(descs, dsz uintptr, nd int, pa, n uintptr) bool {
	for i := 0; i < nd; i++ {
		d := descs + uintptr(i)*dsz
		start := uintptr(efiRead64(d + efiMDStart))
		end := start + uintptr(efiRead64(d+efiMDPages))<<arch.PageShift
		if pa >= start && pa+n <= end {
			return true
		}
	}
	return false
}

// efiCall runs the runtime service at offset off of the services table,
// with efiMu held by the caller. The function pointer is read by
// arch.EFICall under the EFI root (the table is firmware memory, outside
// the direct map).
//
//go:nosplit
func efiCall(off uintptr, a0, a1, a2, a3, a4 uint64) uint64 {
	if !efi.ok || !atomic.CompareAndSwapUint32(&efiBusy, 0, 1) { // ended by a fault while this call waited for efiMu; or the kernel ends (crashSave)
		return EFIUnsupported
	}
	efiShare()
	st := arch.EFICall(uint64(efi.root), uint64(efi.stack), uint64(efi.rt+off), a0, a1, a2, a3, a4)
	atomic.StoreUint32(&efiBusy, 0)
	return st
}

// efiShare gives the EFI root the kernel's half of the runtime root as it is
// now.
//
//go:nosplit
func efiShare() {
	for k := uintptr(256); k < 512; k++ {
		*pteAt(efi.root, k) = *pteAt(rtRoot, k)
	}
	arch.PTEStoreBarrier()
}

// efiInCall reports whether an exception context is inside a runtime
// service call: its SP is on the EFI stack (from the switch to it until
// the switch back).
//
//go:nosplit
func efiInCall(sp uintptr) bool {
	return efi.root != 0 && sp > efi.stack-efiStkPages<<arch.PageShift && sp <= efi.stack
}

// efiOption reports whether the boot arguments have the word w. (They are
// parsed only later.)
//
//go:nosplit
func efiOption(w string) bool {
	pa := uintptr(bi(biCmdlinePA))
	if pa == 0 {
		return false
	}
	start := true
	for p := p2v(pa); *(*byte)(unsafe.Pointer(p)) != 0; p++ {
		if start && hasPrefix(p, uintptr(len(w)), w) {
			if c := *(*byte)(unsafe.Pointer(p + uintptr(len(w)))); c == 0 || c == ' ' {
				return true
			}
		}
		start = *(*byte)(unsafe.Pointer(p)) == ' '
	}
	return false
}

// EFIProblem says why variable services cannot be called ("": they can, or
// the kernel was not started by UEFI firmware).
func EFIProblem() string {
	switch efi.why {
	case efiNoHandoff:
		return "bad handoff block"
	case efiNoTable:
		return "the firmware has no memory attributes table"
	case efiNoRegions:
		return "the firmware has no runtime regions"
	case efiNoMemory:
		return fmt.Sprintf("a runtime page cannot be mapped (%#x)", efi.at)
	case efiBadRegion:
		return fmt.Sprintf("unusable runtime region at %#x", efi.at)
	case efiOutside:
		return fmt.Sprintf("the services' table is outside runtime memory (%#x)", efi.at)
	case efiFaulted:
		return fmt.Sprintf("the firmware faulted (exception %d at %#x, address %#x)", efi.vec, efi.at, efi.addr)
	}
	return ""
}

// EFIBooted reports whether the kernel was started by UEFI firmware.
func EFIBooted() bool { return bi(biEFIPA) != 0 }

// EFIAvailable reports whether UEFI variable services can be called.
func EFIAvailable() bool { return efi.ok }

//go:nosplit
func efiBuf(off uintptr) uintptr { return p2v(efi.buf + off) }

func efiAcquire() { efiMu.Lock() }
func efiRelease() { efiMu.Unlock() }

func efiPutName(name []uint16) bool {
	if len(name) == 0 || len(name) >= EFINameMax {
		return false
	}
	b := (*[EFINameMax]uint16)(unsafe.Pointer(efiBuf(efiBufName)))
	copy(b[:], name)
	b[len(name)] = 0
	return true
}

func efiPutGUID(g *[16]byte) {
	copy((*[16]byte)(unsafe.Pointer(efiBuf(efiBufGUID)))[:], g[:])
}

// EFIGetVariable reads a variable into data. It returns the attributes,
// the variable's size (larger than len(data) with EFIBufferTooSmall) and
// the EFI_STATUS.
func EFIGetVariable(name []uint16, guid *[16]byte, data []byte) (attr uint32, size int, st uint64) {
	if !efi.ok {
		return 0, 0, EFIUnsupported
	}
	if len(data) > EFIDataMax {
		data = data[:EFIDataMax]
	}
	efiAcquire()
	defer efiRelease()
	if !efiPutName(name) {
		return 0, 0, EFIInvalidParameter
	}
	efiPutGUID(guid)
	*(*uint32)(unsafe.Pointer(efiBuf(efiBufAttr))) = 0
	*(*uint64)(unsafe.Pointer(efiBuf(efiBufSize))) = uint64(len(data))
	st = efiCall(efiRTGetVariable, uint64(efi.buf+efiBufName), uint64(efi.buf+efiBufGUID),
		uint64(efi.buf+efiBufAttr), uint64(efi.buf+efiBufSize), uint64(efi.buf+efiBufData))
	n := *(*uint64)(unsafe.Pointer(efiBuf(efiBufSize)))
	attr = *(*uint32)(unsafe.Pointer(efiBuf(efiBufAttr)))
	if n > 1<<30 {
		n = 1 << 30
	}
	if st == EFISuccess {
		if n > uint64(len(data)) {
			return 0, 0, EFIDeviceError // firmware wrote past the buffer it was given
		}
		copy(data, unsafe.Slice((*byte)(unsafe.Pointer(efiBuf(efiBufData))), n))
	}
	return attr, int(n), st
}

// EFISetVariable writes (len(data) > 0) or deletes a variable.
func EFISetVariable(name []uint16, guid *[16]byte, attr uint32, data []byte) uint64 {
	if !efi.ok {
		return EFIUnsupported
	}
	if len(data) > EFIDataMax {
		return EFIOutOfResources
	}
	efiAcquire()
	defer efiRelease()
	if !efiPutName(name) {
		return EFIInvalidParameter
	}
	efiPutGUID(guid)
	copy(unsafe.Slice((*byte)(unsafe.Pointer(efiBuf(efiBufData))), len(data)), data)
	return efiCall(efiRTSetVariable, uint64(efi.buf+efiBufName), uint64(efi.buf+efiBufGUID),
		uint64(attr), uint64(len(data)), uint64(efi.buf+efiBufData))
}

// EFINextVariable steps the firmware's variable enumeration: given the
// previous name and GUID (empty name: start), it returns the next ones, or
// EFINotFound at the end.
func EFINextVariable(prev []uint16, guid *[16]byte) (name []uint16, next [16]byte, st uint64) {
	if !efi.ok {
		return nil, next, EFIUnsupported
	}
	efiAcquire()
	defer efiRelease()
	b := (*[EFINameMax]uint16)(unsafe.Pointer(efiBuf(efiBufName)))
	if len(prev) >= EFINameMax {
		return nil, next, EFIInvalidParameter
	}
	copy(b[:], prev)
	b[len(prev)] = 0
	efiPutGUID(guid)
	*(*uint64)(unsafe.Pointer(efiBuf(efiBufSize))) = EFINameMax * 2
	st = efiCall(efiRTGetNextName, uint64(efi.buf+efiBufSize), uint64(efi.buf+efiBufName),
		uint64(efi.buf+efiBufGUID), 0, 0)
	if st != EFISuccess {
		return nil, next, st
	}
	n := 0
	for n < EFINameMax && b[n] != 0 {
		n++
	}
	if n == EFINameMax {
		return nil, next, EFIDeviceError // not NUL-terminated
	}
	name = append([]uint16(nil), b[:n]...)
	copy(next[:], (*[16]byte)(unsafe.Pointer(efiBuf(efiBufGUID)))[:])
	return name, next, st
}

// EFIQueryVariableInfo reports the variable store's maximum, remaining and
// largest-variable sizes for the given attributes (UEFI >= 2.0).
func EFIQueryVariableInfo(attr uint32) (max, remaining, largest uint64, st uint64) {
	if !efi.ok {
		return 0, 0, 0, EFIUnsupported
	}
	efiAcquire()
	defer efiRelease()
	aux := efi.buf + efiBufAux
	st = efiCall(efiRTQueryVarInfo, uint64(attr), uint64(aux), uint64(aux+8), uint64(aux+16), 0)
	p := (*[3]uint64)(unsafe.Pointer(p2v(aux)))
	return p[0], p[1], p[2], st
}
