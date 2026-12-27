// Command bridges is the init of a machine whose disk and network card are
// behind PCI bridges: it reads and writes the one, asks the other's network
// for an answer, and prints where /sys shows it. For scripts/test-m14.sh.
package main

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io"
	"net"
	"os"
	"syscall"
	"time"
	"unsafe"
)

func main() {
	for _, d := range []string{"dev", "proc", "sys"} {
		os.Mkdir("/"+d, 0755)
	}
	syscall.Mount("dev", "/dev", "devtmpfs", 0, "")
	syscall.Mount("sys", "/sys", "sysfs", 0, "")
	l, err := os.Readlink("/sys/class/net/eth0")
	fmt.Println("BRIDGES eth0", l, err)
	a, err := os.ReadFile("/sys/class/net/eth0/address")
	fmt.Println("BRIDGES address", string(bytes.TrimSpace(a)), err)
	s, err := os.Readlink("/sys/class/net/eth0/subsystem")
	_, err2 := os.Stat("/sys/class/net/eth0/subsystem/lo")
	fmt.Println("BRIDGES subsystem", s, err, err2)
	_, err = os.Stat("/sys/class/net/eth0/device/vendor")
	fmt.Println("BRIDGES device", err)

	want := make([]byte, 8<<20)
	for i := range want {
		want[i] = byte(i * i >> 7)
	}
	f, err := os.Create("/data")
	if err == nil {
		_, err = f.Write(want)
		err = firstErr(err, f.Sync(), f.Close())
	}
	got := make([]byte, 64<<20) // (the device, not what the file system has in memory)
	d, err2 := os.Open("/dev/vda")
	if err2 == nil {
		_, err2 = io.ReadFull(d, got)
	}
	found := 0 // the file's blocks, wherever they are on the disk
	at := map[[32]byte]bool{}
	for i := 0; i < len(got); i += 1024 {
		at[sha256.Sum256(got[i:i+1024])] = true
	}
	for i := 0; i < len(want); i += 1024 {
		if at[sha256.Sum256(want[i:i+1024])] {
			found++
		}
	}
	fmt.Println("BRIDGES disk", err, found == len(want)/1024, err2)

	up()
	c, err := net.DialTimeout("tcp", "10.0.2.100:80", 10*time.Second)
	n := 0
	if err == nil {
		c.Write([]byte("hello\n"))
		c.SetReadDeadline(time.Now().Add(10 * time.Second))
		n, err = c.Read(make([]byte, 16))
	}
	fmt.Println("BRIDGES network", n, err)
	syscall.Sync()
	syscall.Reboot(0x4321fedc)
}

// up gives eth0 its address and starts it (SIOCSIFADDR, NETMASK, FLAGS).
func up() {
	fd, _ := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, 0)
	for _, c := range []struct {
		cmd uintptr
		arg []byte
	}{{0x8916, []byte{2, 0, 0, 0, 10, 0, 2, 15}}, {0x891c, []byte{2, 0, 0, 0, 255, 255, 255, 0}}, {0x8914, []byte{syscall.IFF_UP, 0}}} {
		r := make([]byte, 40)
		copy(r, "eth0")
		copy(r[16:], c.arg)
		if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), c.cmd, uintptr(unsafe.Pointer(&r[0]))); e != 0 {
			fmt.Printf("BRIDGES ioctl %#x: %v\n", c.cmd, e)
		}
	}
	syscall.Close(fd)
}

func firstErr(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}
