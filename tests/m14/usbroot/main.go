// Command usbroot is the init of a machine that runs from a memory stick: it
// writes and reads, then uses a second stick that is pulled out while it is
// being written to, and put back. For scripts/m14usbroot.py.
package main

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"syscall"
	"time"
)

func main() {
	for _, d := range []string{"dev", "proc", "mnt"} {
		os.Mkdir("/"+d, 0755)
	}
	syscall.Mount("dev", "/dev", "devtmpfs", 0, "")
	syscall.Mount("proc", "/proc", "proc", 0, "")
	cmd, _ := os.ReadFile("/proc/cmdline")
	fmt.Printf("USBROOT cmdline %s\n", bytes.TrimSpace(cmd))
	want := make([]byte, 24<<20)
	for i := range want {
		want[i] = byte(i * i >> 9)
	}
	t := time.Now()
	f, err := os.Create("/data")
	if err == nil {
		_, err = f.Write(want)
		err = errors.Join(err, f.Sync(), f.Close())
	}
	w := time.Since(t)
	t = time.Now()
	raw := make([]byte, len(want)) // (the device, not what the file system has in memory)
	d, err2 := os.Open("/dev/sda")
	if err2 == nil {
		_, err2 = io.ReadFull(d, raw)
	}
	r := time.Since(t)
	fmt.Println("USBROOT write", err, "read the device", err2)
	fmt.Printf("USBROOT speed write %.0f MB/s read %.0f MB/s\n", 24/w.Seconds(), 24/r.Seconds())

	fmt.Println("USBROOT mount", syscall.Mount("/dev/sdb", "/mnt", "ext4", 0, ""))
	fmt.Println("USBROOT kept", os.WriteFile("/mnt/kept", want[:1<<20], 0644))
	syscall.Sync()
	fmt.Println("PULL")
	err = nil
	for i, t := 0, time.Now(); err == nil && time.Since(t) < 20*time.Second; i++ {
		var f *os.File
		if f, err = os.Create(fmt.Sprintf("/mnt/f%d", i%8)); err == nil {
			_, err = f.Write(want[:2<<20])
			err = errors.Join(err, f.Sync(), f.Close())
		}
	}
	fmt.Println("USBROOT pulled", err != nil)
	_, err = os.Stat("/dev/sdb")
	fmt.Println("USBROOT node gone", os.IsNotExist(err), "umount", syscall.Unmount("/mnt", 0))
	fmt.Println("PUT")
	for i := 0; i < 500; i++ {
		if _, err = os.Stat("/dev/sdb"); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	fmt.Println("USBROOT mount again", syscall.Mount("/dev/sdb", "/mnt", "ext4", 0, ""))
	got, err := os.ReadFile("/mnt/kept")
	fmt.Println("USBROOT still there", err, bytes.Equal(got, want[:1<<20]), "write", os.WriteFile("/mnt/new", want[:4096], 0644), "umount", syscall.Unmount("/mnt", 0))
	syscall.Sync()
	fmt.Println("USBROOT END")
	syscall.Reboot(0x4321fedc)
}
