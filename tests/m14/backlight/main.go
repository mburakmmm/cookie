// Command backlight shows and sets the light of a screen as programs do.
// scripts/m14backlight.py runs it on Cookie and on Linux, and compares.
package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const class = "/sys/class/backlight/"

func read(p string) string {
	b, err := os.ReadFile(p)
	var no syscall.Errno
	if errors.As(err, &no) {
		return fmt.Sprint("errno ", int(no))
	}
	return fmt.Sprintf("%q", b)
}

func main() {
	for _, m := range [][2]string{{"proc", "/proc"}, {"sysfs", "/sys"}, {"devtmpfs", "/dev"}} {
		os.MkdirAll(m[1], 0o755)
		syscall.Mount(m[0], m[1], m[0], 0, "")
	}
	nl, _ := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_DGRAM|syscall.SOCK_NONBLOCK, 15)
	syscall.Bind(nl, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK, Groups: 1})
	for _, m := range []string{"evdev", "wmi", "video"} {
		args := []byte{0}
		if m == "video" { // the keys are told of, not acted on: Cookie leaves that to the desktop
			args = []byte("brightness_switch_enabled=0\x00")
		}
		if f, err := os.Open("/mods/" + m + ".ko"); err == nil {
			if _, _, e := syscall.Syscall(313, f.Fd(), uintptr(unsafe.Pointer(&args[0])), 0); e != 0 {
				fmt.Println("module", m, e)
			}
		}
	}
	d := class + "acpi_video0/"
	for range 80 {
		if _, err := os.Stat(d); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	time.Sleep(700 * time.Millisecond)
	fmt.Println("== START")
	l, _ := filepath.Glob(class + "*")
	fmt.Println(l)
	files := []string{"actual_brightness", "bl_power", "brightness", "max_brightness", "scale", "type", "uevent"}
	show := func() {
		for _, f := range files {
			fmt.Println(f, read(d+f))
		}
	}
	show()
	for _, f := range files {
		if fi, err := os.Stat(d + f); err == nil && f != "uevent" { // (Linux can be asked to send one again)
			fmt.Println(f, fi.Mode())
		}
	}
	s, _ := os.Readlink(d + "subsystem")
	fmt.Println("subsystem", filepath.Base(s))
	// The keys.
	var keys *os.File
	l, _ = filepath.Glob("/dev/input/event*")
	for _, p := range l {
		f, err := os.OpenFile(p, os.O_RDWR|syscall.O_NONBLOCK, 0)
		if err != nil {
			continue
		}
		b := make([]byte, 64)
		n, _, _ := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), 2<<30|64<<16|'E'<<8|6, uintptr(unsafe.Pointer(&b[0])))
		if name := strings.TrimRight(string(b[:n]), "\x00"); name == "Video Bus" {
			keys = f
			id, bits := make([]byte, 8), make([]byte, 96)
			syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), 2<<30|8<<16|'E'<<8|2, uintptr(unsafe.Pointer(&id[0])))
			syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), 2<<30|96<<16|'E'<<8|0x21, uintptr(unsafe.Pointer(&bits[0])))
			fmt.Printf("%s %x %x\n", name, id, bits)
		}
	}
	events := func() {
		time.Sleep(500 * time.Millisecond)
		b := make([]byte, 24*64)
		if keys != nil {
			n, _ := syscall.Read(int(keys.Fd()), b)
			for ; n >= 24; n -= 24 {
				fmt.Printf("event %x\n", b[16:24])
				b = b[24:]
			}
		}
		for b = make([]byte, 8192); ; {
			n, err := syscall.Read(nl, b)
			if err != nil {
				break
			}
			if s := string(b[:n]); strings.HasPrefix(s, "change@") && strings.Contains(s, "backlight") {
				for _, v := range strings.Split(s, "\x00")[1:] {
					if v != "" && !strings.HasPrefix(v, "SEQNUM") && !strings.HasPrefix(v, "DEVPATH") {
						fmt.Println("  ", v)
					}
				}
			}
		}
	}
	events()
	for _, w := range [][2]string{{"brightness", "2"}, {"brightness", "3\n"}, {"brightness", "4"}, {"brightness", "9"}, {"brightness", "0"}, {"brightness", "10"}, {"brightness", "-1"},
		{"brightness", "x"}, {"brightness", ""}, {"brightness", "0x7"}, {"bl_power", "4"}, {"bl_power", "0"}, {"max_brightness", "3"}} {
		f, err := os.OpenFile(d+w[0], os.O_WRONLY, 0)
		n := -1
		if err == nil {
			n, err = syscall.Write(int(f.Fd()), []byte(w[1]))
			f.Close()
		}
		var no syscall.Errno
		errors.As(err, &no)
		fmt.Printf("write %s %q: %d errno %d\n", w[0], w[1], n, int(no))
		events()
		show()
	}
	fmt.Println("== END")
	syscall.Sync()
	syscall.Reboot(0x4321fedc)
}
