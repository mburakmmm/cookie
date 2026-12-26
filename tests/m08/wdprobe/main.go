//go:build linux && (arm64 || amd64)

// Command wdprobe uses /dev/watchdog through raw system calls.
//
//	wdprobe abi          every operation and its result, for the comparison
//	                     with Linux's watchdog core (scripts/fsdiff.sh)
//	wdprobe info         identity, boot status and timeout; magic close
//	wdprobe hold T       timeout T: alive for 2T+1 s while it pings, then
//	                     it goes on without pinging
//	wdprobe drop T       timeout T, then exit without the magic close
//	wdprobe disarm T     timeout T, magic close, alive for 2T s
package main

import (
	"fmt"
	"os"
	"strconv"
	"syscall"
	"time"
	"unsafe"
)

const (
	getSupport, getStatus, getBootStatus, getTemp = 0x80285700, 0x80045701, 0x80045702, 0x80045703
	setOptions, keepalive, setTimeout, getTimeout = 0x80045704, 0x80045705, 0xc0045706, 0x80045707
	getPretimeout, getTimeleft, unknown           = 0x80045709, 0x8004570a, 0x8004570b
)

var fd int

func res(r uintptr, e syscall.Errno) string {
	if e != 0 {
		return fmt.Sprintf("errno %d", int(e))
	}
	return fmt.Sprint(int64(r))
}

// ctl does an ioctl with a pointer to v and shows v after it.
func ctl(name string, cmd uintptr, v int32) int32 {
	r, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), cmd, uintptr(unsafe.Pointer(&v)))
	fmt.Printf("%s: %s value=%#x\n", name, res(r, e), v)
	return v
}

func open(name string) int {
	f, err := syscall.Open(name, syscall.O_WRONLY|syscall.O_CLOEXEC, 0)
	if err != nil {
		fmt.Printf("open %s: errno %d\n", name, int(err.(syscall.Errno)))
		return -1
	}
	fmt.Printf("open %s: ok\n", name)
	return f
}

func write(s string) {
	n, err := syscall.Write(fd, []byte(s))
	fmt.Printf("write %q: %d %v\n", s, n, err)
}

// status leaves out WDIOF_PRETIMEOUT (0x200): Linux sets it whenever it is
// built with CONFIG_WATCHDOG_HRTIMER_PRETIMEOUT, as the reference kernel is.
// That option also gives every driver a software pretimeout, so
// WDIOC_SETPRETIMEOUT is not compared; Cookie has none (EOPNOTSUPP).
func status() {
	v := int32(-1)
	r, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), getStatus, uintptr(unsafe.Pointer(&v)))
	fmt.Printf("GETSTATUS: %s value=%#x\n", res(r, e), v&^0x200)
}

func abi() {
	for _, n := range []string{"/dev/watchdog", "/dev/watchdog0"} {
		var st syscall.Stat_t
		err := syscall.Stat(n, &st)
		fmt.Printf("stat %s: %v mode=%o misc=%v\n", n, err, st.Mode, st.Rdev == 10<<8|130)
	}
	fd = open("/dev/watchdog")
	open("/dev/watchdog")
	open("/dev/watchdog0")
	var info [40]byte
	r, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), getSupport, uintptr(unsafe.Pointer(&info)))
	fmt.Printf("GETSUPPORT: %s options=%#x\n", res(r, e), *(*uint32)(unsafe.Pointer(&info)))
	status()
	status()
	ctl("KEEPALIVE", keepalive, 7)
	status()
	ctl("GETBOOTSTATUS", getBootStatus, -1)
	ctl("GETTIMEOUT", getTimeout, -1)
	for _, v := range []int32{40, 0, -1, 1 << 30, 1, 30} {
		ctl(fmt.Sprintf("SETTIMEOUT %d", v), setTimeout, v)
		ctl("GETTIMEOUT", getTimeout, -1)
	}
	ctl("GETPRETIMEOUT", getPretimeout, -1)
	ctl("GETTIMELEFT", getTimeleft, -1)
	ctl("GETTEMP", getTemp, -1)
	ctl("unknown ioctl", unknown, -1)
	for _, c := range []uintptr{getSupport, getStatus, setOptions, setTimeout, getTimeout} {
		r, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), c, 8)
		fmt.Printf("ioctl %#x with a bad pointer: %s\n", c, res(r, e))
	}
	status()
	write("x")
	status()
	write("")
	status()
	write("abVcd")
	status()
	status()
	write("")
	status()
	write("x")
	status()
	r, _, e = syscall.Syscall(syscall.SYS_WRITE, uintptr(fd), 8, 4)
	fmt.Printf("write from a bad pointer: %s\n", res(r, e))
	ctl("SETOPTIONS 0", setOptions, 0)
	ctl("SETOPTIONS 4", setOptions, 4)
	ctl("SETOPTIONS DISABLECARD", setOptions, 1)
	status()
	ctl("KEEPALIVE while disabled", keepalive, 0)
	status()
	write("x")
	status()
	ctl("SETTIMEOUT 20 while disabled", setTimeout, 20)
	status()
	ctl("SETOPTIONS ENABLECARD", setOptions, 2)
	status()
	ctl("SETOPTIONS both", setOptions, 3)
	status()
	_, _, e = syscall.Syscall(syscall.SYS_LSEEK, uintptr(fd), 0, 0)
	fmt.Printf("lseek: errno %d\n", int(e))
	_, _, e = syscall.Syscall(syscall.SYS_FSYNC, uintptr(fd), 0, 0)
	fmt.Printf("fsync: errno %d\n", int(e))
	p := struct {
		fd          int32
		events, rev int16
	}{int32(fd), 0x7ff, 0}
	ts := syscall.Timespec{}
	r, _, e = syscall.Syscall6(syscall.SYS_PPOLL, uintptr(unsafe.Pointer(&p)), 1, uintptr(unsafe.Pointer(&ts)), 0, 0, 0)
	fmt.Printf("poll: %s revents=%#x\n", res(r, e), p.rev)
	d, _ := syscall.Dup(fd)
	syscall.Close(fd)
	open("/dev/watchdog") // still open through the duplicate
	syscall.Close(d)      // no magic close: it runs on
	fd = open("/dev/watchdog0")
	status()
	ctl("GETTIMEOUT", getTimeout, -1)
	write("V")
	fmt.Println("close:", syscall.Close(fd))
	fd, _ = syscall.Open("/dev/watchdog", syscall.O_RDWR, 0)
	var b [4]byte
	_, _, e = syscall.Syscall(syscall.SYS_READ, uintptr(fd), uintptr(unsafe.Pointer(&b)), 4)
	fmt.Printf("read: errno %d\n", int(e))
	status()
	write("V")
	fmt.Println("close:", syscall.Close(fd))
	// Without a free descriptor the open fails before it does anything.
	var old syscall.Rlimit
	syscall.Getrlimit(syscall.RLIMIT_NOFILE, &old)
	low := syscall.Rlimit{Cur: 3, Max: old.Max}
	r, _, e = syscall.RawSyscall6(syscall.SYS_PRLIMIT64, 0, syscall.RLIMIT_NOFILE, uintptr(unsafe.Pointer(&low)), 0, 0, 0)
	fmt.Printf("RLIMIT_NOFILE 3: %s\n", res(r, e))
	open("/dev/watchdog")
	open("/no/such/file")
	_, err := syscall.Open("/tmp/wd-new", syscall.O_CREAT|syscall.O_WRONLY, 0o600)
	fmt.Println("create at the limit:", err)
	syscall.RawSyscall6(syscall.SYS_PRLIMIT64, 0, syscall.RLIMIT_NOFILE, uintptr(unsafe.Pointer(&old)), 0, 0, 0)
	var st syscall.Stat_t
	fmt.Println("created:", syscall.Stat("/tmp/wd-new", &st))
	fd = open("/dev/watchdog")
	write("V")
	fmt.Println("close:", syscall.Close(fd))
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "abi" {
		abi()
		return
	}
	t := 0
	if len(os.Args) > 2 {
		t, _ = strconv.Atoi(os.Args[2])
	}
	if fd = open("/dev/watchdog"); fd < 0 {
		os.Exit(1)
	}
	if t > 0 {
		ctl("SETTIMEOUT", setTimeout, int32(t))
	}
	switch os.Args[1] {
	case "info":
		var info [40]byte
		syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), getSupport, uintptr(unsafe.Pointer(&info)))
		n := 8
		for n < 40 && info[n] != 0 {
			n++
		}
		fmt.Printf("identity %q\n", info[8:n])
		ctl("GETTIMEOUT", getTimeout, -1)
		ctl("GETBOOTSTATUS", getBootStatus, -1)
		write("V")
	case "hold":
		for i := 0; i <= 2*t; i++ {
			write(".")
			time.Sleep(time.Second)
		}
		fmt.Printf("WD alive after %d s with pings\n", 2*t+1)
		write(".") // the last one: the seconds below count from here
		for i := 0; i < 5*t; i++ {
			fmt.Printf("WD %d s without a ping\n", i)
			time.Sleep(time.Second)
		}
		fmt.Println("WD FAIL the machine was not reset")
	case "drop":
		syscall.Close(fd)
		fmt.Println("WD closed without V")
		time.Sleep(time.Duration(5*t) * time.Second)
		fmt.Println("WD FAIL the machine was not reset")
	case "disarm":
		write("V")
		syscall.Close(fd)
		time.Sleep(time.Duration(2*t) * time.Second)
		fmt.Printf("WD alive %d s after the magic close\n", 2*t)
	}
}
