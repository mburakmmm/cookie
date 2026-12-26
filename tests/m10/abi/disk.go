package main

import (
	"bytes"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"strings"
	"syscall"
)

// Writing to a block device, and its partitions: what an installer does.
// The scratch disk is the one with 16 MiB and one sector.

const (
	diskSize  = 16<<20 + 512
	blkRrPart = 0x125f
)

// table is a GPT disk's first 34 sectors with one partition, 1 MiB at 1 MiB.
func table() []byte {
	b := make([]byte, 34*512)
	b[510], b[511], b[450] = 0x55, 0xaa, 0xee // protective MBR
	le.PutUint32(b[454:], 1)
	le.PutUint32(b[458:], diskSize/512-1)
	e := b[1024:]
	for i := 0; i < 32; i++ {
		e[i] = byte(i + 1) // type and own GUID
	}
	le.PutUint64(e[32:], 2048)
	le.PutUint64(e[40:], 4095)
	copy(e[56:], "o\x00n\x00e\x00")
	h := b[512:]
	copy(h, "EFI PART\x00\x00\x01\x00\x5c\x00\x00\x00")
	le.PutUint64(h[24:], 1)
	le.PutUint64(h[32:], diskSize/512-1)
	le.PutUint64(h[40:], 34)
	le.PutUint64(h[48:], diskSize/512-34)
	le.PutUint64(h[72:], 2)
	le.PutUint32(h[80:], 128)
	le.PutUint32(h[84:], 128)
	le.PutUint32(h[88:], crc32.ChecksumIEEE(e[:128*128]))
	le.PutUint32(h[16:], crc32.ChecksumIEEE(h[:92]))
	return b
}

func disk() {
	name := ""
	list := func() (l []string) {
		b, _ := os.ReadFile("/proc/partitions")
		for _, s := range strings.Split(string(b), "\n") {
			f := strings.Fields(s)
			if len(f) == 4 && f[2] == fmt.Sprint(diskSize/1024) {
				name = f[3]
			}
			if len(f) == 4 && name != "" && strings.HasPrefix(f[3], name) {
				l = append(l, f[2]+" disk"+f[3][len(name):])
			}
		}
		return l
	}
	say := func(s string, v ...any) { fmt.Println(append([]any{"disk", s + ":"}, v...)...) }
	say("before", list())
	if name == "" {
		return
	}
	d, err := os.OpenFile("/dev/"+name, os.O_RDWR, 0)
	say("open", name != "", err)
	if err != nil {
		return
	}
	at := func(what string, off int64, s string) {
		n, err := syscall.Pwrite(int(d.Fd()), []byte(s), off)
		b := make([]byte, len(s)+8)
		m, _ := syscall.Pread(int(d.Fd()), b, max(off-4, 0))
		say(what, n, err, m, bytes.TrimRight(b, "\x00"))
	}
	at("a few bytes", 1005, "across a sector's end")
	at("again inside", 1007, "ROSS")
	at("at the last bytes", diskSize-3, "end")
	at("over the end", diskSize-3, "beyond")
	at("at the end", diskSize, "beyond")
	at("nothing", diskSize, "")
	end, err := d.Seek(0, io.SeekEnd)
	say("size", end, err)
	n, err := d.Write([]byte("x"))
	say("append", n, err != nil)
	big := bytes.Repeat([]byte("0123456789abcdef"), 40000)
	n, err = syscall.Pwrite(int(d.Fd()), big, 1<<20+3)
	got := make([]byte, len(big))
	d.ReadAt(got, 1<<20+3)
	say("640000 bytes", n, err, bytes.Equal(big, got))
	say("sync", d.Sync(), syscall.Fdatasync(int(d.Fd())))
	p := make([]byte, 512)
	r, _, e := syscall.Syscall6(syscall.SYS_PWRITE64, d.Fd(), 8, 512, 0, 0, 0)
	say("bad address", int(r), e)

	rr := func(f *os.File) string {
		_, _, e := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), blkRrPart, 0)
		return e.Error()
	}
	say("read again, no table", rr(d), list())
	d.WriteAt(table(), 0)
	say("read again", rr(d), list())
	q, err := os.OpenFile("/dev/"+name+"1", os.O_RDWR, 0)
	if err != nil {
		say("partition", err)
		return
	}
	end, _ = q.Seek(0, io.SeekEnd)
	say("partition", end, rr(q))
	n, err = q.WriteAt([]byte("in the partition"), 512)
	q.Sync()
	syscall.Syscall(syscall.SYS_IOCTL, d.Fd(), 0x1261, 0) // BLKFLSBUF: Linux has cached the disk
	d.ReadAt(p, 1<<20+512)
	say("write", n, err, string(p[:16]))
	n, err = syscall.Pwrite(int(q.Fd()), make([]byte, 1024), 1<<20-512)
	say("end of the partition", n, err)
	say("read again while open", rr(d))
	q.Close()
	ro, _ := os.Open("/dev/" + name)
	n, err = syscall.Write(int(ro.Fd()), p)
	say("read only", n, err, rr(ro))
	ro.Close()
	os.Chmod("/dev/"+name, 0o666)
	d.WriteAt(make([]byte, 34*512), 0)
	say("table gone", rr(d), list())
	_, err = os.Stat("/dev/" + name + "1")
	say("its node", err != nil)
	d.Close()
	say("the root again", syscall.Mount("", "/", "", syscall.MS_REMOUNT, ""), os.WriteFile("/written", nil, 0o600))
}
