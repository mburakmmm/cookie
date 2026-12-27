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
	if now >= sliceEnd && otherRunnable() {
		setState(th(cur), tsRunnable)
		preemptions++
	}
}

// armTimer programs the one-shot timer for the next event and the
// console RX interrupt for current readers. Runs at every trap exit.
//
//go:nosplit
func armTimer() {
	next := earliestDeadline()
	if otherRunnable() && (next == 0 || sliceEnd < next) {
		next = sliceEnd
	}
	if next != 0 {
		timerArm(next)
	} else {
		timerDisarm()
	}
	consoleIRQ(anyConsoleWaiter())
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
