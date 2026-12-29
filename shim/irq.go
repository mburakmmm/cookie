package shim

import (
	"cookie/arch"
)

// ---------------------------------------------------------------------------
// Interrupts (M01). The controllers and the timer are the architecture's:
// GICv3, EL1 virtual timer, PL011 (irq_arm64.go); APICs and 16550 (irq_amd64.go).
//
// The runtime domain runs with interrupts on. One is taken onto the trap
// stack exactly like a syscall, the interrupted thread's full context is
// saved, and trapDispatch -> handleIRQ runs with interrupts masked (no
// nesting). The hard-IRQ part only acknowledges and records events; wakeups
// and scheduling run at the common trap exit.
//
// The timer is a one-shot programmed at every trap exit to the
// earliest of: a timed waiter's deadline, or the end of the running thread's
// time slice when another thread is runnable. No periodic tick.
// ---------------------------------------------------------------------------

const (
	sliceHz = 250 // 4 ms time slice
	SliceNs = 1000000000 / sliceHz
)

var (
	sliceTicks uint64
	sliceEnd   uint64
	uartRxIRQ  bool

	irqsTaken, timerIRQs, uartIRQs, sgiIRQs, spuriousIRQs, preemptions uint64
)

// mapDevice maps [pa, pa+size) as device memory in the physmap; returns its VA.
//
//go:nosplit
func mapDevice(pa, size uintptr) (uintptr, bool) {
	base := pa &^ (arch.PageSize - 1)
	for off := uintptr(0); base+off < pa+size; off += arch.PageSize {
		va := physOff + base + off
		if translate(kRoot, va) == 0 && !mapPage(kRoot, va, base+off, arch.PTEDevice) {
			return 0, false
		}
	}
	return physOff + pa, true
}

// handleIRQ is the IRQ trap body: ack, expire deadlines, preempt on slice end.
//
//go:nosplit
func handleIRQ() {
	before := irqsTaken
	ackIRQs()
	if irqsTaken == before {
		spuriousIRQs++
	}
	now := monoTicks()
	expireDeadlines(now)
	if now >= sliceEnd && (otherRunnable() || capped()) {
		setState(th(cur), tsRunnable)
		preemptions++
	}
}

// timerSlackNs is how much later than asked a busy CPU may end a wait, as on
// Linux (timer_slack_ns, 50 us): most waits then end at some trap in between,
// without an interrupt of their own. An idle CPU keeps the exact time.
const timerSlackNs = 50000

// nextEvent settles, at every trap exit, when this CPU's timer is to fire
// (0: never) and enables the console RX interrupt for current readers. The
// caller arms the timer once it has released the lock: under a hypervisor
// that may leave the guest, and nobody should wait for it (M13).
//
//go:nosplit
func nextEvent() uint64 {
	next := earliestDeadline()
	if next != 0 {
		if now := monoTicks(); now >= next {
			expireDeadlines(now)
			next = earliestDeadline()
		}
	}
	if next != 0 {
		next += nsToTicks(timerSlackNs)
	}
	if (next == 0 || sliceEnd < next) && (otherRunnable() || capped()) {
		next = sliceEnd
	}
	consoleIRQ(anyConsoleWaiter())
	return next
}

// setTimer arms this CPU's timer for at, 0: disarms it. IRQs masked.
//
//go:nosplit
func setTimer(at uint64) {
	if at != 0 {
		timerArm(at)
	} else {
		timerDisarm()
	}
}

// consoleIRQ enables the UART's receive interrupt only while someone waits for it
// (the level-sensitive line would otherwise stay asserted on unread input).
//
//go:nosplit
func consoleIRQ(want bool) {
	want = want && uartHasIRQ()
	if want != uartRxIRQ {
		uartRxIRQEnable(want)
		uartRxIRQ = want
	}
}
