package linux

import (
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
)

// perf accounts where upcall service time goes (M07.5). It is written only
// with k.mu held, except lockWait, which serve adds after taking k.mu.
//
// Times are wall-clock inside the kernel: a syscall that blocks (wait4,
// read on a pipe) counts its sleep too, so "ns" is latency, not CPU.
type perf struct {
	nr        map[uint64]*perfCount
	fault     perfCount
	lockWait  time.Duration // waiting for k.mu at upcall entry
	lockWaits uint64
	service   time.Duration // k.mu held, upcall entry to resume
	// dispatcher stages (atomic: no k.mu): futex return -> upcalls taken,
	// and ev signalled -> the thread's goroutine runs
	takeNs, takes, handNs, hands atomic.Int64
	abi                          map[abiKey]*abiSeen // M07H errno inventory
}

type perfCount struct {
	n  uint64
	ns time.Duration
}

func (c *perfCount) add(d time.Duration) { c.n++; c.ns += d }

// PerfReport writes the upcall cost table: per syscall, sorted by total time.
// Lines start with "[perf]" so log comparisons can drop them.
// abiGapErrnos are the results that may mean "not implemented" rather
// than a caller error; M07H inventories them per syscall (first caller
// and arguments kept for triage). Other errnos are only counted.
var abiGapErrnos = map[int]string{ENOSYS: "ENOSYS", EINVAL: "EINVAL", EOPNOTSUPP: "EOPNOTSUPP", ENODEV: "ENODEV", ENOMEM: "ENOMEM", EAFNOSUPPORT: "EAFNOSUPPORT", EPROTONOSUPPORT: "EPROTONOSUPPORT"}

type abiKey struct {
	nr    uint64
	errno int
}

type abiSeen struct {
	n     uint64
	first string // pid, name and the first three arguments of the first call
}

// abiGap records a syscall that failed with errno (k.mu held).
func (k *Kernel) abiGap(t *Thread, nr uint64, errno int, a [6]uint64) {
	if _, ok := abiGapErrnos[errno]; !ok {
		return
	}
	key := abiKey{nr, errno}
	s := k.perf.abi[key]
	if s == nil {
		if k.perf.abi == nil {
			k.perf.abi = map[abiKey]*abiSeen{}
		}
		s = &abiSeen{first: fmt.Sprintf("pid=%d comm=%q a0=%#x a1=%#x a2=%#x", t.p.pid, t.p.name, a[0], a[1], a[2])}
		k.perf.abi[key] = s
	}
	s.n++
}

// traceCall writes down a system call of the programs that the boot argument
// linux.trace= names, with the names among its arguments.
func (k *Kernel) traceCall(t *Thread, nr uint64, a [6]uint64, v int64) {
	s := fmt.Sprintf("[trace %7.3f] %d %s: %d(", time.Since(bootTime).Seconds(), t.tid, t.comm(), nr)
	for i, x := range a {
		if i > 0 {
			s += ", "
		}
		if x > 0xffff {
			if n, err := k.readString(t.p, x, 120); err == nil && len(n) > 1 && !strings.ContainsFunc(n, func(r rune) bool { return r < 32 || r > 126 }) {
				s += strconv.Quote(n)
				continue
			}
		}
		s += fmt.Sprintf("%#x", x)
	}
	fmt.Fprintf(k.log, "%s) = %d\n", s, v)
}

// ABIReport prints the inventory of possibly-unimplemented results.
func (k *Kernel) ABIReport(w io.Writer) {
	keys := make([]abiKey, 0, len(k.perf.abi))
	for key := range k.perf.abi {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].nr != keys[j].nr {
			return keys[i].nr < keys[j].nr
		}
		return keys[i].errno < keys[j].errno
	})
	for _, key := range keys {
		s := k.perf.abi[key]
		fmt.Fprintf(w, "[abi] nr=%d %s n=%d first: %s\n", key.nr, abiGapErrnos[key.errno], s.n, s.first)
	}
}

func (k *Kernel) PerfReport(w io.Writer, top int) {
	k.mu.Lock()
	defer k.mu.Unlock()
	pf := &k.perf
	type row struct {
		nr uint64
		c  perfCount
	}
	rows := make([]row, 0, len(pf.nr))
	var total perfCount
	for nr, c := range pf.nr {
		rows = append(rows, row{nr, *c})
		total.n += c.n
		total.ns += c.ns
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].c.ns > rows[j].c.ns })
	fmt.Fprintf(w, "[perf] upcall syscalls=%d syscall_ms=%d faults=%d fault_ms=%d lock_waits=%d lock_wait_ms=%d service_ms=%d\n",
		total.n, total.ns.Milliseconds(), pf.fault.n, pf.fault.ns.Milliseconds(), pf.lockWaits, pf.lockWait.Milliseconds(), pf.service.Milliseconds())
	fmt.Fprintf(w, "[perf] fault_around pages=%d\n", faultAroundMapped.Load())
	fmt.Fprintf(w, "[perf] fast_faults n=%d ms=%d anon_around=%d\n", fastFaults.Load(), fastFaultNs.Load()/1e6, anonAroundMapped.Load())
	fmt.Fprintf(w, "[perf] prefetch pages=%d dropped=%d unlocked_ms=%d\n", prefetchPages.Load(), prefetchDropped.Load(), prefetchNs.Load()/1e6)
	if n := pf.takes.Load(); n > 0 {
		fmt.Fprintf(w, "[perf] dispatch take_avg_us=%d takes=%d", pf.takeNs.Load()/n/1000, n)
		if h := pf.hands.Load(); h > 0 {
			fmt.Fprintf(w, " handoff_avg_us=%d handoffs=%d", pf.handNs.Load()/h/1000, h)
		}
		fmt.Fprintf(w, " served_there=%d\n", k.served.Load())
	}
	for _, fs := range k.extVolumes() {
		{
			io, ind := fs.io, 0
			if e, ok := fs.volumeOps.(*ext2FS); ok {
				ind = len(e.ind)
			}
			fmt.Fprintf(w, "[perf] ext2 dev=%d data_r=%d data_w=%d ind_r=%d ind_cached=%d ino_r=%d ino_w=%d ino_unchanged=%d inodes=%d ra_reqs=%d\n",
				fs.devID, io.dataR, io.dataW, io.indR, ind, io.inoR, io.inoW, io.inoSkip, len(fs.inodes), io.raReqs)
		}
	}
	for i, r := range rows {
		if i == top {
			break
		}
		fmt.Fprintf(w, "[perf] nr=%d n=%d ms=%d avg_us=%d\n", r.nr, r.c.n, r.c.ns.Milliseconds(), (r.c.ns / time.Duration(r.c.n)).Microseconds())
	}
}
