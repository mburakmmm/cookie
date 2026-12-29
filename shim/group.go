package shim

import (
	"unsafe"

	"cookie/arch"
)

// ---------------------------------------------------------------------------
// Groups (M11): what the kernel's control groups (cgroup v2) need down here.
// A group has a parent (0: none, everything), a weight and a quota of CPU
// time, and counts the frames its processes caused to be allocated.
//   - CPU: with groups present the scheduler goes down the tree and takes, at
//     each level, whoever has had the least time for its weight; the threads
//     of one group take turns as they do without groups. A group that has used
//     up its quota of the period does not run: its threads wait in
//     tsThrottled, a timed state, until the next one begins.
//   - Memory: frameGroup remembers which group a frame is charged to. It
//     stays charged there until it is freed, whoever maps it by then. A group
//     that was removed lives on, unseen, until its last frame is gone.
// All of it changes with bigLock held.
// ---------------------------------------------------------------------------

const (
	maxGroups   = 1024      // power of two
	tsThrottled = 10        // a user task whose group has had its share of the period
	groupShare  = 1024      // a group's weight, if nothing else is said, and that of threads beside groups
	kernelShare = 10 * 1024 // weight of the runtime's own threads
)

// MaxGroups bounds the ids of groups: 1 to MaxGroups-1.
const MaxGroups = maxGroups

type cpuGroup struct {
	used, dying bool
	parent      int
	kids        int // groups below that are still in use
	weight      uint64
	ticks       uint64 // CPU time of the group and those below

	quota, period, periodEnd, spent    uint64 // quota 0: none
	throttledAt                        uint64
	periods, throttles, throttledTicks uint64

	pages, peak, limit uint64 // limit 0: none
	since              uint64 // the peak since GroupPeakReset

	// the choice of who runs
	vtime, direct, kern uint64 // time by weight: of the group among its siblings, of its own threads, of the runtime
	least               uint64 // the least time that any of what can run below it had, on whatever CPU; it only grows
	minOf, min          uint64 // the round that min belongs to; least, of this round
	live                uint64 // the round in which something below was found that can run
	seen                uint64 // the round in which something below was found runnable
	bestOf              uint64 // the round that best belongs to
	best                int    // a group, or one of the next
	bestV               uint64
	own                 uint64 // the round that nOwn belongs to
	nOwn                uint64 // runnable threads directly in it
}

const (
	pickOwn    = -1
	pickKernel = -2
)

var (
	groups     [maxGroups]cpuGroup
	nGroups    int     // in use, without group 0
	nQuotas    int     // of them with a quota
	groupRound uint64  // of the choice
	frameGroup uintptr // VA of a uint16 for each frame from memBase on
)

//go:nosplit
func grpAt(i int) *cpuGroup { return &groups[i&(maxGroups-1)] }

// groupInit takes the frames' table, as cowInit does. Boot only.
//
//go:nosplit
func groupInit() bool {
	n := ((memEnd-memBase)>>arch.PageShift*2 + arch.PageSize - 1) &^ (arch.PageSize - 1)
	if n > memEnd-bumpNext {
		return false
	}
	at := bumpNext
	bumpNext += n
	framesUsed += uint64(n >> arch.PageShift)
	framesPeak = max(framesPeak, framesUsed)
	for p := at; p < bumpNext; p += arch.PageSize {
		arch.ZeroPage(p2v(p))
	}
	frameGroup = p2v(at)
	return true
}

//go:nosplit
func groupOfFrame(pa uintptr) *uint16 {
	return (*uint16)(unsafe.Pointer(frameGroup + (pa-memBase)>>arch.PageShift*2))
}

// groupFull reports whether a page more would exceed the limit of g or of a
// group above it.
//
//go:nosplit
func groupFull(g int) bool {
	for ; g > 0; g = grpAt(g).parent {
		if c := grpAt(g); c.limit != 0 && c.pages >= c.limit {
			return true
		}
	}
	return false
}

//go:nosplit
func groupPages(g int, n uint64) { // (n may be "negative")
	for g > 0 {
		c := grpAt(g)
		c.pages += n
		c.peak = max(c.peak, c.pages)
		c.since = max(c.since, c.pages)
		up := c.parent
		groupGone(g)
		g = up
	}
}

// groupGone gives g's slot back if it was removed and nothing is left of it.
//
//go:nosplit
func groupGone(g int) {
	if c := grpAt(g); c.used && c.dying && c.pages == 0 && c.kids == 0 {
		c.used = false
		nGroups--
		if c.parent > 0 {
			grpAt(c.parent).kids-- // (its own pages are looked at next, by who goes up)
		}
	}
}

// chargeFrame: the frame pa, just allocated, is g's.
//
//go:nosplit
func chargeFrame(pa uintptr, g int) {
	if g > 0 && frameGroup != 0 {
		*groupOfFrame(pa) = uint16(g)
		groupPages(g, 1)
	}
}

// unchargeFrame: pa goes back to the allocator.
//
//go:nosplit
func unchargeFrame(pa uintptr) {
	if frameGroup == 0 {
		return
	}
	if p := groupOfFrame(pa); *p != 0 {
		g := int(*p)
		*p = 0
		groupPages(g, ^uint64(0))
	}
}

// chargeCPU: t has run for d ticks.
//
//go:nosplit
func chargeCPU(t *thread, d uint64) {
	if !t.user {
		grpAt(0).kern += arch.UDiv(d*groupShare, kernelShare)
		return
	}
	c := grpAt(t.grp)
	c.direct += arch.UDiv(d, max(c.nOwn, 1))
	for g := t.grp; g > 0; g = c.parent {
		c = grpAt(g)
		c.ticks += d
		c.vtime += arch.UDiv(d*groupShare, max(c.weight, 1))
		if c.quota != 0 {
			c.spent += d
		}
	}
}

// throttled returns until when g must wait (0: it may run), and begins the
// new period of whoever's is over.
//
//go:nosplit
func throttled(g int) (until uint64) {
	if nQuotas == 0 || g == 0 {
		return 0
	}
	now := monoTicks()
	for ; g > 0; g = grpAt(g).parent {
		c := grpAt(g)
		if c.quota == 0 {
			continue
		}
		if now >= c.periodEnd {
			if c.throttledAt != 0 {
				c.throttledTicks += c.periodEnd - c.throttledAt
				c.throttledAt = 0
			}
			if c.spent != 0 {
				c.periods++
			}
			n := arch.UDiv(now-c.periodEnd, c.period) + 1
			c.periodEnd += n * c.period
			if back := n * c.quota; n > 1000 || c.spent <= back {
				c.spent = 0
			} else {
				c.spent -= back // what it had too much counts in the next
			}
		}
		if c.spent >= c.quota {
			if c.throttledAt == 0 {
				c.throttledAt = now
				c.throttles++
			}
			until = max(until, c.periodEnd)
		}
	}
	return until
}

// quotaLeft is how long g may still run in this period (none: ^0).
//
//go:nosplit
func quotaLeft(g int) uint64 {
	left := ^uint64(0)
	if nQuotas == 0 {
		return left
	}
	for ; g > 0; g = grpAt(g).parent {
		if c := grpAt(g); c.quota != 0 {
			if c.spent >= c.quota {
				return 0
			}
			left = min(left, c.quota-c.spent)
		}
	}
	return left
}

// capped reports whether what this CPU runs is subject to a quota.
//
//go:nosplit
func capped() bool {
	return nQuotas != 0 && curAcct && th(cur).user && quotaLeft(th(cur).grp) != ^uint64(0)
}

// present: something with the time v can run below g, here or elsewhere.
//
//go:nosplit
func present(g int, v uint64) {
	c := grpAt(g)
	if v+sliceTicks < c.least {
		v = c.least - sliceTicks
	}
	if c.minOf != groupRound || v < c.min {
		c.minOf, c.min = groupRound, v
	}
}

// contends counts t, which runs or could, for the least time at each level.
//
//go:nosplit
func contends(t *thread) {
	if !t.user {
		present(0, grpAt(0).kern)
		return
	}
	present(t.grp, grpAt(t.grp).direct)
	for g := t.grp; g > 0 && grpAt(g).live != groupRound; g = grpAt(g).parent {
		grpAt(g).live = groupRound
		present(grpAt(g).parent, grpAt(g).vtime)
	}
}

// considered makes e (a group below g, or pickOwn, pickKernel) with the time
// v the choice for g, if it is the best so far.
//
//go:nosplit
func considered(g, e int, v uint64) {
	c := grpAt(g)
	c.least = max(c.least, c.min)
	if floor := c.least; v+sliceTicks < floor {
		v = floor - sliceTicks // it slept: that is no credit for later
	}
	if c.bestOf != groupRound || v < c.bestV {
		c.bestOf, c.best, c.bestV = groupRound, e, v
	}
}

// pickGrouped chooses the next thread for this CPU among the groups, -1 if
// there is none.
//
//go:nosplit
func pickGrouped() int {
	groupRound++
	for i := nextIn(tsRunnable, 0); i >= 0; i = nextIn(tsRunnable, i+1) {
		contends(th(i))
	}
	for i := nextIn(tsRunning, 0); i >= 0; i = nextIn(tsRunning, i+1) {
		contends(th(i))
	}
	for i := runnableFrom(0); i >= 0; i = runnableFrom(i + 1) {
		t := th(i)
		if !t.user {
			considered(0, pickKernel, grpAt(0).kern)
			continue
		}
		g := t.grp
		if c := grpAt(g); c.own != groupRound {
			c.own, c.nOwn = groupRound, 1
			considered(g, pickOwn, c.direct)
		} else {
			c.nOwn++
			continue
		}
		for ; g > 0 && grpAt(g).seen != groupRound; g = grpAt(g).parent {
			c := grpAt(g)
			c.seen = groupRound
			considered(c.parent, g, c.vtime)
		}
	}
	g := 0
	for {
		c := grpAt(g)
		if c.bestOf != groupRound {
			return -1
		}
		switch c.best {
		case pickKernel:
			c.kern = c.bestV
			return nextOf(g, false)
		case pickOwn:
			c.direct = c.bestV
			return nextOf(g, true)
		}
		g = c.best
		grpAt(g).vtime = c.bestV
	}
}

// nextOf is the next thread, in turn, of group g (user) or of the runtime.
//
//go:nosplit
func nextOf(g int, user bool) int {
	first := -1
	for i := runnableFrom(0); i >= 0; i = runnableFrom(i + 1) {
		if t := th(i); t.user != user || user && t.grp != g {
			continue
		}
		if i > cur {
			return i
		}
		if first < 0 {
			first = i
		}
	}
	return first
}

// ---------------------------------------------------------------------------
// Kernel API
// ---------------------------------------------------------------------------

// GroupNew makes a group below parent (0: at the top) with weight 1024 and no
// limits; 0 when there is none left.
func GroupNew(parent int) int {
	d := apiLock()
	id := 0
	for i := 1; i < maxGroups; i++ {
		if !grpAt(i).used {
			id = i
			break
		}
	}
	if id != 0 && parent >= 0 && parent < maxGroups && (parent == 0 || grpAt(parent).used) {
		*grpAt(id) = cpuGroup{used: true, parent: parent, weight: groupShare, vtime: grpAt(parent).least}
		grpAt(parent).kids++
		nGroups++
	} else {
		id = 0
	}
	apiUnlock(d)
	return id
}

// GroupFree removes a group without tasks; its frames stay charged to those
// above it.
func GroupFree(id int) {
	d := apiLock()
	if c := grpAt(id); id > 0 && c.used && !c.dying {
		if c.quota != 0 {
			nQuotas--
		}
		c.dying, c.quota, c.limit = true, 0, 0
		for g := id; g > 0; {
			up := grpAt(g).parent
			groupGone(g)
			g = up
		}
	}
	apiUnlock(d)
}

// GroupSetCPU sets a group's weight and its quota per period (0: none).
func GroupSetCPU(id int, weight, quotaNs, periodNs uint64) {
	d := apiLock()
	if c := grpAt(id); id > 0 && c.used && !c.dying {
		if c.quota != 0 {
			nQuotas--
		}
		c.weight, c.quota, c.period = weight, nsToTicks(quotaNs), nsToTicks(periodNs)
		c.spent, c.periodEnd = 0, monoTicks()+c.period
		if c.throttledAt != 0 {
			c.throttledTicks += monoTicks() - c.throttledAt
			c.throttledAt = 0
		}
		if c.quota != 0 {
			nQuotas++
		}
		for i := nextIn(tsThrottled, 0); i >= 0; i = nextIn(tsThrottled, i+1) {
			th(i).deadline = 0
			setState(th(i), tsRunnable)
		}
	}
	apiUnlock(d)
}

// GroupSetLimit sets how many frames a group may have (0: no limit). What it
// has beyond that stays.
func GroupSetLimit(id int, pages uint64) {
	d := apiLock()
	if c := grpAt(id); id > 0 && c.used && !c.dying {
		c.limit = pages
	}
	apiUnlock(d)
}

// GroupStats is what a group and those below it have used.
type GroupStats struct {
	CPUNs, ThrottledNs, Periods, Throttles uint64
	Pages, Peak, Since                     uint64 // (Since: the peak since GroupPeakReset)
}

// GroupStat reads them.
//
//go:nosplit
func GroupStat(id int) (s GroupStats) {
	d := apiLock()
	if c := grpAt(id); id > 0 && c.used {
		now := monoTicks()
		ticks := c.ticks
		for i := 0; i < maxCPUs; i++ { // what runs has not been charged yet
			if t, n := running(i, now); t >= 0 && th(t).user {
				g := th(t).grp
				for g > 0 && g != id {
					g = grpAt(g).parent
				}
				if g == id {
					ticks += n
				}
			}
		}
		s.CPUNs, s.ThrottledNs, s.Periods, s.Throttles = ticksToNs(ticks), ticksToNs(c.throttledTicks), c.periods, c.throttles
		s.Pages, s.Peak, s.Since = c.pages, c.peak, c.since
	}
	apiUnlock(d)
	return s
}

// GroupPeakReset starts the peak in Since anew. It returns what the group has
// now, and what Since was.
func GroupPeakReset(id int) (now, before uint64) {
	d := apiLock()
	if id > 0 && id < maxGroups && grpAt(id).used {
		c := grpAt(id)
		now, before = c.pages, c.since
		c.since = now
	}
	apiUnlock(d)
	return now, before
}

// GroupCharge adds n pages to (or, negative, takes them from) what a group
// is charged for: memory of the kernel's own that it holds for its processes.
func GroupCharge(id int, n int64) {
	d := apiLock()
	if id > 0 && id < maxGroups && grpAt(id).used {
		groupPages(id, uint64(n))
	}
	apiUnlock(d)
}

// GroupFull returns the group at its limit, id or one above it; 0: none.
func GroupFull(id int) int {
	d := apiLock()
	full := 0
	for g := id; g > 0 && full == 0; g = grpAt(g).parent {
		if c := grpAt(g); c.limit != 0 && c.pages >= c.limit {
			full = g
		}
	}
	apiUnlock(d)
	return full
}

// ChargeFrame charges a frame from DMAAlloc or UserFrameAlloc to a group,
// until it is freed.
func ChargeFrame(pa uintptr, id int) {
	d := apiLock()
	if pa >= memBase && pa < memEnd && id > 0 && id < maxGroups && grpAt(id).used && *groupOfFrame(pa) == 0 {
		chargeFrame(pa, id)
	}
	apiUnlock(d)
}

// FrameGroup is the group a frame is charged to.
func FrameGroup(pa uintptr) int {
	d := apiLock()
	g := 0
	if pa >= memBase && pa < memEnd && frameGroup != 0 {
		g = int(*groupOfFrame(pa))
	}
	apiUnlock(d)
	return g
}

// SetTaskGroup puts a user task into a group.
func SetTaskGroup(task, id int) {
	d := apiLock()
	if task >= 0 && task < maxThreads && th(task).user && id >= 0 && id < maxGroups {
		t := th(task)
		t.grp = id
		if t.state == tsThrottled {
			t.deadline = 0
			setState(t, tsRunnable)
		}
	}
	apiUnlock(d)
}

// SetMMGroup says to which group the frames are charged that an address
// space takes from now on.
func SetMMGroup(mm, id int) {
	d := apiLock()
	if mm > 0 && mm < maxMMs && id >= 0 && id < maxGroups {
		mmAt(mm).grp = id
	}
	apiUnlock(d)
}
