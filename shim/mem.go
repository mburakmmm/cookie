package shim

import (
	"unsafe"

	"cookie/arch/arm64"
)

// ---------------------------------------------------------------------------
// Physical memory: bump region + intrusive free list (GC-independent).
// Every frame handed out is zeroed. Accounting is exact and reported at exit.
// ---------------------------------------------------------------------------

var (
	physOff                             uintptr // VA = physOff + PA (TTBR1 physmap)
	memBase                             uintptr
	memEnd                              uintptr
	bumpNext                            uintptr
	freeHead                            uintptr // PA of first free frame (0 = empty); next PA stored in-frame
	freeCount                           uint64
	framesTotal, framesUsed, framesPeak uint64
	ptFrames                            uint64 // frames used for page tables (subset of framesUsed)
)

//go:nosplit
func p2v(pa uintptr) uintptr { return pa + physOff }

// allocFrame returns the PA of a zeroed 4 KiB frame, or 0 when exhausted.
//
//go:nosplit
func allocFrame() uintptr {
	var pa uintptr
	if freeHead != 0 {
		pa = freeHead
		freeHead = *(*uintptr)(unsafe.Pointer(p2v(pa)))
		freeCount--
	} else if bumpNext+arm64.PageSize <= memEnd {
		pa = bumpNext
		bumpNext += arm64.PageSize
	} else {
		return 0
	}
	arm64.ZeroPage(p2v(pa))
	framesUsed++
	if framesUsed > framesPeak {
		framesPeak = framesUsed
	}
	return pa
}

//go:nosplit
func freeFrame(pa uintptr) {
	if pa < memBase || pa >= memEnd || pa&(arm64.PageSize-1) != 0 {
		fatalMsg("freeFrame: bad PA", uint64(pa))
	}
	*(*uintptr)(unsafe.Pointer(p2v(pa))) = freeHead
	freeHead = pa
	freeCount++
	framesUsed--
}

// ---------------------------------------------------------------------------
// Stage-1 page tables (4 KiB granule, 4 levels, 48-bit VA).
// ---------------------------------------------------------------------------

var ttbr0Root uintptr // PA
var ttbr1Root uintptr // PA

const (
	attrNormalRW = arm64.PTEValid | arm64.PTETable | arm64.PTEAttrIdx1 | arm64.PTESHInner | arm64.PTEAF | arm64.PTEPXN | arm64.PTEUXN
	attrNormalRO = attrNormalRW | arm64.PTEAPRO
	attrDevice   = arm64.PTEValid | arm64.PTETable | arm64.PTEAF | arm64.PTEPXN | arm64.PTEUXN // AttrIdx0
)

//go:nosplit
func pteAt(table uintptr, idx uintptr) *uint64 {
	return (*uint64)(unsafe.Pointer(p2v(table) + (idx&511)*8))
}

// walk returns the level-3 descriptor slot for va under root, creating
// intermediate tables when alloc is set. ok=false if absent (or OOM), or if a
// block descriptor is in the way (block=true).
//
//go:nosplit
func walk(root, va uintptr, alloc bool) (slot *uint64, ok bool, block bool) {
	table := root
	for level := uintptr(0); level < 3; level++ {
		shift := 39 - 9*level
		e := pteAt(table, va>>shift)
		d := *e
		if d&arm64.PTEValid == 0 {
			if !alloc {
				return nil, false, false
			}
			pa := allocFrame()
			if pa == 0 {
				return nil, false, false
			}
			ptFrames++
			*e = uint64(pa) | arm64.PTEValid | arm64.PTETable
			arm64.PTEStoreBarrier()
			d = *e
			if level == 0 && root == ttbr0Root {
				propagateKernelL0((va>>39)&511, d) // upper half shared by every process root
			}
		} else if d&arm64.PTETable == 0 {
			return nil, false, true
		}
		table = uintptr(d & arm64.PTEAddrMask)
	}
	return pteAt(table, va>>12), true, false
}

// mapPage installs a 4 KiB mapping. Fails on OOM or an existing mapping.
//
//go:nosplit
func mapPage(root, va, pa uintptr, attr uint64) bool {
	slot, ok, _ := walk(root, va, true)
	if !ok || *slot&arm64.PTEValid != 0 {
		return false
	}
	*slot = uint64(pa) | attr
	arm64.PTEStoreBarrier()
	return true
}

// unmapPage removes a 4 KiB mapping and returns its PA (0 if none).
//
//go:nosplit
func unmapPage(root, va uintptr) uintptr {
	slot, ok, _ := walk(root, va, false)
	if !ok || *slot&arm64.PTEValid == 0 {
		return 0
	}
	pa := uintptr(*slot & arm64.PTEAddrMask)
	*slot = 0
	arm64.TLBIVA(uint64(va))
	return pa
}

// translate returns the PA backing va (0 if unmapped).
//
//go:nosplit
func translate(root, va uintptr) uintptr {
	slot, ok, _ := walk(root, va, false)
	if !ok || *slot&arm64.PTEValid == 0 {
		return 0
	}
	return uintptr(*slot&arm64.PTEAddrMask) | va&(arm64.PageSize-1)
}

// releaseRange unmaps and frees every present 4 KiB page in [start, end),
// skipping absent upper-level tables so huge sparse reservations are cheap.
// Returns the number of frames freed.
//
//go:nosplit
func releaseRange(start, end uintptr) uint64 {
	var n uint64
	va := start
	for va < end {
		// Find the deepest present table covering va.
		table := ttbr0Root
		skip := uintptr(0)
		var slot *uint64
		for level := uintptr(0); level <= 3; level++ {
			shift := 39 - 9*level
			e := pteAt(table, va>>shift)
			d := *e
			if d&arm64.PTEValid == 0 {
				skip = uintptr(1) << shift
				break
			}
			if level == 3 {
				slot = e
				break
			}
			if d&arm64.PTETable == 0 {
				fatalMsg("releaseRange: block mapping in runtime domain", uint64(va))
			}
			table = uintptr(d & arm64.PTEAddrMask)
		}
		if slot != nil {
			relPA[relN&(relBatch-1)] = uintptr(*slot & arm64.PTEAddrMask)
			relVA[relN&(relBatch-1)] = va
			relN++
			*slot = 0
			if relN == relBatch {
				releaseFlush()
			}
			n++
			va += arm64.PageSize
			continue
		}
		next := (va + skip) &^ (skip - 1)
		if next <= va { // overflow guard
			break
		}
		va = next
	}
	releaseFlush()
	pruneTables(start, end)
	return n
}

// Batched release (M02): descriptors are cleared first, then the TLBs of every
// CPU are invalidated once per batch (per VA for small batches, the whole
// EL1&0 regime for large ones, as Linux's flush_tlb_range threshold), and
// only then are the frames returned to the PMM (break-before-make). One
// broadcast TLBI per page made releasing a 64 MiB range take minutes under
// single-threaded TCG with the other CPUs waiting on bigLock.
const (
	relBatch    = 512
	relPerVAMax = 32
)

var (
	relPA, relVA      [relBatch]uintptr
	relN              int
	tlbiAlls, tlbiVAs uint64
)

//go:nosplit
func releaseFlush() {
	if relN == 0 {
		return
	}
	if relN <= relPerVAMax {
		for i := 0; i < relN; i++ {
			arm64.TLBIVA(uint64(relVA[i&(relBatch-1)]))
		}
		tlbiVAs += uint64(relN)
	} else {
		arm64.TLBIAll()
		tlbiAlls++
	}
	for i := 0; i < relN; i++ {
		freeFrame(relPA[i&(relBatch-1)])
	}
	relN = 0
}

// ---------------------------------------------------------------------------
// VMAs of the runtime domain (sorted, non-overlapping).
// ---------------------------------------------------------------------------

const (
	protRead  = 1
	protWrite = 2
	protExec  = 4

	vmaAnon  = 0
	vmaImage = 1
	vmaStack = 2

	maxVMA = 1024

	// Placement window for non-fixed mmap (top-down below mmapTop).
	// M03 VA split of TTBR0 (48-bit): the runtime domain (kernel ELF, Go
	// heap, its mmaps and stack) owns the upper half, EL1-only and global;
	// Linux processes own the lower half (ADR-0004).
	rtVABase    = 0x0000800000000000
	mmapTop     = 0x0000ff0000000000
	mmapBottom  = 0x0000900000000000
	userVALimit = 0x0001000000000000 // end of the runtime-domain window
	mmapMinAddr = rtVABase           // runtime mmaps never land in the process half
)

type vma struct {
	start, end uintptr
	prot       uint32
	kind       uint32
}

var (
	vmas [maxVMA]vma
	nvma int
)

//go:nosplit
func vmaAt(i int) *vma { return &vmas[i&(maxVMA-1)] }

// findVMA returns the index of the VMA containing va, or -1.
//
//go:nosplit
func findVMA(va uintptr) int {
	lo, hi := 0, nvma
	for lo < hi {
		m := int(uint(lo+hi) >> 1)
		v := vmaAt(m)
		if va < v.start {
			hi = m
		} else if va >= v.end {
			lo = m + 1
		} else {
			return m
		}
	}
	return -1
}

//go:nosplit
func vmaInsertAt(i int, v vma) bool {
	if nvma >= maxVMA {
		return false
	}
	for j := nvma; j > i; j-- {
		*vmaAt(j) = *vmaAt(j - 1)
	}
	*vmaAt(i) = v
	nvma++
	return true
}

//go:nosplit
func vmaDeleteAt(i int) {
	for j := i; j < nvma-1; j++ {
		*vmaAt(j) = *vmaAt(j + 1)
	}
	nvma--
}

// vmaCarve removes [start, end) from the VMA set (splitting as needed) and
// releases backing frames. Returns false if a split would exceed maxVMA
// (nothing is changed in that case).
//
//go:nosplit
func vmaCarve(start, end uintptr) bool {
	// A split of one VMA into two needs one free slot.
	for i := 0; i < nvma; i++ {
		v := vmaAt(i)
		if v.start < start && v.end > end && nvma >= maxVMA {
			return false
		}
	}
	i := 0
	for i < nvma {
		v := vmaAt(i)
		if v.end <= start {
			i++
			continue
		}
		if v.start >= end {
			break
		}
		switch {
		case v.start >= start && v.end <= end: // fully covered
			vmaDeleteAt(i)
			continue
		case v.start < start && v.end > end: // split
			tail := vma{start: end, end: v.end, prot: v.prot, kind: v.kind}
			v.end = start
			vmaInsertAt(i+1, tail)
			i += 2
			continue
		case v.start < start: // trim tail
			v.end = start
		default: // trim head
			v.start = end
		}
		i++
	}
	releaseRange(start, end)
	return true
}

// vmaAdd inserts a VMA over a free range, merging with equal neighbours.
//
//go:nosplit
func vmaAdd(start, end uintptr, prot, kind uint32) bool {
	i := 0
	for i < nvma && vmaAt(i).start < start {
		i++
	}
	if i > 0 {
		p := vmaAt(i - 1)
		if p.end == start && p.prot == prot && p.kind == kind {
			p.end = end
			if i < nvma {
				n := vmaAt(i)
				if n.start == end && n.prot == prot && n.kind == kind {
					p.end = n.end
					vmaDeleteAt(i)
				}
			}
			return true
		}
	}
	if i < nvma {
		n := vmaAt(i)
		if n.start == end && n.prot == prot && n.kind == kind {
			n.start = start
			return true
		}
	}
	return vmaInsertAt(i, vma{start: start, end: end, prot: prot, kind: kind})
}

//go:nosplit
func rangeFree(start, end uintptr) bool {
	if start < mmapMinAddr || end > userVALimit || end <= start {
		return false
	}
	for i := 0; i < nvma; i++ {
		v := vmaAt(i)
		if v.start < end && start < v.end {
			return false
		}
	}
	return true
}

// findFree picks a free range of length n top-down within the mmap window.
//
//go:nosplit
func findFree(n uintptr) uintptr {
	top := uintptr(mmapTop)
	for i := nvma - 1; i >= -1; i-- {
		lowBound := uintptr(mmapBottom)
		if i >= 0 {
			v := vmaAt(i)
			if v.start >= top {
				continue
			}
			if v.end > lowBound {
				lowBound = v.end
			}
		}
		if top >= lowBound && top-lowBound >= n {
			return top - n
		}
		if i >= 0 {
			top = vmaAt(i).start
			if top <= mmapBottom {
				return 0
			}
		}
	}
	return 0
}

//go:nosplit
func attrForProt(prot uint32) uint64 {
	if prot&protWrite != 0 {
		return attrNormalRW
	}
	return attrNormalRO
}

// faultIn makes the page containing va present according to its VMA.
// Returns false if va is not in an accessible VMA, write is not permitted,
// or memory is exhausted (oom=true).
//
//go:nosplit
func faultIn(va uintptr, write bool) (ok bool, oom bool) {
	i := findVMA(va)
	if i < 0 {
		return false, false
	}
	v := vmaAt(i)
	if v.prot&(protRead|protWrite) == 0 || (write && v.prot&protWrite == 0) {
		return false, false
	}
	page := va &^ (arm64.PageSize - 1)
	if translate(ttbr0Root, page) != 0 {
		return true, false // already present (e.g. raced by an earlier touch)
	}
	pa := allocFrame()
	if pa == 0 {
		return false, true
	}
	if !mapPage(ttbr0Root, page, pa, attrForProt(v.prot)) {
		freeFrame(pa)
		return false, true
	}
	faultsServiced++
	return true, false
}

// accessOK validates [va, va+n) for a kernel-side access on behalf of the
// runtime and pre-faults every page so a subsequent direct access cannot trap.
//
//go:nosplit
func accessOK(va, n uintptr, write bool) bool {
	if n == 0 {
		return true
	}
	end := va + n
	if va < rtVABase || end < va || end > userVALimit {
		return false
	}
	for p := va &^ (arm64.PageSize - 1); p < end; p += arm64.PageSize {
		if ok, _ := faultIn(p, write); !ok {
			return false
		}
	}
	return true
}

var faultsServiced uint64

// ---------------------------------------------------------------------------
// Page-table reclamation (M01): after a range is released, translation tables
// in it that became empty are unlinked and freed, deepest level first. Each
// descriptor is cleared before a broadcast TLB invalidation (walk caches on
// every CPU included) and only then is the table frame returned to the PMM.
// ---------------------------------------------------------------------------

var (
	pruneBuf    [32]uintptr
	pruneN      int
	tablesFreed uint64
)

//go:nosplit
func tableEmpty(t uintptr) bool {
	for i := uintptr(0); i < 512; i++ {
		if *pteAt(t, i) != 0 {
			return false
		}
	}
	return true
}

//go:nosplit
func pruneFlush() {
	if pruneN == 0 {
		return
	}
	arm64.TLBIAll()
	for i := 0; i < pruneN; i++ {
		freeFrame(pruneBuf[i&31])
		ptFrames--
		tablesFreed++
	}
	pruneN = 0
}

// pruneLevel frees empty child tables referenced by level-`level` entries
// covering [start, end).
//
//go:nosplit
func pruneLevel(start, end, level uintptr) {
	span := uintptr(1) << (39 - 9*level)
	va := start &^ (span - 1)
	for va < end {
		table := ttbr0Root
		skip := span
		var e *uint64
		for l := uintptr(0); l <= level; l++ {
			shift := 39 - 9*l
			e = pteAt(table, va>>shift)
			d := *e
			if d&arm64.PTEValid == 0 || (l < level && d&arm64.PTETable == 0) {
				e = nil
				skip = uintptr(1) << shift
				break
			}
			table = uintptr(d & arm64.PTEAddrMask)
		}
		if e != nil && *e&arm64.PTETable != 0 {
			child := uintptr(*e & arm64.PTEAddrMask)
			if tableEmpty(child) {
				*e = 0
				arm64.PTEStoreBarrier()
				if pruneN == len(pruneBuf) {
					pruneFlush()
				}
				pruneBuf[pruneN&31] = child
				pruneN++
			}
		}
		next := (va + skip) &^ (skip - 1)
		if next <= va {
			break
		}
		va = next
	}
}

//go:nosplit
func pruneTables(start, end uintptr) {
	for level := uintptr(2); ; level-- {
		pruneLevel(start, end, level)
		pruneFlush() // children must be gone before their parents are tested
		if level == 1 {
			return // L1 tables hang off L0 entries shared with process roots: kept
		}
	}
}
