package shim

import (
	"unsafe"

	"cookie/arch"
)

var trapsTaken, inFatal uint64

// trapDispatch is called by commonEntry on the trap stack with interrupts
// masked. It must stay nosplit, allocation-free and must not call into the Go
// runtime (enforced by cmd/shimcheck on the final ELF).
//
//go:nosplit
func trapDispatch(kind, ctx uintptr) {
	if kind >= kindNested && kind < kindUserSync || kind == kindBad {
		// Nested fault inside the shim (this CPU may hold bigLock), or an
		// AArch32 EL0 exception that cannot exist: fatal without the lock.
		if kind == kindBad {
			fatalCtx("AArch32 exception from EL0 (AArch32 is never entered)", ctx)
		}
		fatalCtx("nested exception inside the shim (SPx vector)", ctx)
	}
	if lockOwner == int32(cpuIndex())+1 {
		// An exception while this CPU holds bigLock (inside a shim API run
		// by a runtime thread). A demand fault of the runtime domain (a
		// goroutine stack page touched for the first time) is serviced
		// here without taking the lock again: the faulting code already
		// holds it. Anything else would wait for the lock forever: fatal.
		if kind == kindSync && lockedDemandFault(ctx) {
			return
		}
		fatalCtx("exception while this CPU holds the shim lock", ctx)
	}
	if kind == kindIRQ || kind == kindUserIRQ {
		ackEarly()
	}
	lockShim()
	trapsTaken++
	switch kind {
	case kindFIQ:
		fatalCtx("FIQ (unexpected)", ctx)
	case kindSError:
		fatalCtx("SError from runtime domain", ctx)
	}
	if ctx != curCtx() {
		fatalCtx("trap context does not match current thread (TPIDR_EL1 corrupt)", ctx)
	}
	switch kind {
	case kindIRQ, kindUserIRQ:
		profCtx = ctx
		handleIRQ()
		profCtx = 0
	case kindSync:
		handleSync(ctx)
	case kindUserSync:
		userTrap(ctx, false)
	case kindUserOther:
		userTrap(ctx, true)
	}
	if wakePending {
		wakePending = false
		wakeWaiters()
	}
	resumeNext()
	at := nextEvent()
	unlockShim()
	setTimer(at)
}

// resumeNext settles which thread this CPU resumes: the scheduler runs if
// the current one stopped running; a kicked user task goes to the kernel
// first; runtime threads get their pending signals.
//
//go:nosplit
func resumeNext() {
	for {
		if th(cur).state != tsRunning {
			schedule() // the handler blocked, yielded, exited or preempted this thread
		}
		if t := th(cur); t.user && t.kick {
			t.kick = false
			upcall(t, UpInterrupt)
			continue
		}
		break
	}
	stepMode(th(cur))
	deliverPending() // signals become visible on return to the runtime domain
}

// ---------------------------------------------------------------------------
// Fatal stop and controlled shutdown. Both may be requested deep inside a
// nosplit call chain; they record their request in plain (pointer-free)
// globals and switch to a dedicated final stack (finalSwitch, entry_arm64.s)
// where finalMain prints diagnostics and powers off. Nothing returns.
// ---------------------------------------------------------------------------

const finalStackSize = 16384

var (
	finalStack   [finalStackSize]byte
	finalCode    int64
	finalWhyPtr  uintptr
	finalWhyLen  int
	finalCtx     uintptr
	finalValue   uint64
	finalIsFatal bool
	finalHasVal  bool
)

// Implemented in entry_arm64.s: RSP = finalStack top; call finalMain.
func finalSwitch()

//go:nosplit
func setWhy(s string) {
	finalWhyPtr = uintptr(unsafe.Pointer(unsafe.StringData(s)))
	finalWhyLen = len(s)
}

//go:nosplit
func fatalMsg(msg string, v uint64) {
	inFatal++
	if inFatal > 1 {
		crashAgain()
	}
	finalIsFatal, finalHasVal, finalValue, finalCtx, finalCode = true, true, v, 0, 255
	setWhy(msg)
	finalSwitch()
}

//go:nosplit
func fatalCtx(msg string, ctx uintptr) {
	inFatal++
	if inFatal > 1 {
		crashAgain()
	}
	finalIsFatal, finalHasVal, finalCtx, finalCode = true, false, ctx, 255
	setWhy(msg)
	finalSwitch()
}

var shutdownRequested uint64

// shutdown requests a controlled power-off with the given exit code.
//
//go:nosplit
func shutdown(code int, why string) {
	shutdownRequested++
	if shutdownRequested > 1 {
		arch.Halt()
	}
	finalIsFatal, finalCode = false, int64(code)
	setWhy(why)
	finalSwitch()
}

//go:nosplit
func putWhy() {
	for i := 0; i < finalWhyLen; i++ {
		putc(*(*byte)(unsafe.Pointer(finalWhyPtr + uintptr(i))))
	}
}

// panicTimeout is the panic= boot argument, with Linux's meaning: a kernel
// that ends abnormally (a Go panic or throw, a fatal signal, a shim fatal
// error: every end with a nonzero code) resets the machine after that many
// seconds, at once if negative; 0 (the default) powers off, or stays on
// where only the screen shows what happened (screenHold).
var panicTimeout int64

//go:nosplit
func panicReset() {
	if panicTimeout == 0 || finalCode == 0 || resetRequested {
		return
	}
	if panicTimeout > 0 {
		puts("[shim] rebooting in ")
		putDec(uint64(panicTimeout))
		puts(" seconds (panic=)\n")
		for t0 := monoNs(); monoNs()-t0 < uint64(panicTimeout)*1e9; {
		}
	}
	resetRequested = true
}

// finalMain runs on finalStack (reached only through finalSwitch).
//
//go:nosplit
func finalMain() {
	if crashDone { // the firmware faulted in crashSave
		arch.SetRoot(uint64(rtRoot))
		logs("EFI: the firmware faulted, these last words are not kept")
		finalEnd()
	}
	mark := crashPos
	if finalCode != 0 {
		screenLast()
	}
	if killSignal != 0 {
		puts("\n[shim] KILLED signal=")
		putDec(killSignal)
		puts(" (default action: core) ")
		putWhy()
		putc('\n')
		dumpCtx(finalCtx)
		puts("[shim] EXIT code=")
		putInt(finalCode)
		puts(" reason=signal\n")
	} else if finalIsFatal {
		puts("\n[shim] FATAL: ")
		putWhy()
		if finalHasVal {
			puts(" value=")
			putHex(finalValue)
		}
		putc('\n')
		if finalCtx != 0 {
			dumpCtx(finalCtx)
		}
		puts("[shim] EXIT code=255 reason=fatal\n")
	} else {
		puts("[shim] EXIT code=")
		putInt(finalCode)
		puts(" reason=")
		putWhy()
		putc('\n')
	}
	if finalCode != 0 {
		crashSave(mark)
	}
	finalEnd()
}

//go:nosplit
func finalEnd() {
	// The statistics would push what happened off a small screen.
	va := screenVA
	if finalCode != 0 {
		screenVA = 0
	}
	report()
	screenVA = va
	panicReset()
	screenHold()
	powerOff()
}

// report prints the machine-readable shim statistics.
//
//go:nosplit
func report() {
	profReport()
	up := monoNs()
	puts("[shim] STATS uptime_us=")
	putDec(up / 1000)
	puts(" traps=")
	putDec(trapsTaken)
	puts(" syscalls=")
	putDec(totalSyscalls)
	puts(" ctx_switches=")
	putDec(ctxSwitches)
	puts(" clones=")
	putDec(clones)
	puts(" threads_peak=")
	putDec(uint64(maxLive))
	puts(" futex_waits=")
	putDec(futexWaits)
	puts(" futex_wakes=")
	putDec(futexWakes)
	puts(" sleeps=")
	putDec(sleeps)
	putc('\n')
	puts("[shim] STATS demand_faults=")
	putDec(faultsServiced)
	puts(" frames_total=")
	putDec(framesTotal)
	puts(" frames_used=")
	putDec(framesUsed)
	puts(" frames_peak=")
	putDec(framesPeak)
	puts(" pt_frames=")
	putDec(ptFrames)
	puts(" vmas=")
	putDec(uint64(nvma))
	puts(" mmaps=")
	putDec(mmaps)
	puts(" munmaps=")
	putDec(munmaps)
	puts(" madvises=")
	putDec(madvises)
	puts(" idle_us=")
	putDec(ticksToNs(idleTicks) / 1000)
	putc('\n')
	puts("[shim] STATS signals_sent=")
	putDec(signalsSent)
	puts(" signals_delivered=")
	putDec(signalsDeliv)
	puts(" signals_dropped=")
	putDec(signalsDropped)
	puts(" sigreturns=")
	putDec(sigreturns)
	puts(" sig_restarts=")
	putDec(sigRestarts)
	puts(" sig_eintr=")
	putDec(sigEINTR)
	puts(" fault_signals=")
	putDec(faultSignals)
	puts(" sig_kicks=")
	putDec(sigKicks)
	putc('\n')
	puts("[shim] STATS lock_acquires=")
	putDec(lockAcquires)
	puts(" lock_contended=")
	putDec(lockContended)
	puts(" lock_spins=")
	putDec(lockSpins)
	puts(" lock_wait_us=")
	putDec(ticksToNs(lockWaitTicks) / 1000)
	puts(" tlbi_all=")
	putDec(tlbiAlls)
	puts(" tlbi_va=")
	putDec(tlbiVAs)
	puts(" locked_faults=")
	putDec(lockedFaults)
	puts(" rng_bytes=")
	putDec(rngBytes)
	putc('\n')
	puts("[shim] STATS irqs=")
	putDec(irqsTaken)
	puts(" timer_irqs=")
	putDec(timerIRQs)
	puts(" uart_irqs=")
	putDec(uartIRQs)
	puts(" spurious_irqs=")
	putDec(spuriousIRQs)
	puts(" cow_shared=")
	putDec(cowShared)
	puts(" cow_copies=")
	putDec(cowCopies)
	puts(" cow_reuses=")
	putDec(cowReuses)
	puts(" cached_maps=")
	putDec(cachedMaps)
	puts(" tables_freed=")
	putDec(tablesFreed)
	puts(" rng_source=")
	putDec(uint64(rngSource))
	puts(" sgi_irqs=")
	putDec(sgiIRQs)
	puts(" cpus=")
	putDec(uint64(onlineCPUs))
	puts(" preemptions=")
	putDec(preemptions)
	puts(" idle_wfi=")
	putDec(idleWFIs)
	puts(" poll_kicks=")
	putDec(pollKicks)
	puts(" poll_hits=")
	putDec(pollHits)
	putc('\n')
	puts("[shim] STATS upcall_pick_us=")
	putDec(ticksToNs(upPickTicks) / 1000)
	puts(" picks=")
	putDec(upPicks)
	puts(" upcall_to_resume_us=")
	putDec(ticksToNs(upServeTicks) / 1000)
	puts(" resumes=")
	putDec(upServes)
	puts(" resume_to_run_us=")
	putDec(ticksToNs(upRunTicks) / 1000)
	puts(" dispatcher_wake_us=")
	putDec(ticksToNs(upWakeTicks) / 1000)
	puts(" wakes=")
	putDec(upWakes)
	putc('\n')
	for nr := 0; nr < maxSyscall; nr++ {
		if c := syscallCount[nr]; c != 0 {
			puts("[shim] SYSCALL nr=")
			putDec(uint64(nr))
			puts(" count=")
			putDec(c)
			if e := enosysCount[nr]; e != 0 {
				puts(" unsupported=")
				putDec(e)
			}
			putc('\n')
		}
	}
}

// resetRequested: the final path resets instead of powering off
// (reboot(2) RESTART, or a kernel panic with panic=N; RequestReset).
var resetRequested bool

// RequestReset makes the coming shutdown a system reset.
func RequestReset() { resetRequested = true }

var lockedFaults uint64
