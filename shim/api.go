package shim

import (
	"unsafe"

	"cookie/arch/arm64"
)

// Stats is a snapshot of shim counters for the kernel's normal Go code.
type Stats struct {
	Syscalls, ContextSwitches, Clones, Faults uint64
	FramesTotal, FramesUsed, FramesPeak       uint64
	LiveThreads, PeakThreads                  int
	SignalsSent, SignalsDelivered, Sigreturns uint64
	FaultSignals, SigRestarts, SigEINTR       uint64
	LockAcquires, LockContended, LockSpins    uint64
	LockWaitNs                                uint64
	HWCAP                                     uint64
	CNTFreq                                   uint64
	IRQs, TimerIRQs, Preemptions              uint64
	PTFrames, TablesFreed                     uint64
	CPUs                                      int
	CPUBusyNs                                 [maxCPUs]uint64 // settled only at trap boundaries: coarse, diagnostics only
}

// Snapshot returns a consistent copy of the shim counters. It runs in normal
// goroutine context (EL1t): with IRQs masked on this CPU it takes bigLock, so
// no trap handler on any CPU updates the counters while they are copied. The
// destination is written before the lock is taken so that copying cannot
// demand-fault (a fault while holding bigLock would deadlock this CPU).
func Snapshot() Stats {
	var s Stats
	b := (*[unsafe.Sizeof(s)]byte)(unsafe.Pointer(&s))
	for i := range b {
		b[i] = 0
	}
	daif := arm64.IRQSave()
	arm64.SpinLock(&bigLock)
	for i := range s.CPUBusyNs {
		s.CPUBusyNs[i] = ticksToNs(cpuBusy[i&(maxCPUs-1)])
	}
	s.Syscalls, s.ContextSwitches, s.Clones, s.Faults = totalSyscalls, ctxSwitches, clones, faultsServiced
	s.FramesTotal, s.FramesUsed, s.FramesPeak = framesTotal, framesUsed, framesPeak
	s.LiveThreads, s.PeakThreads = liveThreads, maxLive
	s.SignalsSent, s.SignalsDelivered, s.Sigreturns = signalsSent, signalsDeliv, sigreturns
	s.FaultSignals, s.SigRestarts, s.SigEINTR = faultSignals, sigRestarts, sigEINTR
	s.LockAcquires, s.LockContended, s.LockSpins, s.LockWaitNs = lockAcquires, lockContended, lockSpins, ticksToNs(lockWaitTicks)
	s.HWCAP, s.CNTFreq = hwcap, cntFreq
	s.IRQs, s.TimerIRQs, s.Preemptions = irqsTaken, timerIRQs, preemptions
	s.PTFrames, s.TablesFreed, s.CPUs = ptFrames, tablesFreed, onlineCPUs
	arm64.SpinUnlock(&bigLock)
	arm64.IRQRestore(daif)
	return s
}
