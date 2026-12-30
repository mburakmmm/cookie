package shim

// The last words of a kernel that ends abnormally, kept in the firmware's
// variables until the next start reads them: a PC has no serial port, and
// nothing is left to write to a disk with.
//
// The names are those of Linux's efi-pstore: dump-type0-PART-1-SECONDS-D under
// LINUX_EFI_CRASH_GUID, each with a line "Panic#1 PartN" and up to
// crashPart bytes of text; part 1 is the end. They are read, and must be
// deleted, through efivarfs; there is no pstore file system.
//
// The variables are in flash memory, which some firmware does not survive
// being full: no more than crashParts are written for one end, none if
// crashKept are there already, or if the firmware says that it has little room
// left. The first of several crashes is so the one that is kept.
//
// All of it runs on the final stack, perhaps with the lock held, perhaps after
// an exception in the firmware itself: nosplit, no lock, no allocation. A
// fault on the way ends the writing, not the end of the machine (crashAgain).

import (
	"sync/atomic"
	"unsafe"

	"cookie/arch"
)

const (
	crashRing  = 32 << 10 // of the console's text; a power of two
	crashPart  = 1000
	crashParts = 8
	crashTail  = 2 // of these, the end, when the middle is left out
	crashKept  = 16
	crashRoom  = 16 << 10
	crashAttr  = 7 // non-volatile, boot services, runtime
)

var (
	crashText [crashRing]byte
	crashPos  uint64 // bytes ever written
	crashNow  bool   // the firmware is being called for this
	crashDone bool
	crashGUID = [16]byte{0x79, 0xfc, 0xc8, 0xcf, 0x2e, 0xbe, 0xdc, 0x4d, 0x97, 0xf0, 0x9f, 0x98, 0xbf, 0xe2, 0x98, 0xa0}
	efiBusy   uint32 // a runtime service runs, or the last words are written
)

//go:nosplit
func crashAt(i uint64) *byte {
	return (*byte)(unsafe.Pointer(uintptr(unsafe.Pointer(&crashText)) + uintptr(i&(crashRing-1))))
}

//go:nosplit
func crashPutc(c byte) {
	*crashAt(crashPos) = c
	crashPos++
}

// crashIs reports whether the text at i is s.
//
//go:nosplit
func crashIs(i uint64, s string) bool {
	for j := 0; j < len(s); j++ {
		if *crashAt(i + uint64(j)) != s[j] {
			return false
		}
	}
	return true
}

// crashFrom finds where the last words begin: a little before the line with
// which the Go runtime or the kernel began them, or before mark, where the
// shim did.
//
//go:nosplit
func crashFrom(mark uint64) uint64 {
	low := uint64(0)
	if crashPos > crashRing {
		low = crashPos - crashRing
	}
	from, before := mark, uint64(1024)
	if from < low {
		from = low
	}
	for i := from; i > low; i-- {
		if *crashAt(i - 1) == '\n' && (crashIs(i, "panic: ") || crashIs(i, "fatal error: ") || crashIs(i, "Kernel panic - ")) {
			from, before = i, 512
			break
		}
	}
	if from-low < before {
		return low
	}
	return from - before
}

//go:nosplit
func crashName(n *uintptr, c byte) {
	*(*uint16)(unsafe.Pointer(efiBuf(efiBufName) + *n*2)) = uint16(c)
	*n++
}

//go:nosplit
//go:noinline
func crashNameStr(n *uintptr, s string) {
	for i := 0; i < len(s); i++ {
		crashName(n, s[i])
	}
}

//go:nosplit
//go:noinline
func crashNameDec(n *uintptr, v uint64) {
	var b [16]byte // seconds have 10 digits
	i := len(b)
	for {
		i--
		b[i&15] = byte('0' + v%10)
		v /= 10
		if v == 0 || i == 0 {
			break
		}
	}
	for ; i < len(b); i++ {
		crashName(n, b[i&15])
	}
}

//go:nosplit
func crashPutGUID() {
	for i := uintptr(0); i < 16; i++ {
		*(*byte)(unsafe.Pointer(efiBuf(efiBufGUID + i))) = *(*byte)(unsafe.Pointer(uintptr(unsafe.Pointer(&crashGUID)) + i))
	}
}

//go:nosplit
func crashCall(off uintptr, a0, a1, a2, a3, a4 uint64) uint64 {
	if !efi.ok {
		return EFIAborted
	}
	return arch.EFICall(uint64(efi.root), uint64(efi.stack), uint64(efi.rt+off), a0, a1, a2, a3, a4)
}

// crashFits: the firmware has room, and few of these are there.
//
//go:nosplit
func crashFits() bool {
	aux := efi.buf + efiBufAux
	if crashCall(efiRTQueryVarInfo, crashAttr, uint64(aux), uint64(aux+8), uint64(aux+16), 0) == EFISuccess &&
		*(*uint64)(unsafe.Pointer(efiBuf(efiBufAux + 8))) < crashRoom {
		return false
	}
	*(*uint16)(unsafe.Pointer(efiBuf(efiBufName))) = 0
	have := 0
	for i := 0; i < 4096; i++ {
		*(*uint64)(unsafe.Pointer(efiBuf(efiBufSize))) = EFINameMax * 2
		if crashCall(efiRTGetNextName, uint64(efi.buf+efiBufSize), uint64(efi.buf+efiBufName), uint64(efi.buf+efiBufGUID), 0, 0) != EFISuccess {
			break
		}
		is := true
		const dump = "dump-type"
		for j := 0; j < len(dump); j++ {
			if *(*uint16)(unsafe.Pointer(efiBuf(efiBufName) + uintptr(j)*2)) != uint16(dump[j]) {
				is = false
				break
			}
		}
		if is {
			have++
		}
	}
	return efi.ok && have < crashKept
}

// crashSave writes the last words; mark is where the shim's begin.
//
//go:nosplit
func crashSave(mark uint64) {
	if !efi.ok || crashDone {
		return
	}
	// Another CPU may be in the firmware; it gets out by itself, if it was not
	// this one that ended there.
	for t0 := monoNs(); !atomic.CompareAndSwapUint32(&efiBusy, 0, 1); {
		if monoNs()-t0 > 1e9 {
			return
		}
	}
	from, end := crashFrom(mark), crashPos
	efiShare()
	crashDone, crashNow = true, true
	if crashFits() {
		crashWrite(from, end)
	} else {
		logs("EFI: no room to keep these last words")
	}
	crashNow = false
}

//go:nosplit
//go:noinline
func crashWrite(from, end uint64) {
	parts := (end - from + crashPart - 1) / crashPart
	all := parts
	if parts > crashParts {
		parts = crashParts
	}
	secs := (realtimeBase + monoNs()) / 1000000000
	wrote := uint64(0)
	for i := uint64(0); i < parts; i++ {
		at, n := from+i*crashPart, uintptr(0)
		if all > parts && i >= parts-crashTail {
			at = end - (parts-i)*crashPart
		}
		crashNameStr(&n, "dump-type0-")
		crashNameDec(&n, parts-i)
		crashNameStr(&n, "-1-")
		crashNameDec(&n, secs)
		crashNameStr(&n, "-D")
		crashName(&n, 0)
		crashPutGUID()
		size := crashFill(at, end, byte('0'+parts-i))
		if crashCall(efiRTSetVariable, uint64(efi.buf+efiBufName), uint64(efi.buf+efiBufGUID), crashAttr, uint64(size), uint64(efi.buf+efiBufData)) != EFISuccess {
			break
		}
		wrote++
	}
	puts("[shim] EFI: these last words are kept for the next start, parts=")
	putDec(wrote)
	puts(" of ")
	putDec(all)
	putc('\n')
}

// crashFill puts the part at at into the argument buffer.
//
//go:nosplit
//go:noinline
func crashFill(at, end uint64, part byte) uintptr {
	const head = "Panic#1 Part"
	p := efiBuf(efiBufData)
	for i := 0; i < len(head); i++ {
		*(*byte)(unsafe.Pointer(p)) = head[i]
		p++
	}
	*(*byte)(unsafe.Pointer(p)) = part
	*(*byte)(unsafe.Pointer(p + 1)) = '\n'
	p += 2
	for i := uint64(0); i < crashPart && at+i < end; i++ {
		*(*byte)(unsafe.Pointer(p)) = *crashAt(at + i)
		p++
	}
	return p - efiBuf(efiBufData)
}

// crashAgain is called for a fatal error after the first: if it was the
// firmware's while the last words were written, the end goes on without them.
//
//go:nosplit
func crashAgain() {
	if crashNow {
		crashNow = false
		efi.ok = false
		finalSwitch()
	}
	arch.Halt()
}
