//go:build linux && (arm64 || amd64)

// Command futexprobe runs the futex operations, the tmpfs mount options
// and fchmodat2 through raw system calls and prints every result;
// scripts/fsdiff.sh runs it on Cookie and on Linux 6.12 and compares the
// output.
package main

import (
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

const (
	wait, wake, fd, requeue, cmpRequeue, wakeOp = 0, 1, 2, 3, 4, 5
	waitBitset, wakeBitset                      = 9, 10
	private, clockRealtime                      = 128, 256
	all                                         = 0xffffffff
)

func ptr(s string) uintptr { p, _ := syscall.BytePtrFromString(s); return uintptr(unsafe.Pointer(p)) }

func res(r uintptr, e syscall.Errno) string {
	if e != 0 {
		return fmt.Sprintf("errno %d (%v)", int(e), e)
	}
	return fmt.Sprint(int64(r))
}

func futex(a uintptr, op int, val uint32, a4, a5 uintptr, val3 uint32) string {
	r, _, e := syscall.Syscall6(syscall.SYS_FUTEX, a, uintptr(op), uintptr(val), a4, a5, uintptr(val3))
	return res(r, e)
}

type waiter struct {
	id  int
	tid int
	out chan string
}

var next int

// start puts a new thread to sleep on a.
func start(a uintptr, op int, val uint32, ts *syscall.Timespec, bits uint32) *waiter {
	next++
	w := &waiter{id: next, out: make(chan string, 1)}
	tid := make(chan int)
	go func() {
		runtime.LockOSThread()
		tid <- syscall.Gettid()
		w.out <- futex(a, op, val, uintptr(unsafe.Pointer(ts)), 0, bits)
	}()
	w.tid = <-tid
	time.Sleep(50 * time.Millisecond) // until it sleeps
	return w
}

func starts(n int, a uintptr) (ws []*waiter) {
	for i := 0; i < n; i++ {
		ws = append(ws, start(a, wait|private, 0, nil, 0))
	}
	return ws
}

// done names the waiters that returned, in order of their start.
func done(ws []*waiter) string {
	time.Sleep(250 * time.Millisecond) // (a busy host runs a woken thread late, Linux's too)
	var s []string
	for i, w := range ws {
		select {
		case r := <-w.out:
			s = append(s, fmt.Sprintf("%d:%s", i, r))
		default:
		}
	}
	sort.Strings(s)
	return "[" + strings.Join(s, " ") + "]"
}

func addr(p *uint32) uintptr { return uintptr(unsafe.Pointer(p)) }

func enc(op, cmp, oparg, cmparg int) uint32 {
	return uint32(op&15)<<28 | uint32(cmp&15)<<24 | uint32(oparg&0xfff)<<12 | uint32(cmparg&0xfff)
}

// blk prints how many bytes each of a block device's ioctls writes and
// what they are: the buffer is all ones before.
func blk(dev string) {
	f, err := os.Open(dev)
	must(err)
	defer f.Close()
	ro := false
	for _, cmd := range []uintptr{0x125e, 0x1260, 0x1268, 0x127b, 0x80081270, 0x80081272} {
		b := [16]byte{}
		for i := range b {
			b[i] = 0xff
		}
		r, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), cmd, uintptr(unsafe.Pointer(&b)))
		_, _, e2 := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), cmd, 4096)
		fmt.Printf("ioctl %#x: %s % x, unmapped %s\n", cmd, res(r, e), b, res(0, e2))
		ro = ro || cmd == 0x125e && b[0] != 0
	}
	for _, fs := range []string{"ext4", "vfat"} { // (last: on Linux a mount that fails changes the block size)
		if ro { // a read-only disk without a file system
			fmt.Println(fs, "mount rw:", syscall.Mount(dev, "/tmp", fs, 0, ""), "ro:", syscall.Mount(dev, "/tmp", fs, syscall.MS_RDONLY, ""))
		}
	}
}

func main() {
	if len(os.Args) == 3 && os.Args[1] == "blk" {
		blk(os.Args[2])
		return
	}
	page, err := syscall.Mmap(-1, 0, 16384, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_ANON|syscall.MAP_PRIVATE)
	must(err)
	a, b := (*uint32)(unsafe.Pointer(&page[0])), (*uint32)(unsafe.Pointer(&page[64]))
	A, B := addr(a), addr(b)
	*a, *b = 0, 0
	kernelAddr := ^uintptr(0) &^ 0xffff

	fmt.Println("-- errors")
	for _, op := range []int{wait, wake, requeue, cmpRequeue, wakeOp, waitBitset, wakeBitset} {
		for _, fl := range []int{0, private} {
			fmt.Println(op, fl, "misaligned", futex(A+2, op|fl, 1, 0, B, 1),
				"kernel", futex(kernelAddr, op|fl, 1, 0, B, 1), "unmapped", futex(4096, op|fl, 1, 0, B, 1))
			if op >= requeue && op <= wakeOp {
				fmt.Println(op, fl, "second: misaligned", futex(A, op|fl, 1, 0, B+1, 0), "kernel", futex(A, op|fl, 1, 0, kernelAddr, 0),
					"unmapped", futex(A, op|fl, 1, 0, 4096, 0))
			}
		}
		if op != waitBitset {
			fmt.Println(op, "realtime", futex(A, op|private|clockRealtime, 1, 0, B, 1))
		}
	}
	fmt.Println("wait value", futex(A, wait|private, 1, 0, 0, 0), "wait bitset 0", futex(A, waitBitset|private, 1, 0, 0, 0), futex(A, waitBitset|private, 0, 0, 0, 0))
	bad := syscall.Timespec{Sec: 0, Nsec: 1000000000}
	neg := syscall.Timespec{Sec: -1}
	T, N := uintptr(unsafe.Pointer(&bad)), uintptr(unsafe.Pointer(&neg))
	fmt.Println("bad timeout", futex(A, wait|private, 1, T, 0, 0), futex(A+2, wait|private, 1, N, 0, 0), futex(A, wait|private, 1, 16, 0, 0), futex(A, wait|private|clockRealtime, 1, T, 0, 0))
	fmt.Println("wake bitset 0", futex(A, wakeBitset|private, 1, 0, 0, 0), "wake none", futex(A, wake|private, 1, 0, 0, 0))
	fmt.Println("requeue negative", futex(A, requeue|private, all, 1, B, 0), futex(A, requeue|private, 1, all, B, 0), futex(A, cmpRequeue|private, 1, 1, B, 9))
	fmt.Println("unknown", futex(A, fd|private, 1, 0, B, 0), futex(A, 14|private, 1, 0, B, 0), futex(A, 77, 1, 0, B, 0))

	fmt.Println("-- wake counts")
	for _, n := range []uint32{0, 1, 2, all, 0x80000000, 100} {
		ws := starts(3, A)
		r := futex(A, wake|private, n, 0, 0, 0)
		fmt.Printf("wake %d: %s %s\n", int32(n), r, done(ws))
		futex(A, wake|private, 100, 0, 0, 0)
		done(ws)
	}

	fmt.Println("-- bitsets")
	var ws []*waiter
	for _, m := range []uint32{1, 2, 3, all, 0x80000000} {
		ws = append(ws, start(A, waitBitset|private, 0, nil, m))
	}
	for _, m := range []uint32{4, 2, 1, 0x80000000} {
		r := futex(A, wakeBitset|private, 1, 0, 0, m)
		fmt.Printf("wake %#x: %s %s\n", m, r, done(ws))
	}
	fmt.Println("rest", futex(A, wake|private, 100, 0, 0, 0), done(ws))

	fmt.Println("-- requeue")
	for _, c := range []struct {
		op          int
		wake, move  uint32
		same        bool
		val3, other uint32
	}{{requeue, 0, 1, false, 0, 9}, {requeue, 1, 2, false, 0, 1}, {requeue, 0, 0, false, 0, 9}, {requeue, 9, 9, false, 0, 9}, {requeue, 1, 1, true, 0, 1},
		{cmpRequeue, 1, 0x7fffffff, false, 0, 2}, {cmpRequeue, 1, 1, false, 5, 9}} {
		ws, to := starts(4, A), B
		if c.same {
			to = A
		}
		r := futex(A, c.op|private, c.wake, uintptr(c.move), to, c.val3)
		fmt.Printf("op %d wake %d move %d: %s %s", c.op, c.wake, c.move, r, done(ws))
		r = futex(B, wake|private, c.other, 0, 0, 0)
		fmt.Printf(" B: %s %s", r, done(ws))
		r = futex(A, wake|private, 100, 0, 0, 0)
		fmt.Printf(" A: %s %s", r, done(ws))
		r = futex(B, wake|private, 100, 0, 0, 0)
		fmt.Printf(" B: %s %s\n", r, done(ws))
	}
	ms := func(n int64) *syscall.Timespec { t := syscall.NsecToTimespec(n * 1e6); return &t }
	w := start(A, wait|private, 0, ms(1500), 0)
	fmt.Println("moved, then its timeout:", futex(A, requeue|private, 0, 1, B, 0), <-w.out, futex(B, wake|private, 1, 0, 0, 0))

	fmt.Println("-- wake_op")
	for op := 0; op <= 9; op++ {
		for cmp := 0; cmp <= 6; cmp++ {
			*b = 6
			r := futex(A, wakeOp|private, 1, 1, B, enc(op, cmp, 5, 6))
			fmt.Printf("op %d cmp %d: %s b=%d; ", op, cmp, r, int32(*b))
		}
		fmt.Println()
	}
	for _, x := range []uint32{enc(8|1, 0, 31, -1), enc(8|1, 1, 33, -1), enc(8|1, 1, -1, -1), enc(1, 2, -2048, 2047), enc(0, 4, 2047, -2048), enc(4, 5, -1, 0)} {
		*b = all
		fmt.Printf("%#x: %s b=%#x; ", x, futex(A, wakeOp|private, 1, 1, B, x), *b)
	}
	fmt.Println()
	for _, v := range []uint32{6, 7} {
		*b = 0
		wa := starts(2, A)
		wb := starts(3, B)
		*b = v
		r := futex(A, wakeOp|private, 1, 2, B, enc(1, 0, 1, 6))
		fmt.Printf("old %d: %s b=%d A %s B %s", v, r, *b, done(wa), done(wb))
		fmt.Println(" rest", futex(A, wake|private, 9, 0, 0, 0), futex(B, wake|private, 9, 0, 0, 0), done(wa), done(wb))
	}
	*b = 0
	must(syscall.Mprotect(page[8192:12288], syscall.PROT_READ))
	ro := addr((*uint32)(unsafe.Pointer(&page[8192])))
	for _, fl := range []int{0, private} {
		fmt.Println("read-only second word:", futex(A, wakeOp|fl, 1, 1, ro, enc(0, 0, 1, 0)), "untouched page:", futex(A, wakeOp|fl, 1, 1, addr((*uint32)(unsafe.Pointer(&page[12288]))), enc(1, 0, 1, 0)))
	}
	fmt.Println("read-only wait, wake:", futex(ro, wait|private, 1, 0, 0, 0), futex(ro, wait, 1, 0, 0, 0), futex(ro, wake, 1, 0, 0, 0))

	// Four threads add with WAKE_OP while four use atomic instructions:
	// no update may be lost.
	*b = 0
	const per = 20000
	ch := make(chan bool)
	for i := 0; i < 8; i++ {
		go func() {
			runtime.LockOSThread()
			for j := 0; j < per; j++ {
				if i < 4 {
					syscall.RawSyscall6(syscall.SYS_FUTEX, A, wakeOp|private, 1, 1, B, uintptr(enc(1, 0, 1, -1)))
				} else {
					atomic.AddUint32(b, 1)
				}
			}
			ch <- true
		}()
	}
	for i := 0; i < 8; i++ {
		<-ch
	}
	fmt.Println("atomic adds:", *b)
	*b = 0

	fmt.Println("-- timeouts")
	timed := func(op int, ts syscall.Timespec) string {
		t0 := time.Now()
		r := futex(A, op|private, 0, uintptr(unsafe.Pointer(&ts)), 0, all)
		d := time.Since(t0)
		return fmt.Sprint(r, " slept ", d > 90*time.Millisecond, " long ", d > 5*time.Second)
	}
	now := func(clk int, d time.Duration) syscall.Timespec {
		var t syscall.Timespec
		syscall.RawSyscall(syscall.SYS_CLOCK_GETTIME, uintptr(clk), uintptr(unsafe.Pointer(&t)), 0)
		return syscall.NsecToTimespec(t.Nano() + int64(d))
	}
	fmt.Println("wait 0:", timed(wait, syscall.Timespec{}), "wait 100 ms:", timed(wait, *ms(100)))
	fmt.Println("bitset past:", timed(waitBitset, *ms(1)), "monotonic:", timed(waitBitset, now(1, 100*time.Millisecond)))
	fmt.Println("realtime past:", timed(waitBitset|clockRealtime, *ms(1)), "realtime:", timed(waitBitset|clockRealtime, now(0, 100*time.Millisecond)))
	t := now(0, time.Hour)
	w = start(A, waitBitset|private|clockRealtime, 0, &t, all)
	w2 := start(A, waitBitset|private|clockRealtime, 0, &t, 2)
	back := now(0, 0)
	fwd := now(0, 2*time.Hour)
	_, _, e := syscall.RawSyscall(syscall.SYS_CLOCK_SETTIME, 0, uintptr(unsafe.Pointer(&fwd)), 0)
	fmt.Println("clock two hours on:", res(0, e), <-w.out, <-w2.out)
	syscall.RawSyscall(syscall.SYS_CLOCK_SETTIME, 0, uintptr(unsafe.Pointer(&back)), 0)
	t = now(0, time.Hour)
	w = start(A, waitBitset|private|clockRealtime, 0, &t, all)
	fwd = now(0, 0)
	syscall.RawSyscall(syscall.SYS_CLOCK_SETTIME, 0, uintptr(unsafe.Pointer(&fwd)), 0)
	fmt.Println("clock set, not reached:", done([]*waiter{w}), "wake", futex(A, wake|private, 1, 0, 0, 0), <-w.out)

	fmt.Println("-- signals")
	c := make(chan os.Signal, 4)
	signal.Notify(c, syscall.SIGUSR1) // Go installs handlers with SA_RESTART
	for _, x := range []struct {
		op int
		ts *syscall.Timespec
	}{{wait, nil}, {wait, ms(5000)}, {waitBitset, nil}} {
		w = start(A, x.op|private, 0, x.ts, all)
		syscall.RawSyscall(syscall.SYS_TGKILL, uintptr(os.Getpid()), uintptr(w.tid), uintptr(syscall.SIGUSR1))
		<-c
		fmt.Println("op", x.op, "timeout", x.ts != nil, done([]*waiter{w}), "wake", futex(A, wake|private, 1, 0, 0, 0))
	}

	fmt.Println("-- shared between mappings")
	must(os.WriteFile("/tmp/futex", make([]byte, 4096), 0o600))
	f, err := syscall.Open("/tmp/futex", syscall.O_RDWR, 0)
	must(err)
	m1, err := syscall.Mmap(f, 0, 4096, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	must(err)
	m2, err := syscall.Mmap(f, 0, 4096, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	must(err)
	P := func(m []byte, i int) uintptr { return uintptr(unsafe.Pointer(&m[i])) }
	ws = []*waiter{start(P(m1, 0), wait, 0, nil, 0), start(P(m1, 0), wait, 0, nil, 0), start(P(m1, 0), wait, 0, nil, 0)}
	fmt.Println("private wake", futex(P(m2, 0), wake|private, 9, 0, 0, 0), "requeue", futex(P(m2, 0), requeue, 1, 1, P(m2, 8), 0), done(ws))
	fmt.Println("wake moved", futex(P(m1, 8), wake, 9, 0, 0, 0), done(ws), "rest", futex(P(m2, 0), wake, 9, 0, 0, 0), done(ws))
	fmt.Println("wake_op", futex(P(m1, 0), wakeOp, 1, 1, P(m2, 4), enc(1, 0, 3, 0)), m1[4])

	tmpfs()
}

func must(err error) {
	if err != nil {
		panic(err)
	}
}

func mount(dir, typ, data string, flags uintptr) string {
	r, _, e := syscall.RawSyscall6(syscall.SYS_MOUNT, ptr("none"), ptr(dir), ptr(typ), flags, ptr(data), 0)
	return res(r, e)
}

func umount(dir string, fl int) string {
	r, _, e := syscall.RawSyscall(syscall.SYS_UMOUNT2, ptr(dir), uintptr(fl), 0)
	return res(r, e)
}

func line(dir string) string {
	b, _ := os.ReadFile("/proc/mounts")
	for _, l := range strings.Split(string(b), "\n") {
		if f := strings.Fields(l); len(f) > 3 && f[1] == dir {
			return f[2] + " " + f[3]
		}
	}
	return "-"
}

func stat(dir string) string {
	var s syscall.Stat_t
	if e := syscall.Stat(dir, &s); e != nil {
		return e.Error()
	}
	return fmt.Sprintf("%o %d:%d", s.Mode, s.Uid, s.Gid)
}

func space(dir string) string {
	var s syscall.Statfs_t
	must(syscall.Statfs(dir, &s))
	r := fmt.Sprintf("blocks %d/%d", s.Bfree, s.Blocks)
	if s.Files < 100000 { // else the default, which follows the size of the memory
		r += fmt.Sprintf(" files %d/%d", s.Ffree, s.Files)
	}
	return r
}

func tmpfs() {
	fmt.Println("-- tmpfs options")
	d := "/tmp/t"
	must(os.MkdirAll(d, 0o700))
	os.Chown(d, 7, 7)
	for _, o := range []string{"size=1m", "size=1m,mode=755", "mode=0700,uid=3,gid=4,size=64k", "size=4097", "size=1M,nr_inodes=1k", "nr_blocks=5", "size=5,size=9000",
		"size=1m,mode=01777", "size=1m,mode=17777", "size=1m,huge=never", "size=1m,inode32", "size=1m,rw", "size=1m,,", "size=0x3000,nr_inodes=010", "size=0,nr_inodes=0",
		"size", "size=", "size=1x", "size=-1", "size=1mm", "mode=8", "mode=", "mode", "uid=-1", "uid=a", "uid", "gid=4294967295", "nosuch", "nosuch=1", "size=1m,nosuch", "SIZE=1m", "nr_inodes=x",
		"huge=sometimes", "inode64=1"} {
		r := mount(d, "tmpfs", o, 0)
		fmt.Printf("%q: %s", o, r)
		if r == "0" {
			fmt.Printf(" %s | %s", stat(d), line(d))
			if !strings.Contains(o, "size=0,") {
				fmt.Printf(" | %s", space(d))
			}
			fmt.Printf(" | %s", umount(d, 0))
		}
		fmt.Println()
	}

	fmt.Println("-- tmpfs limits")
	fmt.Println(mount(d, "tmpfs", "size=64k,nr_inodes=5", 0), space(d))
	put := func(n string, size int) string {
		err := os.WriteFile(d+"/"+n, make([]byte, size), 0o600)
		if err != nil {
			err = err.(*os.PathError).Err
		}
		var s syscall.Stat_t
		syscall.Stat(d+"/"+n, &s)
		return fmt.Sprintf("%v size=%d", err, s.Size)
	}
	show := func(what string, r ...any) { fmt.Println(append(append([]any{what + ":"}, r...), "|", space(d))...) }
	show("a", put("a", 40000))
	show("b, too large", put("b", 40000))
	show("remount below the use", mount(d, "tmpfs", "size=4k", 32))
	show("remount", mount(d, "tmpfs", "size=128k,mode=700,uid=9", 32), stat(d), line(d))
	show("remount unknown", mount(d, "tmpfs", "nosuch", 32))
	show("b", put("b", 40000))
	show("link", os.Link(d+"/a", d+"/a2") == nil)
	show("symlink", syscall.Symlink("x", d+"/s"))
	show("one inode too many", syscall.Mkdir(d+"/dir", 0o700), syscall.Link(d+"/a", d+"/a3"))
	show("rename over", syscall.Rename(d+"/a", d+"/b"))
	show("unlink", syscall.Unlink(d+"/a2"))
	for i := 0; i < 200; i++ { // each replaces the last: nothing may add up
		must(os.WriteFile(d+"/new", make([]byte, 20000), 0o600))
		must(os.Rename(d+"/new", d+"/cur"))
	}
	show("200 replacements")
	f, err := syscall.Open(d+"/cur", syscall.O_RDWR, 0)
	must(err)
	show("unlink open", syscall.Unlink(d+"/cur"))
	show("truncate it", syscall.Ftruncate(f, 0))
	n, err := syscall.Write(f, make([]byte, 5000))
	show("write it", n, err)
	fmt.Println("umount, open:", umount(d, 0))
	syscall.Close(f)
	show("close")
	fmt.Println("no limit to limit:", mount(d, "tmpfs", "size=0", 32), mount(d, "tmpfs", "size=1m", 32), line(d))
	f, err = syscall.Open(d+"/b", syscall.O_RDWR, 0)
	must(err)
	fmt.Println("umount -l:", umount(d, 2), stat(d))
	buf := make([]byte, 8)
	n, err = syscall.Pread(f, buf, 39996)
	fmt.Println("still readable:", n, err, syscall.Ftruncate(f, 10))
	syscall.Close(f)
	bad := 0
	big := make([]byte, 40<<20)
	for i := 0; i < 12; i++ { // 12 times 40 MiB, one instance at a time
		if mount(d, "tmpfs", "size=48m", 0) != "0" || os.WriteFile(d+"/big", big, 0o600) != nil || umount(d, 0) != "0" {
			bad++
		}
	}
	fmt.Println("instances one after another, failures:", bad)
	os.Chown(d, 0, 0)

	fmt.Println("-- fchmodat2")
	os.WriteFile("/tmp/cm", nil, 0o600)
	os.Symlink("cm", "/tmp/cl")
	fcntl := func(p string, mode, fl int, dfd int) string {
		r, _, e := syscall.RawSyscall6(452, uintptr(dfd), ptr(p), uintptr(mode), uintptr(fl), 0, 0)
		return res(r, e) + " " + stat("/tmp/cm")
	}
	const cwd, nofollow, empty = -100, 0x100, 0x1000
	fmt.Println(fcntl("/tmp/cm", 0o640, 0, cwd), "|", fcntl("/tmp/cl", 0o600, 0, cwd), "|", fcntl("/tmp/cm", 0o644, nofollow, cwd), "|", fcntl("/tmp/cl", 0o600, nofollow, cwd))
	f, err = syscall.Open("/tmp/cm", syscall.O_RDONLY, 0)
	must(err)
	fmt.Println(fcntl("", 0o604, empty, f), "|", fcntl("", 0o600, 0, f), "|", fcntl("/tmp/cm", 0o600, 1, cwd), "|", fcntl("/tmp/none", 0o600, 0, cwd))
}
