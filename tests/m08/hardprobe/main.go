//go:build linux && (arm64 || amd64)

// Command hardprobe exercises the M08H hardening cases through raw system
// calls and prints every result; scripts/fsdiff.sh runs it on Cookie and
// on Linux 6.12 and compares the output.
//
//	hardprobe DIR FSTYPE   DIR is an empty directory at the root of a mount
package main

import (
	"fmt"
	"math"
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"unsafe"
)

const (
	atFDCWD           = -100
	noreplace, exchng = 1, 2
	msRdonly          = 1
	msRemount, msBind = 32, 4096
)

func ptr(s string) uintptr { p, _ := syscall.BytePtrFromString(s); return uintptr(unsafe.Pointer(p)) }

func res(r uintptr, e syscall.Errno) string {
	if e != 0 {
		return fmt.Sprintf("errno %d (%v)", int(e), e)
	}
	return fmt.Sprint(int64(r))
}

func rename(a, b string, fl int) {
	d := int64(atFDCWD)
	r, _, e := syscall.RawSyscall6(sysRenameat2, uintptr(d), ptr(a), uintptr(d), ptr(b), uintptr(fl), 0)
	fmt.Printf("rename %s %s flags=%d: %s\n", a, b, fl, res(r, e))
}

func must(err error) {
	if err != nil {
		fmt.Println("SETUP:", err)
	}
}

func write(name, s string) { must(os.WriteFile(name, []byte(s), 0o644)) }

func size(name string) int64 {
	st, err := os.Stat(name)
	if err != nil {
		return -1
	}
	return st.Size()
}

func open(name string, fl int) int {
	fd, err := syscall.Open(name, fl, 0o644)
	must(err)
	return fd
}

func sendfile(out, in int, off *int64, n uint64) string {
	r, _, e := syscall.RawSyscall6(syscall.SYS_SENDFILE, uintptr(out), uintptr(in), uintptr(unsafe.Pointer(off)), uintptr(n), 0, 0)
	return res(r, e)
}

func remount(dir string, fl uintptr) string {
	r, _, e := syscall.RawSyscall6(syscall.SYS_MOUNT, ptr("none"), ptr(dir), 0, msRemount|fl, 0, 0)
	return res(r, e)
}

func main() {
	runtime.LockOSThread()
	signal.Ignore(syscall.SIGXFSZ)
	mnt, fs := os.Args[1], os.Args[2]
	must(os.Chdir(mnt))
	must(os.Mkdir("hp", 0o777))
	must(os.Chdir("hp"))

	for _, d := range []string{"a", "a/b", "a/b/c", "side"} {
		must(os.Mkdir(d, 0o755))
	}
	write("a/b/file", "x")
	rename("a/b/c", "a", exchng)
	rename("a", "a/b/c", exchng)
	rename("a/b/file", "a", exchng)
	rename("a", "a/b/file", exchng)
	rename("a/b", "a", exchng)
	rename("a", "a/b/new", 0)
	rename("a/b/c", "a", 0)
	rename("a/b/file", "a", 0)
	rename("a/b/c", "a", noreplace)
	rename("a/b/c", "a/b/c", exchng)
	rename("a/b/c", "none", exchng)
	rename("a/b/none", "a", exchng)
	rename("a/b/c", "side", exchng)
	rename("a/b/file", "side", exchng)
	must(os.Mkdir("t1", 0o777))
	must(os.Mkdir("t2", 0o777))
	must(os.Mkdir("t1/d", 0o555))
	write("t2/f", "f")
	if fs != "vfat" {
		os.Chmod("t1", 0o777)
		os.Chmod("t2", 0o777)
		must(os.Chown("t1/d", 5, 5))
		syscall.RawSyscall(syscall.SYS_SETFSUID, 5, 0, 0) // setfsuid
		rename("t1/d", "t2/d", 0)
		rename("t1/d", "t2/f", exchng)
		rename("t2/f", "t1/d", exchng)
		rename("t1/d", "t1/e", 0)
		syscall.RawSyscall(syscall.SYS_SETFSUID, 0, 0, 0)
	}

	write("in", "0123456789")
	in := open("in", syscall.O_RDONLY)
	max := int64(math.MaxInt64)
	offs := []int64{max, max - 4}
	switch fs {
	case "ext4":
		m := int64(1<<32-1) * 4096
		offs = append(offs, max-4096, 1<<45, m, m+1, m-4)
	case "vfat":
		offs = append(offs, max-4096, 1<<45, 1<<32, 1<<32-1)
	}
	for i, off := range offs {
		n := fmt.Sprint("w", i)
		fd := open(n, syscall.O_RDWR|syscall.O_CREAT)
		b := []byte("abcdefghij")
		r, _, e := syscall.RawSyscall6(syscall.SYS_PWRITE64, uintptr(fd), uintptr(unsafe.Pointer(&b[0])), 10, uintptr(off), 0, 0)
		fmt.Printf("pwrite at %#x: %s size=%#x\n", off, res(r, e), size(n))
		must(syscall.Ftruncate(fd, 0))
		p, err := syscall.Seek(fd, off, 0)
		fmt.Printf("lseek %#x: %d %v\n", off, p, err)
		if err == nil {
			z := int64(0)
			s := sendfile(fd, in, &z, 10)
			p, _ = syscall.Seek(fd, 0, 1)
			fmt.Printf("sendfile to %#x: %s size=%#x pos=%#x in=%d\n", off, s, size(n), p, z)
		}
		if off != max && off != max-4 {
			fmt.Printf("ftruncate %#x: %v\n", off, syscall.Ftruncate(fd, off))
		}
		syscall.Close(fd)
		must(os.Remove(n))
	}
	out := open("out", syscall.O_RDWR|syscall.O_CREAT)
	for _, x := range []struct {
		off int64
		n   uint64
	}{{0, 1 << 63}, {0, math.MaxUint64}, {5, 1<<63 - 1}, {max, 1}, {-1, 1}, {20, 5}, {8, 5}} {
		o := x.off
		fmt.Printf("sendfile from %d count %#x: %s", x.off, x.n, sendfile(out, in, &o, x.n))
		fmt.Printf(" off=%d size=%d\n", o, size("out"))
	}
	var old syscall.Rlimit
	must(syscall.Getrlimit(syscall.RLIMIT_FSIZE, &old))
	lim := old
	lim.Cur = 5
	must(syscall.Ftruncate(out, 0))
	syscall.Seek(out, 0, 0)
	must(syscall.Setrlimit(syscall.RLIMIT_FSIZE, &lim))
	z := int64(0)
	fmt.Println("RLIMIT_FSIZE 5: sendfile", sendfile(out, in, &z, 10), "size", size("out"))
	fmt.Println("RLIMIT_FSIZE 5: again", sendfile(out, in, &z, 10), "size", size("out"))
	must(syscall.Setrlimit(syscall.RLIMIT_FSIZE, &old))
	syscall.Close(out)

	// Read-only remounts while something is open for writing.
	w := open("out", syscall.O_WRONLY)
	fmt.Println("remount ro, open for writing:", remount(mnt, msRdonly))
	fmt.Println("remount bind,ro, open for writing:", remount(mnt, msBind|msRdonly))
	syscall.Close(w)
	w = open("out", syscall.O_RDWR)
	must(syscall.Ftruncate(w, 4096))
	mem, err := syscall.Mmap(w, 0, 4096, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
	must(err)
	syscall.Close(w)
	fmt.Println("remount ro, mapped for writing:", remount(mnt, msRdonly))
	if mem != nil {
		must(syscall.Munmap(mem))
	}
	fmt.Println("remount bind,ro:", remount(mnt, msBind|msRdonly))
	_, err = syscall.Open("new", syscall.O_CREAT|syscall.O_WRONLY, 0o644)
	fmt.Println("create:", err)
	fmt.Println("unlink:", syscall.Unlink("in"), "missing:", syscall.Unlink("none"), "rmdir:", syscall.Rmdir("t2"))
	rename("in", "x", 0)
	rename("none", "x", 0)
	fmt.Println("truncate:", syscall.Truncate("in", 0), "chmod:", syscall.Chmod("in", 0o600))
	fmt.Println("remount bind,rw:", remount(mnt, msBind))
	fmt.Println("remount ro:", remount(mnt, msRdonly))
	fmt.Println("unlink:", syscall.Unlink("in"))
	fmt.Println("remount rw:", remount(mnt, 0))
	fmt.Println("fsync:", syscall.Fsync(in))
	syscall.Close(in)
	must(os.Chdir("/"))
	must(os.RemoveAll(mnt + "/hp"))
}
