// M14: what programs see of the machine's devices, on Cookie and on Linux
// (scripts/m14dev.py): /sys for USB devices and disks, and the uevents of a
// memory stick, keyboard and mouse that are unplugged and plugged in again.
// Only what Cookie has is compared: Linux tells of more devices and files.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

func read(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return "error " + err.Error()
	}
	return fmt.Sprintf("%q", b)
}

var usbFiles = strings.Fields(`idVendor idProduct bcdDevice bDeviceClass bDeviceSubClass bDeviceProtocol bMaxPacketSize0 bNumConfigurations
	version speed busnum devpath manufacturer product serial bInterfaceNumber bInterfaceClass bInterfaceSubClass bInterfaceProtocol bAlternateSetting bNumEndpoints`)

func show(dir string, files []string) {
	l, _ := filepath.Glob(dir + "/*")
	slices.Sort(l)
	for _, d := range l {
		n := filepath.Base(d)
		if strings.HasPrefix(n, "usb") || strings.HasSuffix(n, "-0:1.0") || strings.HasPrefix(n, "vd") || strings.HasPrefix(n, "host") || strings.HasPrefix(n, "target") || strings.HasPrefix(n, "loop") || strings.HasPrefix(n, "ram") {
			continue
		}
		p, err := filepath.EvalSymlinks(d)
		fmt.Println(d, p, err)
		for _, l := range []string{"subsystem", "driver", "device"} {
			if t, err := os.Readlink(d + "/" + l); err == nil {
				fmt.Println(" ", l, "->", t)
			}
		}
		for _, f := range files {
			if _, err := os.Stat(d + "/" + f); err == nil {
				fmt.Println(" ", f, read(d+"/"+f))
			}
		}
	}
}

func state() {
	show("/sys/bus/usb/devices", usbFiles)
	show("/sys/bus/scsi/devices", []string{"vendor", "model", "rev", "type"})
	block := []string{"dev", "size", "ro", "removable", "partition", "start"}
	show("/sys/block", block)
	show("/sys/class/block", block)
	l, _ := filepath.Glob("/sys/dev/block/8:*")
	fmt.Println(l)
}

// events prints those that come until none has come for a while.
func events(fd int) {
	var l []string
	last, seq := time.Now(), ""
	b := make([]byte, 8192)
	for time.Since(last) < 4*time.Second {
		n, from, err := syscall.Recvfrom(fd, b, syscall.MSG_DONTWAIT)
		if err != nil {
			time.Sleep(20 * time.Millisecond)
			continue
		}
		last = time.Now()
		if a, ok := from.(*syscall.SockaddrNetlink); !ok || a.Pid != 0 || a.Groups != 1 {
			fmt.Println("from", from)
		}
		v := strings.Split(strings.TrimSuffix(string(b[:n]), "\x00"), "\x00")
		m := map[string]string{}
		for _, s := range v[1:] {
			k, x, _ := strings.Cut(s, "=")
			m[k] = x
		}
		if v[0] != m["ACTION"]+"@"+m["DEVPATH"] || m["SEQNUM"] == seq {
			fmt.Println("odd", v)
		}
		seq = m["SEQNUM"]
		if a := m["ACTION"]; a != "add" && a != "remove" {
			continue
		}
		s := v[0] + " " + m["SUBSYSTEM"]
		switch {
		case m["SUBSYSTEM"] == "block":
			s += " " + m["MAJOR"] + ":" + m["MINOR"] + " " + m["DEVNAME"] + " " + m["DEVTYPE"] + " " + m["PARTN"] + fmt.Sprint(" ", m["DISKSEQ"] != "")
		case m["SUBSYSTEM"] == "usb":
			s += " " + m["DEVTYPE"] + " " + m["PRODUCT"] + " " + m["TYPE"] + " " + m["INTERFACE"] + " " + m["MODALIAS"] + " " + m["BUSNUM"] // (the numbers of the devices depend on who is first)
		case m["SUBSYSTEM"] == "scsi" && m["DEVTYPE"] == "scsi_device":
			s += " " + m["MODALIAS"]
		default:
			continue
		}
		l = append(l, s)
	}
	slices.Sort(l) // (devices of different ports come in any order)
	fmt.Println(strings.Join(l, "\n"))
}

func try(what string, err error) { fmt.Println(what, err) }

func main() {
	os.MkdirAll("/sys", 0o755)
	syscall.Mount("proc", "/proc", "proc", 0, "")
	try("sysfs", syscall.Mount("sysfs", "/sys", "sysfs", 0, ""))
	if o, _ := os.ReadFile("/mods/order"); len(o) > 0 { // Linux
		for _, m := range strings.Fields(string(o)) {
			b, err := os.ReadFile("/mods/" + m)
			if err == nil {
				_, _, e := syscall.Syscall(syscall.SYS_INIT_MODULE, uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)), uintptr(unsafe.Pointer(&[]byte("\x00")[0])))
				if e != 0 {
					err = e
				}
			}
			if err != nil {
				fmt.Println("[usb] module", m, err)
			}
		}
	}
	for i := 0; i < 100; i++ {
		if _, err := os.Stat("/sys/block/sda/sda2"); err == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	time.Sleep(time.Second)
	fmt.Println("== START")
	fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_DGRAM|syscall.SOCK_CLOEXEC, 15)
	try("socket", err)
	try("bind", syscall.Bind(fd, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK, Groups: 1}))
	state()
	fmt.Println("UNPLUG")
	events(fd)
	state()
	fmt.Println("PLUG")
	events(fd)
	state()
	fmt.Println("== END")
	syscall.Sync()
	syscall.Reboot(syscall.LINUX_REBOOT_CMD_POWER_OFF)
	select {}
}
