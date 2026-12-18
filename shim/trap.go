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
	lockShim()
	trapsTaken++
	if kind != kindSP0Sync && kind != kindSP0IRQ {
		switch kind {
		case kindSP0FIQ:
			fatalCtx("FIQ (unexpected)", ctx)
		case kindSP0SError:
			fatalCtx("SError from runtime domain", ctx)
		case kindLower:
			fatalCtx("exception from lower EL (no EL0 in M00)", ctx)
		default:
			fatalCtx("nested exception inside the shim (SPx vector)", ctx)
		}
	}
	if ctx != curCtx() {
		fatalCtx("trap context does not match current thread (TPIDR_EL1 corrupt)", ctx)
	}
	if kind == kindSP0IRQ {
		handleIRQ()
	} else {
		handleSync(ctx)
	}
	if wakePending {
		wakePending = false
		wakeWaiters()
	}
	if th(cur).state != tsRunning {
		schedule() // the handler blocked, yielded, exited or preempted this thread
	}
	armTimer()
	unlockShim()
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
		fatalCtx("instruction abort in runtime domain", ctx)
	case arm64.ECBRK:
		fatalCtx("BRK instruction in runtime domain", ctx)
	case arm64.ECPCAlign, arm64.ECSPAlign:
		fatalCtx("PC/SP alignment fault in runtime domain", ctx)
	default:
		fatalCtx("unhandled synchronous exception class", ctx)
	}
}

//go:nosplit
func handleDataAbort(ctx uintptr, esr uint64) {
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
	// A real Linux kernel would deliver SIGSEGV; the shim cannot deliver
	// signals yet (M01/M02), so this is a controlled fatal stop.
	fatalCtx("invalid memory access in runtime domain (SIGSEGV delivery unsupported in M00)", ctx)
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

// finalMain runs on finalStack (reached only through finalSwitch).
//
//go:nosplit
func finalMain() {
	if finalIsFatal {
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
	puts(" signals_requested=")
	putDec(signalsRequested)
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

//go:nosplit
func powerOff() {
	puts("[shim] POWEROFF\n")
	qemuvirt.PSCISystemOff(psciSMC)
	arm64.Halt()
}
