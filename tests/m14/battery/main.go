// Command battery shows /sys/class/power_supply and the lid as programs see
// them, and again after each change that it asks the host for.
// scripts/m14battery.py runs it on Cookie and on Linux, and compares.
package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const class = "/sys/class/power_supply/"

func get(fd int, nr, size uintptr) string {
	b := make([]byte, size)
	n, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), 2<<30|size<<16|'E'<<8|nr, uintptr(unsafe.Pointer(&b[0])))
	if e != 0 {
		return e.Error()
	}
	return fmt.Sprintf("%d %q", n, strings.TrimRight(string(b), "\x00"))
}

// What Linux has besides, and Cookie not: "alarm" writes to the firmware,
// "extensions" and the like belong to its driver model.
var linuxOnly = []string{"alarm", "power", "hwmon", "device", "extensions", "wakeup"}

func show(name string) {
	es, err := os.ReadDir(class + name)
	if err != nil {
		fmt.Println(name, err)
		return
	}
	for _, e := range es {
		if slices.ContainsFunc(linuxOnly, func(s string) bool { return strings.HasPrefix(e.Name(), s) }) {
			continue
		}
		p := class + name + "/" + e.Name()
		if e.Type()&os.ModeSymlink != 0 {
			l, _ := os.Readlink(p)
			fmt.Println(name, e.Name(), "->", filepath.Base(l))
			continue
		}
		b, err := os.ReadFile(p)
		var no syscall.Errno
		if errors.As(err, &no) {
			fmt.Println(name, e.Name(), "errno", int(no))
			continue
		}
		fmt.Printf("%s %s %q\n", name, e.Name(), b)
	}
}

func main() {
	for _, m := range [][2]string{{"proc", "/proc"}, {"sysfs", "/sys"}, {"devtmpfs", "/dev"}} {
		os.MkdirAll(m[1], 0o755)
		syscall.Mount(m[0], m[1], m[0], 0, "")
	}
	nl, _ := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_DGRAM|syscall.SOCK_NONBLOCK, 15)
	syscall.Bind(nl, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK, Groups: 1})
	for _, m := range []string{"evdev", "button", "ac", "battery"} {
		if f, err := os.Open("/mods/" + m + ".ko"); err == nil {
			if _, _, e := syscall.Syscall(313, f.Fd(), uintptr(unsafe.Pointer(&[]byte{0}[0])), 0); e != 0 {
				fmt.Println("module", m, e)
			}
		}
	}
	for range 50 {
		if l, _ := filepath.Glob(class + "BAT*"); len(l) == 2 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	time.Sleep(500 * time.Millisecond)
	fmt.Println("== START")
	es, _ := os.ReadDir(class)
	for _, e := range es {
		show(e.Name())
	}
	l, _ := filepath.Glob("/dev/input/event*")
	for _, p := range l {
		if fd, err := syscall.Open(p, syscall.O_RDONLY|syscall.O_NONBLOCK, 0); err == nil {
			if get(fd, 6, 64) == `11 "Lid Switch"` {
				fmt.Println("lid", get(fd, 7, 64), get(fd, 2, 8), "bits", get(fd, 0x20, 8), get(fd, 0x25, 8), "closed", get(fd, 0x1b, 8))
			}
			syscall.Close(fd)
		}
	}
	// state | charger 4 | lid 8 | there 0x10 | eighths of the charge << 5
	for _, c := range []struct {
		what string
		v    byte
	}{{"charging", 0x56}, {"full", 0xf4}, {"held", 0xb4}, {"without charger", 0x31}, {"nearly empty", 0x11}, {"taken out", 0x04}, {"back", 0xf2}} {
		b := make([]byte, 4096)
		for {
			if n, _, err := syscall.Recvfrom(nl, b, 0); n <= 0 || err != nil {
				break
			}
		}
		fmt.Printf("HOST %d\n", c.v)
		time.Sleep(6500 * time.Millisecond) // (Cookie asks every 5 s; Linux when the file is read)
		fmt.Println("--", c.what)
		show("ACAD")
		if c.v&0x10 != 0 {
			show("BAT1")
		} else if _, err := os.Stat("/mods"); err != nil { // nobody told Linux, and it does not ask
			_, err := os.Stat(class + "BAT1")
			fmt.Println("OWN BAT1 is away:", os.IsNotExist(err))
		}
	}
	fmt.Println("== END")
	os.Stdout.Sync()
	syscall.Reboot(syscall.LINUX_REBOOT_CMD_POWER_OFF)
}
