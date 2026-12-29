// The calls for mounts by descriptor, openat2, execveat, proc's options and
// what statx and statfs say (M11). PID 1; the same program runs on Linux
// 6.12 (scripts/m11.py).
package main

import (
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const (
	openTree, moveMount, fsopen, fsconfig, fsmount, fspick, openat2, mountSetattr = 428, 429, 430, 431, 432, 433, 437, 442

	cwd, empty, recursive, nofollow = ^uintptr(99), 0x1000, 0x8000, 0x100
	path                            = 0x200000
)

func say(a ...any) { fmt.Println(a...) }

func call(nr uintptr, a ...any) (int, int) {
	var x [6]uintptr
	var keep []any
	for i, v := range a {
		switch v := v.(type) {
		case int:
			x[i] = uintptr(v)
		case uintptr:
			x[i] = v
		case string:
			b := append([]byte(v), 0)
			x[i] = uintptr(unsafe.Pointer(&b[0]))
			keep = append(keep, b)
		case []byte:
			x[i] = uintptr(unsafe.Pointer(&v[0]))
			keep = append(keep, v)
		}
	}
	r, _, e := syscall.Syscall6(nr, x[0], x[1], x[2], x[3], x[4], x[5])
	runtime.KeepAlive(keep)
	return int(r), int(e)
}

func res(r, e int) string {
	if e != 0 {
		return fmt.Sprint("errno ", e)
	}
	if r > 2 {
		return "fd"
	}
	return "ok"
}

func u64s(v ...uint64) (b []byte) {
	for _, x := range v {
		b = binary.LittleEndian.AppendUint64(b, x)
	}
	return
}

func do(name string, nr uintptr, a ...any) int {
	r, e := call(nr, a...)
	say(name+":", res(r, e))
	if e != 0 {
		return -1
	}
	return r
}

func mnt(src, dir, kind string, flags uintptr, opts string) {
	if err := syscall.Mount(src, dir, kind, flags, opts); err != nil {
		say("mount", dir, kind, err)
	}
}

func put(name, text string) { os.WriteFile(name, []byte(text), 0755) }

func read(name string) string {
	b, err := os.ReadFile(name)
	if err != nil {
		return no(err)
	}
	return strings.TrimSpace(string(b))
}

func no(e error) string {
	for {
		switch x := e.(type) {
		case nil:
			return "ok"
		case syscall.Errno:
			return fmt.Sprint("errno ", int(x))
		case interface{ Unwrap() error }:
			e = x.Unwrap()
		default:
			return e.Error()
		}
	}
}

var ids = regexp.MustCompile(`(shared|master):\d+`)

// table shows the mounts below /w without their numbers.
func table(under string) {
	for _, l := range strings.Split(read("/proc/self/mountinfo"), "\n") {
		f := strings.Fields(l)
		if len(f) > 6 && strings.HasPrefix(f[4], under) {
			i := strings.Index(l, " - ")
			t := strings.Fields(l[i+3:])
			o := t[2]
			o = regexp.MustCompile(`,(size|nr_inodes|inode64|seclabel)[^,]*`).ReplaceAllString(o, "")
			say("  |", f[3], f[4], f[5], ids.ReplaceAllString(strings.Join(f[6:len(f)-4], " "), "$1"), t[0], t[1], o)
		}
	}
}

func closeAll(fds ...int) {
	for _, f := range fds {
		if f > 2 {
			syscall.Close(f)
		}
	}
}

func names(dir string) string {
	d, err := os.ReadDir(dir)
	if err != nil {
		return no(err)
	}
	var s []string
	for _, e := range d {
		s = append(s, e.Name())
	}
	return strings.Join(s, " ")
}

func at(fd int, name string) string { return names(fmt.Sprintf("/proc/self/fd/%d/%s", fd, name)) }

func trees() {
	say("-- open_tree")
	for _, f := range []uintptr{0, 1, 2, recursive, 1 | recursive, 0x80000, 0x10000, 1 | 0x800, 1 | nofollow} {
		closeAll(do(fmt.Sprintf("open_tree %#x", f), openTree, cwd, "/w/a", f))
	}
	do("no such", openTree, cwd, "/w/none", uintptr(1))
	do("empty", openTree, cwd, "", uintptr(1))
	d := do("clone", openTree, cwd, "/w/a", uintptr(1))
	r := do("with what is on it", openTree, cwd, "/w/a", uintptr(1|recursive))
	say("on it:", at(d, "sub"), "/", at(r, "sub"))
	l, _ := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", d))
	fl, _ := call(syscall.SYS_FCNTL, d, 3)
	say("link", l, "flags", fl&path != 0)
	closeAll(do("a clone of a clone", openTree, d, "", uintptr(1|empty)))
	do("mount in it", syscall.SYS_MOUNT, "t", fmt.Sprintf("/proc/self/fd/%d/sub", d), "tmpfs", 0, 0)
	do("move to nothing", moveMount, d, "", cwd, "/w/none", 4)
	do("move without flag", moveMount, d, "", cwd, "/w/b", 0)
	do("bad flags", moveMount, d, "", cwd, "/w/b", 8)
	do("bad flags", moveMount, d, "", cwd, "/w/b", 0x304)
	do("on a file", moveMount, d, "", cwd, "/w/file", 4)
	do("not its root", moveMount, d, "sub", cwd, "/w/b", 0)
	do("move", moveMount, d, "", cwd, "/w/b", 4)
	do("again", moveMount, d, "", cwd, "/w/c", 4)
	do("back", moveMount, cwd, "/w/c", cwd, "/w/b", 0)
	table("/w")
	closeAll(d)
	say("after the end", names("/w/b"))
	do("the other below it", moveMount, r, "", cwd, "/w/b/sub", 4)
	table("/w/b")
	closeAll(r)
	do("into itself", moveMount, cwd, "/w/b", cwd, "/w/b/sub", 0)
	do("off", syscall.SYS_UMOUNT2, "/w/b", 2)
	f := do("a file", openTree, cwd, "/w/file", uintptr(1))
	put("/w/other", "")
	do("on a directory", moveMount, f, "", cwd, "/w/b", 4)
	do("on another", moveMount, f, "", cwd, "/w/other", 4)
	say(read("/w/other"))
	do("off", syscall.SYS_UMOUNT2, "/w/other", 0)
	closeAll(f)
	p := do("no clone", openTree, cwd, "/w/a", 0)
	do("move by it", moveMount, p, "", cwd, "/w/b", 4)
	say(names("/w/a"), "/", names("/w/b"))
	do("back", moveMount, p, "", cwd, "/w/a", 4)
	closeAll(p)
	x := do("walk in a clone", openTree, cwd, "/w/a", uintptr(1|recursive))
	syscall.Fchdir(x)
	wd, err := os.Getwd()
	say("cwd", strings.TrimPrefix(wd, "(unreachable)"), no(err), names("."), names(".."), names("sub"))
	closeAll(x)
	say("still", names("."), names("sub"))
	os.Chdir("/")
	say("-- beneath")
	mnt("one", "/w/c", "tmpfs", 0, "")
	put("/w/c/one", "")
	b := do("clone", openTree, cwd, "/w/a", uintptr(1))
	do("beneath nothing", moveMount, b, "", cwd, "/w/b", 0x204)
	do("beneath", moveMount, b, "", cwd, "/w/c", 0x204)
	say(names("/w/c"))
	do("off", syscall.SYS_UMOUNT2, "/w/c", 0)
	say(names("/w/c"))
	do("off", syscall.SYS_UMOUNT2, "/w/c", 0)
	say(names("/w/c"))
	closeAll(b)
}

func spread() {
	say("-- shared")
	mnt("s", "/w/s", "tmpfs", 0, "")
	os.Mkdir("/w/s/x", 0755)
	os.Mkdir("/w/t", 0755)
	mnt("", "/w/s", "", syscall.MS_SHARED, "")
	mnt("/w/s", "/w/t", "", syscall.MS_BIND, "")
	d := do("clone", openTree, cwd, "/w/a", uintptr(1|recursive))
	do("into a shared one", moveMount, d, "", cwd, "/w/s/x", 4)
	say(names("/w/t/x"))
	do("out of a shared one", moveMount, cwd, "/w/s/x", cwd, "/w/c", 0)
	table("/w/s")
	table("/w/t")
	closeAll(d)
	g := do("clone of a shared one", openTree, cwd, "/w/s", uintptr(1))
	do("placed", moveMount, g, "", cwd, "/w/c", 4)
	table("/w/c")
	do("off", syscall.SYS_UMOUNT2, "/w/c", 0)
	closeAll(g)
	mnt("/w/s", "/w/c", "", syscall.MS_BIND, "")
	mnt("", "/w/c", "", syscall.MS_PRIVATE, "")
	do("join the group", moveMount, cwd, "/w/s", cwd, "/w/c", 0x100)
	do("twice", moveMount, cwd, "/w/s", cwd, "/w/c", 0x100)
	do("another file system", moveMount, cwd, "/w/s", cwd, "/w/a", 0x100)
	table("/w/c")
	mnt("", "/w/c", "", syscall.MS_UNBINDABLE, "")
	do("unbindable", openTree, cwd, "/w/c", uintptr(1))
	for _, m := range []string{"/w/c", "/w/s/x", "/w/t", "/w/s"} {
		syscall.Unmount(m, 2)
	}
}

func attrs() {
	say("-- mount_setattr")
	set := func(name, dir string, flags uintptr, v ...uint64) {
		b := u64s(v...)
		do(name, mountSetattr, cwd, dir, flags, b, len(b))
	}
	for _, v := range [][]uint64{{0, 0, 0}, {0, 0, 0, 0}, {0, 0, 0, 0, 0}, {0, 0, 0, 0, 1}, {1 << 40, 0, 0, 0}, {0, 1 << 9, 0, 0}, {0, 0, 1, 0}, {0, 0, 1<<18 | 1<<19, 0}, {0x10, 0, 0, 0}, {0, 0x10, 0, 0}, {0x30, 0x70, 0, 0}, {0, 0x100000, 0, 0}, {0x100000, 0, 0, 99}, {0x100000, 0, 0, 1 << 32}} {
		set(fmt.Sprint(v), "/w/a", 0, v...)
	}
	set("flags", "/w/a", 0x10, 1, 0, 0, 0)
	set("no mount", "/w/b", 0, 1, 0, 0, 0)
	set("none", "/w/none", 0, 1, 0, 0, 0)
	table("/w/a")
	set("ro nosuid", "/w/a", 0, 3, 0, 0, 0)
	table("/w/a")
	say("write", no(os.WriteFile("/w/a/n", nil, 0644)), no(os.WriteFile("/w/a/sub/n", nil, 0644)))
	set("all, noexec", "/w/a", recursive, 8|1, 2, 0, 0)
	table("/w/a")
	set("rw noatime", "/w/a", recursive, 0x10, 0x70|1|8, 0, 0)
	table("/w/a")
	set("strictatime nodiratime", "/w/a", 0, 0x20|0x80, 0x70, 0, 0)
	table("/w/a")
	set("relatime", "/w/a", recursive, 0, 0x70|0x80, 0, 0)
	set("shared", "/w/a", recursive, 0, 0, syscall.MS_SHARED, 0)
	table("/w/a")
	set("private", "/w/a", recursive, 0, 0, syscall.MS_PRIVATE, 0)
	f, _ := os.Create("/w/a/open")
	set("ro while one writes", "/w/a", 0, 1, 0, 0, 0)
	f.Close()
	set("nosymfollow", "/w/a", 0, 0x200000, 0, 0, 0)
	os.Symlink("f", "/w/a/link")
	table("/w/a")
	say("a link", read("/w/a/link"), read("/w/a/f"), func() string { s, e := os.Readlink("/w/a/link"); return s + no(e) }())
	set("symfollow", "/w/a", 0, 0, 0x200000, 0, 0)
	say("a link", read("/w/a/link"))
	d := do("a loose one", openTree, cwd, "/w/a", uintptr(1))
	b := u64s(1, 0, 0, 0)
	do("its flags", mountSetattr, d, "", empty, b, 32)
	do("placed", moveMount, d, "", cwd, "/w/b", 4)
	table("/w/b")
	do("off", syscall.SYS_UMOUNT2, "/w/b", 0)
	closeAll(d)
	say("-- access times")
	for _, o := range []struct {
		name string
		v    []uint64
	}{{"relatime", []uint64{0, 0x70, 0, 0}}, {"noatime", []uint64{0x10, 0x70, 0, 0}}, {"strictatime", []uint64{0x20, 0x70, 0, 0}}} {
		set(o.name, "/w/a", 0, o.v...)
		for _, age := range []int64{10, 100000} { // seconds; what was read, changed long before
			now := time.Now().Unix()
			tv := []syscall.Timeval{{Sec: now - age}, {Sec: now - 200000}}
			syscall.Utimes("/w/a/f", tv)
			syscall.Utimes("/w/a/f", tv)
			var st, st2 syscall.Stat_t
			syscall.Stat("/w/a/f", &st)
			time.Sleep(20 * time.Millisecond)
			read("/w/a/f")
			syscall.Stat("/w/a/f", &st2)
			say("read changes the time", st.Atim != st2.Atim)
			syscall.Utimes("/w/a/f", []syscall.Timeval{{Sec: now - 9}, {Sec: now - 5}})
			syscall.Stat("/w/a/f", &st)
			read("/w/a/f")
			syscall.Stat("/w/a/f", &st2)
			say("after a change", st.Atim != st2.Atim)
		}
	}
}

func cfg(fd, cmd int, key, val any, aux any) string {
	if key == nil {
		key = 0
	}
	if val == nil {
		val = 0
	}
	if aux == nil {
		aux = 0
	}
	return res(call(fsconfig, fd, cmd, key, val, aux))
}

func logOf(fd int) string {
	b := make([]byte, 200)
	n, err := syscall.Read(fd, b)
	if err != nil {
		return no(err)
	}
	return string(b[:n])
}

func contexts() {
	say("-- fsopen")
	do("bad flags", fsopen, "tmpfs", 2)
	do("unknown", fsopen, "nofs", 0)
	f := do("tmpfs", fsopen, "tmpfs", 1)
	l, _ := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", f))
	say(l, "log:", logOf(f))
	say("too early:", res(call(fsmount, f, 0, 0)))
	say("args", cfg(f, 0, nil, nil, nil), cfg(f, 0, "ro", "x", nil), cfg(f, 1, "size", nil, nil), cfg(f, 1, "size", "1m", 1), cfg(f, 2, "size", "1", 0), cfg(f, 5, "size", nil, -1), cfg(f, 6, "x", nil, nil), cfg(f, 9, nil, nil, nil), cfg(-1, 6, nil, nil, nil), cfg(99, 6, nil, nil, nil), cfg(1, 6, nil, nil, nil))
	say("options", cfg(f, 1, "size", "1m", nil), cfg(f, 1, "mode", "0700", nil), cfg(f, 0, "nonsense", nil, nil), logOf(f), cfg(f, 1, "nonsense", "1", nil), cfg(f, 1, "size", "x", nil))
	for i := 0; i < 3; i++ {
		s := logOf(f)
		say("log", s == "errno 61" || strings.HasPrefix(s, "e tmpfs: "), s == "errno 61")
	}
	say("source", cfg(f, 1, "source", "me", nil), cfg(f, 1, "source", "you", nil), logOf(f))
	say("reconfigure", cfg(f, 7, nil, nil, nil))
	say("create", cfg(f, 6, nil, nil, nil), cfg(f, 6, nil, nil, nil), cfg(f, 1, "size", "2m", nil))
	say("mount", res(call(fsmount, f, 2, 0)), res(call(fsmount, f, 0, 0x100)), res(call(fsmount, f, 0, 0x30)), res(call(fsmount, 99, 0, 0)), res(call(fsmount, 1, 0, 0)))
	m := do("fsmount", fsmount, f, 1, 2|4)
	say("once more", res(call(fsmount, f, 1, 0)))
	put(fmt.Sprintf("/proc/self/fd/%d/x", m), "in it")
	do("placed", moveMount, m, "", cwd, "/w/b", 4)
	table("/w/b")
	st, _ := os.Stat("/w/b")
	say(st.Mode(), names("/w/b"))
	say("changed", cfg(f, 1, "size", "2m", nil), cfg(f, 7, nil, nil, nil))
	var s syscall.Statfs_t
	syscall.Statfs("/w/b", &s)
	say("blocks", s.Blocks, "flags", s.Flags)
	closeAll(f, m)
	p := do("fspick", fspick, cwd, "/w/b", 0)
	do("no mount", fspick, cwd, "/w/c", 0)
	do("flags", fspick, cwd, "/w/b", 16)
	say("pick", cfg(p, 6, nil, nil, nil), cfg(p, 0, "ro", nil, nil), cfg(p, 7, nil, nil, nil))
	say("write", no(os.WriteFile("/w/b/y", nil, 0644)))
	closeAll(p)
	do("off", syscall.SYS_UMOUNT2, "/w/b", 0)
	for _, k := range []string{"proc", "sysfs", "cgroup2", "devpts"} {
		f := do(k, fsopen, k, 1)
		say("option", cfg(f, 1, "gid", "5", nil), cfg(f, 0, "nsdelegate", nil, nil), cfg(f, 1, "hidepid", "invisible", nil), cfg(f, 1, "subset", "pid", nil), cfg(f, 1, "ptmxmode", "666", nil))
		say("create", cfg(f, 6, nil, nil, nil))
		m := do("mount", fsmount, f, 1, 0xf)
		do("placed", moveMount, m, "", cwd, "/w/b", 4)
		table("/w/b")
		syscall.Statfs("/w/b", &s)
		say(fmt.Sprintf("type %#x", s.Type), "bsize", s.Bsize, "name", s.Namelen, "flags", s.Flags)
		closeAll(f, m)
		do("off", syscall.SYS_UMOUNT2, "/w/b", 0)
	}
	e := do("unused", fsopen, "tmpfs", 0)
	say(cfg(e, 6, nil, nil, nil))
	closeAll(e)
}

func how(flags, mode, resolve uint64) []byte { return u64s(flags, mode, resolve) }

func opens() {
	say("-- openat2")
	o := func(dir int, name string, v ...uint64) string {
		b := u64s(v...)
		r, e := call(openat2, dir, name, b, len(b))
		if e == 0 {
			l, _ := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", r))
			fl, _ := call(syscall.SYS_FCNTL, r, 3)
			syscall.Close(r)
			return fmt.Sprintf("%s %#x", l, fl&^0x20000&^0x8000)
		}
		return fmt.Sprint("errno ", e)
	}
	at := -100
	for _, v := range [][]uint64{{0, 0}, {0, 0, 0}, {0, 0, 0, 0}, {0, 0, 0, 1}, {1 << 40, 0, 0}, {0, 0644, 0}, {0, 0, 64}, {0, 0, 8 | 16}, {path | 2, 0, 0}, {path, 0, 0}, {0x40 | 1, 0644, 0}, {0x40 | 1, 010644, 0}, {0x40 | 1, 07777, 0}, {0x400000 | 2, 0600, 0}} {
		say(v, o(at, "/w/file", v...))
	}
	d, _ := syscall.Open("/w/r", path, 0)
	for _, n := range []string{"f", "d/f", "d/../f", "../file", "/w/r/f", "/f", "in", "out", "abs", "absin", "d/up", "d/up/f", "loop", "mp/f", "mp/../f", "d/..", "..", ".", "self", "self/f", "self/../f", "d/magic", "dirlink/f"} {
		var s []string
		for _, r := range []uint64{0, 1, 2, 4, 8, 16, 1 | 8, 32} {
			if r == 32 { // it may always ask to try again
				continue
			}
			s = append(s, o(d, n, 0, 0, r))
		}
		say(n+":", strings.Join(s, " | "))
	}
	say("nofollow", o(d, "in", nofollowFlag, 0, 0), o(d, "in", nofollowFlag, 0, 4), o(d, "in", nofollowFlag|path, 0, 4))
	say("make", o(d, "d/new", 0x40|1, 0600, 8), o(d, "../new", 0x40|1, 0600, 8), o(d, "/new", 0x40|1, 0600, 16), o(d, "out", 0x40|1, 0600, 8), names("/w/r"))
	os.Remove("/w/r/d/new")
	os.Remove("/w/r/new")
	closeAll(d)
}

func execs() {
	say("-- execveat")
	if len(os.Args) > 1 {
		return
	}
	self, _ := os.ReadFile("/proc/self/exe")
	os.WriteFile("/w/self", self, 0755)
	put("/w/script", "#!/w/self child\n")
	for _, c := range []struct {
		name, file string
		flags      int
		open       int
	}{{"by name", "self", 0, 0}, {"by descriptor", "", empty, 0}, {"without the flag", "", 0, 0}, {"script", "script", 0, 0}, {"script by descriptor", "", empty, 1}, {"link", "link", nofollow, 0}, {"link", "link", 0, 0}, {"bad flags", "self", 1, 0}, {"none", "none", 0, 0}, {"directory", "", empty, 2}} {
		out, err := exec.Command("/w/self", "exec", c.file, fmt.Sprint(c.flags), fmt.Sprint(c.open)).CombinedOutput()
		say(c.name+":", strings.TrimSpace(string(out)), no(err))
	}
}

// child of execs: replaces itself by execveat.
func replace() {
	var flags, open int
	fmt.Sscan(os.Args[3], &flags)
	fmt.Sscan(os.Args[4], &open)
	dir, _ := syscall.Open("/w", path, 0)
	if os.Args[2] == "" {
		dir, _ = syscall.Open([]string{"/w/self", "/w/script", "/w"}[open], path, 0)
	}
	a, _ := syscall.SlicePtrFromStrings([]string{"/w/self", "child", "x"})
	e, _ := syscall.SlicePtrFromStrings([]string{"A=1"})
	n := append([]byte(os.Args[2]), 0)
	_, _, errno := syscall.RawSyscall6(sysExecveat, uintptr(dir), uintptr(unsafe.Pointer(&n[0])), uintptr(unsafe.Pointer(&a[0])), uintptr(unsafe.Pointer(&e[0])), uintptr(flags), 0)
	say("errno", int(errno))
}

func stats() {
	say("-- statx")
	ask := func(dir int, name string, flags int, mask int) (string, uint64) {
		b := make([]byte, 256)
		_, e := call(sysStatx, dir, name, flags, mask, b)
		if e != 0 {
			return fmt.Sprint("errno ", e), 0
		}
		m := binary.LittleEndian.Uint32(b)
		return fmt.Sprintf("mask %#x root %v %v", m&(0x1000|0x4000), b[9]&0x20 != 0, b[57]&0x20 != 0), binary.LittleEndian.Uint64(b[144:])
	}
	at := -100
	for _, n := range []string{"/", "/w", "/w/a", "/w/a/sub", "/w/b", "/w/file", "/proc", "/proc/self", "/dev/null"} {
		s, id := ask(at, n, 0, 0x7ff)
		s2, id2 := ask(at, n, 0, 0x4000)
		s3, id3 := ask(at, n, 0, 0x1000)
		say(n, s, "|", s2, "|", s3, "same", id == id3, "big", id2 > 1<<31)
	}
	_, a := ask(at, "/w/a", 0, 0x1000)
	_, b := ask(at, "/w/a/f", 0, 0x1000)
	_, c := ask(at, "/w", 0, 0x1000)
	want := ""
	for _, l := range strings.Split(read("/proc/self/mountinfo"), "\n") {
		if f := strings.Fields(l); len(f) > 4 && f[4] == "/w/a" {
			want = f[0]
		}
	}
	say("of one", a == b, "another", a != c, "as in mountinfo", want == fmt.Sprint(a))
	s, _ := ask(at, "", empty, 0x7ff)
	s2, _ := ask(99, "", empty, 0x7ff)
	say("no name", s, s2)
	say("-- statfs")
	for _, n := range []string{"/w", "/proc", "/sys", "/dev", "/proc/self/ns/net", "/sys/fs/cgroup"} {
		var s syscall.Statfs_t
		err := syscall.Statfs(n, &s)
		say(n, no(err), fmt.Sprintf("%#x", s.Type), s.Namelen, s.Frsize)
	}
	var p [2]int
	syscall.Pipe(p[:])
	so, _ := syscall.Socket(1, 1, 0)
	ep, _ := syscall.EpollCreate1(0)
	pf, _ := call(434, os.Getpid(), 0)
	for _, f := range []int{p[0], so, ep, pf} {
		var s syscall.Statfs_t
		err := syscall.Fstatfs(f, &s)
		say(no(err), fmt.Sprintf("%#x", s.Type), s.Bsize, s.Blocks, s.Namelen)
	}
	pf2, _ := call(434, os.Getpid(), 0)
	pf3, _ := call(434, 2, 0)
	var x, y, z syscall.Stat_t
	syscall.Fstat(pf, &x)
	syscall.Fstat(pf2, &y)
	say("pidfd", x.Ino == y.Ino, pf3 < 0 || syscall.Fstat(pf3, &z) == nil && z.Ino != x.Ino)
	closeAll(p[0], p[1], so, ep, pf, pf2, pf3)
}

func handles() {
	say("-- name_to_handle_at")
	mnt("cg", "/w/b", "cgroup2", 0, "")
	os.Mkdir("/w/b/one", 0755)
	h := make([]byte, 200)
	id := make([]byte, 8)
	at := -100
	ask := func(name string, n uint32, flags int) string {
		binary.LittleEndian.PutUint32(h, n)
		_, e := call(sysNameToHandle, at, name, h, id, flags)
		return fmt.Sprintf("errno %d size %d type %#x", e, binary.LittleEndian.Uint32(h), binary.LittleEndian.Uint32(h[4:]))
	}
	say(ask("/w/b/one", 0, 0)[:16], ask("/w/b/one", 129, 0)[:8], ask("/w/b/one", 8, 2)[:8], ask("/w/b/none", 8, 0)[:7], ask("/w/b/one", 128, 0))
	var st syscall.Stat_t
	syscall.Stat("/w/b/one", &st)
	say("the number", binary.LittleEndian.Uint64(h[8:]) == st.Ino)
	dir, _ := syscall.Open("/w/b", 0, 0)
	r, e := call(sysOpenByHandle, dir, h, 0)
	l, _ := os.Readlink(fmt.Sprintf("/proc/self/fd/%d", r))
	say("open", res(r, e), l, strings.Contains(at2(r), "cgroup.procs"))
	closeAll(r)
	binary.LittleEndian.PutUint64(h[8:], 1<<40)
	say("none", res(call(sysOpenByHandle, dir, h, 0)))
	closeAll(dir)
	os.Remove("/w/b/one")
	syscall.Unmount("/w/b", 0)
}

func at2(fd int) string { return names(fmt.Sprintf("/proc/self/fd/%d", fd)) }

func procs() {
	say("-- proc's options")
	for _, o := range []string{"hidepid=3", "hidepid=x", "subset=no", "nothing", "gid=x"} {
		say(o, no(syscall.Mount("p", "/w/b", "proc", 0, o)))
	}
	look := func() string {
		c := exec.Command("/proc/self/exe", "look")
		c.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 1000, Gid: 1000}}
		out, err := c.CombinedOutput()
		return strings.TrimSpace(string(out)) + " " + no(err)
	}
	for _, o := range []string{"", "hidepid=1", "hidepid=2", "hidepid=invisible,gid=1000", "hidepid=ptraceable", "subset=pid"} {
		mnt("p", "/w/b", "proc", 0, o)
		table("/w/b")
		say(look())
		syscall.Unmount("/w/b", 0)
	}
}

func lookAt() {
	d, _ := os.ReadDir("/w/b")
	n, pids := 0, 0
	for _, e := range d {
		if e.Name()[0] >= '0' && e.Name()[0] <= '9' {
			pids++
		} else {
			n++
		}
	}
	_, e1 := os.Stat("/w/b/1")
	_, e2 := os.ReadFile("/w/b/1/status")
	_, e3 := os.ReadDir("/w/b/1")
	_, e4 := os.ReadFile("/w/b/self/status")
	_, e5 := os.ReadFile("/w/b/version")
	say("pids", pids > 1, "others", n > 2, "1:", no(e1), no(e2), no(e3), "self", no(e4), "version", no(e5))
}

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "exec":
			replace()
		case "child":
			exe, _ := os.Readlink("/proc/self/exe")
			c := read("/proc/self/comm")
			if len(c) > 0 && c[0] >= '0' && c[0] <= '9' {
				c = "(number)"
			}
			for i, a := range os.Args {
				if strings.HasPrefix(a, "/dev/fd/") {
					os.Args[i] = "/dev/fd/N" + strings.TrimLeft(a[8:], "0123456789")
				}
			}
			say(os.Args, os.Environ(), exe, c)
		case "look":
			lookAt()
		}
		return
	}
	for _, d := range []string{"/proc", "/dev", "/sys", "/w"} {
		os.Mkdir(d, 0755)
	}
	syscall.Mount("proc", "/proc", "proc", 0, "")
	syscall.Mount("dev", "/dev", "devtmpfs", 0, "")
	syscall.Mount("sys", "/sys", "sysfs", 0, "")
	os.Symlink("/proc/self/fd", "/dev/fd")
	say("== START")
	mnt("w", "/w", "tmpfs", 0, "")
	for _, d := range []string{"a", "b", "c", "s", "r/d", "r/mp"} {
		os.MkdirAll("/w/"+d, 0755)
	}
	mnt("a", "/w/a", "tmpfs", 0, "")
	os.Mkdir("/w/a/sub", 0755)
	put("/w/a/f", "f")
	mnt("sub", "/w/a/sub", "tmpfs", 0, "")
	put("/w/a/sub/deep", "")
	put("/w/file", "text")
	put("/w/r/f", "")
	put("/w/r/d/f", "")
	for a, b := range map[string]string{"/w/r/in": "d/f", "/w/r/out": "../file", "/w/r/abs": "/w/file", "/w/r/absin": "/f", "/w/r/d/up": "..", "/w/r/loop": "loop", "/w/r/self": "/proc/self/cwd", "/w/r/d/magic": "/proc/self/root", "/w/r/dirlink": "d", "/w/link": "self"} {
		os.Symlink(b, a)
	}
	mnt("mp", "/w/r/mp", "tmpfs", 0, "")
	put("/w/r/mp/f", "")
	os.Chdir("/w/r")
	opens()
	os.Chdir("/")
	trees()
	spread()
	attrs()
	contexts()
	execs()
	stats()
	handles()
	procs()
	left, _ := filepath.Glob("/w/*")
	sort.Strings(left)
	say(left)
	say("== END")
	syscall.Sync()
	syscall.Reboot(syscall.LINUX_REBOOT_CMD_POWER_OFF)
}
