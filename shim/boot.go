package shim

import (
	"unsafe"

	"cookie/arch/arm64"
	"cookie/platform/fdt"
	"cookie/platform/qemuvirt"
)

// Bootinfo layout (mirror of arch/arm64/boot/bootinfo.h; layout_test.go).
const (
	biMagicValue   = 0x4942454b4f4f43
	biVersionValue = 1

	biMagic       = 0
	biVersion     = 8
	biDTBPA       = 16
	biDTBSize     = 24
	biMemBase     = 32
	biMemSize     = 40
	biUARTPA      = 48
	biImageStart  = 56
	biImageEnd    = 64
	biAllocStart  = 72
	biAllocNext   = 80
	biTTBR0       = 88
	biTTBR1       = 96
	biPhysOff     = 104
	biELFPA       = 112
	biELFSize     = 120
	biELFEntry    = 128
	biELFPhdr     = 136
	biELFPhnum    = 144
	biNSeg        = 152
	biSegs        = 160
	biSegSize     = 24
	biMaxSegs     = 8
	biIdentStart  = 352
	biIdentEnd    = 360
	biBootStackLo = 368
	biBootStackHi = 376
	biOutSP       = 384
	biOutTrapSP   = 392
	biVectorsVA   = 400
	biBootEntryVA = 408
	biCurrentEL   = 416
	biSecondaryPA = 424
	biCmdlinePA   = 432 // EFI stub: command line (0: FDT /chosen/bootargs)
	biEFIPA       = 440 // EFI stub: handoff block (0: not booted through UEFI)
	biSize        = 512
)

const (
	// Runtime-domain main thread stack (grows down, demand paged).
	stackTop  = 0x0000fffffff00000
	stackSize = 8 << 20

	// Per-CPU trap stack in TTBR1 with an unmapped guard page below it.
	trapStackBase  = 0xfffff00000000000
	trapStackPages = 16

	maxBootArgs = 32
)

var (
	bootInfo uintptr
	hwcap    uint64
	midr     uint64
	bootArgv [maxBootArgs]uintptr
	bootEnvp [maxBootArgs]uintptr
	bootArgc int
	bootEnvc int
	fdtCPUs  int
	elfEntry uintptr
	rtcVA    uintptr
	psciVer  uint64
)

//go:nosplit
func bi(off uintptr) uint64 { return *(*uint64)(unsafe.Pointer(bootInfo + off)) }

//go:nosplit
func biSet(off uintptr, v uint64) { *(*uint64)(unsafe.Pointer(bootInfo + off)) = v }

// bootInit runs once, before the Go runtime, on the stub's boot stack.
// Returns 0 on success; any failure is reported and the machine is powered
// off through PSCI (controlled stop, never a silent hang).
//
//go:nosplit
func bootInit(info uintptr) uintptr {
	bootInfo = info
	if bi(biMagic) != biMagicValue || bi(biVersion) != biVersionValue {
		return 1 // no console known yet: bootEntry parks the CPU
	}
	physOff = uintptr(bi(biPhysOff))
	uartVA = physOff + uintptr(bi(biUARTPA))
	logs("Cookie Shim M00 (stock Go linux/arm64 runtime host)")
	logDec("boot EL=", bi(biCurrentEL))
	if rc := bootInitPlatform(); rc != 0 {
		fatalMsg("shim boot initialisation failed, code", uint64(rc))
	}
	// Secondary CPUs need the identity map for their MMU-on transition.
	if rc := smpInit(); rc != 0 {
		fatalMsg("SMP bring-up failed, code", uint64(rc))
	}
	onlineCPUMask = 1<<uint(onlineCPUs) - 1
	if rc := bootInitRuntime(); rc != 0 {
		fatalMsg("shim boot initialisation failed, code", uint64(rc))
	}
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

//go:nosplit
func bootInitPlatform() uintptr {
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
	ttbr0Root = uintptr(bi(biTTBR0))
	ttbr1Root = uintptr(bi(biTTBR1))
	framesTotal = uint64(memEnd-bumpNext) >> arm64.PageShift
	logDec("free frames at handoff=", framesTotal)
	if rc := checkReserved(blob); rc != 0 {
		return rc
	}

	pciInit(blob)

	// AT_RANDOM / getrandom need real entropy (FEAT_RNG or virtio-rng).
	if rc := entropyInit(blob); rc != 0 {
		return rc
	}
	isar0 := arm64.ReadIDAA64ISAR0()
	hwcap = arm64.HWCAPFromID(isar0, arm64.ReadIDAA64ISAR1(), arm64.ReadIDAA64PFR0())
	midr = arm64.ReadMIDR()
	logHex("AT_HWCAP=", hwcap)
	logHex("MIDR_EL1=", midr)

	cntFreq = arm64.ReadCNTFRQ()
	if cntFreq == 0 {
		logs("FATAL: CNTFRQ_EL0 is zero")
		return 3
	}
	bootCount = arm64.ReadCNTVCT()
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
				if translate(ttbr1Root, va&^(arm64.PageSize-1)) == 0 &&
					!mapPage(ttbr1Root, va&^(arm64.PageSize-1), uintptr(pa)&^(arm64.PageSize-1), attrDevice) {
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

// bootInitRuntime finishes the runtime domain once all CPUs are up.
//
//go:nosplit
func bootInitRuntime() uintptr {
	userInit(true) // PAN + user-copy fixup PCs (M03); sets the runtime SPSR
	blob, _ := fdt.Open(physOff+uintptr(bi(biDTBPA)), fdtLimit())
	// Drop the stub's identity mapping from TTBR0 (2 MiB blocks).
	if !unmapIdentity(uintptr(bi(biIdentStart)), uintptr(bi(biIdentEnd))) {
		logs("FATAL: identity map removal failed")
		return 8
	}

	// Trap stack with guard page.
	for i := uintptr(1); i <= trapStackPages; i++ {
		pa := allocFrame()
		if pa == 0 || !mapPage(ttbr1Root, trapStackBase+i*arm64.PageSize, pa, attrNormalRW) {
			return 9
		}
	}
	biSet(biOutTrapSP, uint64(trapStackBase+(trapStackPages+1)*arm64.PageSize))

	// Main thread stack + Linux initial process stack.
	if !vmaAdd(stackTop-stackSize, stackTop, protRead|protWrite, vmaStack) {
		return 10
	}
	parseBootargs(blob)
	sp, ok := buildInitialStack()
	if !ok {
		logs("FATAL: initial stack construction failed")
		return 11
	}
	biSet(biOutSP, uint64(sp))

	initFDs()

	// Thread 0 = the Go runtime's m0.
	t := th(0)
	t.tid = runtimePID
	t.state = tsRunning
	t.altFlags = 2 // SS_DISABLE
	t.cpu = 0
	cur = 0
	liveThreads, maxLive = 1, 1
	slotHi = 1
	arm64.SetTPIDREL1(uint64(uintptr(unsafe.Pointer(t))))
	now := monoTicks()
	cpuAt(0).cur, cpuAt(0).curAcct, cpuAt(0).runStart, cpuAt(0).sliceEnd = 0, true, now, now+sliceTicks
	arm64.DSBSY()
	*(*uint32)(unsafe.Pointer(&schedReady)) = 1
	arm64.DSBSY()

	logHex("entering stock Go runtime at ELF entry ", uint64(elfEntry))
	return 0
}

// unmapIdentity clears 2 MiB block entries in TTBR0 for [start, end).
//
//go:nosplit
func unmapIdentity(start, end uintptr) bool {
	for va := start; va < end; va += 2 << 20 {
		table := ttbr0Root
		for level := uintptr(0); level < 2; level++ {
			d := *pteAt(table, va>>(39-9*level))
			if d&arm64.PTEValid == 0 || d&arm64.PTETable == 0 {
				return false
			}
			table = uintptr(d & arm64.PTEAddrMask)
		}
		e := pteAt(table, va>>21)
		if *e&(arm64.PTEValid|arm64.PTETable) != arm64.PTEValid { // must be a block
			return false
		}
		*e = 0
	}
	arm64.TLBIAll()
	return true
}

// ---------------------------------------------------------------------------
// Initial process stack (Linux/arm64 ELF ABI): argc, argv[], NULL, envp[],
// NULL, auxv pairs, AT_NULL; strings and AT_RANDOM bytes above.
// ---------------------------------------------------------------------------

var bootargsPtr, bootargsLen uintptr

//go:nosplit
func parseBootargs(b fdt.Blob) {
	if pa := uintptr(bi(biCmdlinePA)); pa != 0 { // UEFI load options (EFI stub)
		bootargsPtr = physOff + pa
		for bootargsLen < 4095 && *(*byte)(unsafe.Pointer(bootargsPtr + bootargsLen)) != 0 {
			bootargsLen++
		}
		puts("[shim] bootargs (EFI): ")
		for i := uintptr(0); i < bootargsLen; i++ {
			putc(*(*byte)(unsafe.Pointer(bootargsPtr + i)))
		}
		putc('\n')
		return
	}
	n, ok := b.FindNode("/chosen")
	if !ok {
		return
	}
	p, ok := b.Prop(n, "bootargs")
	if !ok || p.Len == 0 {
		return
	}
	bootargsPtr, bootargsLen = p.Ptr, uintptr(p.Len)
	puts("[shim] bootargs: ")
	for i := uintptr(0); i < bootargsLen; i++ {
		c := *(*byte)(unsafe.Pointer(bootargsPtr + i))
		if c == 0 {
			break
		}
		putc(c)
	}
	putc('\n')
}

// Bootargs returns the boot command line (/proc/cmdline).
func Bootargs() string {
	n := uintptr(0)
	for n < bootargsLen && *(*byte)(unsafe.Pointer(bootargsPtr + n)) != 0 {
		n++
	}
	return string(unsafe.Slice((*byte)(unsafe.Pointer(bootargsPtr)), n))
}

var stackCursor uintptr

//go:nosplit
func pushBytes(src, n uintptr) uintptr {
	stackCursor -= n + 1
	for i := uintptr(0); i < n; i++ {
		*(*byte)(unsafe.Pointer(stackCursor + i)) = *(*byte)(unsafe.Pointer(src + i))
	}
	*(*byte)(unsafe.Pointer(stackCursor + n)) = 0
	return stackCursor
}

//go:nosplit
func pushString(s string) uintptr {
	return pushBytes(uintptr(unsafe.Pointer(unsafe.StringData(s))), uintptr(len(s)))
}

//go:nosplit
func hasPrefix(p, n uintptr, pre string) bool {
	if n < uintptr(len(pre)) {
		return false
	}
	for i := 0; i < len(pre); i++ {
		if *(*byte)(unsafe.Pointer(p + uintptr(i))) != pre[i] {
			return false
		}
	}
	return true
}

// parseInt reads a decimal number with an optional '-' (0 if malformed;
// clamped, so that seconds times 1e9 cannot overflow).
//
//go:nosplit
func parseInt(p, n uintptr) int64 {
	neg, i, v := false, uintptr(0), int64(0)
	if n > 0 && *(*byte)(unsafe.Pointer(p)) == '-' {
		neg, i = true, 1
	}
	if i == n {
		return 0
	}
	for ; i < n; i++ {
		c := *(*byte)(unsafe.Pointer(p + i))
		if c < '0' || c > '9' {
			return 0
		}
		if v < 1<<31 {
			v = v*10 + int64(c-'0')
		}
	}
	if neg {
		return -v
	}
	return v
}

//go:nosplit
func buildInitialStack() (uintptr, bool) {
	// Pre-fault the top 64 KiB used for strings/vectors and the start of
	// the runtime's g0 frames.
	for p := uintptr(stackTop - 16*arm64.PageSize); p < stackTop; p += arm64.PageSize {
		if ok, _ := faultIn(p, true); !ok {
			return 0, false
		}
	}
	stackCursor = stackTop - 16
	platform := pushString("aarch64")
	execfn := pushString("/cookie-kernel")
	bootArgv[0] = execfn
	bootArgc, bootEnvc = 1, 0

	// Tokenize bootargs: "shim.*" are shim options, "k=v" become envp, the
	// rest argv (the same split Linux applies for init).
	i := uintptr(0)
	for i < bootargsLen {
		for i < bootargsLen && *(*byte)(unsafe.Pointer(bootargsPtr + i)) == ' ' {
			i++
		}
		s := i
		hasEq := false
		for i < bootargsLen {
			c := *(*byte)(unsafe.Pointer(bootargsPtr + i))
			if c == ' ' || c == 0 {
				break
			}
			if c == '=' {
				hasEq = true
			}
			i++
		}
		n := i - s
		if n == 0 {
			if i < bootargsLen && *(*byte)(unsafe.Pointer(bootargsPtr + i)) == 0 {
				break
			}
			continue
		}
		tok := bootargsPtr + s
		if hasPrefix(tok, n, "shim.") {
			if hasPrefix(tok, n, "shim.prof=1") {
				profOn = true
				profStart(bootRD)
				logs("sampling profiler enabled")
			}
			if hasPrefix(tok, n, "shim.trace=1") {
				traceSyscalls = true
				logs("syscall trace enabled")
			}
			continue
		}
		if hasPrefix(tok, n, "cookie.watchdog=") {
			watchdogBoot(parseInt(tok+16, n-16))
			continue
		}
		if hasPrefix(tok, n, "panic=") {
			panicTimeout = parseInt(tok+6, n-6)
		}
		if hasEq {
			if bootEnvc < maxBootArgs-1 {
				bootEnvp[bootEnvc&(maxBootArgs-1)] = pushBytes(tok, n)
				bootEnvc++
			}
		} else if bootArgc < maxBootArgs-1 {
			bootArgv[bootArgc&(maxBootArgs-1)] = pushBytes(tok, n)
			bootArgc++
		}
	}

	// 16 bytes of AT_RANDOM from FEAT_RNG.
	stackCursor = (stackCursor - 16) &^ 15
	random := stackCursor
	for k := uintptr(0); k < 16; k += 8 {
		v, ok := rndr()
		for !ok && !rngGone(false) {
			v, ok = rndr()
		}
		rngGone(ok)
		if !ok {
			logs("FATAL: no entropy for AT_RANDOM")
			return 0, false
		}
		*(*uint64)(unsafe.Pointer(random + k)) = v
	}

	vdso := vdsoSetup()
	const nauxv = 19 // the auxv() calls below, AT_NULL included
	words := uintptr(1+bootArgc+1+bootEnvc+1) + 2*nauxv
	sp := (stackCursor - words*8) &^ 15
	wcur = sp
	put(uint64(bootArgc))
	for k := 0; k < bootArgc; k++ {
		put(uint64(bootArgv[k&(maxBootArgs-1)]))
	}
	put(0)
	for k := 0; k < bootEnvc; k++ {
		put(uint64(bootEnvp[k&(maxBootArgs-1)]))
	}
	put(0)
	auxv(3, bi(biELFPhdr))  // AT_PHDR
	auxv(4, 56)             // AT_PHENT
	auxv(5, bi(biELFPhnum)) // AT_PHNUM
	auxv(6, arm64.PageSize) // AT_PAGESZ
	auxv(7, 0)              // AT_BASE (no interpreter)
	auxv(8, 0)              // AT_FLAGS
	auxv(9, uint64(elfEntry))
	auxv(11, 0) // AT_UID
	auxv(12, 0) // AT_EUID
	auxv(13, 0) // AT_GID
	auxv(14, 0) // AT_EGID
	auxv(15, uint64(platform))
	auxv(16, hwcap)
	auxv(17, 100) // AT_CLKTCK (USER_HZ)
	auxv(23, 0)   // AT_SECURE
	auxv(25, uint64(random))
	auxv(31, uint64(execfn)) // AT_EXECFN
	if vdso != 0 {
		auxv(33, uint64(vdso)) // AT_SYSINFO_EHDR: the runtime domain's vDSO (vdso.go)
	} else {
		auxv(1, 0) // AT_IGNORE: no vDSO (never a fake AT_SYSINFO_EHDR)
	}
	auxv(0, 0) // AT_NULL
	if wcur > stackCursor {
		return 0, false
	}
	logDec("initial stack argc=", uint64(bootArgc))
	return sp, true
}

var wcur uintptr

//go:nosplit
func put(v uint64) {
	*(*uint64)(unsafe.Pointer(wcur)) = v
	wcur += 8
}

//go:nosplit
func auxv(tag, val uint64) {
	put(tag)
	put(val)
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
