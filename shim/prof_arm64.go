package shim

import (
	"cookie/arch"
)

var profINTID uint32

// profStart enables the profiling timer on this CPU.
//
//go:nosplit
func profStart() {
	if !profOn || profINTID == 0 {
		return
	}
	if !gic.EnablePPI(gic.RedistFor(arch.ReadMPIDR()), profINTID, irqPrioTimer, true) {
		fatalMsg("profiler: physical timer PPI could not be enabled", uint64(profINTID))
	}
	arch.PTimerArm(arch.ReadCNTPCT() + profPeriod)
}

// profTick records one sample and re-arms this CPU's timer.
//
//go:nosplit
func profTick() {
	arch.PTimerArm(arch.ReadCNTPCT() + profPeriod)
	ctx := profCtx
	if ctx == 0 {
		profIdle++
		return
	}
	if ctxField(ctx, ctxFlags)&0xc == 0 { // SPSR.M[3:2] = EL0
		profUser++
		return
	}
	profKernel++
	pc := ctxField(ctx, ctxPC)
	h := (pc >> 2) * 0x9e3779b97f4a7c15 >> 50 // 14 bits
	for i := uint64(0); i < 16; i++ {
		s := (h + i) & (profSlots - 1)
		if profPC[s] == pc || profPC[s] == 0 {
			profPC[s] = pc
			profN[s]++
			return
		}
	}
	profLost++
}
