package shim

import "cookie/arch"

// TLB maintenance. A CPU invalidates only its own TLB; for the others the
// shim sends an interrupt and waits. All of it happens with bigLock held.
//
// flushVA and the others drop this CPU's entries at once and collect what
// the other CPUs have to drop; flushDone has them do it and must run before
// a page or table that was reachable is used for something else. A CPU that
// waits for bigLock (with interrupts off) answers from its spin loop; one
// that sleeps in WFI is not woken: it drops everything before it uses the
// lock again. There are no PCIDs: a change of CR3 drops all but the global
// entries, which are the runtime domain's and the kernel's.

const (
	flushMax        = 32
	flushNonG       = -1 // everything not global (one address space)
	flushEverything = -2
)

var (
	flushN   int // entries of flushVAs, or one of the above
	flushVAs [flushMax]uintptr
	flushFor int // the one address space concerned; 0: the runtime domain's

	tlbIPIs, tlbWaits uint64
)

//go:nosplit
func rootValue(id int) uint64 {
	if id == 0 {
		return uint64(rtRoot)
	}
	return uint64(mmAt(id).root)
}

//go:nosplit
func flushEverythingLocal() {
	c := arch.ReadCR4()
	arch.WriteCR4(c &^ arch.CR4PGE)
	arch.WriteCR4(c)
}

// flushAdd notes that other CPUs must drop va of address space id (n 1) or
// everything (n flushNonG, flushEverything).
//
//go:nosplit
func flushAdd(id int, va uintptr, n int) {
	if onlineCPUs == 1 {
		return
	}
	switch {
	case flushN == 0:
		flushFor = id
	case flushFor != id: // two address spaces: whoever may have either
		flushFor = 0
		if n < 0 || flushN < 0 {
			n, flushN = flushEverything, flushEverything
		}
	}
	switch {
	case flushN == flushEverything:
	case n < 0:
		if id == 0 || flushFor == 0 {
			n = flushEverything
		}
		flushN = n
	case flushN == flushNonG:
	case flushN == flushMax:
		flushN = flushEverything
	default:
		flushVAs[flushN&(flushMax-1)] = va
		flushN++
	}
}

// flushVA drops a page of the runtime domain, flushAll everything, flushMM
// a process's address space and flushMMVA one page of it.
//
//go:nosplit
func flushVA(va uintptr) {
	arch.INVLPG(va)
	flushAdd(0, va, 1)
}

//go:nosplit
func flushAll() {
	flushEverythingLocal()
	flushAdd(0, 0, flushEverything)
}

//go:nosplit
func flushMM(id int) {
	arch.WriteCR3(arch.ReadCR3())
	flushAdd(id, 0, flushNonG)
}

//go:nosplit
func flushMMVA(id int, va uintptr) {
	arch.INVLPG(va)
	flushAdd(id, va, 1)
}

// usesMM reports whether CPU c may have entries of address space id: it runs
// one of its tasks, or a thread that copies from or to it.
//
//go:nosplit
func usesMM(c *cpuState, id int) bool {
	if c.cur < 0 {
		return false
	}
	t := th(c.cur)
	return t.user && t.mm == id || !t.user && t.copyMM == id
}

//go:nosplit
func flushDone() {
	if flushN == 0 {
		return
	}
	arch.Barrier() // the changed entries before the look at copyMM (CopyIn)
	for i := 0; i < onlineCPUs; i++ {
		c, b := cpuAt(i), blk(i)
		if i == thisCPU || !c.online || flushFor != 0 && !usesMM(c, flushFor) {
			continue
		}
		if c.idle {
			b.flushAll = 1
			continue
		}
		setWord(&b.flush, 1)
		lapic.Send(uint32(c.id), vecTLB)
		tlbIPIs++
	}
	for i := 0; i < onlineCPUs; i++ {
		for b := blk(i); word(&b.flush) != 0 && inFatal == 0; {
			tlbWaits++
			arch.Pause()
		}
	}
	flushN = 0
}

// flushPoll does what the interrupt would, for a CPU that has them off.
//
//go:nosplit
func flushPoll(b *cpuBlock) {
	if word(&b.flush) == 0 {
		return
	}
	switch {
	case flushN == flushEverything:
		flushEverythingLocal()
	case flushN < 0:
		arch.WriteCR3(arch.ReadCR3())
	default:
		for i := 0; i < flushN; i++ {
			arch.INVLPG(flushVAs[i&(flushMax-1)])
		}
	}
	setWord(&b.flush, 0)
}

// replacePTE prepares *slot, the present mapping of va in id, for another
// descriptor: no CPU keeps the old one.
//
//go:nosplit
func replacePTE(slot *uint64, id int, va uintptr) {
	*slot = 0
	flushMMVA(id, va)
	flushDone()
}

// relaxedMMVA: the present mapping of va in id got more rights. Another CPU
// that keeps the old one takes a fault too many, which drops it there
// (breakCOW: cowDone): no need to interrupt it.
//
//go:nosplit
func relaxedMMVA(id int, va uintptr) { arch.INVLPG(va) }
