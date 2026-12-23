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
	r := &t.regs
	ec := (r.ESR >> 26) & 0x3f
	if ec != 0x24 && ec != 0x20 { // data / instruction abort from EL0
		return false
	}
	if fsc := r.ESR & 0x3f; fsc < 0x04 || fsc > 0x07 || r.FAR >= userLimit {
		return false
	}
	exec := ec == 0x20
	write := !exec && r.ESR&(1<<6) != 0 && r.ESR&(1<<8) == 0
	m := t.p.mmFast.Load()
	if m == nil {
		return false
	}
	t0 := time.Now()
	m.mu.Lock()
	ok := !m.freed && m.faultAnon(uintptr(r.FAR), write, exec)
	m.mu.Unlock()
	if ok {
		fastFaults.Add(1)
		fastFaultNs.Add(uint64(time.Since(t0)))
	}
	return ok
}

// faultAnon installs a zero page at va if it lies in a private anonymous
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
	switch shim.Map(m.id, pageDown(va), v.prot, nil, 0) {
	case 0:
		m.pagesMapped.Add(1)
		return true
	case 2: // mapped meanwhile (another thread)
		return true
	}
	return false // out of frames: the k.mu path reclaims or OOM-kills
}
