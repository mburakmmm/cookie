package main

// M04 guest mode: the static musl/BusyBox userland. The embedded initramfs
// (scripts/mkrootfs.py) is unpacked into the root tmpfs and /init runs the
// scenarios in /tests; the same initramfs boots Linux 6.12 for the
// differential comparison (scripts/linux-ref.sh m04).

import (
	"cookie/kernel/virtio"
	_ "embed"
	"fmt"
	"os"
	"runtime"
	"sort"
	"syscall"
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
func runRootfs(tag string, cpio []byte, initPath string) { runRootfsWith(tag, cpio, initPath, nil) }

func runRootfsWith(tag string, cpio []byte, initPath string, setup func(*linux.Kernel)) {
	k := linux.New(os.Stdout, os.Stdout)
	if setup != nil {
		setup(k)
	}
	t0 := time.Now()
	if cpio != nil { // nil: setup mounted root= (the release boot, runBoot)
		if err := k.LoadInitramfs(cpio); err != nil {
			check("initramfs-unpack", false, err.Error())
			return
		}
		check("initramfs-unpack", true, fmt.Sprintf("%d bytes", len(cpio)))
	}
	// Watchdog: while init has not powered off, at 60, 180, 420 and 900 s
	// dump every goroutine with a raw write(1) (independent of the kernel
	// lock and of os.Stdout's own lock), then the tty and process table.
	// Each dump is bracketed by "[watchdog]" lines, so log comparisons can
	// drop it exactly (a slow boot under load is not a hang).
	finished := make(chan struct{})
	defer close(finished)
	go func() {
		buf := make([]byte, 1<<20)
		last := time.Duration(0)
		for _, at := range []time.Duration{60, 180, 420, 900} {
			select {
			case <-finished:
				return
			case <-time.After((at - last) * time.Second):
			}
			last = at
			syscall.Write(1, []byte(fmt.Sprintf("[watchdog] begin: no poweroff after %d s: goroutines\n", at)))
			syscall.Write(1, buf[:runtime.Stack(buf, true)])
			k.DumpProcs(os.Stdout)
			syscall.Write(1, []byte(virtio.DumpState()))
			syscall.Write(1, []byte("[watchdog] end\n"))
		}
	}()
	reboot := make(chan uint32, 1)
	k.OnReboot = func(cmd uint32) { reboot <- cmd }
	p, err := k.SpawnInit(initPath, []string{initPath}, []string{"HOME=/", "TERM=linux"})
	if err != nil {
		check("init-spawn", false, err.Error())
		return
	}
	done := make(chan linux.Status, 1)
	go func() { done <- k.Wait(p) }()
	select {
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
	k.PerfReport(os.Stdout, 25)
	k.ABIReport(os.Stdout)
	k.ResourceReport(os.Stdout)
}
