// Command caps says what credentials and capabilities do. scripts/m11.py runs
// it as init on Cookie and on Linux, and compares.
package main

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"unsafe"
)

const (
	prSetDumpable, prGetDumpable                             = 4, 3
	prGetKeep, prSetKeep, prCapRead, prCapDrop               = 7, 8, 23, 24
	prGetSec, prSetSec, prSetNNP, prGetNNP, prAmbient        = 27, 28, 38, 39, 47
	capAll                                            uint64 = 1<<41 - 1
)

func call(nr uintptr, a ...uintptr) (int, int) {
	var x [6]uintptr
	copy(x[:], a)
	r, _, e := syscall.RawSyscall6(nr, x[0], x[1], x[2], x[3], x[4], x[5])
	return int(r), int(e)
}

func prctl(a ...uintptr) string {
	r, e := call(syscall.SYS_PRCTL, a...)
	return fmt.Sprint(r, "/", e)
}

func no(err error) int {
	if err == nil {
		return 0
	}
	if p, ok := err.(*os.PathError); ok {
		err = p.Err
	}
	if s, ok := err.(*os.SyscallError); ok {
		err = s.Err
	}
	if e, ok := err.(syscall.Errno); ok {
		return int(e)
	}
	return -1
}

// status is what /proc says of this thread.
func status() string {
	b, _ := os.ReadFile("/proc/thread-self/status")
	var o []string
	for _, l := range strings.Split(string(b), "\n") {
		k, v, _ := strings.Cut(l, ":")
		switch k {
		case "Uid", "Gid", "Groups", "CapInh", "CapPrm", "CapEff", "CapBnd", "CapAmb", "NoNewPrivs":
			o = append(o, strings.TrimPrefix(k, "Cap")+"="+strings.Join(strings.Fields(v), ","))
		}
	}
	return strings.Join(o, " ") + " sec=" + prctl(prGetSec) + " keep=" + prctl(prGetKeep) + " dump=" + prctl(prGetDumpable)
}

func say(what string, v ...any) { fmt.Println(append([]any{"  " + what + ":"}, v...)...) }

type caps struct{ eff, perm, inh uint64 }

func capget(ver uint32, pid int) (caps, uint32, int) {
	h := [2]uint32{ver, uint32(pid)}
	var d [6]uint32
	_, e := call(syscall.SYS_CAPGET, uintptr(unsafe.Pointer(&h)), uintptr(unsafe.Pointer(&d)))
	return caps{uint64(d[0]) | uint64(d[3])<<32, uint64(d[1]) | uint64(d[4])<<32, uint64(d[2]) | uint64(d[5])<<32}, h[0], e
}

func capset(c caps) int {
	h := [2]uint32{0x20080522, 0}
	d := [6]uint32{uint32(c.eff), uint32(c.perm), uint32(c.inh), uint32(c.eff >> 32), uint32(c.perm >> 32), uint32(c.inh >> 32)}
	_, e := call(syscall.SYS_CAPSET, uintptr(unsafe.Pointer(&h)), uintptr(unsafe.Pointer(&d)))
	return e
}

func ids(nr uintptr, a ...int) int {
	var x []uintptr
	for _, v := range a {
		x = append(x, uintptr(v))
	}
	_, e := call(nr, x...)
	return e
}

// become replaces this program by itself with other words; this thread's
// credentials stay (exec makes the thread the leader).
func become(path string, words ...string) {
	a := append([]string{path}, words...)
	fmt.Println("  exec", no(syscall.Exec(path, a, os.Environ())))
}

func auxSecure() string {
	b, _ := os.ReadFile("/proc/self/auxv")
	for i := 0; i+16 <= len(b); i += 16 {
		if *(*uint64)(unsafe.Pointer(&b[i])) == 23 {
			return fmt.Sprint(*(*uint64)(unsafe.Pointer(&b[i+8])))
		}
	}
	return "none"
}

// only leaves uid 1000 with these capabilities.
func only(c uint64) {
	prctl(prSetKeep, 1)
	syscall.RawSyscall(syscall.SYS_SETGROUPS, 0, 0, 0)
	ids(syscall.SYS_SETRESGID, 1000, 1000, 1000)
	ids(syscall.SYS_SETRESUID, 1000, 1000, 1000)
	capset(caps{c, c, 0})
}

const self = "/me"

var steps = map[string]func(){
	"versions": func() {
		for _, v := range []uint32{0x19980330, 0x20071026, 0x20080522, 0, 0x12345678} {
			c, h, e := capget(v, 0)
			say(fmt.Sprintf("%x", v), fmt.Sprintf("%x %x %x", c, h, e))
		}
		for _, p := range []int{1, -1, 99999} {
			c, _, e := capget(0x20080522, p)
			say("pid", p, fmt.Sprintf("%x", c), e)
		}
		h := [2]uint32{0, 0}
		_, e := call(syscall.SYS_CAPGET, uintptr(unsafe.Pointer(&h)), 0)
		say("asked", fmt.Sprintf("%x", h[0]), e)
		h = [2]uint32{0x20080522, 1}
		var d [6]uint32
		_, e = call(syscall.SYS_CAPSET, uintptr(unsafe.Pointer(&h)), uintptr(unsafe.Pointer(&d)))
		say("another's", e)
	},
	"setuid": func() {
		say("setresuid 1000 1000 0", ids(syscall.SYS_SETRESUID, 1000, 1000, 0), status())
		say("setresuid - 0 -", ids(syscall.SYS_SETRESUID, -1, 0, -1), status())
		say("setreuid 1000 0", ids(syscall.SYS_SETREUID, 1000, 0), status())
		say("setuid 1000", ids(syscall.SYS_SETUID, 1000), status())
		say("setuid 0", ids(syscall.SYS_SETUID, 0), status())
		say("setresuid 5", ids(syscall.SYS_SETRESUID, 5, -1, -1))
		say("setgid 5", ids(syscall.SYS_SETGID, 5))
		say("setgroups", ids(syscall.SYS_SETGROUPS, 0, 0))
	},
	"seteuid": func() {
		say("seteuid 1000", ids(syscall.SYS_SETRESUID, -1, 1000, -1), status())
		say("setuid 1000", ids(syscall.SYS_SETUID, 1000), status())
		say("seteuid 0", ids(syscall.SYS_SETRESUID, -1, 0, -1), status())
	},
	"gids": func() {
		g := []uint32{9, 3, 7, 3}
		r, e := call(syscall.SYS_SETGROUPS, 4, uintptr(unsafe.Pointer(&g[0])))
		say("setgroups", r, e, status())
		say("setresgid 1 2 3", ids(syscall.SYS_SETRESGID, 1, 2, 3), status())
		say("setregid 2 -", ids(syscall.SYS_SETREGID, 2, -1), status())
		say("setregid - 3", ids(syscall.SYS_SETREGID, -1, 3), status())
		say("setgid 8", ids(syscall.SYS_SETGID, 8), status())
		say("setgid -1", ids(syscall.SYS_SETGID, -1), ids(syscall.SYS_SETUID, -1))
	},
	"keep": func() {
		say("keep 2", prctl(prSetKeep, 2), prctl(prSetKeep, 1), prctl(prGetKeep))
		say("setuid 1000", ids(syscall.SYS_SETUID, 1000), status())
		say("raise", capset(caps{1 << 7, capAll, 0}), status())
		say("setuid 0", ids(syscall.SYS_SETUID, 0), status())
		become(self, "show")
	},
	"fsuid": func() {
		for _, v := range []int{1000, -1, 0, 5} {
			r, e := call(syscall.SYS_SETFSUID, uintptr(v))
			say("setfsuid", v, r, e, status())
		}
		r, e := call(syscall.SYS_SETFSGID, 7)
		say("setfsgid", r, e, status())
	},
	"capset": func() {
		say("inheritable", capset(caps{capAll, capAll, 1 << 3}), status())
		say("less", capset(caps{1<<0 | 1<<8, 1<<0 | 1<<1 | 1<<8, 1 << 3}), status())
		say("more", capset(caps{1, 1 | 1<<5, 0}))
		say("eff over perm", capset(caps{1 << 5, 1, 0}))
		say("inh", capset(caps{1, 1 | 1<<1 | 1<<8, 1 << 20}))
		say("no setpcap", capset(caps{1, 1 | 1<<1 | 1<<8, 0}), status())
		say("inh of perm", capset(caps{1, 1 | 1<<1 | 1<<8, 1 << 1}), status())
		say("inh of none", capset(caps{1, 1 | 1<<1 | 1<<8, 1 << 9}), status())
		say("beyond", capset(caps{1 << 60, 1 << 60, 0}), status())
	},
	"bounding": func() {
		say("read", prctl(prCapRead, 0), prctl(prCapRead, 40), prctl(prCapRead, 41), prctl(prCapRead, 63))
		say("drop", prctl(prCapDrop, 21), prctl(prCapDrop, 41), prctl(prCapRead, 21), status())
		say("inh", capset(caps{capAll, capAll, 1 << 21}))
		capset(caps{0, capAll, 0})
		say("drop without", prctl(prCapDrop, 1))
		become(self, "show")
	},
	"ambient": func() {
		say("get", prctl(prAmbient, 1, 5), prctl(prAmbient, 1, 41), prctl(prAmbient, 9, 5), prctl(prAmbient, 2, 5, 1))
		say("raise", prctl(prAmbient, 2, 5))
		capset(caps{capAll, capAll, 1<<5 | 1<<10 | 1<<12})
		say("raise", prctl(prAmbient, 2, 5), prctl(prAmbient, 2, 10), prctl(prAmbient, 2, 12), prctl(prAmbient, 1, 5), status())
		say("lower", prctl(prAmbient, 3, 12), status())
		capset(caps{capAll, capAll, 1 << 10})
		say("inh lowered", status())
		prctl(prSetKeep, 1)
		say("setuid", ids(syscall.SYS_SETUID, 1000), status())
		say("raise", prctl(prAmbient, 2, 10), status())
		become(self, "show")
	},
	"ambient clear": func() {
		capset(caps{capAll, capAll, 1 << 10})
		prctl(prAmbient, 2, 10)
		say("clear", prctl(prAmbient, 4, 0, 0, 1), prctl(prAmbient, 4), status())
		say("no more", prctl(prSetSec, 64), prctl(prAmbient, 2, 10))
	},
	"securebits": func() {
		say("unknown", prctl(prSetSec, 1<<9))
		say("noroot", prctl(prSetSec, 1|2), status())
		say("back", prctl(prSetSec, 0), prctl(prSetSec, 2), prctl(prSetSec, 1), prctl(prSetSec, 3|4))
		say("setuid with no fixup", ids(syscall.SYS_SETRESUID, 1000, 1000, 0), status())
		ids(syscall.SYS_SETRESUID, 0, 0, 0)
		say("keep locked", prctl(prSetSec, 3|4|32), prctl(prSetKeep, 1), status())
		become(self, "show")
	},
	"nnp": func() {
		say("bad", prctl(prSetNNP, 0), prctl(prSetNNP, 1, 1), prctl(prGetNNP, 1), prctl(prGetNNP))
		only(0)
		say("set", prctl(prSetNNP, 1), prctl(prGetNNP), status())
		become("/suid", "show")
	},
	"suid": func() {
		only(0)
		prctl(prSetDumpable, 1)
		say("before", status())
		become("/suid", "show")
	},
	"sgid": func() {
		only(0)
		become("/sgid", "show")
	},
	"suid ambient": func() {
		only(1 << 10)
		capset(caps{1 << 10, 1 << 10, 1 << 10})
		say("raise", prctl(prAmbient, 2, 10))
		become("/suid", "show")
	},
	"suid other": func() { become("/suid1000", "show") },
	"unreadable": func() {
		only(0)
		become("/noread", "show")
	},
	"euid exec": func() {
		ids(syscall.SYS_SETRESUID, 1000, 0, 0)
		say("before", status())
		become(self, "show")
	},
	"euid nnp": func() {
		ids(syscall.SYS_SETRESUID, 1000, 0, 0)
		prctl(prSetNNP, 1)
		become(self, "show")
	},
	"dumpable": func() {
		say("now", status())
		capset(caps{1, 1, 0})
		say("less", status())
		ids(syscall.SYS_SETRESGID, 5, 5, 5)
		say("gid", status())
		only(0)
		say("uid", status())
	},
	"show": func() { fmt.Println("  shown:", status(), "secure", auxSecure()) },
}

// what single capabilities allow
var acts = []struct {
	name string
	f    func() int
}{
	{"chown", func() int { return no(os.Chown("/t/theirs", 5, 5)) }},
	{"chgrp own", func() int { return no(os.Chown("/t/mine", -1, 77)) }},
	{"read", func() int { return no(readable("/t/secret")) }},
	{"list", func() int { _, err := os.ReadDir("/t/closed"); return no(err) }},
	{"search", func() int { _, err := os.Stat("/t/closed/x"); return no(err) }},
	{"write", func() int { return no(writable("/t/secret")) }},
	{"create", func() int {
		err := os.WriteFile("/t/closed/new", nil, 0644)
		os.Remove("/t/closed/new")
		return no(err)
	}},
	{"access", func() int { return no(syscall.Access("/t/secret", 4)) }},
	{"chmod", func() int { return no(os.Chmod("/t/theirs", 0640)) }},
	{"utimes", func() int { return no(syscall.UtimesNano("/t/theirs", []syscall.Timespec{{Sec: 1}, {Sec: 1}})) }},
	{"sgid stays", func() int {
		syscall.Chmod("/t/minex", 02755)
		var st syscall.Stat_t
		syscall.Stat("/t/minex", &st)
		return int(st.Mode & 07777)
	}},
	{"suid write", func() int {
		syscall.Chmod("/t/minex", 04755)
		if f, err := os.OpenFile("/t/minex", os.O_WRONLY, 0); err == nil {
			f.Write([]byte("x"))
			f.Close()
		}
		var st syscall.Stat_t
		syscall.Stat("/t/minex", &st)
		return int(st.Mode & 07777)
	}},
	{"sticky", func() int { return no(syscall.Access("/t/sticky/a", 0)) + 1000*no(renameBack("/t/sticky/a")) }},
	{"link", func() int { err := os.Link("/t/theirs", "/t/open/l"); os.Remove("/t/open/l"); return no(err) }},
	{"kill", func() int { return no(syscall.Kill(1, 0)) }},
	{"setuid", func() int {
		return ids(syscall.SYS_SETRESUID, -1, -1, 1001) + 1000*ids(syscall.SYS_SETRESUID, -1, -1, 1000)
	}},
	{"setgid", func() int {
		return ids(syscall.SYS_SETRESGID, -1, -1, 1001) + 1000*ids(syscall.SYS_SETRESGID, -1, -1, 1000)
	}},
	{"setgroups", func() int { return ids(syscall.SYS_SETGROUPS, 0, 0) }},
	{"bind 80", func() int {
		s, _ := syscall.Socket(syscall.AF_INET, syscall.SOCK_STREAM, 0)
		defer syscall.Close(s)
		return no(syscall.Bind(s, &syscall.SockaddrInet4{Port: 80, Addr: [4]byte{127, 0, 0, 1}}))
	}},
	{"raw", func() int {
		s, err := syscall.Socket(syscall.AF_INET, syscall.SOCK_RAW, 1)
		syscall.Close(s)
		return no(err)
	}},
	{"packet", func() int {
		s, err := syscall.Socket(syscall.AF_PACKET, syscall.SOCK_RAW, 0)
		syscall.Close(s)
		return no(err)
	}},
	{"to device", func() int {
		s, _ := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, 0)
		defer syscall.Close(s)
		return no(syscall.BindToDevice(s, "lo")) + 1000*no(syscall.BindToDevice(s, ""))
	}},
	{"lo down", func() int {
		s, _ := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, 0)
		defer syscall.Close(s)
		b := [40]byte{'l', 'o'}
		b[16] = 1 | 8
		_, e := call(syscall.SYS_IOCTL, uintptr(s), 0x8914, uintptr(unsafe.Pointer(&b)))
		return e
	}},
	{"chroot", func() int { return no(syscall.Chroot("/")) }},
	{"mknod", func() int {
		err := syscall.Mknod("/t/open/n", syscall.S_IFCHR|0600, 0x103)
		os.Remove("/t/open/n")
		return no(err)
	}},
	{"hostname", func() int { return no(syscall.Sethostname([]byte("a"))) }},
	{"mount", func() int {
		err := syscall.Mount("x", "/t/open", "tmpfs", 0, "")
		if err == nil {
			syscall.Unmount("/t/open", 0)
		}
		return no(err)
	}},
	{"umount", func() int { return no(syscall.Unmount("/t/closed", 0)) }},
	{"settime", func() int { var tv syscall.Timeval; syscall.Gettimeofday(&tv); return no(syscall.Settimeofday(&tv)) }},
	{"nice", func() int { return no(syscall.Setpriority(0, 0, -5)) }},
	{"affinity of 1", func() int {
		m := uint64(3)
		_, e := call(syscall.SYS_SCHED_SETAFFINITY, 1, 8, uintptr(unsafe.Pointer(&m)))
		return e
	}},
	{"limit", func() int {
		l := syscall.Rlimit{Cur: 1, Max: 1 << 40}
		return no(syscall.Setrlimit(syscall.RLIMIT_CORE, &l))
	}},
	{"limits of 1", func() int {
		var l syscall.Rlimit
		_, e := call(syscall.SYS_PRLIMIT64, 1, 0, 0, uintptr(unsafe.Pointer(&l)))
		return e
	}},
	{"reboot", func() int { _, e := call(syscall.SYS_REBOOT, 1, 2, 3); return e }},
	{"syslog", func() int { _, e := call(syscall.SYS_SYSLOG, 5, 0, 0); return e }},
	{"fds of 1", func() int { _, err := os.Readlink("/proc/1/exe"); return no(err) }},
	{"sysctl", func() int { return no(os.WriteFile("/proc/sys/kernel/randomize_va_space", []byte("2\n"), 0)) }},
}

func readable(p string) error {
	f, err := os.Open(p)
	if err == nil {
		f.Close()
	}
	return err
}
func writable(p string) error {
	f, err := os.OpenFile(p, os.O_WRONLY, 0)
	if err == nil {
		f.Close()
	}
	return err
}
func renameBack(p string) error {
	err := os.Rename(p, p+"2")
	if err == nil {
		os.Rename(p+"2", p)
	}
	return err
}

func run(words ...string) {
	c := exec.Command(self, words...)
	c.Stdout, c.Stderr = os.Stdout, os.Stderr
	if err := c.Run(); err != nil {
		fmt.Println("  BROKEN:", err)
	}
}

func file(p string, mode os.FileMode, uid int) {
	os.WriteFile(p, []byte("x"), 0600)
	os.Chown(p, uid, uid)
	syscall.Chmod(p, uint32(mode))
}

func dir(p string, mode uint32) {
	os.Mkdir(p, 0755)
	syscall.Chmod(p, mode)
}

func initMain() {
	os.Mkdir("/proc", 0755)
	os.Mkdir("/r", 0755)
	syscall.Mount("proc", "/proc", "proc", 0, "")
	fmt.Println("== START")
	// (lo up: until then Linux has no routing tables at all, and takes any address)
	s, _ := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, 0)
	up := [40]byte{'l', 'o'}
	up[16] = 1 | 8
	call(syscall.SYS_IOCTL, uintptr(s), 0x8914, uintptr(unsafe.Pointer(&up)))
	syscall.Close(s)
	b, _ := os.ReadFile("/proc/self/exe")
	syscall.Mount("r", "/r", "tmpfs", 0, "mode=755")
	for _, d := range []string{"/r/proc", "/r/dev"} {
		os.Mkdir(d, 0755)
	}
	syscall.Mount("proc", "/r/proc", "proc", 0, "")
	os.Chdir("/r")
	syscall.Chroot("/r")
	syscall.Umask(0)
	for p, m := range map[string]uint32{"/me": 0755, "/suid": 04755, "/sgid": 02755, "/suid1000": 04755, "/noread": 0711} {
		os.WriteFile(p, b, 0755)
		switch p {
		case "/suid1000":
			os.Chown(p, 1000, 1000)
		case "/sgid":
			os.Chown(p, 0, 50)
		}
		syscall.Chmod(p, m)
	}
	syscall.Mknod("/dev/null", syscall.S_IFCHR|0666, 0x103)
	dir("/t", 0755)
	dir("/t/closed", 0700)
	dir("/t/open", 0777)
	dir("/t/sticky", 01777)
	file("/t/sticky/a", 0666, 0)
	file("/t/closed/x", 0644, 0)
	file("/t/secret", 0600, 0)
	file("/t/theirs", 0644, 2000)
	file("/t/mine", 0644, 1000)
	file("/t/minex", 0755, 1000)
	os.Chown("/t/minex", 1000, 0)
	for _, n := range strings.Split("show,versions,setuid,seteuid,gids,keep,fsuid,capset,bounding,ambient,ambient clear,securebits,nnp,suid,sgid,suid ambient,suid other,unreadable,euid exec,euid nnp,dumpable", ",") {
		fmt.Println(n)
		run(n)
	}
	run("acts", "none")
	for i := range 41 {
		run("acts", strconv.Itoa(i))
	}
	fmt.Println("== END")
	syscall.Sync()
	syscall.Reboot(syscall.LINUX_REBOOT_CMD_POWER_OFF)
}

func init() { runtime.LockOSThread() }

func main() {
	if os.Getpid() == 1 {
		initMain()
	}
	if os.Args[1] == "acts" {
		n, err := strconv.Atoi(os.Args[2])
		c := uint64(0)
		if err == nil {
			c = 1 << n
		}
		only(c)
		var o []string
		for _, a := range acts {
			o = append(o, fmt.Sprintf("%s=%d", a.name, a.f()))
		}
		fmt.Println("cap", os.Args[2], strings.Join(o, " "))
		return
	}
	steps[os.Args[1]]()
}
