package shim

import (
	"unsafe"

	"cookie/arch/arm64"
	"cookie/platform/qemuvirt"
)

var trapsTaken, inFatal uint64

// trapDispatch is called by commonEntry on the trap stack with interrupts
// masked. It must stay nosplit, allocation-free and must not call into the Go
// runtime (enforced by cmd/shimcheck on the final ELF).
//
//go:nosplit
func trapDispatch(kind, ctx uintptr) {
	if kind >= kindSPXSync && kind < kindLowerSync || kind == kindLowerA32 {
		// Nested fault inside the shim (this CPU may hold bigLock), or an
		// AArch32 EL0 exception that cannot exist: fatal without the lock.
		if kind == kindLowerA32 {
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
		if kind == kindSP0Sync && lockedDemandFault(ctx) {
			return
		}
		fatalCtx("exception while this CPU holds the shim lock", ctx)
	}
	lockShim()
	trapsTaken++
	switch kind {
	case kindSP0FIQ:
		fatalCtx("FIQ (unexpected)", ctx)
	case kindSP0SError:
		fatalCtx("SError from runtime domain", ctx)
	}
	if ctx != curCtx() {
		fatalCtx("trap context does not match current thread (TPIDR_EL1 corrupt)", ctx)
	}
	switch kind {
	case kindSP0IRQ, kindLowerIRQ:
		profCtx = ctx
		handleIRQ()
		profCtx = 0
	case kindSP0Sync:
		handleSync(ctx)
	case kindLowerSync:
		userTrap(ctx, false)
	case kindLowerOther:
		userTrap(ctx, true)
	}
	if wakePending {
		wakePending = false
		wakeWaiters()
	}
	resumeNext()
	armTimer()
	unlockShim()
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
	deliverPending() // signals become visible on return to the runtime domain
}

//go:nosplit
func handleSync(ctx uintptr) {
	esr := ctxField(ctx, ctxESR)
	switch (esr >> 26) & 0x3f {
	case arm64.ECSVC64:
		handleSyscall(ctx)
	case arm64.ECDAbortCur:
		handleDataAbort(ctx, esr)
	case arm64.ECIAbortCur:
		if fsc := esr & 0x3f; fsc >= 0x04 && fsc <= 0x07 {
			if ok, oom := faultIn(uintptr(ctxField(ctx, ctxFAR)), false); ok {
				return
			} else if oom {
				fatalCtx("out of physical memory while demand-paging the runtime domain", ctx)
			}
		}
		faultSignal(ctx, esr)
	default:
		faultSignal(ctx, esr) // SIGBUS / SIGTRAP / SIGILL or fatal (signal.go)
	}
}

//go:nosplit
func handleDataAbort(ctx uintptr, esr uint64) {
	if copyFaultFixup(ctx) {
		return // CopyIn/CopyOut hit a bad or absent user address: EFAULT path
	}
	far := uintptr(ctxField(ctx, ctxFAR))
	dfsc := esr & 0x3f
	write := esr&(1<<6) != 0
	if esr&(1<<10) != 0 { // FnV: FAR not valid
		fatalCtx("data abort with invalid FAR", ctx)
	}
	if dfsc >= 0x04 && dfsc <= 0x07 { // translation fault, level 0..3
		ok, oom := faultIn(far, write)
		if ok {
			return
		}
		if oom {
			fatalCtx("out of physical memory while demand-paging the runtime domain", ctx)
		}
	}
	faultSignal(ctx, esr) // SIGSEGV / SIGBUS (signal.go)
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
		arm64.Halt()
	}
	finalIsFatal, finalHasVal, finalValue, finalCtx, finalCode = true, true, v, 0, 255
	setWhy(msg)
	finalSwitch()
}

//go:nosplit
func fatalCtx(msg string, ctx uintptr) {
	inFatal++
	if inFatal > 1 {
		arm64.Halt()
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
		arm64.Halt()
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

var psciSMC bool

// panicTimeout is the panic= boot argument, with Linux's meaning: a kernel
// that ends abnormally (a Go panic or throw, a fatal signal, a shim fatal
// error: every end with a nonzero code) resets the machine after that many
// seconds, at once if negative; 0 (the default) powers off.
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
	report()
	panicReset()
	powerOff()
}

//go:nosplit
func dumpCtx(ctx uintptr) {
	puts("[shim]   tid=")
	putDec(uint64(th(cur).tid))
	puts(" ESR=")
	putHex(ctxField(ctx, ctxESR))
	puts(" ELR=")
	putHex(ctxField(ctx, ctxELR))
	puts(" FAR=")
	putHex(ctxField(ctx, ctxFAR))
	puts("\n[shim]   SPSR=")
	putHex(ctxField(ctx, ctxSPSR))
	puts(" SP_EL0=")
	putHex(ctxField(ctx, ctxSP))
	puts(" TPIDR_EL0=")
	putHex(ctxField(ctx, ctxTPIDR0))
	for r := 0; r < 31; r++ {
		if r%4 == 0 {
			puts("\n[shim]  ")
		}
		puts(" x")
		putDec(uint64(r))
		putc('=')
		putHex(ctxReg(ctx, r))
	}
	putc('\n')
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

//go:nosplit
func powerOff() {
	if resetRequested {
		puts("[shim] RESET\n")
		qemuvirt.PSCISystemReset(psciSMC)
		arm64.Halt()
	}
	puts("[shim] POWEROFF\n")
	qemuvirt.PSCISystemOff(psciSMC)
	arm64.Halt()
}

// lockedDemandFault services a runtime-domain translation fault taken with
// bigLock held by this CPU (M06: shim APIs touching an untouched goroutine
// stack page). False if it is anything else.
//
//go:nosplit
func lockedDemandFault(ctx uintptr) bool {
	esr := ctxField(ctx, ctxESR)
	if (esr>>26)&0x3f != arm64.ECDAbortCur || esr&(1<<10) != 0 {
		return false
	}
	if dfsc := esr & 0x3f; dfsc < 0x04 || dfsc > 0x07 {
		return false
	}
	ok, _ := faultIn(uintptr(ctxField(ctx, ctxFAR)), esr&(1<<6) != 0)
	if ok {
		lockedFaults++
	}
	return ok
}

var lockedFaults uint64
