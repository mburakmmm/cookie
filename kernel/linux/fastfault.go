package linux

import (
	"sync/atomic"
	"time"

	"cookie/shim"
)

// Fast fault path (M07R, fine-grained locking). A demand fault on a
// private anonymous page (heap, stack, anonymous mmap: the bulk of all
// faults) needs only the faulting address space: it is serviced under
// that space's lock (addrSpace.mu) without the kernel lock k.mu, so it
// neither waits for nor delays the syscalls other CPUs run. Everything
// else (file pages, shared memory, quota exhaustion and OOM, permission
// errors that raise signals) falls back to the k.mu path unchanged.
//
// Correctness rests on three rules:
//   - every change to an address space's VMAs or page tables other than
//     installing a page (mmap, munmap, mprotect, mremap, madvise, brk,
//     the fork copy, free) holds k.mu and then the space's mu, so the
//     fast path sees a consistent VMA list and never maps into a range
//     that is being unmapped, reprotected, copied or freed;
//   - installing a page is idempotent (shim.Map returns 2 when another
//     CPU mapped it first) and pagesMapped is atomic, so the fast path
//     and k.mu faults on the same space may race harmlessly;
//   - the fast path never touches signal or process state. A
//     notification that arrives while it runs (notifyLocked: a signal,
//     a stop, an exit) finds the task waiting, where shim.Kick has no
//     effect, so after resuming the task the fast path kicks it itself
//     when one is pending (t.intr): the task then traps (UpInterrupt)
//     into the k.mu path, which delivers it.

var fastFaults, fastFaultNs atomic.Uint64 // [perf]

func (p *Process) setMM(m *addrSpace) {
	if p.cg != nil && m != nil {
		m.setGroup(p.cg)
	}
	p.mm = m
	p.mmFast.Store(m)
}

// mmLocked runs a VMA syscall of t (k.mu held) with t's address space
// locked against the fast fault path. The syscall must not release k.mu.
func mmLocked(t *Thread, f func() int64) int64 {
	m := t.p.mm
	m.mu.Lock()
	defer m.mu.Unlock()
	return f()
}

// fastFault services t's fault upcall if it is a translation fault on a
// private anonymous page it may access; false leaves it to k.fault.
func (k *Kernel) fastFault(t *Thread) bool {
	addr, write, exec, present, ok := t.regs.PageFault()
	if !ok || present || addr >= userLimit {
		return false
	}
	m := t.p.mmFast.Load()
	if m == nil {
		return false
	}
	t0 := time.Now()
	m.mu.Lock()
	ok = !m.freed && m.faultAnon(uintptr(addr), write, exec)
	m.mu.Unlock()
	if ok {
		swapWake()
		fastFaults.Add(1)
		fastFaultNs.Add(uint64(time.Since(t0)))
	}
	return ok
}

// faultAnon installs zero pages at and around va if it lies in a private anonymous
// VMA whose protection allows the access and the resident quota has room
// (m.mu held). Anything else returns false with nothing changed.
func (m *addrSpace) faultAnon(va uintptr, write, exec bool) bool {
	i := m.find(va)
	if i < 0 {
		return false
	}
	v := &m.vmas[i]
	if v.file != nil || v.shm != nil {
		return false
	}
	if write && v.prot&shim.ProtWrite == 0 || exec && v.prot&shim.ProtExec == 0 ||
		!write && !exec && v.prot&(shim.ProtRead|shim.ProtWrite|shim.ProtExec) == 0 {
		return false
	}
	if m.maxPages != 0 && m.pagesMapped.Load() >= m.maxPages {
		return false // the k.mu path reclaims or OOM-kills
	}
	at, n := anonAround(v, pageDown(va))
	if m.maxPages != 0 && m.pagesMapped.Load()+uint64(n) > m.maxPages {
		at, n = pageDown(va), 1 // the quota is nearly used up: only what was asked for
	}
	if m.swap.has(at, n) {
		if at, n = pageDown(va), 1; m.swap.get(at) != 0 {
			return false // in swap space, or on its way
		}
	}
	mapped, r := shim.MapZero(m.id, pageDown(va), at, n, v.prot)
	m.pagesMapped.Add(uint64(mapped))
	if mapped > 1 {
		anonAroundMapped.Add(uint64(mapped - 1))
	}
	// 2: mapped meanwhile (another thread); else out of frames: the k.mu
	// path reclaims or OOM-kills
	return r == 0 || r == 2
}

// anonAroundPages is the window a fault on private anonymous memory backs
// at once (64 KiB, aligned), as Linux does with its huge pages (2 MiB for a
// large mapping): each fault less is an upcall less.
const anonAroundPages = shim.MaxMapZero

var anonAroundMapped atomic.Uint64 // pages mapped beyond the one asked for ([perf])

// anonAround returns the part of the aligned window around the page va that
// lies in v.
func anonAround(v *vma, va uintptr) (at uintptr, pages int) {
	const win = anonAroundPages * pageSize
	at = max(va&^(win-1), v.start)
	return at, int((min(va&^(win-1)+win, v.end) - at) / pageSize)
}
