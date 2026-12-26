package linux

import (
	"crypto/rand"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"

	"cookie/shim"
)

// /proc/<pid>/task, mountinfo, limits, statm, fdinfo and thread-self.

// comm is the thread's name: its own (PR_SET_NAME) or the program's.
func (t *Thread) comm() string {
	if t.name[0] == 0 {
		return comm(t.p)
	}
	return cString(t.name[:])
}

func cString(b []byte) string {
	if i := strings.IndexByte(string(b), 0); i >= 0 {
		b = b[:i]
	}
	return string(b)
}

func (t *Thread) setName(s string) {
	t.name = [16]byte{}
	copy(t.name[:15], s)
	if t.tid == t.p.pid { // the leader's name is the process's
		t.p.name = cString(t.name[:])
	}
}

func (t *Thread) state() string {
	switch {
	case t.p.stopped:
		return "T"
	case t.inSys < 0 || t == t.p.reader:
		return "R"
	}
	return "S"
}

func threadCPU(t *Thread) time.Duration {
	return time.Duration(shim.TaskCPUNs(t.task))
}

// ownedDir makes a /proc directory whose entries belong to o's user.
func (k *Kernel) ownedDir(o *Process, files map[string]*inode) *inode {
	uid, gid := o.cred.EUID, o.cred.EGID
	if o.undumpable { // Linux: a non-dumpable task's /proc entries belong to root
		uid, gid = 0, 0
	}
	for _, f := range files {
		f.uid, f.gid = uid, gid
	}
	d := k.staticDir(files)
	d.uid, d.gid = uid, gid
	return d
}

func (k *Kernel) commFile(t *Thread) *inode {
	return k.sysctl(func(*Kernel, *Process) string { return t.comm() + "\n" },
		func(k *Kernel, w *Thread, b []byte) int64 {
			if w.p != t.p {
				return -EINVAL
			}
			t.setName(strings.TrimSuffix(cString(b), "\n"))
			return int64(len(b))
		})
}

// taskDir is /proc/<pid>/task.
func (k *Kernel) taskDir(o *Process) *inode {
	d := k.fs.newInode(sIFDIR|0555, o.cred.EUID, o.cred.EGID)
	d.synth = true
	d.dyn = &dynDir{
		list: func(k *Kernel, p *Process) []string {
			tids := make([]int, 0, len(o.threads))
			for tid := range o.threads {
				tids = append(tids, tid)
			}
			sort.Ints(tids)
			out := make([]string, len(tids))
			for i, tid := range tids {
				out[i] = strconv.Itoa(tid)
			}
			return out
		},
		lookup: func(k *Kernel, p *Process, name string) *inode {
			tid, err := strconv.Atoi(name)
			if err != nil || strconv.Itoa(tid) != name || o.threads[tid] == nil {
				return nil
			}
			files := k.pidFiles(o, o.threads[tid])
			delete(files, "task")
			return k.ownedDir(o, files)
		},
	}
	return d
}

func (k *Kernel) mountID(m *mount) int {
	if m.id == 0 {
		k.lastMountID++
		m.id = k.lastMountID + 20
	}
	return m.id
}

// mountinfo (proc_pid_mountinfo(5)). Propagation is not provided: every
// mount is private, so there are no optional fields.
func (k *Kernel) mountInfoText(p *Process) string {
	var b strings.Builder
	line := func(m *mount, root, path string) {
		parent := k.mountID(m)
		if m.parent != nil {
			parent = k.mountID(m.parent)
		} else if m != k.rootMnt {
			parent = k.mountID(k.rootMnt)
		}
		src := m.source
		if src == "" {
			src = "none"
		}
		dev := fsKey(m.root)
		opts := mountOpts(m)
		super := "rw"
		if strings.HasPrefix(opts, "ro") {
			super = "ro"
		}
		if i := strings.Index(opts, ",relatime"); i >= 0 {
			super += opts[i+len(",relatime"):]
			opts = opts[:i+len(",relatime")]
		}
		esc := strings.NewReplacer(" ", `\040`, "\t", `\011`, "\n", `\012`, `\`, `\134`)
		fmt.Fprintf(&b, "%d %d %d:%d %s %s %s - %s %s %s\n", k.mountID(m), parent, dev>>8&0xfff, dev&0xff|dev>>12&0xfff00,
			root, esc.Replace(path), opts, m.fstype, esc.Replace(src), super)
	}
	if _, ok := k.pathOf(p, k.rootMnt, k.fs.root); ok {
		line(k.rootMnt, "/", "/")
	}
	for _, m := range k.mounts {
		if path, ok := k.pathOf(p, m, m.root); ok {
			line(m, inFS(m.root), path)
		}
	}
	return b.String()
}

// inFS is the path of i inside its own file system (a bind mount's root).
func inFS(i *inode) string {
	path := ""
	for i.parent != nil && i.parent != i {
		name := ""
		for n, c := range i.parent.ents {
			if c == i {
				name = n
				break
			}
		}
		if name == "" {
			return "/"
		}
		path = "/" + name + path
		i = i.parent
	}
	if path == "" {
		return "/"
	}
	return path
}

func procLimits(k *Kernel, o *Process) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%-25s %-20s %-20s %-10s\n", "Limit", "Soft Limit", "Hard Limit", "Units")
	for i, l := range []struct{ name, unit string }{{"Max cpu time", "seconds"}, {"Max file size", "bytes"},
		{"Max data size", "bytes"}, {"Max stack size", "bytes"}, {"Max core file size", "bytes"}, {"Max resident set", "bytes"},
		{"Max processes", "processes"}, {"Max open files", "files"}, {"Max locked memory", "bytes"}, {"Max address space", "bytes"},
		{"Max file locks", "locks"}, {"Max pending signals", "signals"}, {"Max msgqueue size", "bytes"},
		{"Max nice priority", ""}, {"Max realtime priority", ""}, {"Max realtime timeout", "us"}} {
		v := func(n uint64) string {
			if n == rlimInf {
				return "unlimited"
			}
			return strconv.FormatUint(n, 10)
		}
		fmt.Fprintf(&b, "%-25s %-20s %-20s %-10s\n", l.name, v(o.rlim[i].cur), v(o.rlim[i].max), l.unit)
	}
	return b.String()
}

func procStatm(k *Kernel, o *Process) string {
	var size, text, data, shared uint64
	for _, v := range o.mm.vmas {
		n := uint64(v.end-v.start) / pageSize
		size += n
		switch {
		case v.prot&shim.ProtExec != 0:
			text += n
		case v.prot&shim.ProtWrite != 0 && v.shm == nil:
			data += n
		}
	}
	return fmt.Sprintf("%d %d %d %d 0 %d 0\n", size, o.mm.pagesMapped.Load(), shared, text, data)
}

func (k *Kernel) fdinfoText(f *openFile) string {
	mnt := 0
	if f.mnt != nil {
		mnt = k.mountID(f.mnt)
	}
	s := fmt.Sprintf("pos:\t%d\nflags:\t0%o\nmnt_id:\t%d\nino:\t%d\n", f.off, f.flags, mnt, k.fileInode(f).ino)
	if f.kind == filePidfd {
		pid := f.pidfd.pid
		if f.pidfd.reaped {
			pid = -1
		}
		s += fmt.Sprintf("Pid:\t%d\nNSpid:\t%d\n", pid, pid)
	}
	return s
}

func newUUID() string {
	b := make([]byte, 16)
	rand.Read(b)
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// cpuList: "0-3,5", as in Cpus_allowed_list.
func cpuList(m uint64) string {
	var out []string
	for i := 0; i < 64; i++ {
		if m>>i&1 == 0 {
			continue
		}
		j := i
		for j < 63 && m>>(j+1)&1 != 0 {
			j++
		}
		if j > i {
			out = append(out, fmt.Sprintf("%d-%d", i, j))
		} else {
			out = append(out, strconv.Itoa(i))
		}
		i = j
	}
	return strings.Join(out, ",")
}
