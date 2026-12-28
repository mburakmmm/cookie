package shim

import (
	"cookie/arch"
	"cookie/platform/acpi"
	"cookie/platform/pc"
)

var (
	madt, mcfg uintptr // mapped tables
	fadt       acpi.FADT
	s5a, s5b   uint8
	hasS5      bool
	ssdts      [64]uint64 // the other tables with bytecode, in their order
	nSSDT      int
)

// acpiTable maps the table at pa whole; 0: it is not there or damaged.
//
//go:nosplit
func acpiTable(pa uint64) uintptr {
	va, ok := physMap(uintptr(pa), acpi.HeaderSize)
	if pa == 0 || !ok {
		return 0
	}
	n := uintptr(acpi.R32(va + 4))
	if n < acpi.HeaderSize || n > 16<<20 {
		return 0
	}
	if _, ok = physMap(uintptr(pa), n); !ok || acpi.Sum(va, n) != 0 {
		return 0
	}
	return va
}

// physMap maps [pa, pa+n), which may lie in RAM (mapped already) or not.
//
//go:nosplit
func physMap(pa, n uintptr) (uintptr, bool) {
	if pa >= memBase && pa+n <= memEnd {
		return p2v(pa), true
	}
	return mapDevice(pa, n)
}

// acpiInit finds the tables. Returns 0 or a boot failure code.
//
//go:nosplit
func acpiInit() uintptr {
	pa := uintptr(efiRead64(uintptr(bi(biEFIPA)) + 104)) // EFI_HO_RSDP
	va, ok := physMap(pa, acpi.HeaderSize)
	if !ok {
		return 4
	}
	root, entry, ok := acpi.Root(va)
	if !ok {
		logs("FATAL: bad ACPI root pointer")
		return 4
	}
	t := acpiTable(root)
	if t == 0 {
		logs("FATAL: bad ACPI root table")
		return 4
	}
	for off := uintptr(acpi.HeaderSize); off+entry <= uintptr(acpi.R32(t+4)); off += entry {
		at := uint64(acpi.R32(t + off))
		if entry == 8 {
			at = acpi.R64(t + off)
		}
		v := acpiTable(at)
		if v == 0 {
			continue
		}
		switch acpi.R32(v) {
		case acpi.Sig("APIC"):
			madt = v
		case acpi.Sig("MCFG"):
			mcfg = v
		case acpi.Sig("FACP"):
			acpi.ReadFADT(v, &fadt)
		case acpi.Sig("SSDT"):
			if nSSDT < len(ssdts) {
				ssdts[nSSDT&(len(ssdts)-1)] = at
				nSSDT++
			}
		}
	}
	if madt == 0 {
		logs("FATAL: no MADT (interrupt controllers unknown)")
		return 5
	}
	if d := acpiTable(fadt.DSDT); d != 0 {
		s5a, s5b, hasS5 = acpi.S5(d)
	}
	if !hasS5 || fadt.PM1aCnt == 0 {
		logs("ACPI: no power-off method; the machine will halt instead")
	}
	return 0
}

// bootInitPlatform sets up the CPU and reads ACPI: power control, entropy,
// clock, interrupts and devices.
//
//go:nosplit
func bootInitPlatform() uintptr {
	memBase = uintptr(bi(biMemBase))
	memEnd = memBase + uintptr(bi(biMemSize))
	bumpNext = uintptr(bi(biAllocNext))
	rtRoot = uintptr(bi(biTTBR0))
	kRoot = rtRoot
	framesTotal = uint64(memEnd-bumpNext) >> arch.PageShift
	screenBoot()
	logDec("free frames at handoff=", framesTotal)
	if !cpuFeatures() {
		return 2
	}
	if !bootTrapStack() {
		return 9
	}
	idtInit(vectorsPC())
	cpuInit(0, uintptr(bi(biOutTrapSP)))
	if rc := acpiInit(); rc != 0 {
		return rc
	}
	if mcfg != 0 {
		if base, size, ok := acpi.MCFG(mcfg); ok {
			pciHost.OpenAt(base, size)
			pciInit()
		}
	}
	if haveRNDR {
		rngSource = 1
		logs("entropy: the CPU's generator (RDSEED or RDRAND)")
	} else if rc := entropyPCI(); rc != 0 {
		return rc
	}
	logHex("AT_HWCAP=", hwcap)
	logHex("XCR0=", xcr0)
	if rc := irqInit(); rc != 0 {
		return rc
	}
	devInitPCI()
	watchdogInit()
	if s, ok := pc.RTCSeconds(fadt.CenturyInCMOS); ok {
		realtimeBase = s * 1000000000
		logDec("RTC epoch seconds=", s)
	} else {
		logs("no CMOS clock: CLOCK_REALTIME starts at the epoch")
	}
	if !bootSegments() {
		return 7
	}
	efiInit() // before any frame is freed (contiguous buffers)
	return 0
}

// firmwareBootargs: the command line always comes from the EFI stub.
//
//go:nosplit
func firmwareBootargs() (ptr, n uintptr) { return 0, 0 }

// enterRuntime prepares the first thread's start at pc on stack sp:
// bootEntry resumes it as any other.
//
//go:nosplit
func enterRuntime(ctx, pc, sp uintptr) {
	ctxSetField(ctx, ctxPC, uint64(pc))
	ctxSetField(ctx, ctxSP, uint64(sp))
	ctxSetField(ctx, ctxFlags, runtimeFlags)
	ctxSetField(ctx, ctxTLS, blk(0).fs) // until the runtime sets its own
	fxInit(ctx)
}

// powerOff ends the machine: S5, or a halt where ACPI offers none.
//
//go:nosplit
func powerOff() {
	if resetRequested {
		puts("[shim] RESET\n")
		pc.Reset(&fadt)
		arch.Halt()
	}
	puts("[shim] POWEROFF\n")
	if hasS5 {
		pc.PowerOff(&fadt, s5a, s5b)
	}
	arch.Halt()
}

// screenBoot turns on the console on the framebuffer the firmware left, if
// there is one. A PC may have no serial port: what the kernel says is then
// seen here only.
//
//go:nosplit
func screenBoot() {
	ho := uintptr(bi(biEFIPA))
	pa, size := uintptr(efiRead64(ho+efiHoFB)), uintptr(efiRead64(ho+efiHoFBSize))
	geo, stride := efiRead64(ho+efiHoFBGeo), uint32(efiRead64(ho+efiHoFBFmt))
	if pa == 0 || pa&3 != 0 || !screenFits(size, uint32(geo), uint32(geo>>32), stride) {
		return
	}
	arch.SetPAT()
	for at := pa &^ (arch.PageSize - 1); at < pa+size; at += arch.PageSize {
		if va := physOff + at; translate(kRoot, va) != 0 || !mapPage(kRoot, va, at, arch.PTEFramebuffer) {
			logs("screen: its memory cannot be mapped")
			return
		}
	}
	screenRGB = uint32(efiRead64(ho+efiHoFBFmt)>>32) == 0
	screenOn(physOff+pa, uint32(geo), uint32(geo>>32), stride)
	logs("screen: console on the firmware's framebuffer")
}
