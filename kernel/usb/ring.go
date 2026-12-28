package usb

import (
	"sync/atomic"
	"unsafe"

	"cookie/arch"
	"cookie/shim"
)

// Transfer request blocks (xHCI 1.2 §4.11, §6.4) and the rings they are in.

const (
	trbNormal, trbSetup, trbData, trbStatus, trbLink = 1, 2, 3, 4, 6

	cmdEnableSlot, cmdDisableSlot, cmdAddress, cmdConfigure, cmdEvaluate = 9, 10, 11, 12, 13
	cmdResetEP, cmdStopEP, cmdSetDequeue                                 = 14, 15, 16

	evTransfer, evCommand, evPort = 32, 33, 34

	trbCycle = 1 << 0
	trbISP   = 1 << 2 // an event when less comes than asked for
	trbChain = 1 << 4
	trbIOC   = 1 << 5
	trbIDT   = 1 << 6 // the data is in the block itself
	trbIn    = 1 << 16
	linkFlip = 1 << 1

	ringLen = shim.PageSize / 16

	ccSuccess, ccTransaction, ccStall, ccShort = 1, 4, 6, 13
)

type trb struct {
	ptr    uint64
	status uint32
	ctrl   uint32
}

func trbAt(va uintptr, i int) *trb { return (*trb)(unsafe.Pointer(va + uintptr(i)*16)) }

// ring is one the driver fills; its last block leads back to the first.
type ring struct {
	pa, va uintptr
	at     int
	cycle  uint32
}

func (r *ring) init() bool {
	r.pa, r.va = shim.DMAAlloc()
	r.cycle = 1
	return r.pa != 0
}

func (r *ring) free() {
	if r.pa != 0 {
		shim.DMAFree(r.pa)
		r.pa = 0
	}
}

// put adds a block and returns its place. The controller may take it at once.
func (r *ring) put(t trb) int {
	i := r.at
	b := trbAt(r.va, i)
	b.ptr, b.status = t.ptr, t.status
	shim.Barrier()
	atomic.StoreUint32(&b.ctrl, t.ctrl&^trbCycle|r.cycle)
	if r.at++; r.at == ringLen-1 {
		l := trbAt(r.va, r.at)
		l.ptr, l.status = uint64(r.pa), 0
		shim.Barrier()
		atomic.StoreUint32(&l.ctrl, trbLink<<10|linkFlip|t.ctrl&trbChain|r.cycle)
		r.at, r.cycle = 0, r.cycle^1
	}
	return i
}

// next is where the controller is to go on, as Set TR Dequeue wants it.
func (r *ring) next() uint64 { return uint64(r.pa) + uint64(r.at)*16 | uint64(r.cycle) }

// after is next for the place that follows the count blocks from first on,
// which have been put: what was put behind them is still to be done.
func (r *ring) after(first, count int) uint64 {
	i, c := (first+count)%(ringLen-1), r.cycle
	if i > r.at { // from the lap before
		c ^= 1
	}
	return uint64(r.pa) + uint64(i)*16 | uint64(c)
}

// index says which block of the ring is at pa.
func (r *ring) index(pa uint64) (int, bool) {
	d := pa - uint64(r.pa)
	return int(d / 16), d < shim.PageSize && d%16 == 0
}

func (h *Host) rd(r uintptr) uint32    { return arch.MMIORead32(r) }
func (h *Host) wr(r uintptr, v uint32) { arch.MMIOWrite32(r, v) }

func (h *Host) wr64(r uintptr, v uint64) {
	h.wr(r, uint32(v))
	h.wr(r+4, uint32(v>>32))
}
