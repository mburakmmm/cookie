package shim

import (
	"unsafe"

	"cookie/arch/arm64"
	"cookie/platform/fdt"
	"cookie/platform/gicv3"
	"cookie/platform/qemuvirt"
)

// ---------------------------------------------------------------------------
// SMP (M01). Every CPU runs runtime-domain threads (Go Ms) in parallel; shim
// code runs under one big spinlock (bigLock) taken at trap entry and released
// at trap exit, so shim state is never accessed concurrently. The per-CPU
// scheduler variables (cur, sliceEnd, runStart, curAcct) are swapped in from
// cpus[] when the lock is taken and written back when it is released, which
// keeps the single-CPU code paths unchanged and correct.
//
// Idle CPUs release the lock around WFI; a CPU that makes threads runnable
// wakes idle CPUs with SGI 0 when it releases the lock. TLB maintenance uses
// inner-shareable broadcast operations (TLBI ...IS + DSB ISH), so page-table
// changes are visible to every CPU before the lock is released.
//
// The fatal nested-exception path has a per-CPU emergency stack and context
// slot (M02) and does not take bigLock (the faulting CPU may already hold it).
// ---------------------------------------------------------------------------

const (
	maxCPUs      = 8
	sgiWake      = 0
	irqPrioSGI   = 0x90
	trapStackVA  = trapStackBase // CPU n's stack: trapStackBase + n*cpuStackSpan
	cpuStackSpan = (trapStackPages + 1) * arm64.PageSize
)

type cpuState struct {
	mpidr    uint64
	rd       uintptr
	cur      int
	sliceEnd uint64
	runStart uint64
	curAcct  bool
	online   bool
	idle     bool
	sgis     uint64
	entries  uint64 // times this CPU took bigLock at trap entry (membarrier)
}

// cpuStart is the block secondary_entry (boot.S) reads with the MMU off.
type cpuStart struct {
	ttbr0, ttbr1, tcr, mair, sctlr, sp, entry, cpu uint64
}

var (
	bigLock    uint32
	thisCPU    int // CPU holding bigLock
	cpus       [maxCPUs]cpuState
	onlineCPUs int
	cpuStarts  [maxCPUs]cpuStart
	arrived    [maxCPUs]uint32 // written by a secondary once on its VA stack
	schedReady uint32          // set when thread 0 exists; secondaries wait for it
	curAcct    bool
	cpuBusy    [maxCPUs]uint64 // CNTVCT ticks each CPU spent running threads

	// bigLock contention (M02 measurement)
	lockAcquires, lockContended, lockSpins, lockWaitTicks uint64
)

// Implemented in entry_arm64.s.
func secondaryEntry()
func secondaryEntryPC() uintptr

//go:nosplit
func cpuAt(i int) *cpuState { return &cpus[i&(maxCPUs-1)] }

//go:nosplit
func cpuIndex() int {
	m := arm64.ReadMPIDR() & 0xff00ffffff
	for i := 0; i < onlineCPUs; i++ {
		if cpuAt(i).mpidr == m {
			return i
		}
	}
	return 0 // only reachable on the boot CPU before onlineCPUs is set
}

//go:nosplit
func lockShim() {
	t0 := arm64.ReadCNTVCT()
	spins := arm64.SpinLock(&bigLock)
	lockAcquires++
	if spins != 0 {
		lockContended++
		lockSpins += spins
		lockWaitTicks += arm64.ReadCNTVCT() - t0
	}
	thisCPU = cpuIndex()
	lockOwner = int32(thisCPU) + 1
	c := cpuAt(thisCPU)
	c.entries++
	cur, sliceEnd, runStart, curAcct = c.cur, c.sliceEnd, c.runStart, c.curAcct
}

//go:nosplit
func unlockShim() {
	c := cpuAt(thisCPU)
	c.cur, c.sliceEnd, c.runStart, c.curAcct = cur, sliceEnd, runStart, curAcct
	kickIdle()
	lockOwner = 0
	arm64.SpinUnlock(&bigLock)
}

// kickIdle sends a wake-up SGI to as many idle CPUs as there are runnable
// threads (an idle CPU re-checks the run queue after WFI).
//
//go:nosplit
func kickIdle() {
	n := 0
	for i := 0; i < slotHi; i++ {
		if t := th(i); t.state == tsRunnable {
			if t.allowed != 0 { // one of its own CPUs, not just any
				kickIdleOf(t.allowed, 1)
				continue
			}
			n++
		}
	}
	kickIdleOf(^uint64(0), n)
}

//go:nosplit
func kickIdleOf(cpus uint64, n int) {
	for i := 0; i < onlineCPUs && n > 0; i++ {
		if i != thisCPU && cpus>>uint(i&63)&1 != 0 && cpuAt(i).online && cpuAt(i).idle {
			arm64.SendSGI1R(gicv3.SGIValue(sgiWake, cpuAt(i).mpidr))
			cpuAt(i).sgis++
			cpuAt(i).idle = false // one kick per idle period
			n--
		}
	}
}

// mapTrapStack maps CPU n's trap stack (guard page below) and returns its top.
//
//go:nosplit
func mapTrapStack(n int) (uintptr, bool) {
	base := trapStackVA + uintptr(n)*cpuStackSpan
	for i := uintptr(1); i <= trapStackPages; i++ {
		pa := allocFrame()
		if pa == 0 || !mapPage(ttbr1Root, base+i*arm64.PageSize, pa, attrNormalRW) {
			return 0, false
		}
	}
	return base + cpuStackSpan, true
}

// smpInit records the boot CPU and starts every other CPU in the FDT with
// PSCI CPU_ON. Runs before the identity map is removed; returns when every
// started secondary has reached the shim on its own stack.
//
//go:nosplit
func smpInit() uintptr {
	*cpuAt(0) = cpuState{mpidr: bootMPIDR & 0xff00ffffff, rd: bootRD, online: true}
	onlineCPUs = 1
	n := fdtCPUs
	if n > maxCPUs {
		logDec("FDT lists more CPUs than supported, using ", maxCPUs)
		n = maxCPUs
	}
	for i := 0; i < n; i++ {
		mpidr, ok := cpuMPIDR(i)
		if !ok || mpidr == cpuAt(0).mpidr {
			continue
		}
		if rc := startCPU(onlineCPUs, mpidr); rc != 0 {
			return rc
		}
	}
	logDec("CPUs online=", uint64(onlineCPUs))
	return 0
}

// cpuMPIDR returns the affinity (reg) of the i-th /cpus cpu node if it uses
// the PSCI enable-method.
//
//go:nosplit
func cpuMPIDR(i int) (uint64, bool) {
	blob, ok := fdt.Open(physOff+uintptr(bi(biDTBPA)), fdtLimit())
	if !ok {
		return 0, false
	}
	node, ok := blob.NthDeviceType("/cpus", "cpu", i)
	if !ok {
		return 0, false
	}
	p, ok := blob.Prop(node, "reg")
	if !ok {
		return 0, false
	}
	var mpidr uint64
	if p.Len >= 8 {
		mpidr = fdt.BE64(p.Ptr)
	} else if c, ok := fdt.Cell(p, 0); ok {
		mpidr = uint64(c)
	}
	if em, ok := blob.Prop(node, "enable-method"); ok && !fdt.PropStringEq(em, "psci") {
		logHex("CPU without PSCI enable-method skipped, MPIDR=", mpidr)
		return 0, false
	}
	return mpidr & 0xff00ffffff, true
}

// startCPU powers on one secondary as CPU index idx and waits for it.
// A PSCI refusal leaves the CPU offline (reported); a CPU that accepts but
// never arrives is a fatal boot error.
//
//go:nosplit
func startCPU(idx int, mpidr uint64) uintptr {
	top, ok := mapTrapStack(idx)
	if !ok {
		return 30
	}
	*cpuAt(idx) = cpuState{mpidr: mpidr, cur: -1}
	s := &cpuStarts[(idx)&(maxCPUs-1)]
	s.tcr, s.mair, s.sctlr, s.ttbr1 = arm64.ReadMMUConfig()
	s.ttbr0 = arm64.ReadTTBR0()
	s.sp, s.entry, s.cpu = uint64(top), uint64(secondaryEntryPC()), uint64(idx)
	blk := uintptr(unsafe.Pointer(s))
	arm64.DCCleanRange(uint64(blk), uint64(unsafe.Sizeof(*s)))
	pa := translate(ttbr0Root, blk)
	if pa == 0 {
		return 31
	}
	onlineCPUs = idx + 1 // before it runs, so its cpuIndex() resolves
	if rc := qemuvirt.PSCICPUOn(psciSMC, mpidr, bi(biSecondaryPA), uint64(pa)); rc != 0 {
		logHex("PSCI CPU_ON refused, MPIDR=", mpidr)
		logHex("  PSCI status=", rc)
		onlineCPUs = idx
		return 0
	}
	for spin := 0; spin < 1<<26; spin++ {
		if *(*uint32)(unsafe.Pointer(&arrived[idx&(maxCPUs-1)])) != 0 {
			return 0
		}
	}
	logHex("FATAL: secondary CPU did not reach the shim, MPIDR=", mpidr)
	return 32
}

// secondaryMain runs on a secondary CPU's trap stack with the MMU on
// (called from secondaryEntry). It brings up the CPU's GIC redistributor and
// timer, then waits for runnable threads; it returns with TPIDR_EL1 naming
// the thread restoreCtx resumes.
//
//go:nosplit
func secondaryMain(cpu uintptr) {
	c := cpuAt(int(cpu))
	*(*uint32)(unsafe.Pointer(&arrived[cpu&(maxCPUs-1)])) = 1
	arm64.DSBSY()
	for *(*uint32)(unsafe.Pointer(&schedReady)) == 0 {
	}
	lockShim()
	c.rd = gic.RedistFor(c.mpidr)
	if !gic.InitCPU(c.rd) || !gic.EnablePPI(c.rd, timerINTID, irqPrioTimer, true) ||
		!gic.EnableSGI(c.rd, sgiWake, irqPrioSGI) {
		fatalMsg("secondary CPU GIC initialisation failed, CPU", uint64(cpu))
	}
	arm64.TimerDisarm()
	profStart(c.rd)
	c.online = true
	cur = -1
	curAcct = false
	schedule()
	resumeNext()
	userInit(false)
	armTimer()
	unlockShim()
}
