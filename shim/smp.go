package shim

import (
	"sync/atomic"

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
	id        uint64 // the hardware's name of the CPU: MPIDR affinity, APIC id
	cur       int
	sliceEnd  uint64
	runStart  uint64
	curAcct   bool
	online    bool
	idle      bool
	polling   bool // idle, and watches pollKick
	kicked    bool // was idle, has been woken and has not looked at the run queue yet
	sgis      uint64
	pollTicks uint64 // how long it does so before it sleeps
	entries   uint64 // times this CPU took bigLock at trap entry (membarrier)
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
	cpuUser    [maxCPUs]uint64 // of these: programs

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
	wake := kickIdle()
	lockOwner = 0
	arch.SpinUnlock(&bigLock)
	sendWakes(wake)
}

// kickIdle picks as many idle CPUs as there are runnable threads and wakes
// those that watch for it (an idle CPU re-checks the run queue then). It
// returns the ones, a bit each, that need an interrupt: the caller sends it
// with sendWakes once it has released the lock.
//
//go:nosplit
func kickIdle() (wake uint64) {
	// A CPU on its way takes a thread each; what it leaves is looked at again
	// when it releases the lock.
	n, coming := 0, uint64(0)
	for i := nextIn(tsRunnable, 0); i >= 0; i = nextIn(tsRunnable, i+1) {
		if n == 0 && coming == 0 {
			for j := 0; j < onlineCPUs; j++ {
				if cpuAt(j).kicked {
					coming |= 1 << uint(j&63)
				}
			}
		}
		if t := th(i); t.allowed != 0 { // one of its own CPUs, not just any
			if t.allowed&coming == 0 {
				wake |= kickIdleOf(t.allowed, 1)
			}
			continue
		}
		n++
	}
	for ; coming != 0 && n > 0; coming &= coming - 1 {
		n--
	}
	if n > 0 {
		wake |= kickIdleOf(^uint64(0), n)
	}
	return wake
}

//go:nosplit
func kickIdleOf(cpus uint64, n int) (wake uint64) {
	for i := 0; i < onlineCPUs && n > 0; i++ { // those that need no interrupt first
		if c := cpuAt(i); c.polling && c.idle && i != thisCPU && cpus>>uint(i&63)&1 != 0 {
			atomic.StoreUint32(&pollKick[i&(maxCPUs-1)].v, 1)
			c.idle, c.kicked = false, true
			pollKicks++
			n--
		}
	}
	for i := 0; i < onlineCPUs && n > 0; i++ {
		if i != thisCPU && cpus>>uint(i&63)&1 != 0 && cpuAt(i).online && cpuAt(i).idle {
			wake |= 1 << uint(i&63)
			cpuAt(i).idle, cpuAt(i).kicked = false, true // one kick per idle period
			n--
		}
	}
	return wake
}

//go:nosplit
func sendWakes(wake uint64) {
	for i := 0; wake != 0; i, wake = i+1, wake>>1 {
		if wake&1 != 0 {
			wakeCPU(cpuAt(i))
		}
	}
}

// Polling before sleeping (M13). Under a hypervisor a wake-up interrupt and
// the sleep it ends each leave the guest, for several us, and a system call
// is served by another thread, often on another CPU. So an idle CPU first
// watches a word for a while, which costs the waker one store. How long
// follows what the last idle periods were like, as KVM's halt polling does:
// up to pollMaxUs while they are short, not at all once one is longer.
const (
	pollStartUs = 10
	pollMaxUs   = 200
)

var (
	pollKick [maxCPUs]struct { // a cache line each
		v uint32
		_ [124]byte
	}
	pollKicks, pollHits uint64
)

// pollIdle watches for work for up to the CPU's window, without the lock
// (held on entry and on return), with the timer set for at. It reports whether there may be some.
//
//go:nosplit
func pollIdle(at uint64) bool {
	i := thisCPU & (maxCPUs - 1)
	c := cpuAt(i)
	if c.pollTicks == 0 {
		return false
	}
	atomic.StoreUint32(&pollKick[i].v, 0)
	c.polling, c.idle = true, true
	end := monoTicks() + c.pollTicks
	unlockShim()
	setTimer(at)
	irq := false
	for atomic.LoadUint32(&pollKick[i].v) == 0 && monoTicks() < end {
		if irq = irqWaiting(); irq {
			break
		}
	}
	ackEarly()
	lockShim()
	hit := irq || !c.idle // kicked, perhaps just now
	c.polling, c.idle, c.kicked = false, false, false
	if hit {
		pollHits++
	}
	return hit
}

// pollAdapt sets the CPU's window after it was idle for ticks.
//
//go:nosplit
func pollAdapt(c *cpuState, ticks uint64) {
	limit := nsToTicks(pollMaxUs * 1000)
	switch {
	case ticks <= c.pollTicks:
	case ticks > limit:
		c.pollTicks = 0
	case c.pollTicks == 0:
		c.pollTicks = nsToTicks(pollStartUs * 1000)
	default:
		c.pollTicks = min(2*c.pollTicks, limit)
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
