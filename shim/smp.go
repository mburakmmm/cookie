package shim

import (
	"cookie/arch"
)

// ---------------------------------------------------------------------------
// SMP (M01). Every CPU runs runtime-domain threads (Go Ms) in parallel; shim
// code runs under one big spinlock (bigLock) taken at trap entry and released
// at trap exit, so shim state is never accessed concurrently. The per-CPU
// scheduler variables (cur, sliceEnd, runStart, curAcct) are swapped in from
// cpus[] when the lock is taken and written back when it is released, which
// keeps the single-CPU code paths unchanged and correct.
//
// Idle CPUs release the lock while they wait for an interrupt; a CPU that
// makes threads runnable wakes idle CPUs with an inter-processor interrupt
// when it releases the lock. Page-table changes are visible to every CPU
// before the lock is released: arm64 broadcasts TLB maintenance in hardware,
// amd64 asks the other CPUs (mmu_<arch>.go).
//
// The fatal nested-exception path has a per-CPU emergency stack and context
// slot (M02) and does not take bigLock (the faulting CPU may already hold it).
// ---------------------------------------------------------------------------

const (
	maxCPUs      = 8
	trapStackVA  = trapStackBase // CPU n's stack: trapStackBase + n*cpuStackSpan
	cpuStackSpan = (trapStackPages + 1) * arch.PageSize
)

type cpuState struct {
	id       uint64 // the hardware's name of the CPU: MPIDR affinity, APIC id
	cur      int
	sliceEnd uint64
	runStart uint64
	curAcct  bool
	online   bool
	idle     bool
	sgis     uint64
	entries  uint64 // times this CPU took bigLock at trap entry (membarrier)
}

var (
	bigLock    uint32
	thisCPU    int // CPU holding bigLock
	cpus       [maxCPUs]cpuState
	onlineCPUs int
	arrived    [maxCPUs]uint32 // written by a secondary once on its VA stack
	schedReady uint32          // set when thread 0 exists; secondaries wait for it
	curAcct    bool
	cpuBusy    [maxCPUs]uint64 // counter ticks each CPU spent running threads

	// bigLock contention (M02 measurement)
	lockAcquires, lockContended, lockSpins, lockWaitTicks uint64
)

// Implemented in entry_<arch>.s.
func secondaryEntry()
func secondaryEntryPC() uintptr

//go:nosplit
func cpuAt(i int) *cpuState { return &cpus[i&(maxCPUs-1)] }

//go:nosplit
func lockShim() {
	t0 := arch.Counter()
	spins := spinLock()
	lockAcquires++
	if spins != 0 {
		lockContended++
		lockSpins += spins
		lockWaitTicks += arch.Counter() - t0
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
	arch.SpinUnlock(&bigLock)
}

// kickIdle interrupts as many idle CPUs as there are runnable
// threads (an idle CPU re-checks the run queue then).
//
//go:nosplit
func kickIdle() {
	n := 0
	for i := nextIn(tsRunnable, 0); i >= 0; i = nextIn(tsRunnable, i+1) {
		if t := th(i); t.allowed != 0 { // one of its own CPUs, not just any
			kickIdleOf(t.allowed, 1)
			continue
		}
		n++
	}
	if n > 0 {
		kickIdleOf(^uint64(0), n)
	}
}

//go:nosplit
func kickIdleOf(cpus uint64, n int) {
	for i := 0; i < onlineCPUs && n > 0; i++ {
		if i != thisCPU && cpus>>uint(i&63)&1 != 0 && cpuAt(i).online && cpuAt(i).idle {
			wakeCPU(cpuAt(i))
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
		if pa == 0 || !mapPage(kRoot, base+i*arch.PageSize, pa, arch.PTERuntimeRW) {
			return 0, false
		}
	}
	return base + cpuStackSpan, true
}
