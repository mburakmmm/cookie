// Command bluetooth is a Bluetooth controller (/dev/vhci) and the program
// that has it (the HCI user channel), and an input device (/dev/uhid) and the
// one who types on it. scripts/m14bluetooth.py runs it on Cookie and on
// Linux, and compares.
package main

import (
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

func no(err error) int {
	if e, ok := err.(syscall.Errno); ok {
		return int(e)
	}
	return 0
}

func open(p string) int {
	fd, err := syscall.Open(p, syscall.O_RDWR|syscall.O_NONBLOCK, 0)
	if err != nil {
		fmt.Println("open", p, no(err))
	}
	return fd
}

// get reads what comes soon.
func get(fd int) string {
	b := make([]byte, 5000)
	for range 100 {
		n, err := syscall.Read(fd, b)
		if err == nil {
			return fmt.Sprintf("%d %s", n, strings.TrimRight(hex.EncodeToString(b[:n]), "0"))
		}
		if err != syscall.EAGAIN {
			return fmt.Sprint("errno ", no(err))
		}
		time.Sleep(5 * time.Millisecond)
	}
	return "nothing"
}

func put(fd int, b []byte) string {
	n, err := syscall.Write(fd, b)
	return fmt.Sprintf("%d errno %d", n, no(err))
}

func hci(dev, channel uint16) (int, string) {
	s, err := syscall.Socket(31, syscall.SOCK_RAW|syscall.SOCK_NONBLOCK, 1)
	if err != nil {
		return -1, fmt.Sprint("socket errno ", no(err))
	}
	a := []uint16{31, dev, channel}
	_, _, e := syscall.Syscall(syscall.SYS_BIND, uintptr(s), uintptr(unsafe.Pointer(&a[0])), 6)
	return s, fmt.Sprint("bind errno ", int(e))
}

func poll(fd int) int {
	time.Sleep(50 * time.Millisecond) // (Linux hands packets on in a while)
	type pfd struct {
		fd         int32
		ev, revent int16
	}
	p := pfd{int32(fd), 1 | 4, 0}
	ts := [2]int64{}
	syscall.Syscall6(syscall.SYS_PPOLL, uintptr(unsafe.Pointer(&p)), 1, uintptr(unsafe.Pointer(&ts)), 0, 0, 0)
	return int(p.revent)
}

func main() {
	for _, m := range [][2]string{{"proc", "/proc"}, {"sysfs", "/sys"}, {"devtmpfs", "/dev"}} {
		os.MkdirAll(m[1], 0o755)
		syscall.Mount(m[0], m[1], m[0], 0, "")
	}
	finit := uintptr(313)
	for _, m := range []string{"evdev", "libaes", "crc16", "ecc", "ecdh_generic", "rfkill", "bluetooth", "hci_vhci", "hid", "uhid", "hid-generic"} {
		if f, err := os.Open("/mods/" + m + ".ko"); err == nil {
			if _, _, e := syscall.Syscall(finit, f.Fd(), uintptr(unsafe.Pointer(&[]byte{0}[0])), 0); e != 0 {
				fmt.Println("module", m, e)
			}
		}
	}
	time.Sleep(500 * time.Millisecond)
	fmt.Println("== START")
	class := func() (l []string) {
		l, _ = filepath.Glob("/sys/class/bluetooth/*")
		for i := range l {
			l[i] = filepath.Base(l[i])
		}
		return
	}
	fmt.Println(class())
	_, s := hci(0, 1)
	fmt.Println("without a controller:", s)
	v := open("/dev/vhci")
	fmt.Println("create", put(v, []byte{0xff, 0}), get(v))
	fmt.Println("again", put(v, []byte{0xff, 0}))
	time.Sleep(300 * time.Millisecond)
	fmt.Println(class())
	b, _ := os.ReadFile("/sys/class/bluetooth/hci0/uevent")
	fmt.Printf("%q\n", b)
	// Linux sets a new controller up itself first: it is given answers.
	for quiet := 0; quiet < 4; {
		q := make([]byte, 300)
		n, err := syscall.Read(v, q)
		if err != nil || q[0] != 1 {
			time.Sleep(50 * time.Millisecond)
			quiet++
			continue
		}
		quiet = 0
		say := make([]byte, 249)
		switch op := binary.LittleEndian.Uint16(q[1:n]); op {
		case 0x1005:
			copy(say, []byte{0, 0xfd, 3, 64, 8, 0, 8, 0})
		case 0x1009:
			copy(say, []byte{0, 1, 2, 3, 4, 5, 6})
		}
		put(v, append([]byte{4, 14, byte(3 + len(say)), 1, q[1], q[2]}, say...))
	}
	h, s := -1, ""
	for range 40 {
		if h, s = hci(0, 1); s == "bind errno 0" {
			break
		}
		syscall.Close(h)
		time.Sleep(200 * time.Millisecond)
	}
	fmt.Println("user channel:", s)
	h2, s := hci(0, 1)
	fmt.Println("twice:", s, put(h2, []byte{1, 3, 12, 0}))
	syscall.Close(h2)
	h2, s = hci(7, 1)
	fmt.Println("none such:", s)
	syscall.Close(h2)
	h2, s = hci(0, 1000)
	fmt.Println("no such channel:", s)
	syscall.Close(h2)
	fmt.Println("reset", put(h, []byte{1, 3, 12, 0}), get(v))
	fmt.Println("ready", poll(h))
	fmt.Println("done", put(v, []byte{4, 14, 4, 1, 3, 12, 0}), poll(h), get(h))
	data := append([]byte{2, 1, 0x20, 200, 0}, make([]byte, 200)...)
	data[204] = 9
	fmt.Println("data out", put(h, data), get(v))
	fmt.Println("data in", put(v, data), get(h))
	fmt.Println("nonsense", put(h, []byte{9, 1, 2, 3}), put(v, []byte{9, 1, 2, 3}), get(h))
	syscall.Close(v)
	time.Sleep(200 * time.Millisecond)
	fmt.Println("gone", poll(h)&^4, get(h), class())
	syscall.Close(h)

	// Input.
	u := open("/dev/uhid")
	desc, _ := hex.DecodeString("05010906a101050719e029e71500250175019508810295017508810195057501050819012905910295017503910195067508150025650507190029658100c0")
	c := make([]byte, 4380)
	binary.LittleEndian.PutUint32(c, 11)
	copy(c[4:], "Test keyboard")
	copy(c[132:], "somewhere")
	copy(c[196:], "00:11:22")
	binary.LittleEndian.PutUint16(c[260:], uint16(len(desc)))
	binary.LittleEndian.PutUint16(c[262:], 5)
	binary.LittleEndian.PutUint32(c[264:], 0x1234)
	binary.LittleEndian.PutUint32(c[268:], 0x5678)
	binary.LittleEndian.PutUint32(c[272:], 0x111)
	copy(c[280:], desc)
	fmt.Println("too early", put(u, []byte{12, 0, 0, 0, 1, 0, 5}))
	fmt.Println("create", put(u, c))
	time.Sleep(300 * time.Millisecond)
	var evs []string
	for {
		e := get(u)
		if e == "nothing" {
			break
		}
		evs = append(evs, e)
	}
	slices.Sort(evs) // (when it is opened is Linux's own affair)
	fmt.Println("events", evs)
	key := -1
	l, _ := filepath.Glob("/dev/input/event*")
	for _, p := range l {
		fd := open(p)
		q := make([]byte, 64)
		ask := func(nr, n uintptr) []byte {
			clear(q)
			syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), 2<<30|n<<16|'E'<<8|nr, uintptr(unsafe.Pointer(&q[0])))
			return q[:n]
		}
		if strings.HasPrefix(string(ask(6, 64)), "Test keyboard") {
			key = fd
			fmt.Printf("%q %x\n", strings.TrimRight(string(q), "\x00"), ask(2, 8))
			fmt.Printf("%q\n", strings.TrimRight(string(ask(7, 64)), "\x00"))
			fmt.Printf("%q\n", strings.TrimRight(string(ask(8, 64)), "\x00"))
			fmt.Printf("%x\n", ask(0x20, 8))
		} else {
			syscall.Close(fd)
		}
	}
	report := func(r ...byte) {
		m := append([]byte{12, 0, 0, 0, byte(len(r)), 0}, r...)
		fmt.Println("report", put(u, m))
		time.Sleep(50 * time.Millisecond)
		b := make([]byte, 24*32)
		n, _ := syscall.Read(key, b)
		for ; n >= 24; n -= 24 {
			fmt.Printf("  %x\n", b[16:24])
			b = b[24:]
		}
	}
	report(2, 0, 4, 0, 0, 0, 0, 0)
	report(0, 0, 0, 0, 0, 0, 0, 0)
	led := make([]byte, 48)
	binary.LittleEndian.PutUint16(led[16:], 0x11)
	binary.LittleEndian.PutUint16(led[18:], 1)
	led[20] = 1
	fmt.Println("light", put(key, led), get(u))
	fmt.Println("destroy", put(u, []byte{1, 0, 0, 0}))
	time.Sleep(200 * time.Millisecond)
	fmt.Println("the keyboard is gone:", get(key))
	fmt.Println("twice", put(u, []byte{1, 0, 0, 0}))
	log := make([]byte, 1<<18)
	if n, _ := syscall.Klogctl(3, log); n > 0 { // for whoever looks into a difference
		for _, l := range strings.Split(string(log[:n]), "\n") {
			if strings.Contains(l, "luetooth") || strings.Contains(l, "hci") {
				fmt.Println("[linux]", l)
			}
		}
	}
	fmt.Println("== END")
	syscall.Sync()
	syscall.Reboot(0x4321fedc)
}
