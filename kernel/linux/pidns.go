package linux

import "strconv"

// PID namespaces (pid_namespaces(7)). The kernel counts all processes and
// threads by the first namespace's numbers; every other has a table of its
// own numbers for those in it and below it. What a program says or hears is
// turned over at the system call.

type pidNS struct {
	nsBase
	parent *pidNS
	depth  int
	init   *Process
	begun  bool // it has had an init
	dead   bool // which has ended: nobody is born there any more
	last   int
	in     map[int]int // the first's number -> its own
	out    map[int]int
}

const noPid = 1 << 40 // a number nobody has

func (k *Kernel) newPidNS(parent *pidNS, b nsBase) *pidNS {
	return &pidNS{nsBase: b, parent: parent, depth: parent.level() + 1, in: map[int]int{}, out: map[int]int{}}
}

func (n *pidNS) ownerNS() *userNS {
	if n == nil {
		return nil
	}
	return n.owner
}

func (n *pidNS) level() int {
	if n == nil {
		return 0
	}
	return n.depth
}

func (n *pidNS) under(top *pidNS) bool {
	for ; n != top; n = n.parent {
		if n == nil {
			return false
		}
	}
	return true
}

// enter gives a new process or thread its numbers in n and those above.
func (n *pidNS) enter(pid int) {
	for ; n != nil; n = n.parent {
		n.last++
		n.in[pid], n.out[n.last] = n.last, pid
	}
}

func (k *Kernel) forgetPid(n *pidNS, pid int) {
	if n == nil {
		return
	}
	for _, p := range k.procs { // it still names a group or a session
		if p.pid != pid && (p.pgid == pid || p.sid == pid) {
			return
		}
	}
	for ; n != nil; n = n.parent {
		delete(n.out, n.in[pid])
		delete(n.in, pid)
	}
}

// local is n's number for one of the first's: 0 for whom it does not know.
func (n *pidNS) local(pid int) int {
	if n == nil {
		return pid
	}
	return n.in[pid]
}

// global is the first's number for one of n's; a negative one is a group.
func (n *pidNS) global(pid int) int {
	switch {
	case n == nil || pid == 0:
		return pid
	case pid < 0:
		return -n.global(-pid)
	}
	if g, ok := n.out[pid]; ok {
		return g
	}
	return noPid
}

func (t *Thread) pidArg(pid int) int  { return t.p.pidNS.global(pid) }
func (t *Thread) showPid(pid int) int { return t.p.pidNS.local(pid) }
func (t *Thread) vtid() int           { return t.p.pidNS.local(t.tid) }
func (t *Thread) pidResult(r int64) int64 {
	if r <= 0 {
		return r
	}
	return int64(t.showPid(int(r)))
}

// nsPids is the text of status' NS lines: the numbers from top's down.
func (p *Process) nsPids(top *pidNS, pid int) (s string) {
	for n := p.pidNS; ; n = n.parent {
		s = "\t" + strconv.Itoa(n.local(pid)) + s
		if n == top || n == nil {
			return
		}
	}
}

// isInit: PID 1 of the system or of its namespace.
func (p *Process) isInit() bool { return p.pid == 1 || p.pidNS != nil && p.pidNS.init == p }

// reaperOf: who takes the children of p when it ends (find_new_reaper).
func (k *Kernel) reaperOf(p *Process) *Process {
	for x := p.parent; x != nil && x.pidNS == p.pidNS; x = x.parent {
		if x.subreaper && !x.exiting && !x.zombie {
			return x
		}
	}
	init := k.procs[1]
	if p.pidNS != nil {
		init = p.pidNS.init
	}
	if init == p || init != nil && (init.zombie || init.exiting) {
		return nil
	}
	return init
}

// zapPidNS: the init of a namespace ends, and with it everybody there
// (zap_pid_ns_processes): it is gone only after they are.
func (k *Kernel) zapPidNS(p *Process) {
	n := p.pidNS
	n.dead = true
	for {
		left := false
		for _, o := range k.procs {
			if o == p || !o.pidNS.under(n) {
				continue
			}
			if !o.zombie {
				if left = true; !o.exiting {
					k.exitGroupLocked(o, Status{Signal: sigKILL})
				}
				continue
			}
			if o.parent == nil || o.parent.zombie || o.parent.pidNS.under(n) {
				if o.parent != nil {
					delete(o.parent.children, o.pid)
				}
				o.reaped = true
				delete(k.procs, o.pid)
				k.forgetPid(o.pidNS, o.pid)
			} else {
				left = true // whoever made it, outside, has not waited for it yet
			}
		}
		if !left {
			return
		}
		k.waitq.Wait()
	}
}
