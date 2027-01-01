// Swap space (M18.2): swapon, swapoff, /proc/swaps, and programs that need
// more memory than there is. PID 1; the same program runs on Linux 6.12
// (scripts/m11.py, with two disks more and 512 MiB of memory).
package main

import (
	"encoding/binary"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"unsafe"
)

const page, mb = 4096, 1 << 20

func say(a ...any) { fmt.Println(append([]any{" "}, a...)...) }

func no(e error) int {
	switch e := e.(type) {
	case nil:
		return 0
	case syscall.Errno:
		return int(e)
	case *os.PathError:
		return no(e.Err)
	}
	return -1
}

func call(nr uintptr, path string, a uintptr) int {
	p, _ := syscall.BytePtrFromString(path)
	_, _, e := syscall.Syscall(nr, uintptr(unsafe.Pointer(p)), a, 0)
	return int(e)
}

func on(path string, flags uintptr) int { return call(syscall.SYS_SWAPON, path, flags) }
func off(path string) int               { return call(syscall.SYS_SWAPOFF, path, 0) }

// format does what mkswap does.
func format(path string, pages uint32, bad ...uint32) {
	f, e := os.OpenFile(path, os.O_WRONLY, 0)
	if e != nil {
		say("BROKEN format", e)
		return
	}
	b := make([]byte, page)
	copy(b[page-10:], "SWAPSPACE2")
	binary.LittleEndian.PutUint32(b[1024:], 1)
	binary.LittleEndian.PutUint32(b[1028:], pages-1)
	binary.LittleEndian.PutUint32(b[1032:], uint32(len(bad)))
	for i, n := range bad {
		binary.LittleEndian.PutUint32(b[1536+4*i:], n)
	}
	if _, e := f.Write(b); e != nil {
		say("BROKEN write", e)
	}
	f.Sync()
	f.Close()
}

func field(file, name string) int {
	b, _ := os.ReadFile(file)
	for l := range strings.Lines(string(b)) {
		if f := strings.Fields(l); len(f) > 1 && f[0] == name {
			n, _ := strconv.Atoi(f[1])
			return n
		}
	}
	return -1
}

var disk string // as this system calls it

func swaps() {
	b, _ := os.ReadFile("/proc/swaps")
	for l := range strings.Lines(string(b)) {
		say(strings.Replace(strconv.Quote(l), disk, "/dev/DISK", 1))
	}
}

// fill writes a page of its own to every place, but for one in five of zeros.
func fill(m []byte, seed uint64) {
	for i := 0; i < len(m)/page; i++ {
		p := m[i*page:][:page]
		if i%5 == 4 {
			p[0] = 1 // touched
			p[0] = 0
			continue
		}
		x := seed + uint64(i)*0x9e3779b97f4a7c15
		for j := 0; j < page; j += 512 {
			binary.LittleEndian.PutUint64(p[j:], x^uint64(j))
		}
	}
}

// before is the seed for what comes n pages later.
func before(seed, n uint64) uint64 { return seed + n*0x9e3779b97f4a7c15 }

func wrong(m []byte, seed uint64) (n int) {
	for i := 0; i < len(m)/page; i++ {
		p := m[i*page:][:page]
		x := seed + uint64(i)*0x9e3779b97f4a7c15
		for j := 0; j < page; j += 512 {
			want := x ^ uint64(j)
			if i%5 == 4 {
				want = 0
			}
			if got := binary.LittleEndian.Uint64(p[j:]); got != want {
				if n++; n < 4 {
					fmt.Printf("page %d at %d: %#x, not %#x (seed %d); the next is %#x\n", i, j, got, want, seed, binary.LittleEndian.Uint64(p[(j+512)%page:]))
				}
				break
			}
		}
	}
	return
}

func space(n int) []byte {
	m, e := syscall.Mmap(-1, 0, n, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_PRIVATE|syscall.MAP_ANON)
	if e != nil {
		say("BROKEN mmap", e)
		os.Exit(1)
	}
	return m
}

// fillRaw and wrongRaw are for a child after fork, where the runtime does not
// work: loops that take no stack and no memory.
//
//go:nosplit
func fillRaw(m []byte, seed uint64) {
	for i := 0; i < len(m); i += page {
		*(*uint64)(unsafe.Pointer(&m[i])) = seed + uint64(i)
	}
}

// forked is what the child of a plain fork does: it has this one thread, so
// nothing here may enter the scheduler of Go (it waited for ever once: a call
// of an ordinary function is where a goroutine is asked to give way).
//
//go:nosplit
func forked(m []byte, fd uintptr) {
	bad := wrongRaw(m, 5)
	fillRaw(m, 6)
	bad += wrongRaw(m, 6)
	b := [1]byte{byte(min(bad, 255))}
	syscall.RawSyscall(syscall.SYS_WRITE, fd, uintptr(unsafe.Pointer(&b[0])), 1)
	syscall.RawSyscall(syscall.SYS_EXIT_GROUP, 0, 0, 0)
}

//go:nosplit
func wrongRaw(m []byte, seed uint64) (n int) {
	for i := 0; i < len(m); i += page {
		want := seed + uint64(i)
		if seed == 5 {
			if want = seed + uint64(i/page)*0x9e3779b97f4a7c15; i/page%5 == 4 {
				want = 0
			}
		}
		if *(*uint64)(unsafe.Pointer(&m[i])) != want {
			n++
		}
	}
	return
}

func child(what string, more ...string) (string, *exec.Cmd, io.WriteCloser, *os.File) {
	c := exec.Command("/proc/self/exe", append([]string{what}, more...)...)
	in, _ := c.StdinPipe()
	r, w, _ := os.Pipe()
	c.Stdout, c.Stderr = w, w
	if e := c.Start(); e != nil {
		say("BROKEN start", e)
	}
	w.Close()
	return what, c, in, r
}

func run(what string, more ...string) string {
	_, c, in, r := child(what, more...)
	in.Close()
	b, _ := io.ReadAll(r)
	e := c.Wait()
	s := strings.TrimSpace(string(b))
	if e != nil {
		s += " " + e.Error()
	}
	return s
}

func swapped() bool { return field("/proc/self/status", "VmSwap:") > 0 }

var children = map[string]func(a []string) string{
	// more than there is, then all of it again
	"big": func(a []string) string {
		n, _ := strconv.Atoi(a[0])
		m := space(n * mb)
		fill(m, 1)
		s := swapped()
		bad := wrong(m, 1)
		fill(m, 2)
		return fmt.Sprint("in swap ", s, ", wrong pages ", bad, " ", wrong(m, 2))
	},
	"words": func([]string) string { cmdline(); return "" },
	// what system calls do with pages that are not there
	"calls": func([]string) string {
		m := space(32 * mb)
		fill(m, 3)
		push()
		var o []string
		f, _ := os.CreateTemp("/disk", "x")
		n, e := f.Write(m[:8*mb])
		o = append(o, fmt.Sprint("write ", n, no(e)))
		clear(m[8*mb : 16*mb])
		push()
		n, e = f.ReadAt(m[8*mb:16*mb], 0)
		o = append(o, fmt.Sprint("read ", n, no(e), wrong(m[8*mb:16*mb], 3)))
		os.Remove(f.Name())
		e = syscall.Mprotect(m[16*mb:20*mb], syscall.PROT_READ)
		const from = 20 * mb / page // (a multiple of 5, as fill counts)
		o = append(o, fmt.Sprint("read-only ", no(e), " ", wrong(m[20*mb:], before(3, from))))
		push()
		e = syscall.Mprotect(m[16*mb:20*mb], syscall.PROT_NONE)
		r, w, _ := os.Pipe()
		_, e2 := w.Write(m[16*mb:][:10])
		r.Close()
		o = append(o, fmt.Sprint("none ", no(e), " ", no(e2)))
		syscall.Mprotect(m[16*mb:20*mb], syscall.PROT_READ|syscall.PROT_WRITE)
		push()
		e = syscall.Madvise(m[24*mb:28*mb], syscall.MADV_DONTNEED)
		zero := 0
		for i := 24 * mb; i < 28*mb; i += 512 {
			if m[i] != 0 {
				zero++
			}
		}
		o = append(o, fmt.Sprint("not needed ", no(e), " ", zero))
		m2 := space(16 * mb)
		fill(m2, 4)
		push()
		at, _, en := syscall.Syscall6(syscall.SYS_MREMAP, uintptr(unsafe.Pointer(&m2[0])), 16*mb, 64*mb, 1, 0, 0)
		m3 := unsafe.Slice((*byte)(*(*unsafe.Pointer)(unsafe.Pointer(&at))), 64*mb)
		o = append(o, fmt.Sprint("moved ", int(en), " ", wrong(m3[:16*mb], 4), " ", m3[16*mb]))
		syscall.Syscall(syscall.SYS_MUNMAP, at, 32*mb, 0)
		return strings.Join(o, "; ")
	},
	// parent and child after a fork
	"fork": func([]string) string {
		m := space(48 * mb)
		fill(m, 5)
		push()
		s := swapped()
		r, w, _ := os.Pipe()
		runtime.LockOSThread()
		fd := w.Fd()
		pid := fork()
		if pid == 0 {
			forked(m, fd)
		}
		w.Close()
		b := make([]byte, 1)
		n, _ := r.Read(b)
		syscall.Wait4(pid, nil, 0, nil)
		return fmt.Sprint("in swap ", s, ", child ", n, " ", b[0], ", parent ", wrong(m, 5))
	},
	// what is locked stays
	"lock": func([]string) string {
		e := syscall.Mlockall(3)
		m := space(32 * mb)
		fill(m, 7)
		push()
		s := swapped()
		l := field("/proc/self/status", "VmLck:") >= 32*1024
		syscall.Munlockall()
		for range 6 { // (which pages go first is the kernel's own affair: Linux does not take these in every round)
			if push(); swapped() {
				break
			}
		}
		return fmt.Sprint(no(e), " locked ", l, " in swap ", s, ", after munlockall ", swapped(), ", wrong ", wrong(m, 7))
	},
	// many threads that change their own parts of the same pages
	"threads": func(a []string) string {
		n, _ := strconv.Atoi(a[0])
		m := space(n * mb)
		var wg sync.WaitGroup
		bad := make([]int, 4)
		for t := range 4 {
			wg.Go(func() {
				last := make([]uint32, len(m)/page)
				x := uint32(t + 1)
				for round := range 3 * len(last) {
					x ^= x << 13
					x ^= x >> 17
					x ^= x << 5
					i := int(x) % len(last)
					if round < len(last) {
						i = round
					}
					p := m[i*page+t*8:]
					if binary.LittleEndian.Uint32(p) != last[i] {
						bad[t]++
					}
					last[i] = x
					binary.LittleEndian.PutUint32(p, x)
				}
			})
		}
		wg.Wait()
		return fmt.Sprint("in swap ", swapped(), " wrong ", bad)
	},
	// it takes n MiB and waits for a word
	"sit": func(a []string) string {
		n, _ := strconv.Atoi(a[0])
		m := space(n * mb)
		fill(m, 8)
		fmt.Println("ready")
		io.ReadAll(os.Stdin)
		return fmt.Sprint("wrong ", wrong(m, 8))
	},
	"hog": func([]string) string {
		m := space(400 * mb)
		fill(m, 9)
		return "done"
	},
	"nobody": func([]string) string {
		syscall.Setresuid(1000, 1000, 1000)
		return fmt.Sprint(on(disk, 0), " ", off(disk))
	},
}

// push fills the memory once, so that what others have goes out.
func push() {
	if s := run("hog"); s != "done" {
		fmt.Println("BROKEN hog:", s)
	}
}

func main() {
	disk = os.Getenv("DISK")
	if os.Getpid() != 1 {
		fmt.Println(children[os.Args[1]](os.Args[2:]))
		return
	}
	for _, m := range [][3]string{{"proc", "/proc", "proc"}, {"sysfs", "/sys", "sysfs"}, {"devtmpfs", "/dev", "devtmpfs"}, {"tmpfs", "/tmp", "tmpfs"}} {
		os.MkdirAll(m[1], 0755)
		syscall.Mount(m[0], m[1], m[2], 0, "")
	}
	mods, _ := filepath.Glob("/mods/*.ko") // (built into Cookie, modules in the reference kernel)
	for range 3 {                          // (in whatever order they need)
		for _, m := range mods {
			f, _ := os.Open(m)
			p := []byte{0}
			syscall.Syscall(uintptr(map[string]int{"arm64": 273, "amd64": 313}[runtime.GOARCH]), f.Fd(), uintptr(unsafe.Pointer(&p[0])), 0)
			f.Close()
		}
	}
	fmt.Println("== START")
	var small string
	l, _ := filepath.Glob("/sys/class/block/*/size")
	for _, f := range l {
		b, _ := os.ReadFile(f)
		switch strings.TrimSpace(string(b)) {
		case strconv.Itoa(700 * mb / 512):
			disk = "/dev/" + filepath.Base(filepath.Dir(f))
		case strconv.Itoa(300 * mb / 512):
			small = "/dev/" + filepath.Base(filepath.Dir(f))
		}
	}
	os.Setenv("DISK", disk)
	os.Mkdir("/disk", 0755)
	if e := syscall.Mount(small, "/disk", "ext4", 0, ""); e != nil {
		fmt.Println("BROKEN mount", small, disk, e)
	}
	only := os.Args[1:]
	step := func(name string, f func()) {
		if len(only) == 0 && name != "again" || slices.Contains(only, name) {
			f()
		}
	}
	step("area", area)
	step("files", files)
	step("again", func() { // (by itself: more of the same)
		format(disk, 700*mb/page)
		say(on(disk, 0))
		for range 6 {
			say(run("big", "600"))
		}
	})
	step("rwx", func() { fmt.Println("== writable and executable"); rwx() })
	step("threads", func() { fmt.Println("== threads by a link count"); threads() })
	step("nameless", func() { fmt.Println("== open files without a name"); nameless() })
	step("keepalive", func() { fmt.Println("== a connection that says nothing"); keepalive() })
	step("cmdline", func() { fmt.Println("== a program's own words"); fmt.Println(run("words", "one", "two")) })
	step("load", load)
	step("groups", groups)
	step("leave", leave)
	fmt.Println("== END")
	syscall.Sync()
	syscall.Reboot(syscall.LINUX_REBOOT_CMD_POWER_OFF)
}

func area() {
	fmt.Println("== an area")
	say("no such file", on("/nowhere", 0), off("/nowhere"))
	say("a directory, a device", on("/tmp", 0), on("/dev/null", 0), off("/dev/null"))
	say("not formatted", on(disk, 0))
	say("no such flag", on(disk, 1<<20))
	say("somebody", run("nobody"))
	format(disk, 700*mb/page+1)
	say("longer than the disk", on(disk, 0))
	format(disk, 700*mb/page, 5, 6)
	say("on", on(disk, 0), "again", on(disk, 0))
	swaps()
	f, e := os.OpenFile(disk, os.O_WRONLY|syscall.O_EXCL, 0)
	say("open it alone", no(e))
	f.Close()
	say("total", field("/proc/meminfo", "SwapTotal:"), "free", field("/proc/meminfo", "SwapFree:"))
	var i syscall.Sysinfo_t
	syscall.Sysinfo(&i)
	say("sysinfo", uint64(i.Totalswap)*uint64(i.Unit), uint64(i.Freeswap)*uint64(i.Unit))
	say("somebody", run("nobody"))
	say("off", off(disk), "again", off(disk), field("/proc/meminfo", "SwapTotal:"))
	swaps()
	say("with a priority", on(disk, 0x8000|7))
	swaps()
	say("off", off(disk), "on with a hint", on(disk, 0x10000))
	swaps()
}

func files() {
	fmt.Println("== files")
	mk := func(name string, how func(f *os.File) error) string {
		f, _ := os.Create(name)
		if e := how(f); e != nil {
			say("BROKEN", name, e)
		}
		f.Close()
		return name
	}
	hole := mk("/disk/hole", func(f *os.File) error { return f.Truncate(8 * mb) })
	format(hole, 8*mb/page)
	say("with holes", on(hole, 0))
	kept := mk("/disk/a file", func(f *os.File) error { return syscall.Fallocate(int(f.Fd()), 0, 0, 32*mb) })
	format(kept, 32*mb/page)
	say("kept free", on(kept, 0))
	whole := mk("/disk/whole", func(f *os.File) error { _, e := f.Write(make([]byte, 32*mb)); return e })
	format(whole, 16*mb/page)
	say("written, half of it", on(whole, 0x8000|1))
	inTmp := mk("/tmp/x", func(f *os.File) error { _, e := f.Write(make([]byte, mb)); return e })
	format(inTmp, mb/page)
	say("in tmpfs", on(inTmp, 0))
	tiny := mk("/disk/tiny", func(f *os.File) error { _, e := f.Write(make([]byte, 5*page)); return e })
	format(tiny, 5)
	say("tiny", on(tiny, 0), off(tiny))
	swaps()
	f, e := os.OpenFile(whole, os.O_RDWR, 0)
	_, e2 := f.WriteAt([]byte("x"), 100000)
	say("open", no(e), "write", no(e2), "truncate", no(syscall.Truncate(whole, 0)), "remove", no(syscall.Unlink(whole)), "rename", no(syscall.Rename(whole, "/disk/other")))
	f.Close()
	say("unmount", no(syscall.Unmount("/disk", 0)))
	say("off", off(whole), off("/disk/../disk/a file"), "remove", no(syscall.Unlink(whole)))
}

func load() {
	fmt.Println("== more than there is")
	say("one", run("big", "600"))
	say("still used", (field("/proc/meminfo", "SwapTotal:")-field("/proc/meminfo", "SwapFree:"))/1024 > 100, "paged out", field("/proc/vmstat", "pswpout") > 10000, "in", field("/proc/vmstat", "pswpin") > 10000)
	say("calls", run("calls"))
	say("fork", run("fork"))
	say("lock", run("lock"))
	say("threads", run("threads", "480"))
	var l []*exec.Cmd
	var in []io.WriteCloser
	var out []*os.File
	for range 5 {
		_, c, i, o := child("sit", "150")
		o.Read(make([]byte, 6))
		l, in, out = append(l, c), append(in, i), append(out, o)
	}
	var s []string
	for i := range l {
		in[i].Close()
		b, _ := io.ReadAll(out[i])
		l[i].Wait()
		s = append(s, strings.TrimSpace(string(b)))
	}
	say("five", strings.Join(s, " "))
}

func groups() {
	fmt.Println("== control groups")
	const g = "/sys/fs/cgroup/g"
	syscall.Mount("none", "/sys/fs/cgroup", "cgroup2", 0, "")
	os.WriteFile("/sys/fs/cgroup/cgroup.subtree_control", []byte("+memory"), 0)
	say(no(os.Mkdir(g, 0755)))
	l, _ := filepath.Glob(g + "/memory.swap.*")
	for i := range l {
		l[i] = filepath.Base(l[i])
	}
	for _, n := range []string{"memory.swap.current", "memory.swap.max", "memory.swap.high", "memory.swap.events"} {
		b, e := os.ReadFile(g + "/" + n)
		say(n, slices.Contains(l, n), no(e), strconv.Quote(string(b)))
	}
	put := func(n, v string) int { return no(os.WriteFile(g+"/"+n, []byte(v), 0)) }
	in := func(what ...string) string { // (in the group from its first page on)
		fd, _ := syscall.Open(g, syscall.O_DIRECTORY|syscall.O_RDONLY, 0)
		defer syscall.Close(fd)
		c := exec.Command("/proc/self/exe", what...)
		c.SysProcAttr = &syscall.SysProcAttr{UseCgroupFD: true, CgroupFD: fd}
		b, e := c.CombinedOutput()
		s := strings.TrimSpace(string(b))
		if e != nil {
			s = strings.TrimSpace(s + " " + e.Error())
		}
		return s
	}
	say("limit", put("memory.max", "64M"))
	say("three times as much", in("big", "192"))
	say("swap for a third", put("memory.swap.max", "40M"), in("big", "192"))
	say("no swap", put("memory.swap.max", "0"), in("big", "192"))
	say("half of the limit", in("big", "32"))
	b, _ := os.ReadFile(g + "/memory.swap.current")
	n, e := strconv.Atoi(strings.TrimSpace(string(b)))
	say("little is left", no(e), n < mb)
	say("no such number", put("memory.swap.max", "x"), put("memory.swap.max", "max"))
}

func leave() {
	fmt.Println("== off with pages in it")
	_, c, in, r := child("sit", "200")
	r.Read(make([]byte, 6))
	push()
	used := field("/proc/meminfo", "SwapTotal:") - field("/proc/meminfo", "SwapFree:")
	say("used", used > 100*1024, "off", off(disk), field("/proc/meminfo", "SwapTotal:"))
	in.Close()
	b, _ := io.ReadAll(r)
	c.Wait()
	say(strings.TrimSpace(string(b)))
	swaps()
}
