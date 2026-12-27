// Command usb shows what USB devices look like to programs: a keyboard, a
// mouse and a tablet (their description, events, lights), a memory stick
// (nodes, sizes, partitions, reads and writes), and all of them unplugged
// and plugged in again. scripts/m14usb.py runs it on Cookie and on Linux
// and compares.
package main

import (
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

var le = binary.LittleEndian

func ioctl(fd int, cmd uintptr, b []byte) (int, error) {
	n, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), cmd, uintptr(unsafe.Pointer(&b[0])))
	if e != 0 {
		return 0, e
	}
	return int(n), nil
}

func get(fd int, nr, size uintptr) string {
	b := make([]byte, size)
	n, err := ioctl(fd, 2<<30|size<<16|'E'<<8|nr, b)
	return fmt.Sprintf("%v %d %x", err, n, strings.TrimRight(string(b), "\x00"))
}

type dev struct {
	fd         int
	name, path string
}

func inputs() (out []dev) {
	l, _ := filepath.Glob("/dev/input/event*")
	for _, p := range l {
		fd, err := syscall.Open(p, syscall.O_RDWR|syscall.O_NONBLOCK, 0)
		if err != nil {
			continue
		}
		b := make([]byte, 64)
		ioctl(fd, 2<<30|64<<16|'E'<<8|6, b)
		name := strings.TrimRight(string(b), "\x00")
		if !strings.Contains(name, "USB") {
			syscall.Close(fd)
			continue
		}
		syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), 0x40044590, 1) // (Linux's console leaves the lights alone)
		out = append(out, dev{fd, name, p})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return
}

// events prints what comes from the devices until nothing has for quiet.
func events(l []dev, quiet time.Duration) {
	b := make([]byte, 24*64)
	lines := make([]string, len(l))
	reps := 0
	for last := time.Now(); time.Since(last) < quiet; {
		any := false
		for i, d := range l {
			n, err := syscall.Read(d.fd, b)
			if err != nil {
				continue
			}
			any = true
			for o := 0; o < n; o += 24 {
				t, c, v := le.Uint16(b[o+16:]), le.Uint16(b[o+18:]), int32(le.Uint32(b[o+20:]))
				if t == 1 && v == 2 || t == 0 && v == 1 { // timing decides how many
					reps++
					continue
				}
				lines[i] += fmt.Sprintf(" %d/%d/%d", t, c, v)
				if t == 0 {
					fmt.Println(strings.Fields(d.name)[3] + lines[i])
					lines[i] = ""
				}
			}
		}
		if any {
			last = time.Now()
		} else {
			time.Sleep(2 * time.Millisecond)
		}
	}
	fmt.Println("repeats", reps > 5)
}

func nodes() string {
	l, _ := filepath.Glob("/dev/sd*")
	var s []string
	for _, p := range l {
		var st syscall.Stat_t
		syscall.Stat(p, &st)
		s = append(s, fmt.Sprintf("%s:%o:%d:%d", p, st.Mode, st.Rdev>>8, st.Rdev&255))
	}
	return strings.Join(s, " ")
}

func wait(what string, f func() bool) {
	for t := time.Now(); !f(); time.Sleep(20 * time.Millisecond) {
		if time.Since(t) > 15*time.Second {
			fmt.Println("waited in vain:", what)
			return
		}
	}
	time.Sleep(200 * time.Millisecond)
}

func stick() {
	fmt.Println("== stick", nodes())
	for _, p := range []string{"/dev/sda", "/dev/sda1", "/dev/sda2"} {
		fd, err := syscall.Open(p, syscall.O_RDWR, 0)
		b := make([]byte, 8)
		_, e := ioctl(fd, 0x80081272, b)
		size := le.Uint64(b)
		clear(b)
		_, e2 := ioctl(fd, 0x1268, b)
		sector := le.Uint32(b)
		clear(b)
		_, e3 := ioctl(fd, 0x125e, b)
		fmt.Println(p, err, "size", size, e, "sector", sector, e2, "read-only", le.Uint32(b), e3)
		h, n := sha256.New(), 0
		buf := make([]byte, 300<<10)
		for {
			m, err := syscall.Read(fd, buf)
			if m <= 0 {
				fmt.Println("read", n, err)
				break
			}
			n += m
			h.Write(buf[:m])
		}
		fmt.Printf("sha256 %x\n", h.Sum(nil))
		syscall.Close(fd)
	}
	fd, _ := syscall.Open("/dev/sda2", syscall.O_RDWR, 0)
	data := make([]byte, 1<<20+1234)
	for i := range data {
		data[i] = byte(i * 7 >> 3)
	}
	n, err := syscall.Pwrite(fd, data, 777)
	fmt.Println("write", n, err, "sync", syscall.Fsync(fd))
	back := make([]byte, len(data))
	n, err = syscall.Pread(fd, back, 777)
	fmt.Println("read back", n, err, string(back) == string(data))
	n, err = syscall.Pwrite(fd, data, 2<<20-512)
	fmt.Println("write over the end", n, err)
	syscall.Close(fd)
}

func main() {
	for _, d := range []string{"dev", "proc"} {
		os.Mkdir("/"+d, 0755)
	}
	syscall.Mount("dev", "/dev", "devtmpfs", 0, "")
	syscall.Mount("proc", "/proc", "proc", 0, "")
	order, _ := os.ReadFile("/mods/order") // the reference kernel
	for _, n := range strings.Fields(string(order)) {
		m, _ := os.ReadFile("/mods/" + n)
		if _, _, e := syscall.Syscall(syscall.SYS_INIT_MODULE, uintptr(unsafe.Pointer(&m[0])), uintptr(len(m)), uintptr(unsafe.Pointer(&[]byte{0}[0]))); e != 0 {
			fmt.Println(n, e)
		}
	}
	ready := func() bool { l := inputs(); closeAll(l); return len(l) == 3 && strings.Contains(nodes(), "sda2") }
	wait("devices", ready)
	fmt.Println("\n== START")
	l := inputs()
	for _, d := range l {
		fmt.Println("--", d.name)
		fmt.Println("id", get(d.fd, 2, 8), "phys", strings.Contains(get(d.fd, 7, 64), "2f696e70757430"), "uniq", get(d.fd, 8, 64), "prop", get(d.fd, 9, 8), "types", get(d.fd, 0x20, 8))
		for _, t := range []uintptr{1, 2, 3, 4, 5, 0x11, 0x14} {
			fmt.Printf("codes %#x %s\n", t, get(d.fd, 0x20+t, 96))
		}
		fmt.Println("repeat", get(d.fd, 3, 8), "x", get(d.fd, 0x40, 24), "y", get(d.fd, 0x41, 24))
	}
	fmt.Println("KEYS")
	events(l, 3*time.Second)
	for _, d := range l {
		if get(d.fd, 0x31, 8) == "<nil> 8 " {
			continue
		}
		for _, c := range [][2]uint16{{0, 1}, {1, 1}, {2, 1}, {1, 0}, {0, 0}, {2, 0}} {
			b := make([]byte, 24)
			b[16], b[18], b[20] = 0x11, byte(c[0]), byte(c[1])
			_, err := syscall.Write(d.fd, b)
			time.Sleep(200 * time.Millisecond)
			fmt.Println("light", c, err, get(d.fd, 0x19, 8))
		}
	}
	stick()

	st, _ := syscall.Open("/dev/sda1", syscall.O_RDONLY, 0)
	fmt.Println("UNPLUG")
	wait("unplugged", func() bool {
		m, _ := filepath.Glob("/dev/sd*")
		i := inputs()
		closeAll(i)
		return len(m) == 0 && len(i) == 0
	})
	for _, d := range l {
		_, err := syscall.Read(d.fd, make([]byte, 24))
		_, err2 := syscall.Write(d.fd, make([]byte, 24))
		_, err3 := ioctl(d.fd, 0x80044501, make([]byte, 4))
		_, err4 := os.Stat(d.path)
		fmt.Println("gone:", d.name, err, err2, err3, os.IsNotExist(err4))
	}
	_, err := syscall.Pread(st, make([]byte, 512), 0)
	fmt.Println("the open disk", err != nil, nodes())
	closeAll(l)
	syscall.Close(st)
	fmt.Println("PLUG")
	wait("devices again", ready)
	l2 := inputs()
	for i := range l2 {
		fmt.Println("again:", l2[i].name, i < len(l))
	}
	fmt.Println("AGAIN")
	events(l2, 1500*time.Millisecond)
	stick()
	fmt.Println("== END")
	syscall.Sync()
	syscall.Reboot(0x4321fedc)
}

func closeAll(l []dev) {
	for _, d := range l {
		syscall.Close(d.fd)
	}
}
