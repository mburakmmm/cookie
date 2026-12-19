package main

// M04 guest mode: the static musl/BusyBox userland. The embedded initramfs
// (scripts/mkrootfs.py) is unpacked into the root tmpfs and /init runs the
// scenarios in /tests; the same initramfs boots Linux 6.12 for the
// differential comparison (scripts/linux-ref.sh m04).

import (
	_ "embed"
	"fmt"
	"os"
	"sort"
	"time"

	"cookie/kernel/linux"
	"cookie/shim"
)

//go:embed initramfs/initramfs.cpio
var initramfs []byte

// m05.cpio: the dynamic userland with BusyBox init as PID 1 (M05).
//
//go:embed initramfs/m05.cpio
var initramfsM05 []byte

func runM04() { runRootfs("M04", initramfs, "/init") }

func runM05() { runRootfs("M05", initramfsM05, "/sbin/init") }

// runRootfs unpacks an initramfs, starts init and waits for its poweroff.
func runRootfs(tag string, cpio []byte, initPath string) {
	k := linux.New(os.Stdout, os.Stdout)
	t0 := time.Now()
	if err := k.LoadInitramfs(cpio); err != nil {
		check("initramfs-unpack", false, err.Error())
		return
	}
	check("initramfs-unpack", true, fmt.Sprintf("%d bytes", len(cpio)))
	reboot := make(chan uint32, 1)
	k.OnReboot = func(cmd uint32) { reboot <- cmd }
	p, err := k.SpawnInit(initPath, []string{initPath}, []string{"HOME=/", "TERM=linux"})
	if err != nil {
		check("init-spawn", false, err.Error())
		return
	}
	done := make(chan linux.Status, 1)
	go func() { done <- k.Wait(p) }()
	dump := time.After(60 * time.Second) // a healthy run powers off long before
wait:
	select {
	case <-dump:
		fmt.Println("[linux] no poweroff after 60 s: process table")
		k.DumpProcs(os.Stdout)
		goto wait
	case cmd := <-reboot:
		check("init-poweroff", cmd == 0x4321fedc, fmt.Sprintf("reboot cmd=%#x after %v", cmd, time.Since(t0).Round(time.Millisecond)))
	case st := <-done:
		check("init-poweroff", false, fmt.Sprintf("init exited without poweroff: %v", st))
	case <-time.After(55 * time.Minute): // the outer QEMU timeout normally ends a hang first
		check("init-poweroff", false, "timeout")
	}
	cnt := k.SyscallCounts()
	nrs := make([]int, 0, len(cnt))
	for nr := range cnt {
		nrs = append(nrs, int(nr))
	}
	sort.Ints(nrs)
	fmt.Printf("COOKIE-%s syscalls served:", tag)
	for _, nr := range nrs {
		fmt.Printf(" %d:%d", nr, cnt[uint64(nr)])
	}
	fmt.Println()
	up, sc, fl := k.Stats()
	us := shim.ReadUserStats()
	fmt.Printf("COOKIE-%s upcalls=%d syscalls=%d faults=%d tasks=%d\n", tag, up, sc, fl, us.Tasks)
}
