// Package apic drives the x86 interrupt controllers: the local APIC of each
// CPU (as x2APIC where the CPU has it, through its registers in memory
// otherwise), its timer, inter-processor interrupts, and the I/O APIC. All
// functions are nosplit and allocation-free (trap-context safe).
package apic

import "cookie/arch"

const (
	regID      = 0x020
	regEOI     = 0x0b0
	regSpur    = 0x0f0
	regICR     = 0x300
	regICRHi   = 0x310
	regLVTTimr = 0x320
	regLVTPC   = 0x340
	regLVT0    = 0x350
	regLVT1    = 0x360
	regLVTErr  = 0x370
	regInit    = 0x380
	regCount   = 0x390
	regDivide  = 0x3e0
	regTPR     = 0x080

	lvtMasked   = 1 << 16
	lvtDeadline = 2 << 17
	spurEnable  = 1 << 8
	baseEnable  = 1 << 11
	baseX2      = 1 << 10

	icrInit    = 5 << 8
	icrStartup = 6 << 8
	icrAssert  = 1 << 14
	icrPending = 1 << 12
)

// Local is the local APIC of whatever CPU uses it.
type Local struct {
	X2       bool
	Deadline bool    // the timer takes a time stamp counter value
	Base     uintptr // mapped registers, without X2
}

//go:nosplit
func (l *Local) read(r uint32) uint32 {
	if l.X2 {
		return uint32(arch.ReadMSR(arch.MSRX2APIC + r>>4))
	}
	return arch.MMIORead32(l.Base + uintptr(r))
}

//go:nosplit
func (l *Local) write(r, v uint32) {
	if l.X2 {
		arch.WriteMSR(arch.MSRX2APIC+r>>4, uint64(v))
		return
	}
	arch.MMIOWrite32(l.Base+uintptr(r), v)
}

// Init turns this CPU's local APIC on with everything masked.
//
//go:nosplit
func (l *Local) Init(spurious uint8) {
	b := arch.ReadMSR(arch.MSRAPICBase)
	if l.X2 {
		if b&(baseEnable|baseX2) == baseX2 { // cannot be: off first
			arch.WriteMSR(arch.MSRAPICBase, b&^(baseEnable|baseX2))
		}
		arch.WriteMSR(arch.MSRAPICBase, b|baseEnable)
		arch.WriteMSR(arch.MSRAPICBase, b|baseEnable|baseX2)
	} else {
		arch.WriteMSR(arch.MSRAPICBase, b|baseEnable)
	}
	l.write(regSpur, spurEnable|uint32(spurious))
	l.write(regTPR, 0)
	l.write(regLVT0, lvtMasked)
	l.write(regLVT1, lvtMasked)
	l.write(regLVTErr, lvtMasked)
	l.write(regLVTPC, lvtMasked)
	l.write(regLVTTimr, lvtMasked)
	l.write(regDivide, 3) // by 16
}

//go:nosplit
func (l *Local) ID() uint32 {
	if l.X2 {
		return l.read(regID)
	}
	return l.read(regID) >> 24
}

//go:nosplit
func (l *Local) EOI() { l.write(regEOI, 0) }

//go:nosplit
func (l *Local) icr(id, lo uint32) {
	if l.X2 {
		arch.Barrier() // the write does not wait for earlier stores
		arch.WriteMSR(arch.MSRX2APIC+regICR>>4, uint64(id)<<32|uint64(lo))
		return
	}
	for l.read(regICR)&icrPending != 0 {
	}
	l.write(regICRHi, id<<24)
	l.write(regICR, lo)
	for l.read(regICR)&icrPending != 0 {
	}
}

// Send interrupts the CPU with APIC id id.
//
//go:nosplit
func (l *Local) Send(id uint32, vector uint8) { l.icr(id, icrAssert|uint32(vector)) }

// SendInit and SendStartup start a CPU: the second at page<<12, in real mode.
//
//go:nosplit
func (l *Local) SendInit(id uint32) { l.icr(id, icrInit|icrAssert) }

//go:nosplit
func (l *Local) SendStartup(id uint32, page uint8) { l.icr(id, icrStartup|icrAssert|uint32(page)) }

// TimerInit selects how the timer works on this CPU, with its interrupt.
//
//go:nosplit
func (l *Local) TimerInit(vector uint8) {
	v := uint32(vector)
	if l.Deadline {
		v |= lvtDeadline
	}
	l.write(regLVTTimr, v)
	arch.Barrier() // (SDM: before the first write of the deadline register)
}

// SetDeadline and SetCount arm the one-shot timer, for a time stamp counter
// value or for a number of ticks; 0 disarms it.
//
//go:nosplit
func (l *Local) SetDeadline(tsc uint64) { arch.WriteMSR(arch.MSRTSCDeadline, tsc) }

//go:nosplit
func (l *Local) SetCount(n uint32) { l.write(regInit, n) }

//go:nosplit
func (l *Local) Count() uint32 { return l.read(regCount) }

// IO is an I/O APIC at mapped registers.
type IO struct {
	Base  uintptr
	First uint32 // number of its first interrupt
	N     uint32
}

//go:nosplit
func (a *IO) rd(r uint32) uint32 {
	arch.MMIOWrite32(a.Base, r)
	return arch.MMIORead32(a.Base + 0x10)
}

//go:nosplit
func (a *IO) wr(r, v uint32) {
	arch.MMIOWrite32(a.Base, r)
	arch.MMIOWrite32(a.Base+0x10, v)
}

// Init masks every interrupt.
//
//go:nosplit
func (a *IO) Init() {
	a.N = a.rd(1)>>16&0xff + 1
	for i := uint32(0); i < a.N; i++ {
		a.wr(0x10+2*i, lvtMasked)
		a.wr(0x11+2*i, 0)
	}
}

// Route sends interrupt gsi to a vector of the CPU with APIC id cpu (below
// 256: there is no interrupt remapping).
//
//go:nosplit
func (a *IO) Route(gsi uint32, vector uint8, level, low bool, cpu uint32) bool {
	i := gsi - a.First
	if gsi < a.First || i >= a.N || cpu > 255 {
		return false
	}
	v := uint32(vector)
	if level {
		v |= 1 << 15
	}
	if low {
		v |= 1 << 13
	}
	a.wr(0x11+2*i, cpu<<24)
	a.wr(0x10+2*i, v)
	return true
}

// Mask holds interrupt gsi back, which Route has routed; Unmask lets it
// through again.
//
//go:nosplit
func (a *IO) Mask(gsi uint32) {
	r := 0x10 + 2*(gsi-a.First)
	a.wr(r, a.rd(r)|lvtMasked)
}

//go:nosplit
func (a *IO) Unmask(gsi uint32) {
	r := 0x10 + 2*(gsi-a.First)
	a.wr(r, a.rd(r)&^lvtMasked)
}
