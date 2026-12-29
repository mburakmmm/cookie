// Command disks shows what a PC's own disks (NVMe, SATA) look like to
// programs: nodes, sizes, partitions, contents, reads and writes of many
// sizes at once, a bad sector. scripts/m14disks.py runs it on Cookie and on
// Linux and compares. The argument (or the variable) disks=... says what
// else to do, on Cookie only: "stall", "readonly".
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

var le = binary.LittleEndian

func ioctl(fd int, cmd uintptr) (uint64, error) {
	b := make([]byte, 8)
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), cmd, uintptr(unsafe.Pointer(&b[0]))); e != 0 {
		return 0, e
	}
	return le.Uint64(b), nil
}

func nodes() (out []string) {
	for _, g := range []string{"/dev/nvme*n*", "/dev/sd*"} {
		l, _ := filepath.Glob(g)
		out = append(out, l...)
	}
	return
}

// name is what to call it: Linux numbers the controllers as they answer, and
// the namespaces of one too. The one with the disk of 32 MiB is A, and that
// disk is An1.
func name(p string) string {
	for _, c := range []string{"A", "B"} {
		if rest, ok := strings.CutPrefix(p, "/dev/"+ctrl[c]+"n"); ok && ctrl[c] != "" {
			return c + "n" + swap(c, rest)
		}
	}
	return p
}

// dev is the other way round: the node of An1p2.
func dev(n string) string { return "/dev/" + ctrl[n[:1]] + "n" + swap(n[:1], n[2:]) }

func swap(c, rest string) string {
	if c == "A" && swapped {
		return string('1'+'2'-rest[0]) + rest[1:]
	}
	return rest
}

var (
	ctrl    = map[string]string{}
	swapped bool
)

func controllers() {
	for _, c := range []string{"nvme0", "nvme1"} {
		as := "B"
		for _, ns := range []string{"n1", "n2"} {
			fd, err := syscall.Open("/dev/"+c+ns, syscall.O_RDONLY, 0)
			if err != nil {
				continue
			}
			if n, _ := ioctl(fd, 0x80081272); n == 32<<20 {
				as, swapped = "A", ns == "n2"
			}
			syscall.Close(fd)
		}
		ctrl[as] = c
	}
}

func describe(p string) {
	var st syscall.Stat_t
	syscall.Stat(p, &st)
	fd, err := syscall.Open(p, syscall.O_RDONLY, 0)
	if err != nil {
		fmt.Println(p, err)
		return
	}
	defer syscall.Close(fd)
	size, e1 := ioctl(fd, 0x80081272)
	sector, e2 := ioctl(fd, 0x1268)
	phys, e3 := ioctl(fd, 0x127b)
	ro, e4 := ioctl(fd, 0x125e)
	fmt.Printf("%s mode %o major %d size %d %v sector %d %v %d %v read-only %d %v\n", name(p), st.Mode, st.Rdev>>8, size, e1, sector, e2, phys, e3, ro, e4)
	h, n, buf := sha256.New(), 0, make([]byte, 700<<10)
	for {
		m, err := syscall.Read(fd, buf)
		if m <= 0 {
			fmt.Printf("read %d %v %x\n", n, err, h.Sum(nil)[:8])
			return
		}
		n += m
		h.Write(buf[:m])
	}
}

// hammer has eight writers, each in its own part of the partition, with
// sizes and places of its own, then reads all of it back.
func hammer(p string) {
	fd, err := syscall.Open(p, syscall.O_RDWR, 0)
	if err != nil {
		fmt.Println("hammer", name(p), err)
		return
	}
	defer syscall.Close(fd)
	const part = 1 << 20
	want := make([]byte, 8*part)
	n, err := syscall.Pread(fd, want, 0)
	fmt.Println("before", name(p), n, err)
	var w sync.WaitGroup
	errs := make([]error, 8)
	for g := range errs {
		w.Go(func() {
			r := rand.New(rand.NewSource(int64(g + len(name(p)))))
			for i := 0; i < 60 && errs[g] == nil; i++ {
				n := []int{1, 100, 512, 4096, 5000, 65536, 300000}[r.Intn(7)]
				at := g*part + r.Intn(part-n)
				if r.Intn(2) == 0 {
					at &^= 511
				}
				r.Read(want[at : at+n])
				var m int
				if m, errs[g] = syscall.Pwrite(fd, want[at:at+n], int64(at)); errs[g] == nil && m != n {
					errs[g] = fmt.Errorf("short: %d of %d", m, n)
				}
				if i%20 == 19 {
					syscall.Fsync(fd)
				}
			}
		})
	}
	w.Wait()
	got := make([]byte, len(want))
	n, err = syscall.Pread(fd, got, 0)
	fmt.Println("hammer", name(p), errs, "sync", syscall.Fsync(fd), "read", n, err, bytes.Equal(got, want))
}

func sorted() []string {
	l := nodes()
	sort.Slice(l, func(i, j int) bool { return name(l[i]) < name(l[j]) })
	return l
}

func edges(p string) {
	fd, err := syscall.Open(p, syscall.O_RDWR, 0)
	if err != nil {
		fmt.Println("edges", name(p), err)
		return
	}
	defer syscall.Close(fd)
	size, _ := ioctl(fd, 0x80081272)
	b := bytes.Repeat([]byte{0xa5}, 8192)
	for _, at := range []int64{int64(size) - 4096, int64(size) - 100, int64(size), int64(size) + 512} {
		n, err := syscall.Pwrite(fd, b, at)
		m, err2 := syscall.Pread(fd, make([]byte, 8192), at)
		fmt.Println("edge", name(p), at-int64(size), n, err, m, err2)
	}
	fmt.Println("sync", syscall.Fsync(fd))
}

// mounted uses a file system on the partition.
func mounted(p string) {
	os.Mkdir("/mnt", 0755)
	err := syscall.Mount(p, "/mnt", "ext4", 0, "")
	data := bytes.Repeat([]byte("cookie on a disk of the machine\n"), 100000)
	err2 := os.WriteFile("/mnt/new", data, 0644)
	old, err3 := os.ReadFile("/mnt/hello")
	fmt.Printf("mounted %s %v %v %q %v, umount %v\n", name(p), err, err2, old, err3, syscall.Unmount("/mnt", 0))
}

// claims opens a disk, its first part and the second one (which has a file
// system) with O_EXCL, in turns. (Writing to what is mounted is left out:
// that Linux lets one do it is an option of its build.)
func claims(disk string, part func(i int) string) {
	const rw, excl = syscall.O_RDWR, syscall.O_EXCL
	open := func(p string, flags int) (int, error) { return syscall.Open(p, flags, 0) }
	try := func(what string) {
		var l []any
		for _, p := range []string{disk, part(1), part(2)} {
			for _, f := range []int{0, rw, excl, rw | excl} {
				if f == rw && what == "mounted" {
					continue
				}
				fd, err := open(p, f)
				l = append(l, err)
				syscall.Close(fd)
			}
		}
		err := syscall.Mount(part(2), "/mnt", "ext4", syscall.MS_RDONLY, "")
		fmt.Println("claims", name(disk), what, l, "mount", err, syscall.Unmount("/mnt", 0))
	}
	try("nothing")
	for i, p := range []string{disk, part(1), part(2)} {
		for _, f := range []int{excl, rw | excl} {
			fd, err := open(p, f)
			try(fmt.Sprintf("%d flags %#x %v", i, f, err))
			syscall.Close(fd)
		}
	}
	fmt.Println(syscall.Mount(part(2), "/mnt", "ext4", syscall.MS_RDONLY, ""))
	try("mounted")
	syscall.Unmount("/mnt", 0)
	try("nothing again")
}

func rwset(p string, ro uint32) error {
	fd, err := syscall.Open(p, syscall.O_RDONLY, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	if _, _, e := syscall.Syscall(syscall.SYS_IOCTL, uintptr(fd), 0x125d, uintptr(unsafe.Pointer(&ro))); e != 0 {
		return e
	}
	return nil
}

// locked makes a disk read-only and writable again (BLKROSET).
func locked(disk, part string) {
	try := func(what string) {
		for _, p := range []string{disk, part} {
			fd, err := syscall.Open(p, syscall.O_RDWR, 0)
			ro, _ := ioctl(fd, 0x125e)
			b := make([]byte, 512)
			syscall.Pread(fd, b, 0)
			n, err2 := syscall.Pwrite(fd, b, 0)
			syscall.Close(fd)
			fmt.Println("BLKROSET", what, name(p), "read-only", ro, err, n, err2)
		}
	}
	fmt.Println(rwset(disk, 1))
	try("disk 1")
	fmt.Println(rwset(part, 0))
	try("disk 1, partition 0")
	fmt.Println(rwset(disk, 0), rwset(part, 1))
	try("disk 0, partition 1")
	fmt.Println(rwset(part, 0))
	try("both 0")
	f, _ := os.Open(disk)
	defer f.Close()
	c := exec.Command("/proc/self/exe", "nobody")
	c.Stdout, c.ExtraFiles = os.Stdout, []*os.File{f}
	c.SysProcAttr = &syscall.SysProcAttr{Credential: &syscall.Credential{Uid: 65534, Gid: 65534}}
	fmt.Println(c.Run())
}

func bad(p string) { // sector 5000 cannot be read (scripts/m14disks.py)
	fd, err := syscall.Open(p, syscall.O_RDONLY, 0)
	if err != nil {
		fmt.Println("bad", name(p), err)
		return
	}
	defer syscall.Close(fd)
	b := make([]byte, 4096)
	n, err := syscall.Pread(fd, b, 5000*512)
	fmt.Println("bad sector", name(p), n, err)
	n, err = syscall.Pread(fd, b, 6000*512)
	fmt.Println("after it", name(p), n, err)
}

func stall() {
	l := []string{"/dev/nvme0n1p1", "/dev/sda1"}
	var fds []int
	for _, p := range l {
		fd, err := syscall.Open(p, syscall.O_RDWR, 0)
		fmt.Println("open", p, err)
		fds = append(fds, fd)
	}
	fmt.Println("STALL")
	time.Sleep(time.Second)
	var w sync.WaitGroup
	for i, fd := range fds {
		w.Go(func() {
			t := time.Now()
			b := bytes.Repeat([]byte{byte(0x51 + i)}, 65536)
			n, err := syscall.Pwrite(fd, b, 0)
			err2 := syscall.Fsync(fd)
			got := make([]byte, len(b))
			m, err3 := syscall.Pread(fd, got, 0)
			fmt.Println("stalled", l[i], n, err, err2, m, err3, bytes.Equal(got, b), "waited", time.Since(t) > 3*time.Second)
		})
	}
	w.Wait()
}

func readonly() {
	for _, p := range nodes() {
		w, err := syscall.Open(p, syscall.O_WRONLY, 0)
		fd, err2 := syscall.Open(p, syscall.O_RDWR, 0)
		_, err3 := syscall.Pwrite(fd, make([]byte, 512), 0)
		syscall.Close(w)
		syscall.Close(fd)
		fmt.Println("read-only", p, err, err2, err3)
	}
	for _, p := range []string{"/dev/nvme0n1", "/dev/sda"} { // root allows it for a disk; the others stay as they are
		part := p + map[bool]string{true: "p1", false: "1"}[strings.Contains(p, "nvme")]
		defer func() {
			b := make([]byte, 512)
			err := rwset(part, 0)
			fd, _ := syscall.Open(part, syscall.O_RDWR, 0)
			syscall.Pread(fd, b, 0)
			_, err2 := syscall.Pwrite(fd, b, 0)
			err3 := rwset(p, 0)
			n, err4 := syscall.Pwrite(fd, b, 0)
			fmt.Println("allowed", p, err, err2, err3, n, err4, syscall.Fsync(fd))
			syscall.Close(fd)
		}()
	}
	os.Mkdir("/mnt", 0755)
	for _, p := range []string{"/dev/nvme0n1p2", "/dev/sda2"} {
		err := syscall.Mount(p, "/mnt", "ext4", 0, "")
		err2 := syscall.Mount(p, "/mnt", "ext4", syscall.MS_RDONLY, "")
		old, err3 := os.ReadFile("/mnt/hello")
		err4 := syscall.Mount("", "/mnt", "", syscall.MS_REMOUNT, "")
		fmt.Printf("read-only mount %s: %v; %v %q %v, remount %v %v\n", p, err, err2, old, err3, err4, syscall.Unmount("/mnt", 0))
	}
}

func main() {
	if len(os.Args) > 1 && os.Args[1] == "nobody" { // has a disk that root opened
		var ro uint32
		_, _, e := syscall.Syscall(syscall.SYS_IOCTL, 3, 0x125d, uintptr(unsafe.Pointer(&ro)))
		fmt.Println("BLKROSET by nobody", e)
		return
	}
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
	for t := time.Now(); len(nodes()) < 11 && time.Since(t) < 15*time.Second; {
		time.Sleep(20 * time.Millisecond)
	}
	cmd, _ := os.ReadFile("/proc/cmdline")
	fmt.Println("\n== START")
	controllers()
	var names []string
	for _, p := range nodes() {
		names = append(names, name(p))
	}
	sort.Strings(names)
	fmt.Println(names)
	switch {
	case strings.Contains(string(cmd), "disks=stall"):
		stall()
	case strings.Contains(string(cmd), "disks=readonly"):
		readonly()
	default:
		for _, p := range sorted() {
			describe(p)
		}
		for _, p := range []string{dev("An1p1"), dev("Bn1p2"), "/dev/sda1", "/dev/sdb"} {
			hammer(p)
			edges(p)
		}
		for _, p := range []string{dev("An1p2"), "/dev/sda2"} {
			mounted(p)
		}
		claims(dev("An1"), func(i int) string { return dev(fmt.Sprintf("An1p%d", i)) })
		claims("/dev/sda", func(i int) string { return fmt.Sprintf("/dev/sda%d", i) })
		locked(dev("An1"), dev("An1p1"))
		locked("/dev/sda", "/dev/sda1")
		bad(dev("An2"))
		bad("/dev/sdc")
	}
	fmt.Println("== END")
	syscall.Sync()
	syscall.Reboot(0x4321fedc)
}
