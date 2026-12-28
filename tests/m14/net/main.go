// Command net shows what a network card looks like to programs while its
// cable, and the card itself, come and go: /sys, the ioctls, netlink, and
// connections with much data in both directions. scripts/m14net.py runs it
// on Cookie and on Linux and compares. The kernel's command line has
// "net=pull" if the card can be pulled out.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

const dir = "/sys/class/net/eth0"

func ifreq(cmd uintptr, arg []byte) ([]byte, error) {
	fd, _ := syscall.Socket(syscall.AF_INET, syscall.SOCK_DGRAM, 0)
	defer syscall.Close(fd)
	r := make([]byte, 40)
	copy(r, "eth0")
	copy(r[16:], arg)
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), cmd, uintptr(unsafe.Pointer(&r[0]))); e != 0 {
		return nil, e
	}
	return r[16:], nil
}

func up() {
	_, e1 := ifreq(0x8916, []byte{2, 0, 0, 0, 10, 0, 2, 15})
	_, e2 := ifreq(0x891c, []byte{2, 0, 0, 0, 255, 255, 255, 0})
	_, e3 := ifreq(0x8914, []byte{syscall.IFF_UP | syscall.IFF_BROADCAST, syscall.IFF_MULTICAST >> 8})
	fmt.Println("up", e1, e2, e3)
}

func read(f string) string {
	b, err := os.ReadFile(dir + "/" + f)
	if err != nil {
		return err.(*os.PathError).Err.Error()
	}
	return strings.TrimSpace(string(b))
}

// link is what netlink says: flags and the state of operation.
func link() string {
	b, err := syscall.NetlinkRIB(syscall.RTM_GETLINK, syscall.AF_UNSPEC)
	if err != nil {
		return err.Error()
	}
	ms, _ := syscall.ParseNetlinkMessage(b)
	for _, m := range ms {
		if m.Header.Type != syscall.RTM_NEWLINK {
			continue
		}
		at, _ := syscall.ParseNetlinkRouteAttr(&m)
		name, oper, mtu, mac := "", byte(255), uint32(0), ""
		for _, a := range at {
			switch a.Attr.Type {
			case syscall.IFLA_IFNAME:
				name = string(bytes.TrimRight(a.Value, "\x00"))
			case 16:
				oper = a.Value[0]
			case syscall.IFLA_MTU:
				mtu = binary.LittleEndian.Uint32(a.Value)
			case syscall.IFLA_ADDRESS:
				mac = fmt.Sprintf("%x", a.Value)
			}
		}
		if name == "eth0" {
			return fmt.Sprintf("flags %#x state %d mtu %d %s", binary.LittleEndian.Uint32(m.Data[8:]), oper, mtu, mac)
		}
	}
	return "no eth0"
}

func state(when string) {
	f, err := ifreq(0x8913, nil)
	flags := "-"
	if err == nil {
		flags = fmt.Sprintf("%#x", binary.LittleEndian.Uint16(f))
	}
	fmt.Println("==", when)
	fmt.Println("ioctl", flags, err, "netlink", link())
	for _, n := range []string{"address", "addr_len", "carrier", "duplex", "flags", "mtu", "operstate", "speed", "type"} {
		fmt.Print(n, " ", read(n), "; ")
	}
	fmt.Println()
}

func wait(what string, f func() bool) {
	for t := time.Now(); !f(); time.Sleep(20 * time.Millisecond) {
		if time.Since(t) > 20*time.Second {
			fmt.Println("waited in vain:", what)
			return
		}
	}
}

func dial() net.Conn {
	c, err := net.DialTimeout("tcp", "10.0.2.100:80", 10*time.Second)
	if err != nil {
		fmt.Println("dial", err)
		return nil
	}
	return c
}

// echo sends n bytes on each of several connections and gets them back.
func echo(conns, n int) {
	var w sync.WaitGroup
	res := make([]string, conns)
	t := time.Now()
	for i := range res {
		w.Go(func() {
			c := dial()
			if c == nil {
				return
			}
			defer c.Close()
			c.SetDeadline(time.Now().Add(60 * time.Second))
			go func() {
				b := make([]byte, 50000)
				for at := 0; at < n; at += len(b) {
					for k := range b {
						b[k] = byte((at + k) * (i + 3) >> 3)
					}
					if _, err := c.Write(b[:min(len(b), n-at)]); err != nil {
						return
					}
				}
			}()
			h, want := sha256.New(), sha256.New()
			got, err := io.CopyN(h, c, int64(n))
			all := make([]byte, n)
			for k := range all {
				all[k] = byte(k * (i + 3) >> 3)
			}
			want.Write(all)
			res[i] = fmt.Sprint(got, " ", err, " ", bytes.Equal(h.Sum(nil), want.Sum(nil)))
		})
	}
	w.Wait()
	fmt.Println("echo", res)
	fmt.Printf("SPEED %.1f MB/s each way\n", float64(conns*n)/1e6/time.Since(t).Seconds())
}

func small(c net.Conn, what string) {
	if c == nil {
		return
	}
	c.SetDeadline(time.Now().Add(30 * time.Second))
	b := make([]byte, 16)
	_, err := c.Write([]byte("still here?\n"))
	n, err2 := c.Read(b)
	fmt.Printf("%s %v %q %v\n", what, err, b[:n], err2)
}

func main() {
	for _, d := range []string{"dev", "proc", "sys"} {
		os.Mkdir("/"+d, 0755)
	}
	syscall.Mount("dev", "/dev", "devtmpfs", 0, "")
	syscall.Mount("proc", "/proc", "proc", 0, "")
	syscall.Mount("sys", "/sys", "sysfs", 0, "")
	order, _ := os.ReadFile("/mods/order") // the reference kernel
	for _, n := range strings.Fields(string(order)) {
		m, _ := os.ReadFile("/mods/" + n)
		if _, _, e := syscall.Syscall(syscall.SYS_INIT_MODULE, uintptr(unsafe.Pointer(&m[0])), uintptr(len(m)), uintptr(unsafe.Pointer(&[]byte{0}[0]))); e != 0 {
			fmt.Println(n, e)
		}
	}
	there := func() bool { _, err := os.Stat(dir); return err == nil }
	wait("eth0", there)
	cmd, _ := os.ReadFile("/proc/cmdline")
	running := func() bool {
		return read("operstate") == "up" || read("operstate") == "unknown" && read("carrier") == "1"
	}

	fmt.Println("\n== START")
	state("down")
	_, err := os.Readlink(dir)
	s, _ := os.Readlink(dir + "/subsystem")
	_, err2 := os.Stat(dir + "/subsystem/lo")
	fmt.Println("links", err, s[strings.LastIndex(s, "/")+1:], err2)
	up()
	wait("the cable", running)
	state("up")
	echo(4, 4<<20)
	c := dial()
	small(c, "before")
	if !strings.Contains(string(cmd), "net=nocable") {
		fmt.Println("CABLE OUT")
		wait("no cable", func() bool { return !running() })
		state("no cable")
		go func() { time.Sleep(time.Second); fmt.Println("CABLE IN") }()
		small(c, "written without a cable") // (sent again until it is there)
		wait("the cable again", running)
		state("cable again")
		echo(2, 1<<20)
	}
	if strings.Contains(string(cmd), "net=pull") {
		fmt.Println("PULL")
		wait("no card", func() bool { return !there() })
		state("no card")
		_, err := net.DialTimeout("tcp", "10.0.2.100:80", 5*time.Second)
		fmt.Println("dial without a card", err != nil)
		fmt.Println("PUT")
		wait("the card again", there)
		state("card again")
		up()
		wait("the cable of the card", running)
		echo(2, 1<<20)
		small(c, "the old connection")
	}
	fmt.Println("== END")
	syscall.Reboot(0x4321fedc)
}
