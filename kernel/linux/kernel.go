// Package linux is Cookie's Linux ABI adapter for EL0 processes (M03): the
// process and thread model, address spaces (VMAs, demand paging, brk, mmap),
// the static ELF loader, the syscall dispatcher, signals and credentials.
//
// It is ordinary Go kernel code running in the runtime domain. The shim
// provides only mechanisms (shim/user.go, ADR-0004): address-space tables,
// EL0 tasks, upcalls and user copies. Every EL0 exception reaches this
// package as an upcall; a per-thread goroutine services it, blocking as a
// goroutine when the syscall blocks, then resumes the task.
package linux

import (
	"fmt"

	knet "cookie/kernel/net"
	"io"
	"os"
	"runtime"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"cookie/kernel/event"
	"cookie/shim"
)

// Kernel is the Linux personality. One instance per boot.
type Kernel struct {
	locks       map[*inode]*fileLocks // advisory file locks (lock.go)
	mu          sync.Mutex
	procs       map[int]*Process
	byTask      [shim.MaxTasks]atomic.Pointer[Thread] // written with mu held; the dispatcher reads it without mu
	nextPID     int
	load        [3]float64 // averages of what runs (countLoad)
	waitq       *sync.Cond // process state changes (exit, stop, continue)
	gen         uint64     // bumped with every waitq broadcast
	futex       map[futexKey][]*futexWaiter
	bootID      string
	lastMountID int
	devTm       *tmpfs                // the devtmpfs
	wbEvery     int                   // dirty_writeback_centisecs
	wbSet       chan int              // tells writeback of a new one
	firstIPC    ipcNS                 // the message queues of the first IPC namespace
	mqBytes     map[uint32]int64      // what the queues of each user count for (RLIMIT_MSGQUEUE)
	lastTmpfs   uint32                // device numbers of tmpfs instances
	pi          map[futexKey]*piState // robust.go
	rtTimers    map[*ktimer]bool      // armed on CLOCK_REALTIME (ktimer.go)
	cancelOnSet map[*openFile]bool    // timerfds with TFD_TIMER_CANCEL_ON_SET
	sigfds      map[*openFile]bool    // open signalfds (sigfd.go)
	fuses       int                   // mounted file systems of programs (fuse.go)
	fuseT       *Thread               // who looks up a name
	fdChange    chan struct{}         // closed (and replaced) on every file readiness change
	out         io.Writer             // raw serial output
	console     *tty                  // the console TTY
	// Of a console that is drawn on the screen (SetConsoleScreen), as Linux's
	// virtual terminals: KD_GRAPHICS keeps its text away also while no program
	// shows a picture, KD_TEXT does not.
	consoleScreen func(text bool)
	consoleHidden bool
	fs            *vfs
	OnReboot      func(cmd uint32)
	Cmdline       string // the boot command line (/proc/cmdline)
	rebootCmd     uint32
	stdin         io.Reader
	log           io.Writer // k.klog: the console log, recorded for syslog(2)
	klog          *klog
	nl            nlNet                     // netlink sockets and the link/address state the stack lacks
	ptys          []*pty                    // by index (pty.go)
	async         map[*openFile]*asyncState // O_ASYNC files (async.go)
	mapOrphans    map[*inode]bool           // unlinked, closed ext2 inodes still mapped (fsio.go)
	inAsync       bool
	devpts        []*devpts    // mounted devpts instances
	watchdog      *watchdogDev // /dev/watchdog; nil until it is first opened
	drm           *drmDev      // /dev/dri/card0 (drm.go)
	sound         *soundCard   // /dev/snd (sound.go)
	soundMic      *SoundCard   // a microphone that is not on the card
	videos        []*videoDev  // /dev/videoN (video.go)
	inputs        []*inputDev  // /dev/input/eventN (evdev.go)
	enosys        map[uint64]bool

	rtQueued int // queued real-time signal instances (all processes)

	traced      map[*Thread]bool // who is traced (ptrace.go)
	ghosts      []*ghost
	nrCount     map[uint64]uint64 // syscalls served, by number (evidence for the ABI table)
	mounts      []*mount
	rootMnt     *mount                  // the initial tmpfs root ("rootfs")
	goneTmpfs   []*tmpfs                // unmounted, perhaps still in use (tmpfs.go)
	initRoot    *mount                  // root= mounted by the kernel (boot.go): init's root and cwd
	cgroups     *cgroup                 // the root control group; nil: nobody has looked yet (cgroup.go)
	cgByID      [shim.MaxGroups]*cgroup // by the shim's number
	cgOpts      string                  // of the cgroup2 mount
	cgDelegate  bool                    // nsdelegate: a cgroup namespace is a border
	listeners   int                     // of seccomp notifications
	inotifies   []*inotify
	watching    int // inotify watches
	firstVer    uint64
	epolls      map[*openFile]bool // that are open
	lastUniq    uint64
	Trace       string // programs whose system calls are written down
	lastMount   uint64
	inCookie    uint32
	scLogged    int
	reader      *nsSet          // the namespaces of who opened the file that is generated now
	charge      int             // the group that files read now are charged to
	sw          swapper         // swap space (swap.go)
	pc          pageCache       // ext2 page-cache reclaim (pagecache.go)
	mountAt     map[mkey]*mount // top mount attached at (parent mount, point)
	blocks      []*blockDev     // disks and their partitions, by registration (gpt.go)
	diskSeq     uint64          // how many disks there ever were
	efiBoot     bool            // started by UEFI firmware (/sys/firmware/efi)
	lights      []*backlight
	hcis        []*hciDev
	sleep       sleep
	asleep      atomic.Bool
	efi         EFIVars           // its variable store (nil: no runtime services; efivarfs.go)
	net         *netNS            // the first (nil in an nsSet)
	nics        []*NIC            // the first is eth0
	drivers     map[string]string // those in use, and their versions (drivers.go)
	sysDevs     []*SysDevice      // sysdev.go: what is below comes later
	ueventSeq   uint64
	unixBound   map[*inode]*unixSock
	uts         utsNS
	firstNS     [8]nsBase        // those of the first namespaces, by kind (ns.go)
	liveNS      []any            // those that hold something (*mntNS, *netNS)
	nsMade      [limKinds]nsMade // nslimit.go
	nsMax       nsLimits
	nsfs        *mount
	peerIDs     map[int]bool  // in use (mntns.go)
	nsLast      uint64        // number of the namespace made last
	randomizeVA int           // /proc/sys/kernel/randomize_va_space (aslr.go)
	realtimeSet chan struct{} // closed and renewed when CLOCK_REALTIME is set (clock.go)

	upcalls, syscalls, faults, served atomic.Uint64
	perf                              perf // upcall cost accounting (perf.go)

	// MaxProcessPages is the resident-page quota of each new process (the
	// role of a memory cgroup limit); exceeding it OOM-kills the process.
	MaxProcessPages uint64
}

// New creates the kernel personality and starts its upcall dispatcher.
func New(console io.Writer, log io.Writer) *Kernel {
	k := &Kernel{
		procs:       map[int]*Process{},
		nextPID:     2, // 1 is init: the runtime domain itself
		futex:       map[futexKey][]*futexWaiter{},
		pi:          map[futexKey]*piState{},
		fdChange:    make(chan struct{}),
		out:         console,
		fs:          newVFS(),
		stdin:       os.Stdin,
		log:         newKlog(log),
		enosys:      map[uint64]bool{},
		nrCount:     map[uint64]uint64{},
		traced:      map[*Thread]bool{},
		uts:         utsNS{host: "(none)", domain: "(none)"}, // UTS_NODENAME, the Linux default until sethostname
		randomizeVA: 2,
		realtimeSet: make(chan struct{}),

		// Three quarters of the memory (at least 256 MiB): one process
		// cannot take the rest of the system down with it.
		MaxProcessPages: max(65536, shim.Snapshot().FramesTotal*3/4),
	}
	k.rootMnt = &mount{fstype: "rootfs", source: "rootfs", root: k.fs.root}
	k.mountAt = map[mkey]*mount{}
	k.waitq = sync.NewCond(&k.mu)
	k.console = newTTY(k, console)
	k.net = &netNS{k: k, Stack: knet.New(nil, [6]byte{}), abstract: map[string]*unixSock{}} // loopback only; AddNIC gives it a card
	k.unixBound = map[*inode]*unixSock{}
	go k.netEvents(k.net)
	go k.dispatch()
	go k.readInput(k.stdin)
	k.wbEvery, k.wbSet = defaultWriteback, make(chan int, 1)
	go k.writeback()
	go k.countLoad()
	k.klog = k.log.(*klog)
	return k
}

// dispatch waits on the shim's upcall futex word and routes every queued
// task to its thread goroutine. A short wait keeps this goroutine's M and P,
// a longer one gives both to other goroutines (package event).
func (k *Kernel) dispatch() {
	word := shim.UpcallWord()
	wait := event.New(word)
	var buf [shim.MaxTasks]int32
	handed := false
	for {
		seen := atomic.LoadUint32(word)
		n := shim.TakeUpcalls(&buf)
		if n == 0 && handed {
			// The goroutines just signalled sit in this P's run queue
			// (runnext). Let them run before this goroutine blocks in
			// the futex: a P blocked in a syscall keeps its queue until
			// sysmon retakes it (M07.5: ~150 us per upcall otherwise).
			handed = false
			runtime.Gosched()
			continue
		}
		if n == 0 {
			wait.Wait(seen, 0)
			woke := time.Now()
			n = shim.TakeUpcalls(&buf)
			k.perf.takeNs.Add(int64(time.Since(woke)))
			k.perf.takes.Add(1)
			if n == 0 {
				continue
			}
		}
		for i := 0; i < n; i++ {
			k.upcalls.Add(1)
			task := int(buf[i])
			// No k.mu here: a syscall holds it for its whole service,
			// and the dispatcher must not wait behind it (M07.5).
			t := k.byTask[task&(shim.MaxTasks-1)].Load()
			if t == nil {
				fmt.Fprintf(k.log, "[linux] upcall for unknown task %d\n", task)
				continue
			}
			if k.serveNow(t) {
				continue
			}
			t.sentAt.Store(time.Now().UnixNano())
			select {
			case t.ev <- struct{}{}:
				handed = true
			default: // already signalled; the goroutine re-reads the state
			}
		}
	}
}

// Status describes how a process ended.
type Status struct {
	Exited   bool
	Code     int // exit code when Exited
	Signal   int // terminating signal otherwise
	Core     bool
	Detail   string
	Upcalls  uint64
	Syscalls uint64
}

func (s Status) String() string {
	if s.Exited {
		return fmt.Sprintf("exit=%d", s.Code)
	}
	c := ""
	if s.Core {
		c = " (core)"
	}
	return fmt.Sprintf("signal=%d%s %s", s.Signal, c, s.Detail)
}

// waitStatus encodes s as wait4's status word.
func (s Status) waitStatus() int32 {
	if s.Exited {
		return int32(s.Code&0xff) << 8
	}
	return int32(s.Signal & 0x7f) // WCOREDUMP stays clear: no core file is ever written
}

// Stats summarises the personality for test reports.
func (k *Kernel) Stats() (upcalls, syscalls, faults uint64) {
	return k.upcalls.Load(), k.syscalls.Load(), k.faults.Load()
}

// changedLocked announces a process state change (exit, stop, continue).
func (k *Kernel) changedLocked() {
	k.gen++
	k.waitq.Broadcast()
}

// anyChangedLocked wakes every wait on file readiness.
func (k *Kernel) anyChangedLocked() {
	k.asyncNotifyLocked()
	close(k.fdChange)
	k.fdChange = make(chan struct{})
}

// SyscallCounts returns how often each syscall number was served.
func (k *Kernel) SyscallCounts() map[uint64]uint64 {
	k.mu.Lock()
	defer k.mu.Unlock()
	out := make(map[uint64]uint64, len(k.nrCount))
	for nr, c := range k.nrCount {
		out[nr] = c
	}
	return out
}

// DumpProcs writes every process and thread with the syscall it is in
// (diagnostics for hangs; takes k.mu, so it shows only a consistent state).
func (k *Kernel) DumpProcs(w io.Writer) {
	k.mu.Lock()
	defer k.mu.Unlock()
	pids := make([]int, 0, len(k.procs))
	for pid := range k.procs {
		pids = append(pids, pid)
	}
	sort.Ints(pids)
	if c := k.console; c != nil {
		fmt.Fprintf(w, "[linux] tty pgrp=%d sid=%d lflag=%#o edit=%d lines=%d raw=%d in=%d out=%d\n",
			c.pgrp, c.sid, c.tio.lflag, len(c.edit), len(c.lines), len(c.raw), c.inBytes, c.outBytes)
	}
	for _, pid := range pids {
		p := k.procs[pid]
		fmt.Fprintf(w, "[linux] proc pid=%d ppid=%d pgid=%d sid=%d name=%s zombie=%v stopped=%v exiting=%v pending=%#x vforkers=%d mmusers=%d\n",
			p.pid, p.ppid, p.pgid, p.sid, p.name, p.zombie, p.stopped, p.exiting, p.pending, len(p.vforkers), mmUsers(p.mm))
		for _, t := range p.threads {
			fmt.Fprintf(w, "[linux]   tid=%d task=%d in_syscall=%d mask=%#x pending=%#x pc=%#x\n", t.tid, t.task, t.inSys, t.mask, t.pending, t.regs.PC)
		}
	}
}

func mmUsers(m *addrSpace) int {
	if m == nil {
		return 0
	}
	return m.users
}
