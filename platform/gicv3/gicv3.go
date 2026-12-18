// Package gicv3 drives an Arm GICv3 distributor and redistributors (affinity
// routing, Group 1 non-secure, system-register CPU interface). Base addresses
// come from the FDT; all functions are nosplit and allocation-free so they
// can run in trap context. Every operation acts on real device registers;
// there are no simulated paths.
package gicv3

import (
	"unsafe"

	"cookie/arch/arm64"
)

const (
	gicdCTLR      = 0x0000
	gicdTYPER     = 0x0004
	gicdIGROUPR   = 0x0080
	gicdISENABLER = 0x0100
	gicdICENABLER = 0x0180
	gicdIPRIORITY = 0x0400
	gicdICFGR     = 0x0C00
	gicdIROUTER   = 0x6000

	ctlrRWP   = 1 << 31
	ctlrARE   = 1 << 4
	ctlrGrp1A = 1 << 1 // NS view: EnableGrp1A; DS=1: EnableGrp1
	ctlrGrp1  = 1 << 0 // NS view: EnableGrp1;  DS=1: EnableGrp0 (unused)

	gicrTYPER    = 0x0008
	gicrWAKER    = 0x0014
	gicrFrame    = 0x20000 // RD_base + SGI_base (no VLPI frames on GICv3)
	sgiBase      = 0x10000
	gicrIGROUPR0 = sgiBase + 0x0080
	gicrISENABLE = sgiBase + 0x0100
	gicrICENABLE = sgiBase + 0x0180
	gicrIPRIO    = sgiBase + 0x0400
	gicrICFGR1   = sgiBase + 0x0C04

	wakerProcessorSleep = 1 << 1
	wakerChildrenAsleep = 1 << 2
	typerLast           = 1 << 4

	spinLimit = 1 << 24
)

// GIC is one distributor plus its redistributor region.
type GIC struct {
	Dist        uintptr
	Redist      uintptr
	RedistSize  uintptr
	MaxSPI      uint32 // highest implemented SPI INTID
	initialised bool
}

//go:nosplit
func r32(a uintptr) uint32 { return *(*uint32)(unsafe.Pointer(a)) }

//go:nosplit
func w32(a uintptr, v uint32) { *(*uint32)(unsafe.Pointer(a)) = v }

//go:nosplit
func r64(a uintptr) uint64 { return *(*uint64)(unsafe.Pointer(a)) }

//go:nosplit
func w64(a uintptr, v uint64) { *(*uint64)(unsafe.Pointer(a)) = v }

//go:nosplit
func (g *GIC) waitRWP() bool {
	for i := 0; i < spinLimit; i++ {
		if r32(g.Dist+gicdCTLR)&ctlrRWP == 0 {
			return true
		}
	}
	return false
}

// InitDistributor enables affinity routing and Group 1. Call once, on the
// boot CPU, before any CPU interface is enabled. All SPIs start disabled.
//
//go:nosplit
func (g *GIC) InitDistributor() bool {
	w32(g.Dist+gicdCTLR, 0)
	if !g.waitRWP() {
		return false
	}
	lines := (r32(g.Dist+gicdTYPER)&0x1f + 1) * 32
	if lines > 1020 {
		lines = 1020
	}
	g.MaxSPI = lines - 1
	for n := uint32(32); n < lines; n += 32 {
		w32(g.Dist+gicdICENABLER+uintptr(n/8), 0xffffffff)
		w32(g.Dist+gicdIGROUPR+uintptr(n/8), 0xffffffff) // Group 1
	}
	if !g.waitRWP() {
		return false
	}
	w32(g.Dist+gicdCTLR, ctlrARE)
	if !g.waitRWP() {
		return false
	}
	w32(g.Dist+gicdCTLR, ctlrARE|ctlrGrp1A|ctlrGrp1)
	g.initialised = g.waitRWP()
	return g.initialised
}

// RedistFor returns the redistributor frame whose GICR_TYPER affinity matches
// mpidr (Aff3.Aff2.Aff1.Aff0), or 0.
//
//go:nosplit
func (g *GIC) RedistFor(mpidr uint64) uintptr {
	aff := (mpidr & 0xffffff) | (mpidr>>32&0xff)<<24
	for off := uintptr(0); off+gicrFrame <= g.RedistSize; off += gicrFrame {
		t := r64(g.Redist + off + gicrTYPER)
		if t>>32 == aff {
			return g.Redist + off
		}
		if t&typerLast != 0 {
			break
		}
	}
	return 0
}

// InitCPU wakes this CPU's redistributor, puts all SGIs/PPIs in Group 1
// (disabled) and enables the system-register CPU interface.
//
//go:nosplit
func (g *GIC) InitCPU(rd uintptr) bool {
	if rd == 0 || !g.initialised {
		return false
	}
	w32(rd+gicrWAKER, r32(rd+gicrWAKER)&^wakerProcessorSleep)
	ok := false
	for i := 0; i < spinLimit; i++ {
		if r32(rd+gicrWAKER)&wakerChildrenAsleep == 0 {
			ok = true
			break
		}
	}
	if !ok {
		return false
	}
	w32(rd+gicrICENABLE, 0xffffffff)
	w32(rd+gicrIGROUPR0, 0xffffffff)
	arm64.WriteICCSRE(arm64.ReadICCSRE() | 1)
	if arm64.ReadICCSRE()&1 == 0 {
		return false // system-register interface disabled by a higher EL
	}
	arm64.GICCPUIfEnable()
	return true
}

// EnablePPI enables a private interrupt (16..31) on the redistributor rd.
// level selects level-sensitive (true) or edge-triggered configuration.
//
//go:nosplit
func (g *GIC) EnablePPI(rd uintptr, intid uint32, prio uint8, level bool) bool {
	if intid < 16 || intid > 31 || rd == 0 {
		return false
	}
	*(*uint8)(unsafe.Pointer(rd + gicrIPRIO + uintptr(intid))) = prio
	shift := (intid - 16) * 2
	cfg := r32(rd+gicrICFGR1) &^ (2 << shift)
	if !level {
		cfg |= 2 << shift
	}
	w32(rd+gicrICFGR1, cfg)
	w32(rd+gicrISENABLE, 1<<intid)
	return true
}

// EnableSPI routes a shared interrupt to the CPU with affinity mpidr and
// enables it.
//
//go:nosplit
func (g *GIC) EnableSPI(intid uint32, prio uint8, level bool, mpidr uint64) bool {
	if intid < 32 || intid > g.MaxSPI {
		return false
	}
	*(*uint8)(unsafe.Pointer(g.Dist + gicdIPRIORITY + uintptr(intid))) = prio
	reg := g.Dist + gicdICFGR + uintptr(intid/16)*4
	shift := (intid % 16) * 2
	cfg := r32(reg) &^ (2 << shift)
	if !level {
		cfg |= 2 << shift
	}
	w32(reg, cfg)
	w64(g.Dist+gicdIROUTER+uintptr(intid)*8, mpidr&0xff00ffffff)
	w32(g.Dist+gicdISENABLER+uintptr(intid/32)*4, 1<<(intid%32))
	return g.waitRWP()
}

// EnableSGI enables a software-generated interrupt (0..15) on rd.
//
//go:nosplit
func (g *GIC) EnableSGI(rd uintptr, intid uint32, prio uint8) bool {
	if intid > 15 || rd == 0 {
		return false
	}
	*(*uint8)(unsafe.Pointer(rd + gicrIPRIO + uintptr(intid))) = prio
	w32(rd+gicrISENABLE, 1<<intid)
	return true
}

// SGIValue encodes ICC_SGI1R_EL1 for one target CPU (by MPIDR affinity).
//
//go:nosplit
func SGIValue(intid uint32, mpidr uint64) uint64 {
	aff0 := mpidr & 0xf // target list covers Aff0 0..15 (RS = 0)
	return (mpidr>>32&0xff)<<48 | (mpidr>>16&0xff)<<32 | uint64(intid&0xf)<<24 |
		(mpidr>>8&0xff)<<16 | 1<<aff0
}
