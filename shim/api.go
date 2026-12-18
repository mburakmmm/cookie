package shim

// Stats is a snapshot of shim counters for the kernel's normal Go code.
type Stats struct {
	Syscalls, ContextSwitches, Clones, Faults uint64
	FramesTotal, FramesUsed, FramesPeak       uint64
	LiveThreads, PeakThreads                  int
	SignalsRequested                          uint64
	HWCAP                                     uint64
	CNTFreq                                   uint64
	IRQs, TimerIRQs, Preemptions              uint64
	PTFrames, TablesFreed                     uint64
	CPUs                                      int
	CPUBusyNs                                 [maxCPUs]uint64 // settled only at trap boundaries: coarse, diagnostics only
}

// Snapshot reads the shim counters. It runs in normal goroutine context; the
// values are only written in trap context on the single online CPU.
func Snapshot() Stats {
	var busy [maxCPUs]uint64
	for i := range busy {
		busy[i] = ticksToNs(cpuBusy[i])
	}
	return Stats{
		CPUBusyNs: busy,
		Syscalls:  totalSyscalls, ContextSwitches: ctxSwitches, Clones: clones, Faults: faultsServiced,
		FramesTotal: framesTotal, FramesUsed: framesUsed, FramesPeak: framesPeak,
		LiveThreads: liveThreads, PeakThreads: maxLive,
		SignalsRequested: signalsRequested, HWCAP: hwcap, CNTFreq: cntFreq,
		IRQs: irqsTaken, TimerIRQs: timerIRQs, Preemptions: preemptions,
		PTFrames: ptFrames, TablesFreed: tablesFreed, CPUs: onlineCPUs,
	}
}
