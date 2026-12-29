package shim

import (
	"cookie/arch"
	"cookie/platform/acpi"
	"cookie/platform/apic"
	"cookie/platform/pc"
)

// Interrupts on x86-64. The entry code (entry_amd64.s) only notes a vector
// in the CPU's pending set; ackIRQs handles and acknowledges what is there,
// from the IRQ trap and from idle.

const (
	vecUART     = 0x30
	vecPS2      = 0x31
	vecLine     = 0x32
	vecDev      = 0x40 // + index in devs (maxDevs of them)
	vecTimer    = 0xec
	vecWake     = 0xf0
	vecTLB      = 0xf1 // entry_amd64.s alone handles it
	vecSpurious = 0xff

	calibrateUs = 50000
)

// isaLine is where an ISA interrupt arrives (the MADT may say so).
type isaLine struct {
	gsi        uint32
	level, low bool
}

var (
	lapic    apic.Local
	ioapic   apic.IO
	lapicHz  uint64
	lapicMul uint64  // timer ticks per TSC tick, 24 fractional bits
	eoiVA    uintptr // of the EOI register; 0: x2APIC (entry_amd64.s)
	uartIRQ  bool
	uartGSI  uint32
)

// timerArm sets this CPU's timer to the TSC value at, timerDisarm turns it
// off. The profiler's next sample may come first.
//
//go:nosplit
func timerArm(at uint64) {
	b := blk(cpuIndex()) // (the lock is not held)
	if profOn && (at == 0 || b.profNext < at) {
		at = b.profNext
	}
	if b.armed != 0 && (at == 0 || b.armed <= at) {
		return // it fires sooner, and is set again then: programming it is what costs (M13)
	}
	if at == 0 {
		return
	}
	b.armed = at
	if lapic.Deadline {
		lapic.SetDeadline(at)
		return
	}
	n := uint64(1)
	if now := monoTicks(); at > now {
		// At most a second: whoever waits longer arms it again then.
		n = min(at-now, cntFreq)*lapicMul>>24 + 1
	}
	lapic.SetCount(uint32(min(n, 1<<32-1)))
}

//go:nosplit
func timerDisarm() { timerArm(0) }

// The serial port, if one ever took a byte (uartNone: the first byte waited in
// vain; a port that was ready before is only slow), and the screen.
var uartWorks, uartNone bool

//go:nosplit
func uartPutc(c byte) {
	if bootInfo == 0 { // (host tests have none)
		return
	}
	if !uartNone {
		if pc.UARTPutc(uint16(bi(biUARTPA)), c) {
			uartWorks = true
		} else if !uartWorks {
			uartNone = true
		}
	}
	screenPutc(c)
}

//go:nosplit
func uartPresent() bool { return bootInfo != 0 && !uartNone && pc.UARTPresent(uint16(bi(biUARTPA))) }

//go:nosplit
func uartGetc() (byte, bool) { return pc.UARTGetc(uint16(bi(biUARTPA))) }

//go:nosplit
func uartRxIRQEnable(on bool) { pc.UARTSetRxIRQ(uint16(bi(biUARTPA)), on) }

// uartHasIRQ: received bytes raise an interrupt (else readers are polled for).
//
//go:nosplit
func uartHasIRQ() bool { return uartIRQ }

// lapicInit turns on this CPU's local APIC and timer.
//
//go:nosplit
func lapicInit() {
	lapic.Init(vecSpurious)
	lapic.TimerInit(vecTimer)
}

// clockInit measures the time stamp counter and the local APIC's timer with
// the ACPI timer, whose frequency is fixed.
//
//go:nosplit
func clockInit() uintptr {
	if fadt.PMTimer == 0 {
		logs("FATAL: no ACPI power management timer to calibrate the clock with")
		return 3
	}
	if _, _, _, d := arch.CPUID(0x80000007, 0); d&(1<<8) == 0 {
		logs("the CPU does not promise a constant time stamp counter rate")
	}
	lapic.SetCount(1<<32 - 1)
	const want = calibrateUs * (pc.PMTimerHz / 1000) / 1000
	pc.PMTimer(fadt.PMTimer, 1) // to the beginning of a tick
	c0, t0 := lapic.Count(), arch.Counter()
	n := uint64(pc.PMTimer(fadt.PMTimer, want))
	t1, c1 := arch.Counter(), lapic.Count()
	lapic.SetCount(0)
	if n == 0 || t1 <= t0 || c1 >= c0 {
		logs("FATAL: the ACPI timer or the local APIC timer does not run")
		return 3
	}
	cntFreq = arch.UDiv((t1-t0)*pc.PMTimerHz, n)
	lapicHz = arch.UDiv(uint64(c0-c1)*pc.PMTimerHz, n)
	lapicMul = arch.UDiv(lapicHz<<24, cntFreq)
	bootCount = arch.Counter()
	logDec("TSC Hz=", cntFreq)
	logDec("local APIC timer Hz=", lapicHz)
	return 0
}

// irqInit brings up the APICs for the boot CPU. Returns 0 or a boot failure
// code.
//
//go:nosplit
func irqInit() uintptr {
	pc.DisablePIC()
	_, _, c1, _ := arch.CPUID(1, 0)
	lapic.X2 = c1&(1<<21) != 0
	lapic.Deadline = c1&(1<<24) != 0
	if !lapic.X2 {
		va, ok := mapDevice(uintptr(acpi.MADTLAPIC(madt)), arch.PageSize)
		if !ok {
			return 21
		}
		lapic.Base, eoiVA = va, va+0xb0
	}
	// The timer is measured in its counting mode.
	deadline := lapic.Deadline
	lapic.Deadline = false
	lapicInit()
	if rc := clockInit(); rc != 0 {
		return rc
	}
	lapic.Deadline = deadline
	lapicInit()
	if lapic.X2 {
		logs("x2APIC")
	} else {
		logs("xAPIC")
	}
	if deadline {
		logs("timer: TSC deadline")
	}
	profPeriod = arch.UDiv(cntFreq, profHz)
	sliceTicks = arch.UDiv(cntFreq, sliceHz)

	// The I/O APIC with the ISA lines, for the console.
	uart := isaLine{gsi: pc.UARTISALine}
	ps2Line = isaLine{gsi: ps2ISALine}
	for off := acpi.MADTNext(madt, 0); off != 0; off = acpi.MADTNext(madt, off) {
		e := madt + off
		switch acpi.R8(e) {
		case acpi.MADTIOAPIC:
			va, ok := mapDevice(uintptr(acpi.R32(e+4)), 0x20)
			if !ok {
				return 22
			}
			io := apic.IO{Base: va, First: acpi.R32(e + 8)}
			io.Init()
			if io.First == 0 {
				ioapic = io
			}
		case acpi.MADTOverride:
			f := acpi.R16(e + 8)
			l := isaLine{acpi.R32(e + 4), f>>2&3 == 3, f&3 == 3}
			switch acpi.R8(e + 3) {
			case pc.UARTISALine:
				uart = l
			case ps2ISALine:
				ps2Line = l
			}
		}
	}
	if !uartPresent() {
		uartNone = true
		logs("no serial port")
		return 0
	}
	if ioapic.Base != 0 {
		uartRxIRQEnable(false)
		uartGSI = uart.gsi
		uartIRQ = ioapic.Route(uart.gsi, vecUART, uart.level, uart.low, lapic.ID())
	}
	if uartIRQ {
		logDec("16550 RX interrupt=", uint64(uart.gsi))
	} else {
		logs("16550 RX interrupt unavailable: console reads poll while idle")
	}
	return 0
}

// ackIRQs handles and acknowledges every vector this CPU has taken.
//
// irqWaiting reports whether ackIRQs has something to do. Only for an idle
// CPU: interrupts that are pending are taken here, as in WFI.
//
//go:nosplit
func irqWaiting() bool {
	b := blk(cpuIndex())
	arch.IRQWindow()
	return b.pending[0]|b.pending[1]|b.pending[2]|b.pending[3] != 0
}

//go:nosplit
func ackIRQs() {
	b := blk(thisCPU)
	for w := uintptr(0); w < 4; w++ {
		for b.pending[w&3] != 0 {
			bits, i := b.pending[w&3], uint64(0)
			for bits&1 == 0 {
				bits >>= 1
				i++
			}
			b.pending[w&3] &^= 1 << i
			vector(b, uint32(w*64)+uint32(i))
		}
	}
}

//go:nosplit
func vector(b *cpuBlock, v uint32) {
	if v == vecSpurious { // not acknowledged
		spuriousIRQs++
		return
	}
	irqsTaken++
	switch {
	case v == vecWake:
		sgiIRQs++ // wake-up only: the run queue is re-checked by the caller
	case v == vecTimer:
		timerIRQs++
		b.armed = 0
		if profOn && monoTicks() >= b.profNext {
			profTick()
		}
	case v == vecUART:
		uartIRQs++
		consoleIRQ(false)
		rxAsk = true
		wakePending = true
	case v == vecPS2:
		ps2IRQ()
		wakePending = true
	case v == vecLine:
		lineIRQ()
		wakePending = true
	case devIRQ(v):
		wakePending = true
	default:
		fatalMsg("interrupt from a source the shim never enabled, vector", uint64(v))
	}
	if b.acked>>(v&63)&1 != 0 && v >= 192 {
		b.acked &^= 1 << (v & 63)
		return
	}
	lapic.EOI()
}

// ackEarly acknowledges this CPU's timer and wake-up interrupts before it
// takes the lock: under a hypervisor that leaves the guest, and nobody should
// wait for it. They are edges, so it does not matter that they are served
// after it. IRQs masked.
//
//go:nosplit
func ackEarly() {
	const early = 1<<(vecTimer-192) | 1<<(vecWake-192)
	b := blk(cpuIndex())
	for bits := b.pending[3] & early &^ b.acked; bits != 0; bits &= bits - 1 {
		b.acked |= bits & -bits
		lapic.EOI()
	}
}

// SerialPort: is there a serial line for the console?
func SerialPort() bool { return uartPresent() }
