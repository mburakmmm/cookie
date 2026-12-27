package shim

import (
	"unsafe"

	"cookie/arch"
	"cookie/platform/acpi"
	"cookie/platform/pc"
)

// word and setWord are accesses the compiler neither removes nor joins:
// other CPUs change these words. (x86 keeps their order.)
//
//go:nosplit
//go:noinline
func word(p *uint32) uint32 { return *p }

//go:nosplit
//go:noinline
func setWord(p *uint32, v uint32) { *p = v }

//go:nosplit
func cpuIndex() int { return arch.CPUIndex() }

// spinLock takes bigLock; it returns how often it found the lock held. The
// holder may wait for this CPU's TLB meanwhile (mmu_amd64.go). The owner is
// noted at once: the calls after that may be the first to touch a page of a
// goroutine's stack, and the trap handler must know who holds the lock.
//
//go:nosplit
func spinLock() uint64 {
	var n uint64
	me := cpuIndex()
	b := blk(me)
	for !arch.TrySpinLock(&bigLock) {
		n++
		flushPoll(b)
		arch.Pause()
	}
	lockOwner = int32(me) + 1
	flushPoll(b)
	if b.flushAll != 0 {
		b.flushAll = 0
		flushEverythingLocal()
	}
	return n
}

// wakeCPU interrupts another CPU, which then looks at its run queue, its
// thread's signals and kicks.
//
//go:nosplit
func wakeCPU(c *cpuState) {
	lapic.Send(uint32(c.id), vecWake)
	c.sgis++
}

// The low-memory page other CPUs start in (boot.S, tramp_start).
const (
	trampStack = 0xf00
	trampEntry = 0xf08
	trampCPU   = 0xf10
	trampPages = 4
)

var trampVA uintptr

// smpInit records the boot CPU and starts every other enabled CPU of the
// MADT. It returns when each one that started has reached the shim on its
// own stack.
//
//go:nosplit
func smpInit() uintptr {
	*cpuAt(0) = cpuState{id: uint64(lapic.ID()), online: true}
	onlineCPUs = 1
	pa := uintptr(bi(biSecondaryPA))
	if pa == 0 {
		logs("no memory below 1 MiB for starting other CPUs: running on one")
		return 0
	}
	trampVA = p2v(pa)
	for i := uintptr(0); i < trampPages*arch.PageSize; i += arch.PageSize {
		if !mapPage(kRoot, trampVA+i, pa+i, arch.PTERuntimeRW) {
			return 33
		}
	}
	for off := acpi.MADTNext(madt, 0); off != 0; off = acpi.MADTNext(madt, off) {
		e := madt + off
		var id, flags uint32
		switch acpi.R8(e) {
		case acpi.MADTLocalAPIC:
			id, flags = uint32(acpi.R8(e+3)), acpi.R32(e+4)
		case acpi.MADTLocalX2APIC:
			if id, flags = acpi.R32(e+4), acpi.R32(e+8); !lapic.X2 {
				continue
			}
		default:
			continue
		}
		if flags&acpi.CPUEnabled == 0 || uint64(id) == cpuAt(0).id {
			continue
		}
		if onlineCPUs == maxCPUs {
			logDec("the machine has more CPUs than supported, using ", maxCPUs)
			break
		}
		if rc := startCPU(onlineCPUs, id); rc != 0 {
			return rc
		}
	}
	logDec("CPUs online=", uint64(onlineCPUs))
	return 0
}

// delayUs waits with the ACPI timer.
//
//go:nosplit
func delayUs(us uint32) { pc.PMTimer(fadt.PMTimer, us*358/100+1) }

// startCPU starts the CPU with APIC id id as CPU index idx. One that never
// arrives is reported and left out.
//
//go:nosplit
func startCPU(idx int, id uint32) uintptr {
	top, ok := mapTrapStack(idx)
	if !ok {
		return 30
	}
	*cpuAt(idx) = cpuState{id: uint64(id), cur: -1}
	// Its first page tables: ours in the upper half.
	for k := uintptr(256); k < 512; k++ {
		*(*uint64)(unsafe.Pointer(trampVA + arch.PageSize + k*8)) = *pteAt(kRoot, k)
	}
	*(*uint64)(unsafe.Pointer(trampVA + trampStack)) = uint64(top - trapFrameRoom)
	*(*uint64)(unsafe.Pointer(trampVA + trampEntry)) = uint64(secondaryEntryPC())
	*(*uint64)(unsafe.Pointer(trampVA + trampCPU)) = uint64(idx)
	arch.Barrier()
	here := &arrived[idx&(maxCPUs-1)]
	page := uint8((trampVA - physOff) >> 12)
	lapic.SendInit(id)
	delayUs(10000)
	for try := 0; try < 2; try++ { // (as Intel's manual: twice)
		lapic.SendStartup(id, page)
		for i := 0; i < 1000; i++ {
			if word(here) != 0 {
				onlineCPUs = idx + 1
				return 0
			}
			delayUs(100 + 900*uint32(try))
		}
	}
	logHex("CPU did not start, APIC id=", uint64(id))
	lapic.SendInit(id) // it must not run into memory that is reused
	return 0
}

// secondaryMain runs on a secondary CPU's trap stack (secondaryEntry); it
// returns with the CPU's block naming the thread restoreCtx resumes.
//
//go:nosplit
func secondaryMain(cpu uintptr) {
	i := int(cpu)
	cpuInit(i, trapStackVA+cpu*cpuStackSpan+cpuStackSpan)
	lapicInit()
	setWord(&arrived[i&(maxCPUs-1)], 1)
	for word(&schedReady) == 0 {
		arch.Pause()
	}
	lockShim()
	flushEverythingLocal()
	profStart()
	cpuAt(i).online = true
	cur = -1
	curAcct = false
	schedule()
	resumeNext()
	at := nextEvent()
	unlockShim()
	setTimer(at)
}
