// Command power shows the PC's power button as programs see it, and then
// switches the machine off or restarts it. scripts/m14power.py runs it on
// Cookie and on Linux, presses the button, and compares.
package main

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

func get(fd int, nr, size uintptr) string {
	b := make([]byte, size)
	n, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), 2<<30|size<<16|'E'<<8|nr, uintptr(unsafe.Pointer(&b[0])))
	if e != 0 {
		return e.Error()
	}
	return fmt.Sprintf("%d %q", n, strings.TrimRight(string(b), "\x00"))
}

func main() {
	for _, m := range [][2]string{{"proc", "/proc"}, {"sysfs", "/sys"}, {"devtmpfs", "/dev"}} {
		os.MkdirAll(m[1], 0o755)
		syscall.Mount(m[0], m[1], m[0], 0, "")
	}
	for _, m := range []string{"evdev", "button"} {
		if f, err := os.Open("/mods/" + m + ".ko"); err == nil {
			if _, _, e := syscall.Syscall(313, f.Fd(), uintptr(unsafe.Pointer(&[]byte{0}[0])), 0); e != 0 {
				fmt.Println("module", m, e)
			}
		}
	}
	fmt.Println("== START")
	fd := -1
	for i := 0; i < 50 && fd < 0; i++ {
		l, _ := filepath.Glob("/dev/input/event*")
		for _, p := range l {
			if d, err := syscall.Open(p, syscall.O_RDONLY|syscall.O_NONBLOCK, 0); err == nil && get(d, 6, 64) == `13 "Power Button"` {
				fd = d
			} else if err == nil {
				syscall.Close(d)
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	fmt.Println("found", fd >= 0)
	fmt.Println("id", get(fd, 2, 8))
	fmt.Println("name", get(fd, 6, 64))
	fmt.Println("phys", get(fd, 7, 64))
	fmt.Println("uniq", get(fd, 8, 64))
	fmt.Println("props", get(fd, 9, 8))
	for _, t := range []uintptr{0, 1, 2, 4, 17, 20} {
		fmt.Println("bits", t, get(fd, 0x20+t, 96))
	}
	b := make([]byte, 24*64)
	for range 3 {
		fmt.Println("PRESS")
		line := ""
		for t := time.Now(); time.Since(t) < 1500*time.Millisecond; time.Sleep(5 * time.Millisecond) {
			n, _ := syscall.Read(fd, b)
			for o := 0; o < n; o += 24 {
				line += fmt.Sprintf(" %d/%d/%d", binary.LittleEndian.Uint16(b[o+16:]), binary.LittleEndian.Uint16(b[o+18:]), int32(binary.LittleEndian.Uint32(b[o+20:])))
			}
		}
		fmt.Println("events" + line)
	}
	fmt.Println("== END")
	how := syscall.LINUX_REBOOT_CMD_POWER_OFF
	if c, _ := os.ReadFile("/proc/cmdline"); strings.Contains(string(c), "how=reboot") {
		how = syscall.LINUX_REBOOT_CMD_RESTART
	}
	fmt.Println(syscall.Reboot(how))
}
