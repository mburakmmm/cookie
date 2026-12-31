package shim

import (
	"runtime"
	"unsafe"

	"cookie/arch"
)

// Bootinfo layout (mirror of arch/boot/bootinfo.h; layout_arm64_test.go).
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
	// Per-CPU trap stack with an unmapped guard page below it.
	trapStackBase  = 0xfffff00000000000
	trapStackPages = 16

	maxBootArgs = 32
)

var (
	bootInfo uintptr
	hwcap    uint64
	bootArgv [maxBootArgs]uintptr
	bootEnvp [maxBootArgs]uintptr
	bootArgc int
	bootEnvc int
	elfEntry uintptr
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
	logs("Cookie Shim (stock Go linux/" + runtime.GOARCH + " runtime host)")
	if rc := bootInitPlatform(); rc != 0 {
		fatalMsg("shim boot initialisation failed, code", uint64(rc))
	}
	if !cowInit() || !groupInit() {
		fatalMsg("no memory for the frame counters", 0)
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

// bootInitRuntime finishes the runtime domain once all CPUs are up.
//
//go:nosplit
func bootInitRuntime() uintptr {
	wxCheck(rtRoot)
	if kRoot != rtRoot {
		wxCheck(kRoot)
	}
	userInit(true) // user access control and copy fixup PCs (M03)
	// Drop the stub's identity mapping from TTBR0 (2 MiB blocks).
	if !unmapIdentity(uintptr(bi(biIdentStart)), uintptr(bi(biIdentEnd))) {
		logs("FATAL: identity map removal failed")
		return 8
	}

	if !bootTrapStack() {
		return 9
	}

	// Main thread stack + Linux initial process stack.
	if !vmaAdd(stackTop-stackSize, stackTop, protRead|protWrite, vmaStack) {
		return 10
	}
	parseBootargs()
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
	setState(t, tsRunning)
	t.altFlags = 2 // SS_DISABLE
	t.cpu = 0
	cur = 0
	liveThreads, maxLive = 1, 1
	slotHi = 1
	enterRuntime(uintptr(unsafe.Pointer(t)), elfEntry, sp)
	arch.SetThread(uint64(uintptr(unsafe.Pointer(t))))
	now := monoTicks()
	cpuAt(0).cur, cpuAt(0).curAcct, cpuAt(0).runStart, cpuAt(0).sliceEnd = 0, true, now, now+sliceTicks
	arch.Barrier()
	*(*uint32)(unsafe.Pointer(&schedReady)) = 1
	arch.Barrier()

	logHex("entering stock Go runtime at ELF entry ", uint64(elfEntry))
	return 0
}

// bootTrapStack maps the boot CPU's trap stack, once.
//
//go:nosplit
func bootTrapStack() bool {
	if bi(biOutTrapSP) != 0 {
		return true
	}
	top, ok := mapTrapStack(0)
	biSet(biOutTrapSP, uint64(top))
	return ok
}

// bootSegments records the runtime domain's VMAs: the ELF segments as loaded
// by the stub.
//
//go:nosplit
func bootSegments() bool {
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
			return false
		}
	}
	elfEntry = uintptr(bi(biELFEntry))
	return true
}

// unmapIdentity clears 2 MiB block entries in TTBR0 for [start, end).
//
//go:nosplit
func unmapIdentity(start, end uintptr) bool {
	for va := start; va < end; va += 2 << 20 {
		table := rtRoot
		for level := uintptr(0); level < 2; level++ {
			d := *pteAt(table, va>>(39-9*level))
			if d&arch.PTEValid == 0 || arch.PTEBlock(d) {
				return false
			}
			table = uintptr(d & arch.PTEAddrMask)
		}
		e := pteAt(table, va>>21)
		if *e&arch.PTEValid == 0 || !arch.PTEBlock(*e) {
			return false
		}
		*e = 0
	}
	flushAll()
	flushDone()
	return true
}

// ---------------------------------------------------------------------------
// Initial process stack (the Linux ELF ABI): argc, argv[], NULL, envp[],
// NULL, auxv pairs, AT_NULL; strings and AT_RANDOM bytes above.
// ---------------------------------------------------------------------------

var bootargsPtr, bootargsLen uintptr

//go:nosplit
func parseBootargs() {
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
	if bootargsPtr, bootargsLen = firmwareBootargs(); bootargsLen == 0 {
		return
	}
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
	for p := uintptr(stackTop - 16*arch.PageSize); p < stackTop; p += arch.PageSize {
		if ok, _ := faultIn(p, true); !ok {
			return 0, false
		}
	}
	stackCursor = stackTop - 16
	platform := pushString(platformName)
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
				profStart()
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
	auxv(6, arch.PageSize)  // AT_PAGESZ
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
