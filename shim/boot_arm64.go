package shim

import (
	"cookie/arch"
	"cookie/platform/fdt"
	"cookie/platform/qemuvirt"
)

var (
	fdtCPUs int
	rtcVA   uintptr
	psciVer uint64
	psciSMC bool
	midr    uint64
)

// bootInitPlatform reads the device tree: memory, power control, entropy,
// clock, interrupts and devices.
//
//go:nosplit
func bootInitPlatform() uintptr {
	logDec("boot EL=", bi(biCurrentEL))
	// PSCI conduit first, so every later failure can power off cleanly.
	blob, ok := fdt.Open(physOff+uintptr(bi(biDTBPA)), fdtLimit())
	if !ok {
		logs("FATAL: FDT invalid")
		return 4
	}
	if n, ok := blob.FindNode("/psci"); ok {
		if p, ok := blob.Prop(n, "method"); ok && fdt.PropStringEq(p, "smc") {
			psciSMC = true
		}
	} else {
		logs("FATAL: no /psci node (controlled shutdown impossible)")
		return 5
	}
	psciVer = qemuvirt.PSCIVersion(psciSMC)
	logHex("PSCI version=", psciVer)

	memBase = uintptr(bi(biMemBase))
	memEnd = memBase + uintptr(bi(biMemSize))
	bumpNext = uintptr(bi(biAllocNext))
	rtRoot = uintptr(bi(biTTBR0))
	kRoot = uintptr(bi(biTTBR1))
	framesTotal = uint64(memEnd-bumpNext) >> arch.PageShift
	logDec("free frames at handoff=", framesTotal)
	if rc := checkReserved(blob); rc != 0 {
		return rc
	}

	if pciHost.Open(blob) {
		pciHost.Assign = bi(biEFIPA) == 0
		pciInit()
	}

	// AT_RANDOM / getrandom need real entropy (FEAT_RNG or virtio-rng).
	rc := entropyInit(blob)
	if rc == entropyNone { // (apart from it: the boot stack's limit)
		rc = entropyPCI()
	}
	if rc != 0 {
		return rc
	}
	isar0 := arch.ReadIDAA64ISAR0()
	hwcap = arch.HWCAPFromID(isar0, arch.ReadIDAA64ISAR1(), arch.ReadIDAA64PFR0())
	midr = arch.ReadMIDR()
	logHex("AT_HWCAP=", hwcap)
	logHex("MIDR_EL1=", midr)

	cntFreq = arch.ReadCNTFRQ()
	if cntFreq == 0 {
		logs("FATAL: CNTFRQ_EL0 is zero")
		return 3
	}
	bootCount = arch.Counter()
	logDec("CNTFRQ=", cntFreq)

	// FDT: bootargs, RTC, CPU count.
	fdtCPUs = blob.CountDeviceType("/cpus", "cpu")
	logDec("FDT cpus=", uint64(fdtCPUs))
	if rc := irqInit(blob); rc != 0 {
		return rc
	}
	devInit(blob) // virtio devices for kernel drivers (M06)
	devInitPCI()
	watchdogInit()
	if n, ok := blob.FindCompatible("arm,pl031"); ok {
		if p, ok := blob.Prop(n, "reg"); ok {
			if pa, _, ok := fdt.Reg(p, 0); ok {
				va := physOff + uintptr(pa)
				if translate(kRoot, va&^(arch.PageSize-1)) == 0 &&
					!mapPage(kRoot, va&^(arch.PageSize-1), uintptr(pa)&^(arch.PageSize-1), arch.PTEDevice) {
					return 6
				}
				rtcVA = va
			}
		}
	}
	if rtcVA != 0 {
		realtimeBase = uint64(qemuvirt.RTCSeconds(rtcVA)) * 1000000000
		logDec("RTC epoch seconds=", realtimeBase/1000000000)
	} else {
		logs("no PL031 RTC: CLOCK_REALTIME starts at the epoch")
	}

	// Runtime-domain VMAs: ELF segments as loaded by the stub.
	nseg := int(bi(biNSeg))
	for i := 0; i < nseg && i < biMaxSegs; i++ {
		base := uintptr(biSegs + i*biSegSize)
		start, end, flags := uintptr(bi(base)), uintptr(bi(base+8)), bi(base+16)
		var prot uint32
		if flags&4 != 0 {
			prot |= protRead
		}
		if flags&2 != 0 {
			prot |= protWrite
		}
		if flags&1 != 0 {
			prot |= protExec
		}
		if !vmaAdd(start, end, prot, vmaImage) {
			return 7
		}
	}
	elfEntry = uintptr(bi(biELFEntry))

	efiInit() // before any frame is freed (contiguous buffers)
	return 0
}

// fdtLimit bounds the FDT by its own totalsize (recorded by the stub):
// UEFI firmware pads the tree it hands over (EDK2: several MiB); QEMU's
// is under 1 MiB. At most 16 MiB.
//
//go:nosplit
func fdtLimit() uint32 {
	n := uint32(min(bi(biDTBSize), 16<<20))
	if n < 1<<20 {
		n = 1 << 20
	}
	if n > 16<<20 {
		n = 16 << 20
	}
	return n
}

// checkReserved verifies that no firmware reservation (/memreserve/ entries,
// /reserved-memory children) and not the DTB itself lies in the frame
// allocator's range [bumpNext, memEnd). Carving holes out of the allocator is
// not implemented, so an overlap is a reported boot failure, never ignored.
//
//go:nosplit
func checkReserved(blob fdt.Blob) uintptr {
	lo, hi := uint64(bumpNext), uint64(memEnd)
	overlap := func(a, s uint64) bool { return s != 0 && a < hi && a+s > lo }
	n := 0
	for i := 0; i < 64; i++ {
		a, sz, ok := blob.MemReserve(i)
		if !ok {
			break
		}
		n++
		if overlap(a, sz) {
			logHex("FATAL: /memreserve/ inside allocatable RAM at ", a)
			return 12
		}
	}
	for i := 0; i < 64; i++ {
		node, ok := blob.NthChild("/reserved-memory", i)
		if !ok {
			break
		}
		p, ok := blob.Prop(node, "reg")
		if !ok {
			continue // dynamically placed pool: nothing allocated yet
		}
		a, sz, ok := fdt.Reg(p, 0)
		if !ok {
			continue
		}
		n++
		if overlap(a, sz) {
			logHex("FATAL: /reserved-memory region inside allocatable RAM at ", a)
			return 12
		}
	}
	if overlap(bi(biDTBPA), bi(biDTBSize)) {
		logs("FATAL: DTB lies inside allocatable RAM")
		return 12
	}
	logDec("firmware memory reservations checked: ", uint64(n))
	return 0
}

// firmwareBootargs is the device tree's /chosen/bootargs.
//
//go:nosplit
func firmwareBootargs() (ptr, n uintptr) {
	blob, ok := fdt.Open(physOff+uintptr(bi(biDTBPA)), fdtLimit())
	if !ok {
		return 0, 0
	}
	node, ok := blob.FindNode("/chosen")
	if !ok {
		return 0, 0
	}
	p, ok := blob.Prop(node, "bootargs")
	if !ok {
		return 0, 0
	}
	return p.Ptr, uintptr(p.Len)
}

// enterRuntime prepares the first thread's start at pc on stack sp: here
// bootEntry does it, from the bootinfo block (biELFEntry, biOutSP).
//
//go:nosplit
func enterRuntime(ctx, pc, sp uintptr) {}
