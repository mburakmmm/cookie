package linux

import (
	"fmt"

	knet "cookie/kernel/net"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"cookie/shim"
)

// mount / umount2 and the synthetic file systems procfs and sysfs (M05,
// ADR-0006). Mount points are crossed during path walks; ".." at the root
// of a mount leaves it. procfs and sysfs inodes are generated on lookup
// and their contents on open, in Linux 6.12 formats.

type mount struct {
	fstype, source string
	flags          uint64
	root           *inode
	point          *inode // the directory it covers
	under          *mount // an earlier mount on the same point
	ext            *ext2FS
}

const (
	msRdonly, msNosuid, msNodev, msNoexec = 1, 2, 4, 8
	msRemount, msBind, msMove             = 32, 4096, 8192
	mntForce, mntDetach                   = 1, 2
)

// dynamic inode providers
type dynDir struct {
	list   func(k *Kernel, p *Process) []string
	lookup func(k *Kernel, p *Process, name string) *inode
}

func (k *Kernel) dynFile(gen func(k *Kernel, p *Process) string, mode uint32) *inode {
	i := k.fs.newInode(sIFREG|mode, 0, 0)
	i.gen, i.synth = gen, true
	return i
}

func (k *Kernel) dynLink(target func(k *Kernel, p *Process) string) *inode {
	i := k.fs.newInode(sIFLNK|0777, 0, 0)
	i.genLink, i.synth = target, true
	return i
}

func (k *Kernel) staticDir(entries map[string]*inode) *inode {
	d := k.fs.newInode(sIFDIR|0555, 0, 0)
	d.synth = true
	names := make([]string, 0, len(entries))
	for n := range entries {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		k.fs.link(d, n, entries[n])
	}
	return d
}

// child looks name up in directory d, generating dynamic entries.
func (k *Kernel) child(p *Process, d *inode, name string) *inode {
	if d.dyn != nil {
		if c := d.dyn.lookup(k, p, name); c != nil {
			c.parent = d
			return c
		}
		return nil
	}
	k.dirLoad(d)
	return d.ents[name]
}

// dirNames lists directory d (without "." and "..").
func (k *Kernel) dirNames(p *Process, d *inode) []string {
	if d.dyn != nil {
		return d.dyn.list(k, p)
	}
	k.dirLoad(d)
	return d.order
}

// ---------------------------------------------------------------------------
// mount
// ---------------------------------------------------------------------------

func (k *Kernel) sysMount(t *Thread, srcVA, dirVA, typeVA uint64, flags uint64, data uint64) int64 {
	if t.p.cred.EUID != 0 {
		return -EPERM
	}
	dir, e := k.pathArg(t, dirVA)
	if e != 0 {
		return e
	}
	res, e := k.lookupLocked(t, lookupReq{dirfd: atFDCWD, path: dir, follow: true})
	if e != 0 {
		return e
	}
	target := res.ino
	if !target.isDir() {
		return -ENOTDIR
	}
	if flags&msRemount != 0 {
		m := target.mntOf // the path resolves to the root of the mount
		if m == nil || target != m.root {
			return -EINVAL
		}
		if m.ext != nil {
			ro := flags&msRdonly != 0
			if ro != m.ext.readOnly {
				// Read-only: write back and mark the volume clean (the root
				// cannot be unmounted, so this is its clean shutdown, as on
				// Linux); read-write again: not clean until the next one.
				if err := m.ext.setClean(ro); err != nil {
					return -EIO
				}
			}
			m.ext.readOnly = ro
		}
		m.flags = flags &^ msRemount
		return 0
	}
	if flags&msMove != 0 {
		return k.moveMount(t, srcVA, target)
	}
	if flags&msBind != 0 {
		return -EINVAL // bind mounts are not provided
	}
	src := ""
	if srcVA != 0 {
		if src, e = k.pathArg(t, srcVA); e != 0 {
			return e
		}
	}
	fstype, e := k.pathArg(t, typeVA)
	if e != 0 {
		return e
	}
	var root *inode
	var mExt *ext2FS
	switch fstype {
	case "proc":
		root = k.procRoot()
	case "sysfs":
		root = k.sysRoot()
	case "ext2":
		dev, e := k.blockSource(t, src)
		if e != 0 {
			return e
		}
		for _, x := range k.mounts {
			if x.ext != nil && x.ext.dev == dev {
				return -EBUSY
			}
		}
		fs, r, err := k.mountExt2(dev, k.diskID(dev), flags&msRdonly != 0)
		if err != nil {
			fmt.Fprintf(k.log, "[linux] mount ext2 %s: %v\n", src, err)
			return -EINVAL
		}
		root = r
		root.parent = root
		mExt = fs
	case "devpts":
		if root, e = k.mountDevpts(t, data); e != 0 {
			return e
		}
	case "tmpfs", "devtmpfs":
		root = k.fs.newInode(sIFDIR|01777, 0, 0)
		if fstype == "devtmpfs" {
			root.mode = sIFDIR | 0755
			k.populateDev(root)
		}
		root.parent = root
	default:
		return -ENODEV
	}
	m := &mount{fstype: fstype, source: src, flags: flags, root: root, point: target, ext: mExt}
	if target.mounted != nil {
		m.under = target.mounted
	}
	target.mounted = m
	root.mntOf = m
	k.mounts = append(k.mounts, m)
	return 0
}

// under: an earlier mount on the same point (stacked mounts).
func (i *inode) mountedHere() *mount { return i.mounted }

func (k *Kernel) sysUmount2(t *Thread, dirVA uint64, flags int) int64 {
	if t.p.cred.EUID != 0 {
		return -EPERM
	}
	if flags&^(mntForce|mntDetach|4|8) != 0 {
		return -EINVAL
	}
	dir, e := k.pathArg(t, dirVA)
	if e != 0 {
		return e
	}
	res, e := k.lookupLocked(t, lookupReq{dirfd: atFDCWD, path: dir, follow: true})
	if e != 0 {
		return e
	}
	m := res.ino.mntOf
	if m == nil || res.ino != m.root {
		return -EINVAL // not a mount point
	}
	if (flags&mntDetach == 0 || m.ext != nil) && k.mountBusy(m) {
		return -EBUSY // ext2: never detached while in use (its cache would go)
	}
	if m.ext != nil {
		if err := m.ext.unmount(); err != nil {
			fmt.Fprintf(k.log, "[linux] umount ext2: %v\n", err)
			return -EIO
		}
	}
	if m.fstype == "devpts" {
		k.devptsUnmounted(m.root)
	}
	m.point.mounted = m.under
	for i, x := range k.mounts {
		if x == m {
			k.mounts = append(k.mounts[:i:i], k.mounts[i+1:]...)
			break
		}
	}
	return 0
}

// mountBusy: a process has its cwd/root or an open file inside m.
func (k *Kernel) mountBusy(m *mount) bool {
	inside := func(i *inode) bool {
		for d := i; d != nil; d = d.parent {
			if d == m.root {
				return true
			}
			if d.parent == d {
				break
			}
		}
		return false
	}
	for _, p := range k.procs {
		if p.zombie {
			continue
		}
		if inside(p.cwd) || inside(p.root) {
			return true
		}
		for _, e := range p.fds.fd {
			if e.f.ino != nil && inside(e.f.ino) {
				return true
			}
		}
		if m.ext != nil && p.mm != nil {
			for _, v := range p.mm.vmas {
				if v.file != nil && v.file.x != nil && v.file.x.fs == m.ext {
					return true // a mapping still reads its page cache
				}
			}
		}
	}
	return false
}

func mountOpts(m *mount) string {
	o := "rw"
	if m.flags&msRdonly != 0 {
		o = "ro"
	}
	for _, f := range []struct {
		bit  uint64
		name string
	}{{msNosuid, "nosuid"}, {msNodev, "nodev"}, {msNoexec, "noexec"}} {
		if m.flags&f.bit != 0 {
			o += "," + f.name
		}
	}
	return o + ",relatime"
}

func (k *Kernel) mountsText(p *Process) string {
	var b strings.Builder
	if _, ok := k.pathOf(p, k.fs.root); ok { // hidden after switch_root/chroot, as on Linux
		b.WriteString("rootfs / rootfs rw 0 0\n")
	}
	for _, m := range k.mounts {
		path, ok := k.pathOf(p, m.root)
		if !ok {
			continue
		}
		src := m.source
		if src == "" {
			src = "none"
		}
		fmt.Fprintf(&b, "%s %s %s %s 0 0\n", src, path, m.fstype, mountOpts(m))
	}
	return b.String()
}

// populateDev creates the device nodes of a devtmpfs.
func (k *Kernel) populateDev(d *inode) {
	for _, n := range []struct {
		name         string
		major, minor uint32
		mode         uint32
	}{{"console", 5, 1, 0600}, {"tty", 5, 0, 0666}, {"ptmx", 5, 2, 0666}, {"null", 1, 3, 0666}, {"zero", 1, 5, 0666},
		{"full", 1, 7, 0666}, {"random", 1, 8, 0666}, {"urandom", 1, 9, 0666}} {
		i := k.fs.newInode(sIFCHR|n.mode, 0, 0)
		i.rdev = n.major<<8 | n.minor
		k.fs.link(d, n.name, i)
	}
	for idx := range k.disks { // virtio-blk: vda, vdb... (major 254, 16 minors each)
		i := k.fs.newInode(sIFBLK|0600, 0, 0) // as devtmpfs on Linux: brw------- root root
		i.rdev = 254<<8 | uint32(idx*16)
		k.fs.link(d, "vd"+string(rune('a'+idx)), i)
	}
}

// ---------------------------------------------------------------------------
// procfs
// ---------------------------------------------------------------------------

func (k *Kernel) procRoot() *inode {
	sys := map[string]*inode{
		"hostname":  k.dynFile(func(k *Kernel, p *Process) string { return k.hostname + "\n" }, 0644),
		"ostype":    k.dynFile(func(*Kernel, *Process) string { return "Linux\n" }, 0444),
		"osrelease": k.dynFile(func(*Kernel, *Process) string { return unameRelease + "\n" }, 0444),
		"pid_max":   k.dynFile(func(*Kernel, *Process) string { return "4194304\n" }, 0644),
		"pty": k.staticDir(map[string]*inode{
			"nr":  k.dynFile(func(k *Kernel, p *Process) string { return fmt.Sprintf("%d\n", k.ptysInUse()) }, 0444),
			"max": k.dynFile(func(*Kernel, *Process) string { return fmt.Sprintf("%d\n", ptyMax) }, 0444),
		}),
	}
	fixed := map[string]*inode{
		"self":    k.dynLink(func(k *Kernel, p *Process) string { return strconv.Itoa(p.pid) }),
		"meminfo": k.dynFile(procMeminfo, 0444),
		"cpuinfo": k.dynFile(procCpuinfo, 0444),
		"uptime":  k.dynFile(procUptime, 0444),
		"loadavg": k.dynFile(procLoadavg, 0444),
		"version": k.dynFile(func(*Kernel, *Process) string { return procVersion }, 0444),
		"stat":    k.dynFile(procStat, 0444),
		"mounts":  k.dynFile(func(k *Kernel, p *Process) string { return k.mountsText(p) }, 0444),
		"filesystems": k.dynFile(func(*Kernel, *Process) string {
			return "nodev\tsysfs\nnodev\ttmpfs\nnodev\tproc\nnodev\tdevtmpfs\nnodev\tdevpts\n\text2\n"
		}, 0444),
		"sys": k.staticDir(map[string]*inode{"kernel": k.staticDir(sys),
			"fs": k.staticDir(map[string]*inode{"file-nr": k.dynFile(procFileNr, 0444)})}),
		"net": k.staticDir(map[string]*inode{"dev": k.dynFile(procNetDev, 0444), "route": k.dynFile(procNetRoute, 0444)}),
	}
	root := k.fs.newInode(sIFDIR|0555, 0, 0)
	root.synth = true
	root.dyn = &dynDir{
		list: func(k *Kernel, p *Process) []string {
			var pids []int
			for pid, o := range k.procs {
				if !o.reaped {
					pids = append(pids, pid)
				}
			}
			sort.Ints(pids)
			var out []string
			for _, pid := range pids {
				out = append(out, strconv.Itoa(pid))
			}
			names := make([]string, 0, len(fixed))
			for n := range fixed {
				names = append(names, n)
			}
			sort.Strings(names)
			return append(names, out...)
		},
		lookup: func(k *Kernel, p *Process, name string) *inode {
			if i := fixed[name]; i != nil {
				return i
			}
			pid, err := strconv.Atoi(name)
			if err != nil || strconv.Itoa(pid) != name {
				return nil
			}
			o := k.procs[pid]
			if o == nil || o.reaped {
				return nil
			}
			return k.pidDir(o)
		},
	}
	root.parent = root
	return root
}

// pidDir builds /proc/<pid> for o (owned by its effective ids, as Linux).
func (k *Kernel) pidDir(o *Process) *inode {
	priv := func(gen func(k *Kernel, o *Process) string) func(*Kernel, *Process) string {
		return func(k *Kernel, caller *Process) string { return gen(k, o) }
	}
	files := map[string]*inode{
		"stat": k.dynFile(func(k *Kernel, c *Process) string {
			o.inProcRead = c == o
			defer func() { o.inProcRead = false }()
			return procPidStat(k, o)
		}, 0444),
		"status": k.dynFile(func(k *Kernel, c *Process) string {
			o.inProcRead = c == o
			defer func() { o.inProcRead = false }()
			return procPidStatus(k, o)
		}, 0444),
		"cmdline": k.dynFile(priv(func(k *Kernel, o *Process) string { return nulJoin(o.argv) }), 0444),
		"comm":    k.dynFile(priv(func(k *Kernel, o *Process) string { return comm(o) + "\n" }), 0644),
		"environ": k.dynFile(priv(func(k *Kernel, o *Process) string { return nulJoin(o.envp) }), 0400),
		"maps":    k.dynFile(priv(procMaps), 0444),
		"mounts":  k.dynFile(func(k *Kernel, p *Process) string { return k.mountsText(o) }, 0444),
		"exe":     k.dynLink(func(k *Kernel, p *Process) string { return o.exePath }),
		"cwd":     k.dynLink(func(k *Kernel, p *Process) string { s, _ := k.pathOf(o, o.cwd); return s }),
		"root":    k.dynLink(func(k *Kernel, p *Process) string { s, _ := k.pathOf(o, o.root); return s }),
	}
	ouid, ogid := o.cred.EUID, o.cred.EGID
	if o.undumpable { // Linux: a non-dumpable task's /proc entries belong to root
		ouid, ogid = 0, 0
	}
	for _, n := range []string{"environ", "exe", "cwd", "root"} {
		files[n].uid, files[n].gid = ouid, ogid
	}
	fd := k.fs.newInode(sIFDIR|0500, ouid, ogid)
	fd.synth = true
	fd.dyn = &dynDir{
		list: func(k *Kernel, p *Process) []string {
			var n []int
			for i := range o.fds.fd {
				n = append(n, i)
			}
			sort.Ints(n)
			out := make([]string, len(n))
			for i, v := range n {
				out[i] = strconv.Itoa(v)
			}
			return out
		},
		lookup: func(k *Kernel, p *Process, name string) *inode {
			n, err := strconv.Atoi(name)
			if err != nil {
				return nil
			}
			e := o.fds.fd[n]
			if e == nil {
				return nil
			}
			l := k.dynLink(func(k *Kernel, p *Process) string { return k.fdTarget(o, e.f) })
			l.mode = sIFLNK | 0700
			l.fdRef = e.f
			l.uid, l.gid = ouid, ogid
			return l
		},
	}
	files["fd"] = fd
	d := k.staticDir(files)
	d.uid, d.gid = ouid, ogid
	return d
}

func nulJoin(v []string) string {
	if len(v) == 0 {
		return ""
	}
	return strings.Join(v, "\x00") + "\x00"
}

func comm(o *Process) string {
	c := o.name
	if len(c) > 15 {
		c = c[:15]
	}
	return c
}

func (k *Kernel) fdTarget(o *Process, f *openFile) string {
	switch f.kind {
	case fileInode:
		if f.path != "" {
			if f.ino.unlinked {
				return f.path + " (deleted)"
			}
			return f.path
		}
		if s, ok := k.pathOf(o, f.ino); ok {
			return s
		}
		return "anon_inode:[file]"
	case fileDevice:
		switch d := f.dev.(type) {
		case *tty:
			if d.pty != nil {
				return fmt.Sprintf("/dev/pts/%d", d.pty.idx)
			}
			return "/dev/console"
		case *ptyMaster:
			return "/dev/ptmx"
		}
		if f.ino != nil {
			if s, ok := k.pathOf(o, f.ino); ok {
				return s
			}
		}
		return "/dev/null"
	case filePipe:
		return fmt.Sprintf("pipe:[%d]", f.pipe.id)
	case fileEventfd:
		return "anon_inode:[eventfd]"
	case fileEpoll:
		return "anon_inode:[eventpoll]"
	case fileSocket:
		return fmt.Sprintf("socket:[%d]", f.sock.id)
	}
	return "anon_inode:[unknown]"
}

func procState(o *Process) string {
	switch {
	case o.zombie:
		return "Z"
	case o.stopped:
		return "T"
	case o.inProcRead:
		return "R" // the reader itself is running
	}
	return "S"
}

func ticks(d time.Duration) uint64 { return uint64(d * clkTck / time.Second) }

func procPidStat(k *Kernel, o *Process) string {
	u, cu := k.processCPU(o)
	tpgid := -1
	ttyNr := 0
	if o.ctty != nil {
		tpgid, ttyNr = o.ctty.pgrp, 5<<8|1
	}
	var vsz uint64
	for _, v := range o.mm.vmas {
		vsz += uint64(v.end - v.start)
	}
	start := ticks(o.startTime.Sub(bootTime))
	// pid (comm) state ppid pgrp session tty_nr tpgid flags minflt cminflt
	// majflt cmajflt utime stime cutime cstime priority nice num_threads
	// itrealvalue starttime vsize rss rsslim ... (proc_pid_stat(5))
	return fmt.Sprintf("%d (%s) %s %d %d %d %d %d 4194304 0 0 0 0 %d 0 %d 0 20 0 %d 0 %d %d %d 18446744073709551615 0 0 0 0 0 0 0 0 0 0 0 0 17 0 0 0 0 0 0 0 0 0 0 0 0 0 0\n",
		o.pid, comm(o), procState(o), o.ppid, o.pgid, o.sid, ttyNr, tpgid,
		ticks(u), ticks(cu), max(1, len(o.threads)), start, vsz, o.mm.pagesMapped)
}

func procPidStatus(k *Kernel, o *Process) string {
	c := o.cred
	var sigIgn, sigCgt uint64
	for s := 1; s <= nsig; s++ {
		switch h := o.sig.act[s].handler; {
		case h == sigIGN:
			sigIgn |= bit(s)
		case h > sigIGN:
			sigCgt |= bit(s)
		}
	}
	var blk uint64
	for _, t := range o.threads {
		blk = t.mask
		break
	}
	var vsz uint64
	for _, v := range o.mm.vmas {
		vsz += uint64(v.end - v.start)
	}
	state := map[string]string{"R": "R (running)", "S": "S (sleeping)", "Z": "Z (zombie)", "T": "T (stopped)"}[procState(o)]
	groups := ""
	for i, g := range c.Groups {
		if i > 0 {
			groups += " "
		}
		groups += strconv.Itoa(int(g))
	}
	return fmt.Sprintf("Name:\t%s\nUmask:\t%04o\nState:\t%s\nTgid:\t%d\nNgid:\t0\nPid:\t%d\nPPid:\t%d\nTracerPid:\t0\n"+
		"Uid:\t%d\t%d\t%d\t%d\nGid:\t%d\t%d\t%d\t%d\nFDSize:\t%d\nGroups:\t%s\n"+
		"VmSize:\t%8d kB\nVmRSS:\t%8d kB\nThreads:\t%d\nSigPnd:\t%016x\nShdPnd:\t%016x\nSigBlk:\t%016x\nSigIgn:\t%016x\nSigCgt:\t%016x\n",
		comm(o), o.umask, state, o.pid, o.pid, o.ppid,
		c.UID, c.EUID, c.SUID, c.FSUID, c.GID, c.EGID, c.SGID, c.FSGID, 64, groups,
		vsz/1024, o.mm.pagesMapped*4, max(1, len(o.threads)), 0, o.pending, blk, sigIgn, sigCgt)
}

func procMaps(k *Kernel, o *Process) string {
	var b strings.Builder
	for _, v := range o.mm.vmas {
		perm := []byte("---p")
		if v.prot&shim.ProtRead != 0 {
			perm[0] = 'r'
		}
		if v.prot&shim.ProtWrite != 0 {
			perm[1] = 'w'
		}
		if v.prot&shim.ProtExec != 0 {
			perm[2] = 'x'
		}
		if v.shared || v.shm != nil {
			perm[3] = 's'
		}
		name := ""
		switch {
		case v.shm != nil && v.file == nil:
			name = "/dev/zero (deleted)" // as Linux shows a shared anonymous mapping
		case v.name != "":
			name = v.name
		case v.file != nil:
			if s, ok := k.pathOf(o, v.file); ok {
				name = s
			}
		case v.kind == vmaStack:
			name = "[stack]"
		case v.kind == vmaHeap:
			name = "[heap]"
		case v.start == sigTrampVA:
			name = "[vdso]"
		}
		ino := uint64(0)
		if v.file != nil {
			ino = v.file.ino
		}
		fmt.Fprintf(&b, "%08x-%08x %s %08x 00:00 %d", v.start, v.end, perm, v.off, ino)
		if name != "" {
			b.WriteString(strings.Repeat(" ", max(1, 26-len(fmt.Sprint(ino)))) + name)
		}
		b.WriteByte('\n')
	}
	return b.String()
}

func procMeminfo(k *Kernel, p *Process) string {
	s := shim.Snapshot()
	total := s.FramesTotal * 4
	free := (s.FramesTotal - s.FramesUsed) * 4
	shmem := uint64(k.fs.used) / 1024
	return fmt.Sprintf("MemTotal:       %8d kB\nMemFree:        %8d kB\nMemAvailable:   %8d kB\nBuffers:               0 kB\n"+
		"Cached:         %8d kB\nSwapCached:            0 kB\nShmem:          %8d kB\nSwapTotal:             0 kB\nSwapFree:              0 kB\n",
		total, free, free, shmem, shmem)
}

func procCpuinfo(k *Kernel, p *Process) string {
	var b strings.Builder
	for i := 0; i < runtime.NumCPU(); i++ {
		fmt.Fprintf(&b, "processor\t: %d\nBogoMIPS\t: 2000.00\nFeatures\t: %s\nCPU implementer\t: 0x00\n"+
			"CPU architecture: 8\nCPU variant\t: 0x0\nCPU part\t: 0x051\nCPU revision\t: 0\n\n", i, hwcapNames())
	}
	return b.String()
}

func hwcapNames() string {
	hw := shim.Snapshot().HWCAP
	names := []string{"fp", "asimd", "evtstrm", "aes", "pmull", "sha1", "sha2", "crc32", "atomics", "fphp", "asimdhp",
		"cpuid", "asimdrdm", "jscvt", "fcma", "lrcpc", "dcpop", "sha3", "sm3", "sm4", "asimddp", "sha512", "sve",
		"asimdfhm", "dit", "uscat", "ilrcpc", "flagm", "ssbs", "sb", "paca", "pacg"}
	var out []string
	for i, n := range names {
		if hw&(1<<uint(i)) != 0 && n != "cpuid" {
			out = append(out, n)
		}
	}
	return strings.Join(out, " ")
}

func procUptime(k *Kernel, p *Process) string {
	up := time.Since(bootTime).Seconds()
	return fmt.Sprintf("%.2f %.2f\n", up, up*float64(runtime.NumCPU()))
}

func procLoadavg(k *Kernel, p *Process) string {
	running, total, last := 0, 0, 0
	for pid, o := range k.procs {
		if o.zombie {
			continue
		}
		total += len(o.threads)
		last = max(last, pid)
	}
	running = 1
	return fmt.Sprintf("0.00 0.00 0.00 %d/%d %d\n", running, total, last)
}

func procStat(k *Kernel, p *Process) string {
	var b strings.Builder
	up := ticks(time.Since(bootTime))
	fmt.Fprintf(&b, "cpu  0 0 0 %d 0 0 0 0 0 0\n", up*uint64(runtime.NumCPU()))
	for i := 0; i < runtime.NumCPU(); i++ {
		fmt.Fprintf(&b, "cpu%d 0 0 0 %d 0 0 0 0 0 0\n", i, up)
	}
	fmt.Fprintf(&b, "intr 0\nctxt 0\nbtime %d\nprocesses %d\nprocs_running 1\nprocs_blocked 0\n", bootTime.Unix(), k.nextPID-1)
	return b.String()
}

const (
	unameRelease = "6.12.0-cookie"
	procVersion  = "Linux version 6.12.0-cookie (cookie@cookie) (go1.27.5) #1 SMP PREEMPT Cookie\n"
)

// ---------------------------------------------------------------------------
// sysfs (read-only subset)
// ---------------------------------------------------------------------------

func (k *Kernel) sysRoot() *inode {
	online := func(*Kernel, *Process) string { return fmt.Sprintf("0-%d\n", runtime.NumCPU()-1) }
	if runtime.NumCPU() == 1 {
		online = func(*Kernel, *Process) string { return "0\n" }
	}
	cpu := k.staticDir(map[string]*inode{"online": k.dynFile(online, 0444), "possible": k.dynFile(online, 0444)})
	thp := k.staticDir(map[string]*inode{"enabled": k.dynFile(func(*Kernel, *Process) string { return "always madvise [never]\n" }, 0444)})
	root := k.staticDir(map[string]*inode{
		"devices": k.staticDir(map[string]*inode{"system": k.staticDir(map[string]*inode{"cpu": cpu})}),
		"kernel":  k.staticDir(map[string]*inode{"mm": k.staticDir(map[string]*inode{"transparent_hugepage": thp})}),
	})
	root.parent = root
	return root
}

// blockSource resolves a mount source path to a disk.
func (k *Kernel) blockSource(t *Thread, src string) (BlockDevice, int64) {
	if src == "" {
		return nil, -ENOTBLK
	}
	res, e := k.lookupLocked(t, lookupReq{dirfd: atFDCWD, path: src, follow: true})
	if e != 0 {
		return nil, e
	}
	if res.ino.mode&sIFMT != sIFBLK {
		return nil, -ENOTBLK
	}
	if !permitted(t.p.cred, res.ino, mayRead, false) {
		return nil, -EACCES
	}
	major, minor := res.ino.rdev>>8, res.ino.rdev&0xff
	if major != 254 || minor%16 != 0 || int(minor/16) >= len(k.disks) {
		return nil, -ENXIO
	}
	return k.disks[minor/16], 0
}

func (k *Kernel) diskID(d BlockDevice) uint32 {
	for i, x := range k.disks {
		if x == d {
			return 254<<8 | uint32(i*16)
		}
	}
	return 0
}

// AddDisk registers a block device (vda, vdb... in devtmpfs).
func (k *Kernel) AddDisk(d BlockDevice) {
	k.mu.Lock()
	k.disks = append(k.disks, d)
	k.mu.Unlock()
}

func procNetDev(k *Kernel, p *Process) string {
	s := "Inter-|   Receive                                                |  Transmit\n" +
		" face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed\n"
	s += "    lo:       0       0    0    0    0     0          0         0        0       0    0    0    0     0       0          0\n"
	if k.netNIC {
		st := k.net.Stats
		s += fmt.Sprintf("  eth0: %7d %7d    0 %4d    0     0          0         0 %8d %7d    0    0    0     0       0          0\n",
			0, st.RxFrames, st.RxDropped, 0, st.TxFrames)
	}
	return s
}

// /proc/net/route: the default route and the local subnet (hex, host order).
func procNetRoute(k *Kernel, p *Process) string {
	s := "Iface\tDestination\tGateway \tFlags\tRefCnt\tUse\tMetric\tMask\t\tMTU\tWindow\tIRTT\n"
	if !k.netNIC {
		return s
	}
	ip, mask, gw, up, _ := k.net.Config()
	if !up || ip.IsZero() {
		return s
	}
	le := func(a knet.IP) uint32 { return uint32(a[0]) | uint32(a[1])<<8 | uint32(a[2])<<16 | uint32(a[3])<<24 }
	if !gw.IsZero() {
		s += fmt.Sprintf("eth0\t%08X\t%08X\t0003\t0\t0\t0\t%08X\t0\t0\t0\n", 0, le(gw), 0)
	}
	var net knet.IP
	for i := range net {
		net[i] = ip[i] & mask[i]
	}
	s += fmt.Sprintf("eth0\t%08X\t%08X\t0001\t0\t0\t0\t%08X\t0\t0\t0\n", le(net), 0, le(mask))
	return s
}

// moveMount implements MS_MOVE (switch_root moves the new root over "/").
func (k *Kernel) moveMount(t *Thread, srcVA uint64, target *inode) int64 {
	src, e := k.pathArg(t, srcVA)
	if e != 0 {
		return e
	}
	res, e := k.lookupLocked(t, lookupReq{dirfd: atFDCWD, path: src, follow: true})
	if e != 0 {
		return e
	}
	m := res.ino.mntOf
	if m == nil || res.ino != m.root {
		return -EINVAL // the source must be a mount point
	}
	for d := target; d != nil; { // no moving a mount below itself
		if d == m.root {
			return -ELOOP
		}
		if d.mntOf != nil && d == d.mntOf.root {
			d = d.mntOf.point
			continue
		}
		if d.parent == d {
			break
		}
		d = d.parent
	}
	m.point.mounted = m.under
	m.point, m.under = target, target.mounted
	target.mounted = m
	return 0
}
