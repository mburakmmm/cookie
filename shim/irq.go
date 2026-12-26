package shim

import (
	"cookie/arch/arm64"
	"cookie/platform/fdt"
	"cookie/platform/gicv3"
	"cookie/platform/qemuvirt"
)

// ---------------------------------------------------------------------------
// Interrupts (M01): GICv3 + EL1 virtual timer + PL011 RX.
//
// The runtime domain runs with PSTATE.I clear. An IRQ is taken through the
// "current EL, SP0" IRQ vector onto the trap stack exactly like an SVC, the
// interrupted thread's full context is saved, and trapDispatch -> handleIRQ
// runs with interrupts masked (no nesting). The hard-IRQ part only acks the
// GIC and records events; wakeups and scheduling run at the common trap exit.
//
// The virtual timer is a one-shot programmed at every trap exit to the
// earliest of: a timed waiter's deadline, or the end of the running thread's
// time slice when another thread is runnable. No periodic tick.
// ---------------------------------------------------------------------------

const (
	irqPrioTimer = 0xa0
	irqPrioUART  = 0xa8
	sliceHz      = 250 // 4 ms time slice
	SliceNs      = 1000000000 / sliceHz
)

var (
	gic        gicv3.GIC
	bootRD     uintptr
	bootMPIDR  uint64
	timerINTID uint32
	uartINTID  uint32
	sliceTicks uint64
	sliceEnd   uint64
	uartRxIRQ  bool

	irqsTaken, timerIRQs, uartIRQs, sgiIRQs, spuriousIRQs, preemptions uint64
)

// mapDevice maps [pa, pa+size) as Device-nGnRnE in the physmap; returns its VA.
//
//go:nosplit
func mapDevice(pa, size uintptr) (uintptr, bool) {
	base := pa &^ (arm64.PageSize - 1)
	for off := uintptr(0); base+off < pa+size; off += arm64.PageSize {
		va := physOff + base + off
		if translate(ttbr1Root, va) == 0 && !mapPage(ttbr1Root, va, base+off, attrDevice) {
			return 0, false
		}
	}
	return physOff + pa, true
}

// fdtIRQ decodes the idx-th 3-cell GIC interrupt specifier of node n into an
// INTID (SPI: 32+n, PPI: 16+n) and whether it is level-sensitive.
//
//go:nosplit
func fdtIRQ(blob fdt.Blob, n fdt.Node, idx int) (uint32, bool, bool) {
	p, ok := blob.Prop(n, "interrupts")
	if !ok {
		return 0, false, false
	}
	typ, ok1 := fdt.Cell(p, idx*3)
	num, ok2 := fdt.Cell(p, idx*3+1)
	flags, ok3 := fdt.Cell(p, idx*3+2)
	if !ok1 || !ok2 || !ok3 {
		return 0, false, false
	}
	level := flags&0xc != 0 // 4 = level-high, 8 = level-low; 1/2 = edge
	switch typ {
	case 0:
		return 32 + num, level, true
	case 1:
		return 16 + num, level, true
	}
	return 0, false, false
}

// irqInit brings up the GIC for the boot CPU and enables the virtual timer
// and console RX interrupts. Returns 0 or a boot failure code.
//
//go:nosplit
func irqInit(blob fdt.Blob) uintptr {
	n, ok := blob.FindCompatible("arm,gic-v3")
	if !ok {
		logs("FATAL: no arm,gic-v3 node (only GICv3 is supported: -M virt,gic-version=3)")
		return 20
	}
	p, ok := blob.Prop(n, "reg")
	if !ok {
		return 21
	}
	dpa, dsz, ok1 := fdt.Reg(p, 0)
	rpa, rsz, ok2 := fdt.Reg(p, 1)
	if !ok1 || !ok2 {
		return 21
	}
	// Map the distributor and as many redistributor frames as there are CPUs.
	if need := uint64(fdtCPUs) * 0x20000; need != 0 && need < rsz {
		rsz = need
	}
	var mok bool
	if gic.Dist, mok = mapDevice(uintptr(dpa), uintptr(dsz)); !mok {
		return 22
	}
	if gic.Redist, mok = mapDevice(uintptr(rpa), uintptr(rsz)); !mok {
		return 22
	}
	gic.RedistSize = uintptr(rsz)
	if !gic.InitDistributor() {
		logs("FATAL: GICv3 distributor did not settle (GICD_CTLR.RWP)")
		return 23
	}
	bootMPIDR = arm64.ReadMPIDR()
	bootRD = gic.RedistFor(bootMPIDR)
	if !gic.InitCPU(bootRD) {
		logs("FATAL: GICv3 redistributor / CPU interface init failed")
		return 24
	}
	logHex("GICv3 dist=", dpa)
	logHex("GICv3 boot redistributor=", uint64(bootRD-physOff))

	// Virtual timer: 3rd entry of arm,armv8-timer interrupts (sec-phys,
	// phys, virt, hyp).
	tn, ok := blob.FindCompatible("arm,armv8-timer")
	if !ok {
		logs("FATAL: no arm,armv8-timer node")
		return 25
	}
	id, _, ok := fdtIRQ(blob, tn, 2)
	if !ok || id < 16 || id > 31 {
		logs("FATAL: virtual timer interrupt not described as a PPI")
		return 25
	}
	timerINTID = id
	if pid, _, ok := fdtIRQ(blob, tn, 1); ok && pid >= 16 && pid <= 31 {
		profINTID = pid // non-secure EL1 physical timer (sampling profiler)
	}
	profPeriod = arm64.UDiv(cntFreq, profHz)
	arm64.TimerDisarm()
	if !gic.EnablePPI(bootRD, timerINTID, irqPrioTimer, true) || !gic.EnableSGI(bootRD, sgiWake, irqPrioSGI) {
		return 26
	}
	logDec("virtual timer INTID=", uint64(timerINTID))
	sliceTicks = arm64.UDiv(cntFreq, sliceHz)

	// Console RX (optional: without it console reads poll in idle).
	if un, ok := blob.FindCompatible("arm,pl011"); ok {
		if id, level, ok := fdtIRQ(blob, un, 0); ok && id >= 32 {
			qemuvirt.UARTSetRxIRQ(uartVA, false)
			if gic.EnableSPI(id, irqPrioUART, level, bootMPIDR) {
				uartINTID = id
				logDec("PL011 RX INTID=", uint64(uartINTID))
			}
		}
	}
	if uartINTID == 0 {
		logs("PL011 RX interrupt unavailable: console reads poll while idle")
	}
	return 0
}

// ackIRQs acknowledges and handles every pending interrupt. Called from the
// IRQ trap and from idle (where WFI woke on a masked pending interrupt).
//
//go:nosplit
func ackIRQs() {
	for {
		id := arm64.GICAck()
		if id >= arm64.GICSpurious {
			return
		}
		irqsTaken++
		switch {
		case id == sgiWake:
			sgiIRQs++ // wake-up only: the run queue is re-checked by the caller
		case profINTID != 0 && id == profINTID:
			profTick()
		case id == timerINTID:
			timerIRQs++
			arm64.TimerDisarm() // deassert; armTimer reprograms at trap exit
		case uartINTID != 0 && id == uartINTID:
			uartIRQs++
			consoleIRQ(false)
			wakePending = true
		case devIRQ(id):
			wakePending = true
		default:
			fatalMsg("interrupt from a source the shim never enabled, INTID", uint64(id))
		}
		arm64.GICEOI(id)
	}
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
		th(cur).state = tsRunnable
		preemptions++
	}
}

// armTimer programs the one-shot virtual timer for the next event and the
// console RX interrupt for current readers. Runs at every trap exit.
//
//go:nosplit
func armTimer() {
	next := earliestDeadline()
	if otherRunnable() && (next == 0 || sliceEnd < next) {
		next = sliceEnd
	}
	if next != 0 {
		arm64.TimerArm(next)
	} else {
		arm64.TimerDisarm()
	}
	consoleIRQ(anyConsoleWaiter())
}

// consoleIRQ enables the PL011 RX interrupt only while someone waits for it
// (the level-sensitive line would otherwise stay asserted on unread input).
//
//go:nosplit
func consoleIRQ(want bool) {
	want = want && uartINTID != 0
	if want != uartRxIRQ {
		qemuvirt.UARTSetRxIRQ(uartVA, want)
		uartRxIRQ = want
	}
}
