package shim

import (
	"unsafe"

	"cookie/arch/arm64"
)

// Linux errno values (asm-generic/errno-base.h, errno.h).
const (
	EPERM     = 1
	ENOENT    = 2
	ESRCH     = 3
	EBADF     = 9
	EAGAIN    = 11
	ENOMEM    = 12
	EACCES    = 13
	EFAULT    = 14
	ENODEV    = 19
	EINTR     = 4
	EINVAL    = 22
	ENOSYS    = 38
	ETIMEDOUT = 110
)

//go:nosplit
func negErrno(e int) uint64 { return uint64(-int64(e)) }

//go:nosplit
func setRet(ctx uintptr, v uint64) { ctxSetReg(ctx, 0, v) }

// Linux/arm64 syscall numbers (asm-generic/unistd.h) serviced by the shim.
const (
	sysEventfd2         = 19
	sysEpollCreate1     = 20
	sysEpollCtl         = 21
	sysEpollPwait       = 22
	sysFcntl            = 25
	sysOpenat           = 56
	sysClose            = 57
	sysRead             = 63
	sysWrite            = 64
	sysExit             = 93
	sysExitGroup        = 94
	sysFutexNR          = 98
	sysNanosleep        = 101
	sysClockGettime     = 113
	sysSchedGetaffinity = 123
	sysSchedYield       = 124
	sysKill             = 129
	sysTgkill           = 131
	sysSigaltstack      = 132
	sysRtSigaction      = 134
	sysRtSigprocmask    = 135
	sysRtSigreturn      = 139
	sysPrctl            = 167
	sysGetpid           = 172
	sysGettid           = 178
	sysMunmap           = 215
	sysCloneNR          = 220
	sysMmap             = 222
	sysMprotect         = 226
	sysMadvise          = 233
	sysGetrandom        = 278

	maxSyscall = 512
)

var (
	syscallCount  [maxSyscall]uint64
	enosysCount   [maxSyscall]uint64
	traceSyscalls bool
	totalSyscalls uint64
)

// handleSyscall services an SVC from the runtime domain (EL1t).
//
//go:nosplit
func handleSyscall(ctx uintptr) {
	nr := ctxReg(ctx, 8)
	totalSyscalls++
	if nr < maxSyscall {
		syscallCount[nr&(maxSyscall-1)]++
	}
	var a0, a1, a2 uint64
	if traceSyscalls {
		a0, a1, a2 = ctxReg(ctx, 0), ctxReg(ctx, 1), ctxReg(ctx, 2)
	}
	tid := th(cur).tid
	th(cur).sysX0 = ctxReg(ctx, 0)
	switch nr {
	case sysWrite:
		sysWriteImpl(ctx)
	case sysRead:
		sysReadImpl(ctx)
	case sysOpenat:
		sysOpenatImpl(ctx)
	case sysClose:
		sysCloseImpl(ctx)
	case sysFcntl:
		sysFcntlImpl(ctx)
	case sysMmap:
		sysMmapImpl(ctx)
	case sysMunmap:
		sysMunmapImpl(ctx)
	case sysMadvise:
		sysMadviseImpl(ctx)
	case sysMprotect:
		sysMprotectImpl(ctx)
	case sysCloneNR:
		sysClone(ctx)
	case sysExit:
		sysExitThread(ctx)
	case sysExitGroup:
		shutdown(int(int32(ctxReg(ctx, 0))), "exit_group")
	case sysFutexNR:
		sysFutex(ctx)
	case sysNanosleep:
		sysNanosleepImpl(ctx)
	case sysClockGettime:
		sysClockGettimeImpl(ctx)
	case sysSchedYield:
		setRet(ctx, 0)
		th(cur).state = tsRunnable // trapDispatch picks the next thread round-robin
	case sysSchedGetaffinity:
		sysSchedGetaffinityImpl(ctx)
	case sysGetpid:
		setRet(ctx, runtimePID)
	case sysGettid:
		setRet(ctx, uint64(th(cur).tid))
	case sysRtSigaction:
		sysRtSigactionImpl(ctx)
	case sysRtSigprocmask:
		sysRtSigprocmaskImpl(ctx)
	case sysSigaltstack:
		sysSigaltstackImpl(ctx)
	case sysTgkill:
		sysTgkillImpl(ctx)
	case sysKill:
		sysKillImpl(ctx)
	case sysGetrandom:
		sysGetrandomImpl(ctx)
	case sysEpollCreate1:
		sysEpollCreate1Impl(ctx)
	case sysEpollCtl:
		sysEpollCtlImpl(ctx)
	case sysEpollPwait:
		sysEpollPwaitImpl(ctx)
	case sysEventfd2:
		sysEventfd2Impl(ctx)
	case sysPrctl:
		sysPrctlImpl(ctx)
	case sysRtSigreturn:
		if why := sysRtSigreturnImpl(ctx); why != "" {
			forceSignal(sigSEGV, siKernel, 0, why)
		}
	default:
		setRet(ctx, negErrno(ENOSYS))
		noteUnsupported(nr, ctxField(ctx, ctxELR))
	}
	if traceSyscalls {
		puts("[trace] tid=")
		putDec(uint64(tid))
		puts(" nr=")
		putDec(nr)
		puts(" (")
		putHex(a0)
		puts(", ")
		putHex(a1)
		puts(", ")
		putHex(a2)
		puts(") = ")
		// The issuing thread may have blocked; its x0 is final once it runs again.
		putInt(int64(ctxReg(ctx, 0)))
		putc('\n')
	}
}

// noteUnsupported logs the first occurrence of an unsupported request.
//
//go:nosplit
func noteUnsupported(nr uint64, detail uint64) {
	i := int(nr & (maxSyscall - 1))
	enosysCount[i]++
	if enosysCount[i] == 1 {
		puts("[shim] UNSUPPORTED syscall nr=")
		putDec(nr)
		puts(" detail=")
		putHex(detail)
		putc('\n')
	}
}

// openat: the runtime domain has an empty file namespace in M00, so every
// path lookup fails with ENOENT. The path is logged for the contract trace.
//
//go:nosplit
func sysOpenatImpl(ctx uintptr) {
	path := uintptr(ctxReg(ctx, 1))
	var n uintptr
	for {
		if n >= 4096 {
			setRet(ctx, negErrno(36)) // ENAMETOOLONG
			return
		}
		if !accessOK(path+n, 1, false) {
			setRet(ctx, negErrno(EFAULT))
			return
		}
		if *(*byte)(unsafe.Pointer(path + n)) == 0 {
			break
		}
		n++
	}
	if n == 0 {
		setRet(ctx, negErrno(ENOENT))
		return
	}
	puts("[shim] openat ENOENT: ")
	for i := uintptr(0); i < n; i++ {
		putc(*(*byte)(unsafe.Pointer(path + i)))
	}
	putc('\n')
	setRet(ctx, negErrno(ENOENT))
}

// ---------------------------------------------------------------------------
// Memory syscalls
// ---------------------------------------------------------------------------

const (
	mapShared         = 0x01
	mapPrivate        = 0x02
	mapType           = 0x0f
	mapFixed          = 0x10
	mapAnonymous      = 0x20
	mapFixedNoReplace = 0x100000

	madvNormal     = 0
	madvRandom     = 1
	madvSequential = 2
	madvWillneed   = 3
	madvDontneed   = 4
	madvFree       = 8
	madvHugepage   = 14
	madvNohugepage = 15
	madvCollapse   = 25
)

var mmaps, munmaps, madvises uint64

//go:nosplit
func pageAlignUp(n uintptr) (uintptr, bool) {
	r := (n + arm64.PageSize - 1) &^ (arm64.PageSize - 1)
	return r, r >= n
}

//go:nosplit
func sysMmapImpl(ctx uintptr) {
	addr := uintptr(ctxReg(ctx, 0))
	length := uintptr(ctxReg(ctx, 1))
	prot := uint32(ctxReg(ctx, 2))
	flags := uint32(ctxReg(ctx, 3))
	fd := int32(ctxReg(ctx, 4))
	mmaps++
	if length == 0 {
		setRet(ctx, negErrno(EINVAL))
		return
	}
	n, ok := pageAlignUp(length)
	if !ok || n > userVALimit {
		setRet(ctx, negErrno(ENOMEM))
		return
	}
	t := flags & mapType
	if t != mapShared && t != mapPrivate && t != 0x03 /* MAP_SHARED_VALIDATE */ {
		setRet(ctx, negErrno(EINVAL))
		return
	}
	if flags&mapAnonymous == 0 {
		// No file objects exist in the runtime domain; the console is not mappable.
		if fd >= 0 && fd < 3 && fdValid(uint64(fd)) {
			setRet(ctx, negErrno(ENODEV))
		} else {
			setRet(ctx, negErrno(EBADF))
		}
		return
	}
	if prot&^(protRead|protWrite|protExec) != 0 {
		setRet(ctx, negErrno(EINVAL))
		return
	}
	if prot&protExec != 0 {
		// Runtime-domain policy: no new executable memory after boot (W^X).
		setRet(ctx, negErrno(EPERM))
		noteUnsupported(sysMmap, uint64(prot))
		return
	}
	fixed := flags&mapFixed != 0
	noReplace := flags&mapFixedNoReplace != 0
	if fixed || noReplace {
		if addr&(arm64.PageSize-1) != 0 {
			setRet(ctx, negErrno(EINVAL))
			return
		}
		if addr < mmapMinAddr || addr+n > userVALimit || addr+n < addr {
			setRet(ctx, negErrno(ENOMEM))
			return
		}
		if noReplace && !fixed && !rangeFree(addr, addr+n) {
			setRet(ctx, negErrno(17)) // EEXIST
			return
		}
		if !vmaCarve(addr, addr+n) {
			setRet(ctx, negErrno(ENOMEM))
			return
		}
	} else {
		hint := addr &^ (arm64.PageSize - 1)
		if hint != 0 && rangeFree(hint, hint+n) {
			addr = hint
		} else {
			addr = findFree(n)
			if addr == 0 {
				setRet(ctx, negErrno(ENOMEM))
				return
			}
		}
	}
	if !vmaAdd(addr, addr+n, prot, vmaAnon) {
		setRet(ctx, negErrno(ENOMEM))
		return
	}
	// Pages are zero-filled on first touch (demand paging in trap.go).
	setRet(ctx, uint64(addr))
}

//go:nosplit
func sysMunmapImpl(ctx uintptr) {
	addr := uintptr(ctxReg(ctx, 0))
	length := uintptr(ctxReg(ctx, 1))
	munmaps++
	n, ok := pageAlignUp(length)
	if addr&(arm64.PageSize-1) != 0 || length == 0 || !ok || addr+n < addr || addr+n > userVALimit {
		setRet(ctx, negErrno(EINVAL))
		return
	}
	if !vmaCarve(addr, addr+n) {
		setRet(ctx, negErrno(ENOMEM))
		return
	}
	setRet(ctx, 0)
}

//go:nosplit
func sysMadviseImpl(ctx uintptr) {
	addr := uintptr(ctxReg(ctx, 0))
	length := uintptr(ctxReg(ctx, 1))
	advice := ctxReg(ctx, 2)
	madvises++
	n, ok := pageAlignUp(length)
	if addr&(arm64.PageSize-1) != 0 || !ok || addr+n < addr {
		setRet(ctx, negErrno(EINVAL))
		return
	}
	switch advice {
	case madvNormal, madvRandom, madvSequential, madvWillneed:
		setRet(ctx, 0) // pure hints
		return
	case madvHugepage, madvNohugepage, madvCollapse:
		// No transparent huge pages (equivalent to CONFIG_TRANSPARENT_HUGEPAGE=n).
		setRet(ctx, negErrno(EINVAL))
		return
	case madvDontneed, madvFree:
	default:
		setRet(ctx, negErrno(EINVAL))
		noteUnsupported(sysMadvise, advice)
		return
	}
	// Every page in the range must be mapped (Linux returns ENOMEM otherwise).
	for p := addr; p < addr+n; {
		i := findVMA(p)
		if i < 0 {
			setRet(ctx, negErrno(ENOMEM))
			return
		}
		p = vmaAt(i).end
	}
	// DONTNEED on private anonymous memory: drop the frames; the next touch
	// observes zero-filled pages. FREE is implemented with the same (allowed,
	// stricter) semantics.
	releaseRange(addr, addr+n)
	setRet(ctx, 0)
}

//go:nosplit
func sysMprotectImpl(ctx uintptr) {
	addr := uintptr(ctxReg(ctx, 0))
	length := uintptr(ctxReg(ctx, 1))
	prot := uint32(ctxReg(ctx, 2))
	n, ok := pageAlignUp(length)
	if addr&(arm64.PageSize-1) != 0 || !ok || addr+n < addr || prot&^(protRead|protWrite|protExec) != 0 {
		setRet(ctx, negErrno(EINVAL))
		return
	}
	// Not needed by the observed M00 runtime contract; reported, not faked.
	setRet(ctx, negErrno(ENOSYS))
	noteUnsupported(sysMprotect, uint64(prot))
}

// ---------------------------------------------------------------------------
// Time
// ---------------------------------------------------------------------------

//go:nosplit
func readTimespec(p uintptr) (sec, nsec int64, ok bool) {
	if !accessOK(p, 16, false) {
		return 0, 0, false
	}
	return *(*int64)(unsafe.Pointer(p)), *(*int64)(unsafe.Pointer(p + 8)), true
}

//go:nosplit
func sysClockGettimeImpl(ctx uintptr) {
	id := int64(ctxReg(ctx, 0))
	tsp := uintptr(ctxReg(ctx, 1))
	var ns uint64
	switch id {
	case 0, 5: // CLOCK_REALTIME, CLOCK_REALTIME_COARSE
		ns = realtimeBase + monoNs()
	case 1, 4, 6, 7: // MONOTONIC, MONOTONIC_RAW, MONOTONIC_COARSE, BOOTTIME (no suspend)
		ns = monoNs()
	case 2: // CLOCK_PROCESS_CPUTIME_ID: all live threads + exited threads
		accountCur(monoTicks())
		t := deadCPUTicks
		for i := 0; i < slotHi; i++ {
			if th(i).state != tsFree {
				t += th(i).cpuTicks
			}
		}
		ns = ticksToNs(t)
	case 3: // CLOCK_THREAD_CPUTIME_ID
		accountCur(monoTicks())
		ns = ticksToNs(th(cur).cpuTicks)
	default:
		// Dynamic per-thread/process clock ids (negative, from
		// pthread_getcpuclockid/clock_getcpuclockid) are not supported yet.
		setRet(ctx, negErrno(EINVAL))
		noteUnsupported(sysClockGettime, uint64(id))
		return
	}
	if !accessOK(tsp, 16, true) {
		setRet(ctx, negErrno(EFAULT))
		return
	}
	*(*int64)(unsafe.Pointer(tsp)) = int64(ns / 1000000000)
	*(*int64)(unsafe.Pointer(tsp + 8)) = int64(ns % 1000000000)
	setRet(ctx, 0)
}

var sleeps uint64

//go:nosplit
func sysNanosleepImpl(ctx uintptr) {
	sec, nsec, ok := readTimespec(uintptr(ctxReg(ctx, 0)))
	if !ok {
		setRet(ctx, negErrno(EFAULT))
		return
	}
	if sec < 0 || nsec < 0 || nsec >= 1000000000 {
		setRet(ctx, negErrno(EINVAL))
		return
	}
	sleeps++
	d := arm64.ReadCNTVCT() + nsToTicks(uint64(sec)*1000000000+uint64(nsec))
	if d == 0 {
		d = 1
	}
	t := th(cur)
	t.deadline = d
	setRet(ctx, 0)
	block(tsSleep)
}

// ---------------------------------------------------------------------------
// Scheduling / identity
// ---------------------------------------------------------------------------

//go:nosplit
func threadByTID(tid int64) *thread {
	for i := 0; i < slotHi; i++ {
		t := th(i)
		if t.state != tsFree && int64(t.tid) == tid {
			return t
		}
	}
	return nil
}

//go:nosplit
func tidExists(tid int64) bool {
	for i := 0; i < slotHi; i++ {
		t := th(i)
		if t.state != tsFree && int64(t.tid) == tid {
			return true
		}
	}
	return false
}

//go:nosplit
func sysSchedGetaffinityImpl(ctx uintptr) {
	pid := int64(int32(ctxReg(ctx, 0)))
	size := uintptr(ctxReg(ctx, 1))
	mask := uintptr(ctxReg(ctx, 2))
	if pid != 0 && !tidExists(pid) {
		setRet(ctx, negErrno(ESRCH))
		return
	}
	if size < 8 || size&7 != 0 {
		setRet(ctx, negErrno(EINVAL))
		return
	}
	if !accessOK(mask, 8, true) {
		setRet(ctx, negErrno(EFAULT))
		return
	}
	*(*uint64)(unsafe.Pointer(mask)) = onlineCPUMask
	setRet(ctx, 8)
}

var onlineCPUMask uint64 = 1 // bit n = CPU index n online (set by smpInit/bootInit)

// ---------------------------------------------------------------------------
// Signals: state is real (actions, masks, altstacks); delivery is not
// implemented in M00 and is reported as unsupported, never faked.
// ---------------------------------------------------------------------------

type kSigaction struct {
	handler, flags, restorer, mask uint64
}

var sigactions [128]kSigaction

const unblockable = 1<<(9-1) | 1<<(19-1) // SIGKILL, SIGSTOP

//go:nosplit
func sysRtSigactionImpl(ctx uintptr) {
	sig := int64(int32(ctxReg(ctx, 0)))
	act := uintptr(ctxReg(ctx, 1))
	oact := uintptr(ctxReg(ctx, 2))
	size := ctxReg(ctx, 3)
	if size != 8 || sig < 1 || sig > 64 {
		setRet(ctx, negErrno(EINVAL))
		return
	}
	if act != 0 && (sig == 9 || sig == 19) {
		setRet(ctx, negErrno(EINVAL))
		return
	}
	if act != 0 && !accessOK(act, 32, false) || oact != 0 && !accessOK(oact, 32, true) {
		setRet(ctx, negErrno(EFAULT))
		return
	}
	s := &sigactions[uint64(sig)&127] // sig in [1,64]
	old := *s
	if act != 0 {
		s.handler = *(*uint64)(unsafe.Pointer(act))
		s.flags = *(*uint64)(unsafe.Pointer(act + 8))
		s.restorer = *(*uint64)(unsafe.Pointer(act + 16))
		s.mask = *(*uint64)(unsafe.Pointer(act + 24)) &^ unblockable
	}
	if act != 0 && handlerIgnored(sig) {
		flushPending(sig)
	}
	if oact != 0 {
		*(*uint64)(unsafe.Pointer(oact)) = old.handler
		*(*uint64)(unsafe.Pointer(oact + 8)) = old.flags
		*(*uint64)(unsafe.Pointer(oact + 16)) = old.restorer
		*(*uint64)(unsafe.Pointer(oact + 24)) = old.mask
	}
	setRet(ctx, 0)
}

//go:nosplit
func sysRtSigprocmaskImpl(ctx uintptr) {
	how := ctxReg(ctx, 0)
	set := uintptr(ctxReg(ctx, 1))
	oset := uintptr(ctxReg(ctx, 2))
	if ctxReg(ctx, 3) != 8 {
		setRet(ctx, negErrno(EINVAL))
		return
	}
	if set != 0 && !accessOK(set, 8, false) || oset != 0 && !accessOK(oset, 8, true) {
		setRet(ctx, negErrno(EFAULT))
		return
	}
	t := th(cur)
	old := t.sigmask
	if set != 0 {
		v := *(*uint64)(unsafe.Pointer(set))
		switch how {
		case 0: // SIG_BLOCK
			t.sigmask |= v
		case 1: // SIG_UNBLOCK
			t.sigmask &^= v
		case 2: // SIG_SETMASK
			t.sigmask = v
		default:
			setRet(ctx, negErrno(EINVAL))
			return
		}
		t.sigmask &^= unblockable
	}
	if oset != 0 {
		*(*uint64)(unsafe.Pointer(oset)) = old
	}
	setRet(ctx, 0)
}

//go:nosplit
func sysSigaltstackImpl(ctx uintptr) {
	ss := uintptr(ctxReg(ctx, 0))
	oss := uintptr(ctxReg(ctx, 1))
	if ss != 0 && !accessOK(ss, 24, false) || oss != 0 && !accessOK(oss, 24, true) {
		setRet(ctx, negErrno(EFAULT))
		return
	}
	t := th(cur)
	osp, oflags, osize := t.altSP, t.altFlags, t.altSize
	if ss != 0 {
		sp := *(*uint64)(unsafe.Pointer(ss))
		flags := uint64(*(*uint32)(unsafe.Pointer(ss + 8)))
		size := *(*uint64)(unsafe.Pointer(ss + 16))
		if onAltStack(t, ctxField(ctx, ctxSP)) {
			setRet(ctx, negErrno(EPERM)) // cannot change the stack in use
			return
		}
		if flags&^(ssDisable|ssAutodisarm|ssOnstack) != 0 {
			setRet(ctx, negErrno(EINVAL))
			return
		}
		flags &^= ssOnstack // accepted and ignored, as Linux
		if flags&ssDisable != 0 {
			t.altSP, t.altSize, t.altFlags = 0, 0, ssDisable
		} else {
			if size < 5120 { // MINSIGSTKSZ (arm64)
				setRet(ctx, negErrno(ENOMEM))
				return
			}
			t.altSP, t.altSize, t.altFlags = sp, size, flags
		}
	}
	if oss != 0 {
		*(*uint64)(unsafe.Pointer(oss)) = osp
		f := uint32(oflags)
		if osize == 0 || oflags&ssDisable != 0 {
			f = ssDisable
		} else if onAltStack(t, ctxField(ctx, ctxSP)) {
			f |= ssOnstack
		}
		*(*uint32)(unsafe.Pointer(oss + 8)) = f
		*(*uint32)(unsafe.Pointer(oss + 12)) = 0
		*(*uint64)(unsafe.Pointer(oss + 16)) = osize
	}
	setRet(ctx, 0)
}

//go:nosplit
func sysTgkillImpl(ctx uintptr) {
	tgid := int64(int32(ctxReg(ctx, 0)))
	tid := int64(int32(ctxReg(ctx, 1)))
	sig := int64(int32(ctxReg(ctx, 2)))
	if tgid <= 0 || tid <= 0 || sig < 0 || sig > 64 {
		setRet(ctx, negErrno(EINVAL))
		return
	}
	t := threadByTID(tid)
	if tgid != runtimePID || t == nil {
		setRet(ctx, negErrno(ESRCH))
		return
	}
	if sig == 0 {
		setRet(ctx, 0) // existence/permission probe
		return
	}
	setRet(ctx, sendSignal(t, sig))
}

// kill(2): the runtime domain is the only process and the only member of
// process group 1. pid -1 means "every process except init and the caller"
// and so has no target here.
//
//go:nosplit
func sysKillImpl(ctx uintptr) {
	pid := int64(int32(ctxReg(ctx, 0)))
	sig := int64(int32(ctxReg(ctx, 1)))
	if sig < 0 || sig > 64 {
		setRet(ctx, negErrno(EINVAL))
		return
	}
	if pid != runtimePID && pid != 0 {
		setRet(ctx, negErrno(ESRCH))
		return
	}
	if sig == 0 {
		setRet(ctx, 0)
		return
	}
	setRet(ctx, sendSignal(nil, sig))
}

// ---------------------------------------------------------------------------
// Misc
// ---------------------------------------------------------------------------

var rngBytes uint64

//go:nosplit
func sysGetrandomImpl(ctx uintptr) {
	buf := uintptr(ctxReg(ctx, 0))
	n := uintptr(ctxReg(ctx, 1))
	flags := ctxReg(ctx, 2)
	const grndNonblock, grndRandom, grndInsecure = 1, 2, 4
	if flags&^(grndNonblock|grndRandom|grndInsecure) != 0 || flags&(grndRandom|grndInsecure) == grndRandom|grndInsecure {
		setRet(ctx, negErrno(EINVAL))
		return
	}
	if n > 33554431 {
		n = 33554431
	}
	if !accessOK(buf, n, true) {
		setRet(ctx, negErrno(EFAULT))
		return
	}
	// A call that waited goes on where it was. Only for the same buffer: a
	// different one must never count bytes as filled that are not.
	t := th(cur)
	var i uintptr
	if t.rngDone != 0 && t.rngBuf == buf && t.rngLen == n {
		i = t.rngDone
	}
	t.rngDone = 0
	from := i
	for i < n {
		v, ok := rndr()
		if !ok {
			break
		}
		for k := 0; k < 8 && i < n; k++ {
			*(*byte)(unsafe.Pointer(buf + i)) = byte(v >> (8 * uint(k)))
			i++
		}
	}
	rngBytes += uint64(i - from)
	gone := rngGone(i > from || i == n)
	if i == n || flags&grndNonblock != 0 && i > 0 {
		setRet(ctx, uint64(i))
		return
	}
	if gone {
		fatalMsg("the entropy source stopped answering; seconds waited", rngPatience)
	}
	if flags&grndNonblock != 0 {
		setRet(ctx, negErrno(EAGAIN))
		return
	}
	// Without GRND_NONBLOCK the call waits until it has everything (Go ends
	// the program if it fails): the thread gives up its turn and issues the
	// SVC again.
	t.rngBuf, t.rngLen, t.rngDone = buf, n, i
	ctxSetField(ctx, ctxELR, ctxField(ctx, ctxELR)-4)
	t.state = tsRunnable
}

// rndr: see entropy.go.

//go:nosplit
func sysPrctlImpl(ctx uintptr) {
	option := ctxReg(ctx, 0)
	const prSetVMA = 0x53564d41
	if option == prSetVMA {
		// Equivalent to CONFIG_ANON_VMA_NAME=n: the runtime disables naming on EINVAL.
		setRet(ctx, negErrno(EINVAL))
		return
	}
	setRet(ctx, negErrno(EINVAL))
	noteUnsupported(sysPrctl, option)
}
