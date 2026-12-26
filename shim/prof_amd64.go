package shim

// The profiler shares the CPU's timer: timerArm sets it to the next sample
// when that comes first.

//go:nosplit
func profStart() {
	if profOn {
		blk(thisCPU).profNext = monoTicks() + profPeriod
	}
}

// profTick records one sample.
//
//go:nosplit
func profTick() {
	blk(thisCPU).profNext = monoTicks() + profPeriod
	ctx := profCtx
	if ctx == 0 {
		profIdle++
		return
	}
	if ctxField(ctx, ctxRing) != 0 {
		profUser++
		return
	}
	profCount(ctxField(ctx, ctxPC), 0)
}
