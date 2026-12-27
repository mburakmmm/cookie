package shim

import (
	"unsafe"

	"cookie/arch"
	"cookie/platform/fdt"
	"cookie/platform/gicv3"
	"cookie/platform/qemuvirt"
)

const (
	sgiWake    = 0
	irqPrioSGI = 0x90
)

// cpuStart is the block secondary_entry (boot.S) reads with the MMU off.
type cpuStart struct {
	ttbr0, ttbr1, tcr, mair, sctlr, sp, entry, cpu uint64
}

var cpuStarts [maxCPUs]cpuStart

//go:nosplit
func cpuIndex() int {
	m := arch.ReadMPIDR() & 0xff00ffffff
	for i := 0; i < onlineCPUs; i++ {
		if cpuAt(i).id == m {
			return i
		}
	}
	return 0 // only reachable on the boot CPU before onlineCPUs is set
}

// spinLock takes bigLock; it returns how often it found the lock held.
//
//go:nosplit
func spinLock() uint64 { return arch.SpinLock(&bigLock) }

// wakeCPU interrupts another CPU, which then looks at its run queue, its
// thread's signals and kicks.
//
//go:nosplit
func wakeCPU(c *cpuState) {
	arch.SendSGI1R(gicv3.SGIValue(sgiWake, c.id))
	c.sgis++
}

// smpInit records the boot CPU and starts every other CPU in the FDT with
// PSCI CPU_ON. Runs before the identity map is removed; returns when every
// started secondary has reached the shim on its own stack.
//
//go:nosplit
func smpInit() uintptr {
	*cpuAt(0) = cpuState{id: bootMPIDR & 0xff00ffffff, online: true}
	onlineCPUs = 1
	n := fdtCPUs
	if n > maxCPUs {
		logDec("FDT lists more CPUs than supported, using ", maxCPUs)
		n = maxCPUs
	}
	for i := 0; i < n; i++ {
		mpidr, ok := cpuMPIDR(i)
		if !ok || mpidr == cpuAt(0).id {
			continue
		}
		if rc := startCPU(onlineCPUs, mpidr); rc != 0 {
			return rc
		}
	}
	logDec("CPUs online=", uint64(onlineCPUs))
	return 0
}

// cpuMPIDR returns the affinity (reg) of the i-th /cpus cpu node if it uses
// the PSCI enable-method.
//
//go:nosplit
func cpuMPIDR(i int) (uint64, bool) {
	blob, ok := fdt.Open(physOff+uintptr(bi(biDTBPA)), fdtLimit())
	if !ok {
		return 0, false
	}
	node, ok := blob.NthDeviceType("/cpus", "cpu", i)
	if !ok {
		return 0, false
	}
	p, ok := blob.Prop(node, "reg")
	if !ok {
		return 0, false
	}
	var mpidr uint64
	if p.Len >= 8 {
		mpidr = fdt.BE64(p.Ptr)
	} else if c, ok := fdt.Cell(p, 0); ok {
		mpidr = uint64(c)
	}
	if em, ok := blob.Prop(node, "enable-method"); ok && !fdt.PropStringEq(em, "psci") {
		logHex("CPU without PSCI enable-method skipped, MPIDR=", mpidr)
		return 0, false
	}
	return mpidr & 0xff00ffffff, true
}

// startCPU powers on one secondary as CPU index idx and waits for it.
// A PSCI refusal leaves the CPU offline (reported); a CPU that accepts but
// never arrives is a fatal boot error.
//
//go:nosplit
func startCPU(idx int, mpidr uint64) uintptr {
	top, ok := mapTrapStack(idx)
	if !ok {
		return 30
	}
	*cpuAt(idx) = cpuState{id: mpidr, cur: -1}
	s := &cpuStarts[(idx)&(maxCPUs-1)]
	s.tcr, s.mair, s.sctlr, s.ttbr1 = arch.ReadMMUConfig()
	s.ttbr0 = arch.Root()
	s.sp, s.entry, s.cpu = uint64(top), uint64(secondaryEntryPC()), uint64(idx)
	blk := uintptr(unsafe.Pointer(s))
	arch.CleanCode(uint64(blk), uint64(unsafe.Sizeof(*s)))
	pa := translate(rtRoot, blk)
	if pa == 0 {
		return 31
	}
	onlineCPUs = idx + 1 // before it runs, so its cpuIndex() resolves
	if rc := qemuvirt.PSCICPUOn(psciSMC, mpidr, bi(biSecondaryPA), uint64(pa)); rc != 0 {
		logHex("PSCI CPU_ON refused, MPIDR=", mpidr)
		logHex("  PSCI status=", rc)
		onlineCPUs = idx
		return 0
	}
	for spin := 0; spin < 1<<26; spin++ {
		if *(*uint32)(unsafe.Pointer(&arrived[idx&(maxCPUs-1)])) != 0 {
			return 0
		}
	}
	logHex("FATAL: secondary CPU did not reach the shim, MPIDR=", mpidr)
	return 32
}

// secondaryMain runs on a secondary CPU's trap stack with the MMU on
// (called from secondaryEntry). It brings up the CPU's GIC redistributor and
// timer, then waits for runnable threads; it returns with TPIDR_EL1 naming
// the thread restoreCtx resumes.
//
//go:nosplit
func secondaryMain(cpu uintptr) {
	c := cpuAt(int(cpu))
	*(*uint32)(unsafe.Pointer(&arrived[cpu&(maxCPUs-1)])) = 1
	arch.Barrier()
	for *(*uint32)(unsafe.Pointer(&schedReady)) == 0 {
	}
	lockShim()
	rd := gic.RedistFor(c.id)
	if !gic.InitCPU(rd) || !gic.EnablePPI(rd, timerINTID, irqPrioTimer, true) ||
		!gic.EnableSGI(rd, sgiWake, irqPrioSGI) {
		fatalMsg("secondary CPU GIC initialisation failed, CPU", uint64(cpu))
	}
	arch.TimerDisarm()
	profStart()
	c.online = true
	cur = -1
	curAcct = false
	schedule()
	resumeNext()
	userInit(false)
	at := nextEvent()
	unlockShim()
	setTimer(at)
}
