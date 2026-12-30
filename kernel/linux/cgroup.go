package linux

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"weak"

	"cookie/shim"
)

// Control groups, version 2 (M11): the tree that cgroup2 shows, with the
// controllers cpu, memory and pids. A process is in one group; its threads
// cannot be spread over several (no "threaded" groups). What a group used
// and what it may have is kept in the shim (group.go there): a group has an
// id of its own there while one of these two controllers is switched on
// for it, or processes in it are to be counted (always: cpu.stat).

const (
	cgCPU = 1 << iota
	cgMemory
	cgPids
	cgAll      = cgCPU | cgMemory | cgPids
	cgThreaded = cgCPU | cgPids // controllers that threads could be put under

	cgroupMagic = 0x63677270
	cgroupMax   = shim.MaxGroups - 1
)

var cgNames = []struct {
	bit  int
	name string
}{{cgCPU, "cpu"}, {cgMemory, "memory"}, {cgPids, "pids"}}

func cgText(set int) string {
	var l []string
	for _, c := range cgNames {
		if set&c.bit != 0 {
			l = append(l, c.name)
		}
	}
	return strings.Join(l, " ") + "\n"
}

const cgNoLimit = math.MaxUint64

type cgroup struct {
	k       *Kernel
	name    string
	parent  *cgroup // nil: the root
	kids    []*cgroup
	dir     *inode
	id      int // of the shim's group (0: the root)
	subtree int // controllers of the groups below
	dead    bool

	depthMax, kidsMax uint64

	eventsVer uint64 // of cgroup.events: poll
	populated bool   // as last shown
	freeze    bool   // asked for here
	frozen    bool   // as last shown

	weight        uint64 // as the scheduler has it: 1024 is a cpu.weight of 100
	idle          bool
	quota, period uint64 // microseconds

	low, min, high, max           uint64 // bytes
	oomGroup                      bool
	mem, memLocal                 cgMemEvents
	peaks                         []weak.Pointer[uint64] // of open files: memory.peak from when they were written to (pages)
	memVer, memLocalVer           uint64
	swapped, swapMax, swapHigh    uint64 // pages in swap space, and the limits (bytes)
	swapOver, swapHighN, swapFail uint64 // memory.swap.events
	files, shmem                  uint64 // pages of files and of tmpfs charged here
	pidsMax, pidsPeak             uint64
	pidsOver, pidsHere            uint64 // forks refused for the limit here or below; for the one here
	pidsVer, pidsLocalVer         uint64
	highUntil                     time.Time
	loan                          bool // more than max for now, until who was killed is gone
}

type cgMemEvents struct{ low, high, max, oom, oomKill, oomGroupKill uint64 }

func (e cgMemEvents) text() string {
	return fmt.Sprintf("low %d\nhigh %d\nmax %d\noom %d\noom_kill %d\noom_group_kill %d\n", e.low, e.high, e.max, e.oom, e.oomKill, e.oomGroupKill)
}

// cgroupNS is a cgroup namespace: the group its processes see as the root.
type cgroupNS struct {
	nsBase
	root *cgroup
}

func (k *Kernel) newCgroupNS(p *Process, b nsBase) *cgroupNS {
	return &cgroupNS{b, k.cgOf(p)}
}

// cgRoot is the root group (made with the first mount or the first look).
func (k *Kernel) cgRoot() *cgroup {
	if k.cgroups == nil {
		c := &cgroup{k: k, depthMax: cgNoLimit, kidsMax: cgNoLimit}
		k.cgroups = c
		k.cgByID[0] = c
		c.dir = k.fs.newInode(sIFDIR|0755, 0, 0)
		c.dir.synth, c.dir.cg, c.dir.parent = true, c, c.dir
		k.lastTmpfs++
		c.dir.dev = anonDev(k.lastTmpfs)
		c.fill()
	}
	return k.cgroups
}

// cgOf is p's group.
func (k *Kernel) cgOf(p *Process) *cgroup {
	if p.cg != nil {
		return p.cg
	}
	return k.cgRoot()
}

func (p *Process) cgID() int {
	if p.cg != nil {
		return p.cg.id
	}
	return 0
}

func (k *Kernel) cgNSRoot(s *nsSet) *cgroup {
	if n := s.cgroup; n != nil {
		return n.root
	}
	return k.cgRoot()
}

func (c *cgroup) under(o *cgroup) bool {
	for ; c != nil; c = c.parent {
		if c == o {
			return true
		}
	}
	return false
}

// path is c's name as seen from the group top.
func (c *cgroup) path(top *cgroup) string {
	if c == top {
		return "/"
	}
	up := ""
	for !c.under(top) {
		up, top = up+"/..", top.parent
	}
	s := ""
	for ; c != top; c = c.parent {
		s = "/" + c.name + s
	}
	return up + s
}

func procCgroup(k *Kernel, o *Process) string {
	c := k.cgOf(o)
	s := "0::" + c.path(k.cgNSRoot(k.reader))
	if c.dead {
		s += " (deleted)"
	}
	return s + "\n"
}

// each calls f for c and every group below it.
func (c *cgroup) each(f func(*cgroup)) {
	f(c)
	for _, x := range c.kids {
		x.each(f)
	}
}

func (c *cgroup) descendants() (n uint64) {
	c.each(func(*cgroup) { n++ })
	return n - 1
}

// members are the living processes in c itself, by number.
func (c *cgroup) members(below bool) []*Process {
	var l []*Process
	for _, p := range c.k.procs {
		if g := c.k.cgOf(p); !p.zombie && len(p.threads) > 0 && (g == c || below && g.under(c)) {
			l = append(l, p)
		}
	}
	slices.SortFunc(l, func(a, b *Process) int { return a.pid - b.pid })
	return l
}

func (c *cgroup) hasTasks() bool { return len(c.members(false)) > 0 }

// available are the controllers that c has files of and may switch on below.
func (c *cgroup) available() int {
	if c.parent == nil {
		return cgAll
	}
	return c.parent.subtree
}

// threadRoot: c has processes, and groups below with a controller that is
// made for threads. Without threaded groups that is a dead end, as on Linux
// until somebody writes "threaded" somewhere below.
func (c *cgroup) threadRoot() bool {
	return c.parent != nil && c.subtree&cgThreaded != 0 && c.hasTasks()
}

func (c *cgroup) validDomain() bool {
	for p := c.parent; p != nil; p = p.parent {
		if p.threadRoot() {
			return false
		}
	}
	return true
}

func (c *cgroup) kind() string {
	switch {
	case !c.validDomain():
		return "domain invalid"
	case c.threadRoot():
		return "domain threaded"
	}
	return "domain"
}

// ---------------------------------------------------------------------------
// Files
// ---------------------------------------------------------------------------

type cgRead func(k *Kernel, p *Process) string
type cgWrite func(t *Thread, s string) int64

// file adds a file to c's directory.
func (c *cgroup) file(name string, mode uint32, read cgRead, write cgWrite) *inode {
	k := c.k
	gen := func(k *Kernel, p *Process) string {
		if c.dead {
			return sysNoDev
		}
		if read == nil {
			return netAttrErr // EINVAL
		}
		return read(k, p)
	}
	i := k.dynFile(gen, mode)
	i.uid, i.gid, i.cg = c.dir.uid, c.dir.gid, c
	i.set = func(k *Kernel, t *Thread, b []byte) int64 {
		if c.dead {
			return -ENODEV
		}
		if len(b) == 0 {
			return 0
		}
		if write == nil {
			return -EINVAL
		}
		return wrote(b, write(t, strings.TrimSpace(string(b))))
	}
	k.fs.link(c.dir, name, i)
	return i
}

// amount is a file with a number or "max".
func (c *cgroup) amount(name string, v *uint64, parse func(s string) (uint64, int64), changed func()) *inode {
	return c.file(name, 0644, func(*Kernel, *Process) string { return cgAmount(*v) }, func(t *Thread, s string) int64 {
		n, e := parse(s)
		if e == 0 {
			*v = n
			if changed != nil {
				changed()
			}
		}
		return e
	})
}

func cgAmount(v uint64) string {
	if v == cgNoLimit {
		return "max\n"
	}
	return strconv.FormatUint(v, 10) + "\n"
}

// cgInt is kstrtoint with base 0 and a sign.
func cgInt(s string, bits int) (int64, int64) {
	n, err := strconv.ParseInt(strings.TrimPrefix(s, "+"), 0, bits)
	if err != nil || strings.Contains(s, "_") {
		if e, ok := err.(*strconv.NumError); ok && e.Err == strconv.ErrRange {
			return 0, -ERANGE
		}
		return 0, -EINVAL
	}
	return n, 0
}

// cgCount: "max" or a number from 0 on (cgroup.max.*).
func cgCount(s string) (uint64, int64) {
	if s == "max" {
		return cgNoLimit, 0
	}
	n, e := cgInt(s, 32)
	if e == 0 && n < 0 {
		e = -ERANGE
	}
	return uint64(n), e
}

// cgBytes: "max" or memparse's number with K, M, G..., in whole pages.
func cgBytes(s string) (uint64, int64) {
	if s == "max" {
		return cgNoLimit, 0
	}
	i, base := 0, 10
	if strings.HasPrefix(s, "0x") || strings.HasPrefix(s, "0X") {
		i, base = 2, 16
	} else if len(s) > 1 && s[0] == '0' {
		base = 8
	}
	at := i
	for i < len(s) && (s[i] >= '0' && s[i] <= '9' && int(s[i]-'0') < base || base == 16 && strings.IndexByte("abcdefABCDEF", s[i]) >= 0) {
		i++
	}
	n := uint64(0)
	if i > at {
		n, _ = strconv.ParseUint(s[at:i], base, 64)
	}
	if i < len(s) {
		p := strings.IndexByte("KMGTPE", s[i]&^0x20)
		if p < 0 || i+1 != len(s) {
			return 0, -EINVAL
		}
		n <<= 10 * (p + 1)
	}
	if n/pageSize >= math.MaxInt64/pageSize {
		return cgNoLimit, 0
	}
	return n / pageSize * pageSize, 0
}

func (c *cgroup) fill() {
	k := c.k
	root := c.parent == nil
	c.file("cgroup.controllers", 0444, func(*Kernel, *Process) string { return cgText(c.available()) }, nil)
	c.file("cgroup.subtree_control", 0644, func(*Kernel, *Process) string { return cgText(c.subtree) }, c.setSubtree)
	pids := func(k *Kernel, p *Process) string {
		var b strings.Builder
		for _, o := range c.members(false) {
			if n := p.pidNS.local(o.pid); n != 0 || p.pidNS == nil {
				fmt.Fprintln(&b, n)
			} else {
				fmt.Fprintln(&b, 0)
			}
		}
		return b.String()
	}
	c.file("cgroup.procs", 0644, pids, func(t *Thread, s string) int64 { return c.attach(t, s, false) })
	c.file("cgroup.threads", 0644, func(k *Kernel, p *Process) string {
		var l []int
		for _, o := range c.members(false) {
			for tid := range o.threads {
				l = append(l, p.pidNS.local(tid))
			}
		}
		slices.Sort(l)
		var b strings.Builder
		for _, n := range l {
			fmt.Fprintln(&b, n)
		}
		return b.String()
	}, func(t *Thread, s string) int64 { return c.attach(t, s, true) })
	c.amount("cgroup.max.depth", &c.depthMax, cgCount, nil)
	c.amount("cgroup.max.descendants", &c.kidsMax, cgCount, nil)
	c.file("cgroup.stat", 0444, func(*Kernel, *Process) string {
		return fmt.Sprintf("nr_descendants %d\nnr_dying_descendants 0\n", c.descendants())
	}, nil)
	c.file("cpu.stat", 0444, func(*Kernel, *Process) string { return c.cpuStat() }, nil)
	c.file("cpu.stat.local", 0444, func(*Kernel, *Process) string {
		return fmt.Sprintf("throttled_usec %d\n", shim.GroupStat(c.id).ThrottledNs/1000)
	}, nil)
	if root {
		return
	}
	c.file("cgroup.type", 0644, func(*Kernel, *Process) string { return c.kind() + "\n" }, func(t *Thread, s string) int64 {
		if s != "threaded" {
			return -EINVAL
		}
		return -EOPNOTSUPP // (there are none: LINUX_ABI.md)
	})
	ev := c.file("cgroup.events", 0444, func(*Kernel, *Process) string {
		return fmt.Sprintf("populated %d\nfrozen %d\n", b2i(c.populated), b2i(c.frozen))
	}, nil)
	ev.ver = &c.eventsVer
	c.file("cgroup.freeze", 0644, func(*Kernel, *Process) string { return fmt.Sprintln(b2i(c.freeze)) }, func(t *Thread, s string) int64 {
		n, e := cgInt(s, 32)
		if e != 0 {
			return e
		}
		if n != 0 && n != 1 {
			return -ERANGE
		}
		c.freeze = n == 1
		for _, p := range c.members(true) {
			for _, o := range p.threads {
				k.notifyLocked(o)
			}
		}
		k.changedLocked()
		k.cgSettle()
		return 0
	})
	c.file("cgroup.kill", 0200, nil, func(t *Thread, s string) int64 {
		n, e := cgInt(s, 32)
		if e != 0 {
			return e
		}
		if n != 1 {
			return -ERANGE
		}
		for _, p := range c.members(true) {
			k.sendProcessSignalLocked(p, sigKILL, sigInfo{code: siKernel})
		}
		return 0
	})
	c.controllerFiles(c.available())
}

// controllerFiles adds the files of the controllers in set.
func (c *cgroup) controllerFiles(set int) {
	if set&cgCPU != 0 {
		c.weight, c.idle, c.quota, c.period = 1024, false, cgNoLimit, 100000
		c.file("cpu.weight", 0644, func(*Kernel, *Process) string {
			return fmt.Sprintln(min(max((c.shares()*100+512)/1024, 1), 10000))
		}, func(t *Thread, s string) int64 {
			n, err := strconv.ParseUint(strings.TrimPrefix(s, "+"), 0, 64)
			if err != nil {
				return -EINVAL
			}
			if n < 1 || n > 10000 {
				return -ERANGE
			}
			return c.setWeight((n*1024 + 50) / 100)
		})
		c.file("cpu.weight.nice", 0644, func(*Kernel, *Process) string {
			best, at := uint64(math.MaxUint64), 0
			for n := -20; n < 20; n++ {
				w := niceWeight(n)
				if d := max(w, c.shares()) - min(w, c.shares()); d < best {
					best, at = d, n
				}
			}
			return fmt.Sprintln(at)
		}, func(t *Thread, s string) int64 {
			n, e := cgInt(s, 64)
			if e != 0 {
				return e
			}
			if n < -20 || n > 19 {
				return -ERANGE
			}
			return c.setWeight(niceWeight(int(n)))
		})
		c.file("cpu.idle", 0644, func(*Kernel, *Process) string { return fmt.Sprintln(b2i(c.idle)) }, func(t *Thread, s string) int64 {
			n, e := cgInt(s, 64)
			if e != 0 {
				return e
			}
			if n != 0 && n != 1 {
				return -EINVAL
			}
			if c.idle && n == 0 {
				c.weight = 1024
			}
			c.idle = n == 1
			c.applyCPU()
			return 0
		})
		c.file("cpu.max", 0644, func(*Kernel, *Process) string {
			return strings.TrimSpace(cgAmount(c.quota)) + fmt.Sprintf(" %d\n", c.period)
		}, func(t *Thread, s string) int64 {
			f := strings.Fields(s)
			if len(f) == 0 {
				return -EINVAL
			}
			q, p := uint64(cgNoLimit), c.period
			if f[0] != "max" {
				var err error
				if q, err = strconv.ParseUint(f[0], 10, 64); err != nil {
					return -EINVAL
				}
			}
			if len(f) > 1 {
				if v, err := strconv.ParseUint(f[1], 10, 64); err == nil {
					p = v
				}
			}
			if q < 1000 || p < 1000 || p > 1000000 || q != cgNoLimit && q > 1<<44 {
				return -EINVAL
			}
			c.quota, c.period = q, p
			c.applyCPU()
			return 0
		})
	}
	if set&cgMemory != 0 {
		c.low, c.min, c.high, c.max, c.oomGroup = 0, 0, cgNoLimit, cgNoLimit, false
		c.mem, c.memLocal = cgMemEvents{}, cgMemEvents{}
		used := func(k *Kernel, p *Process) string { return fmt.Sprintln(shim.GroupStat(c.id).Pages * pageSize) }
		c.file("memory.current", 0444, used, nil)
		c.file("memory.peak", 0644, func(*Kernel, *Process) string { return fmt.Sprintln(shim.GroupStat(c.id).Peak * pageSize) }, nil).open = c.openPeak
		c.amount("memory.min", &c.min, cgBytes, nil)
		c.amount("memory.low", &c.low, cgBytes, nil)
		c.amount("memory.high", &c.high, cgBytes, func() {
			c.applyMemory()
			c.shrinkTo(c.high)
		})
		c.amount("memory.max", &c.max, cgBytes, func() {
			c.applyMemory()
			c.shrinkTo(c.max)
			if c.over(c.max) {
				c.memEvent(func(e *cgMemEvents) { e.oom++ })
				c.k.cgKill(c)
			}
		})
		c.file("memory.events", 0444, func(*Kernel, *Process) string { return c.mem.text() }, nil).ver = &c.memVer
		c.file("memory.events.local", 0444, func(*Kernel, *Process) string { return c.memLocal.text() }, nil).ver = &c.memLocalVer
		c.file("memory.stat", 0444, func(*Kernel, *Process) string {
			var file, shmem uint64
			c.each(func(x *cgroup) { file, shmem = file+x.files, shmem+x.shmem })
			all := shim.GroupStat(c.id).Pages
			return fmt.Sprintf("anon %d\nfile %d\nshmem %d\n", (all-min(all, file+shmem))*pageSize, (file+shmem)*pageSize, shmem*pageSize)
		}, nil)
		c.swapMax, c.swapHigh = cgNoLimit, cgNoLimit
		c.file("memory.swap.current", 0444, func(*Kernel, *Process) string { return fmt.Sprintln(c.swapped * pageSize) }, nil)
		c.amount("memory.swap.max", &c.swapMax, cgBytes, nil)
		c.amount("memory.swap.high", &c.swapHigh, cgBytes, nil)
		c.file("memory.swap.events", 0444, func(*Kernel, *Process) string {
			return fmt.Sprintf("high %d\nmax %d\nfail %d\n", c.swapHighN, c.swapOver, c.swapFail)
		}, nil)
		c.file("memory.oom.group", 0644, func(*Kernel, *Process) string { return fmt.Sprintln(b2i(c.oomGroup)) }, func(t *Thread, s string) int64 {
			n, e := cgInt(s, 32)
			if e != 0 {
				return e
			}
			if n != 0 && n != 1 {
				return -EINVAL
			}
			c.oomGroup = n == 1
			return 0
		})
		c.file("memory.reclaim", 0200, nil, func(t *Thread, s string) int64 {
			n, e := cgBytes(s)
			if e != 0 {
				return e
			}
			if want := int(min(n/pageSize, 1<<30)); c.k.reclaimGroup(c, want) < want {
				return -EAGAIN
			}
			return 0
		})
	}
	if set&cgPids != 0 {
		c.pidsMax, c.pidsPeak, c.pidsOver, c.pidsHere = cgNoLimit, c.tasks(), 0, 0
		c.amount("pids.max", &c.pidsMax, func(s string) (uint64, int64) {
			if s == "max" {
				return cgNoLimit, 0
			}
			n, e := cgInt(s, 64)
			if e == 0 && (n < 0 || n > 4194304) {
				e = -EINVAL
			}
			return uint64(n), e
		}, nil)
		c.file("pids.current", 0444, func(*Kernel, *Process) string { return fmt.Sprintln(c.tasks()) }, nil)
		c.file("pids.peak", 0444, func(*Kernel, *Process) string { return fmt.Sprintln(c.pidsPeak) }, nil)
		c.file("pids.events", 0444, func(*Kernel, *Process) string { return fmt.Sprintf("max %d\n", c.pidsOver) }, nil).ver = &c.pidsVer
		c.file("pids.events.local", 0444, func(*Kernel, *Process) string { return fmt.Sprintf("max %d\n", c.pidsHere) }, nil).ver = &c.pidsLocalVer
	}
}

// openPeak makes memory.peak's open file i one of its own: a write to it
// starts the peak anew for who reads through it, and for nobody else.
func (c *cgroup) openPeak(i *inode) {
	var mine *uint64
	all := i.again
	i.again = func() string {
		if mine == nil || c.dead {
			return all()
		}
		return fmt.Sprintln(max(*mine, shim.GroupStat(c.id).Since) * pageSize)
	}
	i.set = func(k *Kernel, t *Thread, b []byte) int64 {
		switch {
		case c.dead:
			return -ENODEV
		case len(b) == 0:
			return 0
		case strings.TrimSpace(string(b)) == "":
			return -EINVAL
		}
		now, before := shim.GroupPeakReset(c.id)
		c.peaks = slices.DeleteFunc(c.peaks, func(w weak.Pointer[uint64]) bool {
			v := w.Value()
			if v != nil {
				*v = max(*v, before)
			}
			return v == nil
		})
		if mine == nil {
			mine = new(uint64)
			c.peaks = append(c.peaks, weak.Make(mine))
		}
		*mine = now
		return int64(len(b))
	}
}

// setSubtree: "+cpu -memory ...".
func (c *cgroup) setSubtree(t *Thread, s string) int64 {
	on, off := 0, 0
	for _, w := range strings.Fields(s) {
		bit := 0
		for _, n := range cgNames {
			if w[1:] == n.name {
				bit = n.bit
			}
		}
		if bit == 0 {
			return -EINVAL
		}
		switch w[0] {
		case '+':
			on, off = on|bit, off&^bit
		case '-':
			on, off = on&^bit, off|bit
		default:
			return -EINVAL
		}
	}
	on, off = on&^c.subtree, off&c.subtree
	if on&^c.available() != 0 {
		return -ENOENT
	}
	for _, x := range c.kids {
		if x.subtree&off != 0 {
			return -EBUSY
		}
	}
	if on == 0 && off == 0 {
		return 0
	}
	if on != 0 && c.parent != nil && c.hasTasks() {
		busy := on&^cgThreaded != 0 || c.subtree&^cgThreaded != 0
		for _, x := range c.kids {
			busy = busy || len(x.members(true)) > 0
		}
		if busy {
			return -EBUSY
		}
	}
	c.subtree = c.subtree&^off | on
	for _, x := range c.kids {
		x.controllerFiles(on)
		for _, n := range cgNames {
			if off&n.bit == 0 {
				continue
			}
			for _, f := range slices.Clone(x.dir.order) {
				if x.dir.ents[f] != nil && strings.HasPrefix(f, n.name+".") && !strings.HasPrefix(f, "cpu.stat") {
					c.k.fs.unlink(x.dir, f)
				}
			}
			switch n.bit {
			case cgCPU:
				x.weight, x.idle, x.quota, x.period = 1024, false, cgNoLimit, 100000
				x.applyCPU()
			case cgMemory:
				x.max, x.high = cgNoLimit, cgNoLimit
				x.applyMemory()
			case cgPids:
				x.pidsMax = cgNoLimit
			}
		}
	}
	return 0
}

// attach moves the process (or, one, the thread) that s names into c.
func (c *cgroup) attach(t *Thread, s string, one bool) int64 {
	k := c.k
	n, e := cgInt(s, 32)
	if e != 0 || n < 0 {
		return -EINVAL
	}
	p := t.p
	if n != 0 {
		o := k.threadByTID(t.pidArg(int(n)))
		if o == nil {
			if z := k.procs[t.pidArg(int(n))]; z != nil && !z.reaped {
				return 0 // (a zombie stays where it is)
			}
			return -ESRCH
		}
		p = o.p
	}
	if e := c.mayAttach(t, k.cgOf(p), one); e != 0 {
		return e
	}
	k.cgMove(p, c)
	return 0
}

// mayAttach: may t move somebody (one: a single thread) out of from into c?
func (c *cgroup) mayAttach(t *Thread, from *cgroup, one bool) int64 {
	k := c.k
	// cgroup_procs_write_permission: the right to move at the lowest group
	// above both, and no way out of or into what the namespace does not show.
	common := from
	for !c.under(common) {
		common = common.parent
	}
	if !permitted(t.cred, common.dir.ents["cgroup.procs"], mayWrite, false) {
		return -EACCES
	}
	if top := k.cgNSRoot(t.nss()); k.cgDelegate && (!from.under(top) || !c.under(top)) {
		return -ENOENT
	}
	if c.parent != nil {
		if !c.validDomain() {
			return -EOPNOTSUPP
		}
		if c.subtree != 0 && (!one || from != c) {
			return -EBUSY
		}
	}
	if one && from != c {
		return -EOPNOTSUPP
	}
	return 0
}

// cgMove puts p into c. What it has in memory stays charged where it was.
func (k *Kernel) cgMove(p *Process, c *cgroup) {
	if k.cgOf(p) == c {
		return
	}
	p.cg = c
	for _, o := range p.threads {
		shim.SetTaskGroup(o.task, c.id)
		k.notifyLocked(o) // (the new one may be frozen, or the old one)
	}
	if p.mm != nil && !p.mm.freed {
		p.mm.setGroup(c)
	}
	c.sawTasks()
	k.changedLocked()
	k.cgSettle()
}

// ---------------------------------------------------------------------------
// The tree
// ---------------------------------------------------------------------------

func (k *Kernel) cgMkdir(t *Thread, dir *inode, name string, mode uint32) int64 {
	up := dir.cg
	if up.dead {
		return -ENODEV
	}
	if strings.Contains(name, "\n") {
		return -EINVAL
	}
	depth := uint64(1)
	for a := up; a != nil; a = a.parent {
		if a.descendants() >= a.kidsMax || depth > a.depthMax {
			return -EAGAIN
		}
		depth++
	}
	id := shim.GroupNew(up.id)
	if id == 0 {
		return -ENOMEM
	}
	c := &cgroup{k: k, name: name, parent: up, id: id, depthMax: cgNoLimit, kidsMax: cgNoLimit,
		weight: 1024, quota: cgNoLimit, period: 100000, high: cgNoLimit, max: cgNoLimit, pidsMax: cgNoLimit}
	k.cgByID[id] = c
	up.kids = append(up.kids, c)
	c.dir = k.fs.newInode(sIFDIR|mode&07777, t.cred.FSUID, t.cred.FSGID)
	c.dir.synth, c.dir.cg = true, c
	k.fs.link(up.dir, name, c.dir)
	c.fill()
	return 0
}

func (k *Kernel) cgRmdir(dir *inode) int64 {
	c := dir.cg
	if c.parent == nil || len(c.kids) > 0 || c.hasTasks() {
		return -EBUSY
	}
	up := c.parent
	c.dead, c.dir.unlinked = true, true
	k.fs.unlink(up.dir, c.name)
	up.kids = slices.DeleteFunc(up.kids, func(x *cgroup) bool { return x == c })
	k.sw.regroup(c.id, up.id)
	up.files, up.shmem = up.files+c.files, up.shmem+c.shmem // (who is still charged is so further up)
	for i, x := range k.cgByID {
		if x == c {
			k.cgByID[i] = up
		}
	}
	shim.GroupFree(c.id)
	return 0
}

func cgOptions(opts string) (map[string]bool, bool) {
	set := map[string]bool{}
	for _, o := range strings.Split(opts, ",") {
		switch o {
		case "":
		case "nsdelegate", "favordynmods", "memory_localevents", "memory_recursiveprot", "memory_hugetlb_accounting", "pids_localevents":
			set[o] = true
		default:
			return nil, false
		}
	}
	return set, true
}

// cgMount gives the root for a new mount of cgroup2, and takes its options.
func (k *Kernel) cgMount(t *Thread, opts string) (*inode, int64) {
	set, ok := cgOptions(opts)
	if !ok {
		return nil, -EINVAL
	}
	k.cgRoot()
	top := k.cgNSRoot(t.nss())
	if t.nss().cgroup == nil { // (others get what there is)
		k.cgDelegate, k.cgOpts = set["nsdelegate"], ""
		for _, o := range []string{"nsdelegate", "favordynmods", "memory_localevents", "memory_recursiveprot", "memory_hugetlb_accounting", "pids_localevents"} {
			if set[o] {
				k.cgOpts += "," + o
			}
		}
	}
	return top.dir, 0
}

// cgSettle looks at who has become empty, inhabited, frozen or thawed since
// it was last shown in cgroup.events.
func (k *Kernel) cgSettle() {
	if k.cgroups == nil {
		return
	}
	k.cgroups.settle()
}

func (c *cgroup) settle() (living, awake bool) {
	for _, x := range c.kids {
		l, a := x.settle()
		living, awake = living || l, awake || a
	}
	k := c.k
	for _, p := range k.procs {
		if p.zombie || len(p.threads) == 0 || k.cgOf(p) != c {
			continue
		}
		living = true
		for _, t := range p.threads {
			awake = awake || !t.iced && !t.asleep && !p.stopped
		}
	}
	if c.parent == nil {
		return
	}
	frozen := !awake && c.isFrozen()
	if living != c.populated || frozen != c.frozen {
		c.populated, c.frozen = living, frozen
		c.eventsVer++
		k.anyChangedLocked()
	}
	return
}

// isFrozen: c or a group above it is to be.
func (c *cgroup) isFrozen() bool {
	for ; c != nil; c = c.parent {
		if c.freeze {
			return true
		}
	}
	return false
}

// iceLocked holds t while its group is frozen. A signal that kills it ends
// that too.
func (k *Kernel) iceLocked(t *Thread) {
	if t.p.cg == nil || !t.p.cg.isFrozen() {
		return
	}
	t.iced = true
	k.cgSettle()
	for t.p.cg != nil && t.p.cg.isFrozen() && !t.exit && !t.p.exiting && (t.pending|t.p.pending)&bit(sigKILL) == 0 {
		k.waitq.Wait()
	}
	t.iced = false
	k.cgSettle()
}

// ---------------------------------------------------------------------------
// pids
// ---------------------------------------------------------------------------

// tasks counts the threads in c and below, zombies too.
func (c *cgroup) tasks() (n uint64) {
	for _, p := range c.k.procs {
		if !p.reaped && c.k.cgOf(p).under(c) {
			n += uint64(max(len(p.threads), 1))
		}
	}
	return n
}

func (c *cgroup) sawTasks() {
	for ; c != nil && c.parent != nil; c = c.parent {
		if c.parent.subtree&cgPids != 0 {
			c.pidsPeak = max(c.pidsPeak, c.tasks())
		}
	}
}

// cgMayFork: one task more in c (nil: the root).
func (k *Kernel) cgMayFork(in *cgroup) bool {
	for c := in; c != nil && c.parent != nil; c = c.parent {
		if c.pidsMax == cgNoLimit || c.tasks() < c.pidsMax {
			continue
		}
		for b := in; b != c; b = b.parent { // (it counted there, and was taken back)
			b.pidsPeak = max(b.pidsPeak, b.tasks()+1)
		}
		c.pidsHere++
		c.pidsLocalVer++
		for ; c != nil && c.parent != nil; c = c.parent {
			c.pidsOver++
			c.pidsVer++
		}
		k.anyChangedLocked()
		return false
	}
	return true
}

// ---------------------------------------------------------------------------
// cpu
// ---------------------------------------------------------------------------

// niceWeight: sched_prio_to_weight, 1024 for nice 0.
func niceWeight(n int) uint64 {
	return [40]uint64{88761, 71755, 56483, 46273, 36291, 29154, 23254, 18705, 14949, 11916, 9548, 7620, 6100, 4904, 3906, 3121, 2501, 1991, 1586, 1277,
		1024, 820, 655, 526, 423, 335, 272, 215, 172, 137, 110, 87, 70, 56, 45, 36, 29, 23, 18, 15}[n+20]
}

// shares is c's weight; cpu.idle: WEIGHT_IDLEPRIO.
func (c *cgroup) shares() uint64 {
	if c.idle {
		return 3
	}
	return c.weight
}

func (c *cgroup) setWeight(w uint64) int64 {
	if c.idle {
		return -EINVAL
	}
	c.weight = w
	c.applyCPU()
	return 0
}

func (c *cgroup) applyCPU() {
	q := uint64(0)
	if c.quota != cgNoLimit {
		q = c.quota * 1000
	}
	shim.GroupSetCPU(c.id, c.shares(), q, c.period*1000)
}

func (c *cgroup) cpuStat() string {
	if c.parent == nil {
		var ns uint64
		for _, p := range c.k.procs {
			ns += uint64(p.deadCPU)
			for _, t := range p.threads {
				ns += shim.TaskCPUNs(t.task)
			}
		}
		return fmt.Sprintf("usage_usec %d\nuser_usec %d\nsystem_usec 0\nnice_usec 0\n", ns/1000, ns/1000)
	}
	s := shim.GroupStat(c.id)
	b := fmt.Sprintf("usage_usec %d\nuser_usec %d\nsystem_usec 0\nnice_usec 0\n", s.CPUNs/1000, s.CPUNs/1000)
	if c.available()&cgCPU != 0 {
		b += fmt.Sprintf("nr_periods %d\nnr_throttled %d\nthrottled_usec %d\nnr_bursts 0\nburst_usec 0\n", s.Periods, s.Throttles, s.ThrottledNs/1000)
	}
	return b
}

// ---------------------------------------------------------------------------
// memory
// ---------------------------------------------------------------------------

func (c *cgroup) applyMemory() {
	limit := uint64(0)
	if m := min(c.max, c.high); m != cgNoLimit {
		limit = max(m/pageSize, 1)
	}
	shim.GroupSetLimit(c.id, limit)
}

func (c *cgroup) over(limit uint64) bool { return shim.GroupStat(c.id).Pages > limit/pageSize }

func (c *cgroup) shrinkTo(limit uint64) {
	if have, want := shim.GroupStat(c.id).Pages, limit/pageSize; have > want {
		c.k.reclaimGroup(c, int(have-want))
	}
}

// reclaimGroup gives back up to n of the pages that c and the groups below
// are charged for: of files, then of processes, if there is swap space.
func (k *Kernel) reclaimGroup(c *cgroup, n int) int {
	k.pc.only = c
	freed := k.reclaimLocked(n)
	k.pc.only = nil
	if freed < n && k.swapOnFor(c) {
		freed += k.swapOutLocked(n-freed, func(m *addrSpace) bool { return k.cgByID[m.grp&(shim.MaxGroups-1)].under(c) }, false)
	}
	return freed
}

func (e *cgMemEvents) bump(ver *uint64, f func(*cgMemEvents)) { f(e); *ver++ }

func (c *cgroup) memEvent(f func(*cgMemEvents)) {
	if c == nil {
		return
	}
	c.memLocal.bump(&c.memLocalVer, f)
	for ; c != nil && c.parent != nil; c = c.parent {
		c.mem.bump(&c.memVer, f)
	}
}

// cgRoom makes room for a page that the group of m may not take. It returns
// whether to try again; if not, m's process itself was killed, or the limit
// was not what stood in the way.
func (k *Kernel) cgRoom(m *addrSpace) bool {
	id := m.grp
	full := shim.GroupFull(id)
	if full == 0 {
		return false // (all memory is used up, not the group's)
	}
	c := k.cgByID[full]
	if c == nil || c.id != full {
		return false
	}
	used := shim.GroupStat(full).Pages
	if c.max == cgNoLimit || used < c.max/pageSize { // memory.high: slower, not less
		c.memEvent(func(e *cgMemEvents) { e.high++ })
		if k.reclaimGroup(c, 32) == 0 {
			// Let it go on for a piece, later (mem_cgroup_handle_over_high).
			shim.GroupSetLimit(full, min(used+32, max(c.max/pageSize, 1)))
			over := used - min(used, c.high/pageSize)
			wait := time.Duration(over*over) * time.Millisecond / time.Duration(max(c.high/pageSize/16, 1))
			c.highUntil = time.Now().Add(min(wait, 2*time.Second))
		}
		k.anyChangedLocked()
		return true
	}
	c.memEvent(func(e *cgMemEvents) { e.max++ })
	if k.reclaimGroup(c, 32) > 0 {
		k.anyChangedLocked()
		return true
	}
	c.memEvent(func(e *cgMemEvents) { e.oom++ })
	k.cgKill(c)
	k.anyChangedLocked()
	for _, p := range k.procs {
		if p.mm == m && p.exiting {
			return false
		}
	}
	// Somebody else was killed. What it had comes back when it is gone;
	// until then there is a little more for the others.
	c.loan = true
	shim.GroupSetLimit(full, used+32)
	return true
}

// cgDied: p's threads and memory are gone.
func (k *Kernel) cgDied(p *Process) {
	for c := p.cg; c != nil && c.parent != nil; c = c.parent {
		if c.loan {
			c.loan = false
			c.applyMemory()
		}
	}
	k.cgSettle()
}

// cgKill ends the largest process of c and below (memory.oom.group: all of
// the topmost group that says so). False: there was none left to kill.
func (k *Kernel) cgKill(c *cgroup) bool {
	var worst *Process
	size, total := int64(0), int64(ramPages())
	if m := c.max / pageSize; m > 0 && m < uint64(total) {
		total = int64(m)
	}
	for _, p := range c.members(true) {
		if p.exiting || p.pending&bit(sigKILL) != 0 {
			return true // one is on its way out already
		}
		if n, ok := p.badness(total); ok && (worst == nil || n > size) {
			worst, size = p, n
		}
	}
	if worst == nil {
		return false
	}
	in := k.cgOf(worst)
	all := []*Process{worst}
	var group *cgroup
	for g := in; g != nil; g = g.parent {
		if g.oomGroup {
			group = g
		}
		if g == c {
			break
		}
	}
	if group != nil {
		all = group.members(true)
		group.memEvent(func(e *cgMemEvents) { e.oomGroupKill++ })
		in.memEvent(func(e *cgMemEvents) { e.oomKill++ }) // (Linux counts the one it chose twice)
	}
	for _, p := range all {
		k.cgOf(p).memEvent(func(e *cgMemEvents) { e.oomKill++ })
		fmt.Fprintf(k.log, "[linux] memory of %s is used up: pid %d (%s) killed\n", c.path(k.cgRoot()), p.pid, p.name)
		k.terminateLocked(p, sigKILL, "memory limit of its control group")
	}
	return true
}

// highWait delays t for what its groups had beyond memory.high.
func (k *Kernel) highWait(t *Thread) {
	for c := t.p.cg; c != nil; c = c.parent {
		if d := time.Until(c.highUntil); d > 0 && !c.highUntil.IsZero() {
			k.blockLocked(t, nil, d)
			c.highUntil = time.Time{}
		}
	}
}

// chargePages counts n pages (or, negative, no longer) for the group with
// this id: memory of tmpfs files, which is the kernel's own.
func (k *Kernel) chargePages(id int, n int64) {
	if c := k.cgByID[id&(shim.MaxGroups-1)]; id != 0 && c != nil {
		c.shmem += uint64(n)
		shim.GroupCharge(id, n)
	}
}

// cgSwapRoom reports whether the group grp and those above it may have a page
// more in swap space.
func (k *Kernel) cgSwapRoom(grp int) bool {
	for c := k.cgByID[grp&(shim.MaxGroups-1)]; c != nil && c.parent != nil; c = c.parent {
		if c.swapMax != cgNoLimit && c.swapped >= c.swapMax/pageSize {
			for ; c != nil && c.parent != nil; c = c.parent {
				c.swapOver++
				c.swapFail++
			}
			return false
		}
	}
	return true
}

// swapOnFor: pages of c's processes can go to swap space.
func (k *Kernel) swapOnFor(c *cgroup) bool {
	if !swapOn.Load() {
		return false
	}
	for ; c != nil && c.parent != nil; c = c.parent {
		if c.swapMax != cgNoLimit && c.swapped >= c.swapMax/pageSize {
			return false
		}
	}
	return true
}

// cgSwapped: a page of the group grp is in swap space now (n: 1), or no
// longer (-1).
func (k *Kernel) cgSwapped(grp, n int) {
	if grp == 0 || k.cgroups == nil {
		return
	}
	for c := k.cgByID[grp&(shim.MaxGroups-1)]; c != nil && c.parent != nil; c = c.parent {
		c.swapped += uint64(n)
	}
}

// cgCached: the frame pa is a page of a file now (n: 1), or no longer (-1).
func (k *Kernel) cgCached(pa uintptr, n int) {
	if k.cgroups == nil || k.pc.freeFn != nil {
		return
	}
	if n > 0 {
		shim.ChargeFrame(pa, k.charge)
	}
	if c := k.cgByID[shim.FrameGroup(pa)]; c != nil {
		c.files += uint64(n)
	}
}

// cgShared: the frame pa is a page of shared memory now (n: 1), or no longer.
func (k *Kernel) cgShared(pa uintptr, n int) {
	if c := k.cgByID[shim.FrameGroup(pa)]; c != nil {
		c.shmem += uint64(n)
	}
}

func (m *addrSpace) setGroup(c *cgroup) {
	m.grp, m.k = c.id, c.k
	shim.SetMMGroup(m.id, c.id)
}
