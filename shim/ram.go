package shim

import (
	"unsafe"

	"cookie/arch"
)

// ---------------------------------------------------------------------------
// The machine's memory in pieces. The boot stub loads the kernel into the
// largest one, [memBase, memEnd), and maps it. A PC has more: what lies below
// 4 GiB beside what lies above, cut up by what the firmware keeps. Under UEFI
// the stub lists all of it (EFI_HO_RAM); ramInit maps the other pieces in the
// physmap and the frame allocator takes them when the first is used up.
// ---------------------------------------------------------------------------

const (
	ramBlock  = 2 << 20
	ramPieces = 32
	ramLow    = 1 << 20 // the first MiB stays the firmware's
)

type ramPiece struct{ base, next, end uintptr } // next: from here on nobody has had it

var (
	ramMore            [ramPieces]ramPiece
	nRAM               int
	spanBase, spanEnd  uintptr // around all pieces: what the frames' tables count from
	ramUnused, ramAway uint64  // bytes in pieces that are too small, and that lie too far away
)

// isRAM: the frame at pa is the allocator's, handed out or not.
//
//go:nosplit
func isRAM(pa uintptr) bool {
	if pa >= memBase && pa < memEnd {
		return true
	}
	for i := 0; i < nRAM; i++ {
		if p := &ramMore[i&(ramPieces-1)]; pa >= p.base && pa < p.end {
			return true
		}
	}
	return false
}

// ramHolds: all of [pa, end) is memory, and so is mapped.
//
//go:nosplit
func ramHolds(pa, end uintptr) bool {
	if pa >= memBase && end <= memEnd {
		return true
	}
	for i := 0; i < nRAM; i++ {
		if p := &ramMore[i&(ramPieces-1)]; pa >= p.base && end <= p.end {
			return true
		}
	}
	return false
}

// ramOverlaps: some of [pa, end) is memory.
//
//go:nosplit
func ramOverlaps(pa, end uintptr) bool {
	if pa < memEnd && end > memBase {
		return true
	}
	for i := 0; i < nRAM; i++ {
		if p := &ramMore[i&(ramPieces-1)]; pa < p.end && end > p.base {
			return true
		}
	}
	return false
}

// bumpRun takes n frames that follow one another and that nobody has had
// yet, 0: there are none.
//
//go:nosplit
func bumpRun(n uintptr) uintptr {
	if n <= (memEnd-bumpNext)>>arch.PageShift {
		pa := bumpNext
		bumpNext += n << arch.PageShift
		return pa
	}
	for i := 0; i < nRAM; i++ {
		if p := &ramMore[i&(ramPieces-1)]; n <= (p.end-p.next)>>arch.PageShift {
			pa := p.next
			p.next += n << arch.PageShift
			return pa
		}
	}
	return 0
}

// ramInit adds the other pieces. Boot only, before anything else is mapped.
//
//go:nosplit
func ramInit() {
	spanBase, spanEnd = memBase, memEnd
	ho := uintptr(bi(biEFIPA))
	if ho == 0 || efiRead64(ho) != efiMagic {
		return
	}
	l := (*ramList)(unsafe.Pointer(p2v(ho + efiHoRAM)))
	n := int(min(efiRead64(ho+efiHoNRAM), efiRAMMax))
	l.sort(n)
	for i := 0; i < n; {
		at := *l.at(i)
		for i++; i < n && l.at(i)[0] <= at[1]; i++ {
			at[1] = max(at[1], l.at(i)[1])
		}
		ramAdd(max(at[0], ramLow), at[1])
	}
	// The stub took the largest range that was free while the firmware still
	// ran. What the firmware then gave back below it belongs to the first
	// piece, and is mapped, but the boot allocator began behind our image.
	if end := uintptr(bi(biImageStart)) &^ (ramBlock - 1); end > memBase && end <= memEnd && nRAM < ramPieces {
		ramMore[nRAM&(ramPieces-1)] = ramPiece{memBase, memBase, end}
		nRAM++
		framesTotal += uint64(end-memBase) >> arch.PageShift
		logDec("memory: MiB before our image=", uint64(end-memBase)>>20)
	}
	if nRAM > 0 {
		logDec("memory: pieces beside the first=", uint64(nRAM))
	}
	if ramUnused != 0 {
		logDec("memory: KiB in pieces too small to use=", ramUnused>>10)
	}
	if ramAway != 0 {
		logDec("memory: MiB too far away to use=", ramAway>>20)
	}
}

// ramList is the stub's list: start and end of each piece.
type ramList [efiRAMMax][2]uintptr

//go:nosplit
func (l *ramList) at(i int) *[2]uintptr { return &l[i&(efiRAMMax-1)] }

// sort sorts the first n by the start.
//
//go:nosplit
func (l *ramList) sort(n int) {
	for i := 1; i < n; i++ {
		for j := i; j > 0 && l.at(j)[0] < l.at(j - 1)[0]; j-- {
			*l.at(j), *l.at(j - 1) = *l.at(j - 1), *l.at(j)
		}
	}
}

// ramAdd takes one piece, if it is not the one we are in: its whole 2 MiB
// blocks, as the physmap has them.
//
//go:nosplit
func ramAdd(lo, hi uintptr) {
	if lo >= hi || lo < memEnd && hi > memBase {
		return
	}
	base, end := (lo+ramBlock-1)&^(ramBlock-1), hi&^(ramBlock-1)
	if base >= end || nRAM == ramPieces {
		ramUnused += uint64(hi - lo)
		return
	}
	// The frames' tables (6 bytes each) span what lies between, too, and are
	// in the first piece: a small one far away is not worth that. What is not
	// in the first piece's 512 GiB other parts of the shim do not expect.
	from, to := min(spanBase, base), max(spanEnd, end)
	if base>>39 != memBase>>39 || (end-1)>>39 != memBase>>39 || (to-from)>>arch.PageShift*6 > (memEnd-bumpNext)/8 {
		ramAway += uint64(hi - lo)
		return
	}
	for pa := base; pa < end; pa += ramBlock {
		if !mapBlock(kRoot, physOff+pa, pa) {
			end = pa
			break
		}
	}
	ramUnused += uint64(hi - lo - (end - base))
	if end == base {
		return
	}
	ramMore[nRAM&(ramPieces-1)] = ramPiece{base, base, end}
	nRAM++
	spanBase, spanEnd = from, to
	framesTotal += uint64(end-base) >> arch.PageShift
}

// mapBlock maps 2 MiB of memory at va.
//
//go:nosplit
func mapBlock(root, va, pa uintptr) bool {
	table := root
	for shift := uintptr(39); shift > 21; shift -= 9 {
		e := pteAt(table, va>>shift)
		if *e&arch.PTEValid == 0 {
			t := allocFrame()
			if t == 0 {
				return false
			}
			ptFrames++
			*e = arch.TablePTE(t)
			arch.PTEStoreBarrier()
		} else if arch.PTEBlock(*e) {
			return false
		}
		table = uintptr(*e & arch.PTEAddrMask)
	}
	e := pteAt(table, va>>21)
	if *e != 0 {
		return false
	}
	*e = arch.BlockPTE(pa)
	arch.PTEStoreBarrier()
	return true
}
