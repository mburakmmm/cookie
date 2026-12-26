package shim

import (
	"unsafe"

	"cookie/arch/arm64"
	"cookie/platform/gicv3"
)

// ---------------------------------------------------------------------------
// EL0 processes (M03, ADR-0004). The shim owns only the mechanisms:
//   - address spaces: a root table per process whose upper-half L0 entries
//     are shared with the runtime root (kernel mappings, EL1-only, global),
//     user pages tagged with the process ASID (= mm index), always PXN;
//   - user tasks: thread-table entries that run at EL0 with their own TTBR0,
//     scheduled by the same arbitration layer as the runtime's Ms;
//   - upcalls: every synchronous exception from EL0 (SVC, abort, undefined
//     instruction, ...) parks the task in tsUpcall, queues it and wakes the
//     kernel's dispatcher through a futex on upcallSeq. The kernel (normal
//     Go, kernel/linux) services it and calls Resume.
// Everything about Linux semantics (VMAs, ELF, syscalls, signals,
// credentials, fds) lives in the kernel. EL0 never reaches the runtime's
// private syscall contract (handleSyscall serves only EL1t SVCs).
// ---------------------------------------------------------------------------

const (
	// mm 0 = runtime domain (ASID 0); 1..255 processes. The index is the
	// ASID: TCR_EL1.AS=0 (boot.S) gives 8-bit ASIDs, so 256 is the most
	// without ASID recycling. A power of two (mmAt masks).
	maxMMs = 256

	tsUpcall  = 8 // user task waiting for the kernel
	tsStopped = 9 // created, not started yet

	// Upcall kinds (UserRegs.Kind).
	UpSyscall   = 1 // SVC from EL0
	UpFault     = 2 // any other synchronous exception from EL0 (ESR/FAR in regs)
	UpInterrupt = 3 // the kernel asked to see the task (Kick): signals, exit
	UpAsync     = 4 // SError/FIQ taken from EL0

	userSPSR = 0 // EL0t, D/A/I/F unmasked

	ProtRead  = 1
	ProtWrite = 2
	ProtExec  = 4
)

type mmState struct {
	root  uintptr
	used  bool
	pages uint64
}

var (
	mms       [maxMMs]mmState
	upRing    [maxThreads]int32
	upHead    uint64 // consumer
	upTail    uint64 // producer
	upcallSeq uint32 // futex word: bumped on every upcall
	upcalls   uint64
	userPages uint64

	copyFromPC, copyToPC, copyFaultPC uintptr
	panEnabled                        bool
	runtimeSPSRv                      uint64 = runtimeSPSR
)

//go:nosplit
func mmAt(i int) *mmState { return &mms[i&(maxMMs-1)] }

// mmTTBR is the TTBR0 value of address space i.
//
//go:nosplit
func mmTTBR(i int) uint64 {
	if i <= 0 || i >= maxMMs {
		return uint64(ttbr0Root)
	}
	return uint64(mmAt(i).root) | uint64(i)<<48
}

// threadTTBR: a user task runs in its process; a runtime thread in the
// runtime root, or in the process it is copying from/to (copyMM).
//
//go:nosplit
func threadTTBR(t *thread) uint64 {
	if t.user {
		return mmTTBR(t.mm)
	}
	return mmTTBR(t.copyMM)
}

// propagateKernelL0 copies a new runtime-root L0 entry into every process
// root (the upper half is shared).
//
//go:nosplit
func propagateKernelL0(idx uintptr, desc uint64) {
	for i := 1; i < maxMMs; i++ {
		if m := mmAt(i); m.used {
			*pteAt(m.root, idx) = desc
		}
	}
	arm64.PTEStoreBarrier()
}

//go:nosplit
func attrUser(prot int) uint64 {
	a := uint64(arm64.PTEValid | arm64.PTETable | arm64.PTEAttrIdx1 | arm64.PTESHInner | arm64.PTEAF |
		arm64.PTENG | arm64.PTEAPUser | arm64.PTEPXN)
	if prot&ProtWrite == 0 {
		a |= arm64.PTEAPRO
	}
	if prot&ProtExec == 0 {
		a |= arm64.PTEUXN
	}
	return a
}

// copyFaultFixup redirects a fault of an LDTRB/STTRB inside the user-copy
// routines to their fault exit. Called from handleDataAbort.
//
//go:nosplit
func copyFaultFixup(ctx uintptr) bool {
	elr := uintptr(ctxField(ctx, ctxELR))
	inFrom := elr >= copyFromPC && elr < copyFromPC+64
	inTo := elr >= copyToPC && elr < copyToPC+64
	if copyFromPC == 0 || !inFrom && !inTo {
		return false
	}
	insn := *(*uint32)(unsafe.Pointer(elr))
	if insn&arm64.InsnLDTRBMask != arm64.InsnLDTRB && insn&arm64.InsnLDTRBMask != arm64.InsnSTTRB {
		return false // e.g. the kernel-side store demand-faulting: normal path
	}
	ctxSetField(ctx, ctxELR, uint64(copyFaultPC))
	userCopyFaults++
	return true
}

var userCopyFaults uint64

// userInit runs on each CPU once the MMU is up: PAN when available.
//
//go:nosplit
func userInit(boot bool) {
	if boot {
		copyFromPC, copyToPC, copyFaultPC = arm64.CopyUserPCs()
	}
	arm64.EnableEL0Access()
	if (arm64.ReadIDAA64MMFR1()>>20)&0xf != 0 {
		arm64.EnablePAN()
		if boot {
			panEnabled = true
			runtimeSPSRv = runtimeSPSR | 1<<22 // PSTATE.PAN in every runtime thread
		}
	}
}

// userTrap handles a synchronous (or SError) exception taken from EL0.
//
//go:nosplit
func userTrap(ctx uintptr, async bool) {
	t := th(cur)
	if !t.user {
		fatalCtx("lower-EL exception while a runtime thread is current", ctx)
	}
	kind := uint32(UpFault)
	if async {
		kind = UpAsync
	} else if (ctxField(ctx, ctxESR)>>26)&0x3f == arm64.ECSVC64 {
		kind = UpSyscall
	}
	upcall(t, kind)
}

// upcall parks t for the kernel and wakes the dispatcher.
//
//go:nosplit
func upcall(t *thread, kind uint32) {
	t.upKind = kind
	t.state = tsUpcall
	t.upAt = monoTicks()
	upRing[upTail&(maxThreads-1)] = int32(threadIndex(t))
	upTail++
	upcalls++
	upcallSeq++
	for i := 0; i < slotHi; i++ {
		w := th(i)
		if w.state == tsFutex && w.futex == uintptr(unsafe.Pointer(&upcallSeq)) {
			w.upAt = monoTicks() // dispatcher wake latency (switchTo)
			w.state = tsRunnable
			w.deadline, w.futex = 0, 0
		}
	}
}

//go:nosplit
func threadIndex(t *thread) int {
	return int((uintptr(unsafe.Pointer(t)) - uintptr(unsafe.Pointer(&threads[0]))) / unsafe.Sizeof(threads[0]))
}

// ---------------------------------------------------------------------------
// Kernel API (called from normal Go code in the runtime domain). Each call
// takes bigLock with IRQs masked on this CPU, so it must stay nosplit (no
// morestack while the lock is held), must not allocate or write pointers,
// and must not touch memory that could demand-fault: callers' buffers are
// touched before the lock is taken.
// ---------------------------------------------------------------------------

//go:nosplit
func apiLock() uint64 {
	d := arm64.IRQSave()
	me := cpuIndex() // before the lock: nothing that can fault runs while it is held
	arm64.SpinLock(&bigLock)
	thisCPU = me
	lockOwner = int32(me) + 1
	return d
}

//go:nosplit
func apiUnlock(d uint64) {
	kickIdle()
	lockOwner = 0
	arm64.SpinUnlock(&bigLock)
	arm64.IRQRestore(d)
}

// lockOwner is CPU+1 of the bigLock holder, 0 if free: a demand fault
// taken while holding it is serviced without relocking (trap.go).
var lockOwner int32

// touch faults in [p, p+n) (writing zero bytes back when write is set).
//
//go:nosplit
func touch(p unsafe.Pointer, n uintptr, write bool) {
	for off := uintptr(0); off < n; off += 4096 {
		b := (*byte)(unsafe.Add(p, off))
		v := *b
		if write {
			*b = v
		}
	}
	if n > 0 {
		b := (*byte)(unsafe.Add(p, n-1))
		v := *b
		if write {
			*b = v
		}
	}
}

// NewMM creates an empty process address space; 0 when none is free.
//
//go:nosplit
func NewMM() int {
	d := apiLock()
	id := 0
	for i := 1; i < maxMMs; i++ {
		if !mmAt(i).used {
			id = i
			break
		}
	}
	if id != 0 {
		root := allocFrame()
		if root == 0 {
			id = 0
		} else {
			ptFrames++
			for k := uintptr(256); k < 512; k++ {
				*pteAt(root, k) = *pteAt(ttbr0Root, k)
			}
			arm64.PTEStoreBarrier()
			m := mmAt(id)
			m.root, m.used, m.pages = root, true, 0
			arm64.TLBIASID(uint64(id)) // stale entries of a previous user of this ASID
		}
	}
	apiUnlock(d)
	return id
}

// FreeMM releases every user page and table of mm. No task may use it.
//
//go:nosplit
func FreeMM(id int) bool {
	d := apiLock()
	ok := id > 0 && id < maxMMs && mmAt(id).used && !mmInUse(id)
	if ok && arm64.ReadTTBR0()&arm64.PTEAddrMask == uint64(mmAt(id).root) {
		arm64.SetTTBR0(uint64(ttbr0Root)) // this CPU must not keep a root it frees
	}
	if ok {
		m := mmAt(id)
		arm64.TLBIASID(uint64(id)) // no CPU may walk or cache it before frames are reused
		freeUserTables(m.root)
		freeFrame(m.root)
		ptFrames--
		userPages -= m.pages
		m.root, m.used, m.pages = 0, false, 0
	}
	apiUnlock(d)
	return ok
}

//go:nosplit
func mmInUse(id int) bool {
	for i := 0; i < slotHi; i++ {
		t := th(i)
		if t.state != tsFree && (t.user && t.mm == id || !t.user && t.copyMM == id) {
			return true
		}
	}
	return false
}

// freeUserTables frees every page and table below the lower half of root
// (the upper half belongs to the runtime root). Iterative: nosplit code
// cannot recurse. The caller flushed the ASID first.
//
//go:nosplit
func freeUserTables(root uintptr) {
	for i0 := uintptr(0); i0 < 256; i0++ {
		e0 := pteAt(root, i0)
		if *e0&arm64.PTEValid == 0 {
			continue
		}
		t1 := uintptr(*e0 & arm64.PTEAddrMask)
		for i1 := uintptr(0); i1 < 512; i1++ {
			e1 := pteAt(t1, i1)
			if *e1&arm64.PTEValid == 0 {
				continue
			}
			t2 := uintptr(*e1 & arm64.PTEAddrMask)
			for i2 := uintptr(0); i2 < 512; i2++ {
				e2 := pteAt(t2, i2)
				if *e2&arm64.PTEValid == 0 {
					continue
				}
				t3 := uintptr(*e2 & arm64.PTEAddrMask)
				for i3 := uintptr(0); i3 < 512; i3++ {
					if e3 := pteAt(t3, i3); *e3&arm64.PTEValid != 0 && *e3&pteShared == 0 {
						freeFrame(uintptr(*e3 & arm64.PTEAddrMask)) // shared frames belong to the page cache
					}
				}
				freeFrame(t3)
				ptFrames--
			}
			freeFrame(t2)
			ptFrames--
		}
		freeFrame(t1)
		ptFrames--
		*e0 = 0
	}
}

// Map maps one zero-filled user page at va (page aligned, lower half) with
// prot, copying n <= 4096 bytes from src into it first. It returns 0, or
// 1 = bad argument, 2 = already mapped, 3 = out of memory.
//
//go:nosplit
func Map(id int, va uintptr, prot int, src unsafe.Pointer, n uintptr) int {
	if va&(arm64.PageSize-1) != 0 || va >= rtVABase || va < arm64.PageSize || n > arm64.PageSize || id <= 0 || id >= maxMMs {
		return 1
	}
	if n > 0 {
		touch(src, n, false)
	}
	d := apiLock()
	r := 0
	m := mmAt(id)
	if !m.used {
		r = 1
	} else if framesTotal-framesUsed < userReserveFrames {
		r = 3 // the kernel's reserve: a process cannot starve the runtime domain
		userOOM++
	} else if pa := allocFrame(); pa == 0 {
		r = 3
	} else {
		if n > 0 {
			memmoveBytes(p2v(pa), uintptr(src), n)
		}
		if prot&ProtExec != 0 {
			arm64.DCCleanRange(uint64(p2v(pa)), arm64.PageSize)
		}
		slot, ok, _ := walk(m.root, va, true)
		if !ok {
			freeFrame(pa)
			r = 3
		} else if *slot&arm64.PTEValid != 0 {
			freeFrame(pa)
			r = 2
		} else {
			*slot = uint64(pa) | attrUser(prot)
			arm64.PTEStoreBarrier()
			if prot&ProtExec != 0 {
				arm64.ICacheInvalidateAll()
			}
			m.pages++
			userPages++
		}
	}
	apiUnlock(d)
	return r
}

//go:nosplit
func memmoveBytes(dst, src, n uintptr) {
	for i := uintptr(0); i < n; i++ {
		*(*byte)(unsafe.Pointer(dst + i)) = *(*byte)(unsafe.Pointer(src + i))
	}
}

// Unmap removes the user pages in [va, va+n); absent pages are skipped. It
// returns how many private pages (not shared frames) it freed.
//
//go:nosplit
func Unmap(id int, va, n uintptr) (freed uint64) {
	if id <= 0 || id >= maxMMs || va >= rtVABase || n > rtVABase-va {
		return 0
	}
	d := apiLock()
	m := mmAt(id)
	if m.used {
		end := va + n
		for p := va &^ (arm64.PageSize - 1); p < end; p += arm64.PageSize {
			slot, ok, _ := walk(m.root, p, false)
			if !ok { // no table: nothing up to the next 2 MiB boundary
				p = p&^(2<<20-1) + 2<<20 - arm64.PageSize
				continue
			}
			if *slot&arm64.PTEValid == 0 {
				continue
			}
			desc := *slot
			pa := uintptr(desc & arm64.PTEAddrMask)
			*slot = 0
			arm64.TLBIVAASID(uint64(p), uint64(id))
			if desc&pteShared == 0 {
				freeFrame(pa)
				m.pages--
				userPages--
				freed++
			}
		}
	}
	apiUnlock(d)
	return freed
}

// Protect changes the permissions of the present pages in [va, va+n).
//
//go:nosplit
func Protect(id int, va, n uintptr, prot int) {
	if id <= 0 || id >= maxMMs || va >= rtVABase || n > rtVABase-va {
		return
	}
	d := apiLock()
	m := mmAt(id)
	if m.used {
		end := va + n
		for p := va &^ (arm64.PageSize - 1); p < end; p += arm64.PageSize {
			slot, ok, _ := walk(m.root, p, false)
			if !ok || *slot&arm64.PTEValid == 0 {
				continue
			}
			pa := *slot & (arm64.PTEAddrMask | pteShared)
			*slot = 0 // break-before-make
			arm64.TLBIVAASID(uint64(p), uint64(id))
			if prot&ProtExec != 0 {
				arm64.DCCleanRange(uint64(p2v(uintptr(pa&arm64.PTEAddrMask))), arm64.PageSize)
			}
			*slot = pa | attrUser(prot)
			arm64.PTEStoreBarrier()
		}
		if prot&ProtExec != 0 {
			arm64.ICacheInvalidateAll()
		}
	}
	apiUnlock(d)
}

// Present reports whether va is mapped in mm, and writable.
//
//go:nosplit
func Present(id int, va uintptr) (present, writable bool) {
	if id <= 0 || id >= maxMMs || va >= rtVABase {
		return false, false
	}
	d := apiLock()
	if m := mmAt(id); m.used {
		if slot, ok, _ := walk(m.root, va, false); ok && *slot&arm64.PTEValid != 0 {
			present, writable = true, *slot&arm64.PTEAPRO == 0
		}
	}
	apiUnlock(d)
	return
}

// ForkMM copies every present user page of src into dst (an empty mm):
// eager copy, the semantic equivalent of fork without copy-on-write.
// Returns false on OOM (dst then holds a partial copy for FreeMM).
//
//go:nosplit
func ForkMM(dst, src int) bool {
	if dst <= 0 || dst >= maxMMs || src <= 0 || src >= maxMMs || dst == src {
		return false
	}
	d := apiLock()
	ok := mmAt(dst).used && mmAt(src).used && forkCopy(mmAt(dst), mmAt(src).root)
	arm64.ICacheInvalidateAll()
	apiUnlock(d)
	return ok
}

// forkCopy copies every present lower-half page of the source root into
// dm (iterative walk, see freeUserTables).
//
//go:nosplit
func forkCopy(dm *mmState, root uintptr) bool {
	for i0 := uintptr(0); i0 < 256; i0++ {
		d0 := *pteAt(root, i0)
		if d0&arm64.PTEValid == 0 {
			continue
		}
		t1 := uintptr(d0 & arm64.PTEAddrMask)
		for i1 := uintptr(0); i1 < 512; i1++ {
			d1 := *pteAt(t1, i1)
			if d1&arm64.PTEValid == 0 {
				continue
			}
			t2 := uintptr(d1 & arm64.PTEAddrMask)
			for i2 := uintptr(0); i2 < 512; i2++ {
				d2 := *pteAt(t2, i2)
				if d2&arm64.PTEValid == 0 {
					continue
				}
				t3 := uintptr(d2 & arm64.PTEAddrMask)
				for i3 := uintptr(0); i3 < 512; i3++ {
					desc := *pteAt(t3, i3)
					if desc&arm64.PTEValid == 0 {
						continue
					}
					va := i0<<39 | i1<<30 | i2<<21 | i3<<12
					if desc&pteShared != 0 { // MAP_SHARED page: the child maps the same frame
						slot, ok, _ := walk(dm.root, va, true)
						if !ok {
							return false
						}
						*slot = desc
						continue
					}
					if framesTotal-framesUsed < userReserveFrames {
						userOOM++
						return false
					}
					npa := allocFrame()
					if npa == 0 {
						return false
					}
					arm64.CopyPage(p2v(npa), p2v(uintptr(desc&arm64.PTEAddrMask)))
					slot, ok, _ := walk(dm.root, va, true)
					if !ok {
						freeFrame(npa)
						return false
					}
					*slot = uint64(npa) | desc&^arm64.PTEAddrMask
					dm.pages++
					userPages++
				}
			}
		}
	}
	arm64.PTEStoreBarrier()
	return true
}

// UserRegs is the saved EL0 context of a task (mirror of the shim context).
type UserRegs struct {
	X              [31]uint64
	SP, PC, PSTATE uint64
	TPIDR          uint64
	FPSR, FPCR     uint64
	V              [64]uint64 // Q0..Q31 as low/high doublewords
	ESR, FAR       uint64
	Kind           uint32 // upcall kind (read only)
	_              uint32
}

// NewTask creates a stopped user task in mm with the given registers.
// Returns the task id or -1.
//
//go:nosplit
func NewTask(id int, r *UserRegs) int {
	touch(unsafe.Pointer(r), unsafe.Sizeof(*r), false)
	d := apiLock()
	slot := -1
	if id > 0 && id < maxMMs && mmAt(id).used {
		for i := 0; i < maxThreads; i++ { // full range: a free slot may be above slotHi
			if th(i).state == tsFree {
				slot = i
				break
			}
		}
	}
	if slot >= 0 {
		slotTaken(slot)
		t := th(slot)
		*t = thread{}
		t.user, t.mm, t.state = true, id, tsStopped
		putRegs(t, r)
		userTasks++
	}
	apiUnlock(d)
	return slot
}

var userTasks, userOOM uint64

// userReserveFrames is kept for the runtime domain (kernel heap, tables,
// stacks): user page allocations fail below it (OOM for the process only).
const userReserveFrames = 16384 // 64 MiB

//go:nosplit
func putRegs(t *thread, r *UserRegs) {
	ctx := uintptr(unsafe.Pointer(t))
	for i := 0; i < 31; i++ {
		ctxSetReg(ctx, i, r.X[i])
	}
	ctxSetField(ctx, ctxSP, r.SP)
	ctxSetField(ctx, ctxELR, r.PC)
	ctxSetField(ctx, ctxSPSR, r.PSTATE&pstateUserMask|userSPSR) // only NZCV: EL0t, unmasked
	ctxSetField(ctx, ctxTPIDR0, r.TPIDR)
	ctxSetField(ctx, ctxFPSR, r.FPSR)
	ctxSetField(ctx, ctxFPCR, r.FPCR)
	for q := 0; q < 64; q++ {
		ctxSetField(ctx, ctxQ0+uintptr(q)*8, r.V[q])
	}
}

//go:nosplit
func userTask(task int, s1, s2 uint32) *thread {
	if task < 0 || task >= maxThreads {
		return nil
	}
	t := th(task)
	if !t.user || t.state != s1 && t.state != s2 {
		return nil
	}
	return t
}

// GetRegs copies the saved context of a task waiting for the kernel.
//
//go:nosplit
func GetRegs(task int, r *UserRegs) bool {
	touch(unsafe.Pointer(r), unsafe.Sizeof(*r), true)
	d := apiLock()
	t := userTask(task, tsUpcall, tsStopped)
	if t != nil {
		ctx := uintptr(unsafe.Pointer(t))
		for i := 0; i < 31; i++ {
			r.X[i] = ctxReg(ctx, i)
		}
		r.SP, r.PC, r.PSTATE = ctxField(ctx, ctxSP), ctxField(ctx, ctxELR), ctxField(ctx, ctxSPSR)
		r.TPIDR, r.FPSR, r.FPCR = ctxField(ctx, ctxTPIDR0), ctxField(ctx, ctxFPSR), ctxField(ctx, ctxFPCR)
		for q := 0; q < 64; q++ {
			r.V[q] = ctxField(ctx, ctxQ0+uintptr(q)*8)
		}
		r.ESR, r.FAR, r.Kind = ctxField(ctx, ctxESR), ctxField(ctx, ctxFAR), t.upKind
		if t.state == tsUpcall && t.upAt != 0 && !t.upGot {
			upPickTicks += monoTicks() - t.upAt // upcall -> the kernel reads it
			upPicks++
			t.upGot = true
		}
	}
	apiUnlock(d)
	return t != nil
}

// SetRegs replaces the saved context (PSTATE is reduced to NZCV at EL0).
//
//go:nosplit
func SetRegs(task int, r *UserRegs) bool {
	touch(unsafe.Pointer(r), unsafe.Sizeof(*r), false)
	d := apiLock()
	t := userTask(task, tsUpcall, tsStopped)
	if t != nil {
		putRegs(t, r)
	}
	apiUnlock(d)
	return t != nil
}

// SetReturn sets x0 of a task waiting for the kernel (syscall result).
//
//go:nosplit
func SetReturn(task int, v uint64) bool {
	d := apiLock()
	t := userTask(task, tsUpcall, tsStopped)
	if t != nil {
		ctxSetReg(uintptr(unsafe.Pointer(t)), 0, v)
	}
	apiUnlock(d)
	return t != nil
}

// Resume makes a waiting or new task runnable.
//
//go:nosplit
func Resume(task int) bool {
	d := apiLock()
	t := userTask(task, tsUpcall, tsStopped)
	if t != nil {
		if t.state == tsUpcall && t.upAt != 0 {
			now := monoTicks()
			upServeTicks += now - t.upAt // upcall -> Resume
			upServes++
			t.upAt = now
		}
		t.upGot = false
		t.state = tsRunnable
	}
	apiUnlock(d)
	return t != nil
}

var upPickTicks, upServeTicks, upRunTicks, upPicks, upServes, upWakeTicks, upWakes uint64

// SetTaskSched sets the CPUs a user task may run on (bit n: CPU n; 0: all)
// and its time slice in permille of the normal one. The scheduler is round
// robin, so on a busy CPU the slices are the tasks' shares.
//
//go:nosplit
func SetTaskSched(task int, cpus uint64, slicePermille uint32) {
	d := apiLock()
	if task >= 0 && task < maxThreads && th(task).user {
		t := th(task)
		t.allowed = cpus
		t.slice = arm64.UDiv(sliceTicks*uint64(slicePermille), 1000)
		if t.state == tsRunning && !mayRunOn(t, t.cpu) { // trap: it resumes where it may run
			t.kick = true
			if t.cpu != thisCPU {
				c := cpuAt(t.cpu)
				arm64.SendSGI1R(gicv3.SGIValue(sgiWake, c.mpidr))
				c.sgis++
			}
		}
	}
	apiUnlock(d)
}

// TaskCPU is the CPU a user task last ran on.
//
//go:nosplit
func TaskCPU(task int) int {
	d := apiLock()
	n := 0
	if task >= 0 && task < maxThreads {
		n = th(task).cpu
	}
	apiUnlock(d)
	return n
}

// Kick makes a running or runnable task trap to the kernel (UpInterrupt)
// before it executes more EL0 code; no effect while it waits for the kernel.
//
//go:nosplit
func Kick(task int) {
	d := apiLock()
	if t := userTask(task, tsRunning, tsRunnable); t != nil {
		t.kick = true
		if t.state == tsRunning && t.cpu != thisCPU {
			c := cpuAt(t.cpu)
			arm64.SendSGI1R(gicv3.SGIValue(sgiWake, c.mpidr))
			c.sgis++
		}
	}
	apiUnlock(d)
}

// FreeTask releases a waiting or stopped task.
//
//go:nosplit
func FreeTask(task int) bool {
	d := apiLock()
	t := userTask(task, tsUpcall, tsStopped)
	if t != nil {
		*t = thread{}
		t.state = tsFree
		slotFreed()
	}
	apiUnlock(d)
	return t != nil
}

// TakeUpcalls moves queued upcalls (task ids) into buf.
//
//go:nosplit
func TakeUpcalls(buf *[maxThreads]int32) int {
	touch(unsafe.Pointer(buf), unsafe.Sizeof(*buf), true)
	d := apiLock()
	n := 0
	for upHead != upTail && n < maxThreads {
		buf[n&(maxThreads-1)] = upRing[upHead&(maxThreads-1)]
		upHead++
		n++
	}
	apiUnlock(d)
	return n
}

// UpcallWord is the futex word the kernel's dispatcher waits on.
func UpcallWord() *uint32 { return &upcallSeq }

// MaxTasks is the size of the task table (and of TakeUpcalls buffers).
const MaxTasks = maxThreads

// PANEnabled reports whether privileged access to EL0 memory faults.
func PANEnabled() bool { return panEnabled }

// CopyIn copies n bytes from user address src of mm into dst. It returns
// the number of bytes copied (short on a fault: bad pointer, kernel
// address, absent page). Runs without bigLock; the calling thread's TTBR0
// is the process's for the duration (copyMM), even across a context switch.
//
//go:nosplit
func CopyIn(id int, dst unsafe.Pointer, src, n uintptr) uintptr {
	if n == 0 {
		return 0
	}
	if id <= 0 || id >= maxMMs || src >= rtVABase || n > rtVABase-src {
		return 0
	}
	t := (*thread)(unsafe.Pointer(uintptr(arm64.ReadTPIDREL1())))
	t.copyMM = id
	arm64.SetTTBR0(mmTTBR(id))
	left := arm64.CopyFromUser(uintptr(dst), src, n)
	t.copyMM = 0
	arm64.SetTTBR0(uint64(ttbr0Root))
	return n - left
}

// CopyOut copies n bytes from src to user address dst of mm (see CopyIn).
//
//go:nosplit
func CopyOut(id int, dst uintptr, src unsafe.Pointer, n uintptr) uintptr {
	if n == 0 {
		return 0
	}
	if id <= 0 || id >= maxMMs || dst >= rtVABase || n > rtVABase-dst {
		return 0
	}
	t := (*thread)(unsafe.Pointer(uintptr(arm64.ReadTPIDREL1())))
	t.copyMM = id
	arm64.SetTTBR0(mmTTBR(id))
	left := arm64.CopyToUser(dst, uintptr(src), n)
	t.copyMM = 0
	arm64.SetTTBR0(uint64(ttbr0Root))
	return n - left
}

// UserStats: process-side counters for the kernel's reports.
type UserStats struct {
	Upcalls, Tasks, Pages, CopyFaults, OOM uint64
	SharedPages                            uint64 // shared user frames (UserFrameAlloc) still held
	PAN                                    bool
}

func ReadUserStats() UserStats {
	return UserStats{Upcalls: upcalls, Tasks: userTasks, Pages: userPages, CopyFaults: userCopyFaults, OOM: userOOM,
		SharedPages: sharedPages, PAN: panEnabled}
}

// TaskCPUNs is the CPU time a user task has run (CLOCK_THREAD_CPUTIME_ID).
//
//go:nosplit
func TaskCPUNs(task int) uint64 {
	d := apiLock()
	var ns uint64
	if task >= 0 && task < maxThreads && th(task).user {
		ns = ticksToNs(th(task).cpuTicks)
	}
	apiUnlock(d)
	return ns
}

// SetTaskMM moves a task waiting for the kernel to another address space
// (execve); it takes effect when the task resumes.
//
//go:nosplit
func SetTaskMM(task, id int) bool {
	d := apiLock()
	t := userTask(task, tsUpcall, tsStopped)
	ok := t != nil && id > 0 && id < maxMMs && mmAt(id).used
	if ok {
		t.mm = id
	}
	apiUnlock(d)
	return ok
}

// pteShared is a software bit (ignored by the MMU) marking a user PTE that
// maps a frame owned by the kernel's page cache (MAP_SHARED): unmapping it
// does not free the frame and fork maps the same frame.
const pteShared = 1 << 55

// MapFrame maps frame pa (from DMAAlloc, owned by the caller) at user va of
// mm, shared. 0, 1 = bad argument, 2 = already mapped, 3 = out of memory.
//
//go:nosplit
func MapFrame(id int, va, pa uintptr, prot int) int {
	if va&(arm64.PageSize-1) != 0 || pa&(arm64.PageSize-1) != 0 || va >= rtVABase || va < arm64.PageSize || id <= 0 || id >= maxMMs {
		return 1
	}
	if pa < memBase || pa >= memEnd {
		return 1
	}
	d := apiLock()
	r := 0
	m := mmAt(id)
	if !m.used {
		r = 1
	} else if slot, ok, _ := walk(m.root, va, true); !ok {
		r = 3
	} else if *slot&arm64.PTEValid != 0 {
		r = 2
	} else {
		if prot&ProtExec != 0 {
			arm64.DCCleanRange(uint64(p2v(pa)), arm64.PageSize)
		}
		*slot = uint64(pa) | attrUser(prot) | pteShared
		arm64.PTEStoreBarrier()
		if prot&ProtExec != 0 {
			arm64.ICacheInvalidateAll()
		}
	}
	apiUnlock(d)
	return r
}

// Membarrier support (membarrier(2) expedited commands). MembarrierStart
// interrupts, with the wake SGI, every other CPU that is running an EL0
// task of address space mm (mm < 0: any EL0 task), records each one's
// trap-entry count in snap and returns the mask of those CPUs.
// MembarrierPending returns the CPUs of mask that have not yet entered the
// shim since snap. A CPU that has entered has left user mode through an
// exception (context synchronising) and taken and released bigLock: its
// earlier user accesses are ordered before the release, which the caller
// acquires, and its later ones after the caller's own release — the full
// barrier on each running thread that membarrier promises. The caller
// polls without holding any shim state, so the interrupted CPUs can take
// the lock.
//
//go:nosplit
func MembarrierStart(mm int, snap *[maxCPUs]uint64) uint32 {
	touch(unsafe.Pointer(snap), unsafe.Sizeof(*snap), true)
	d := apiLock()
	var mask uint32
	for i := 0; i < onlineCPUs; i++ {
		if i == thisCPU {
			continue
		}
		c := cpuAt(i)
		t := th(c.cur)
		if c.idle || t.state != tsRunning || t.cpu != i || !t.user || mm >= 0 && t.mm != mm {
			continue
		}
		snap[i] = c.entries
		mask |= 1 << i
		arm64.SendSGI1R(gicv3.SGIValue(sgiWake, c.mpidr))
		c.sgis++
	}
	apiUnlock(d)
	return mask
}

//go:nosplit
func MembarrierPending(mask uint32, snap *[maxCPUs]uint64) uint32 {
	touch(unsafe.Pointer(snap), unsafe.Sizeof(*snap), false)
	d := apiLock()
	for i := 0; i < maxCPUs; i++ {
		if mask&(1<<i) != 0 && cpuAt(i).entries != snap[i] {
			mask &^= 1 << i
		}
	}
	apiUnlock(d)
	return mask
}

// MaxCPUs is the size of the membarrier snapshot.
const MaxCPUs = maxCPUs
