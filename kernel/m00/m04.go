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

func runM04() {
	k := linux.New(os.Stdout, os.Stdout)
	t0 := time.Now()
	if err := k.LoadInitramfs(initramfs); err != nil {
		check("initramfs-unpack", false, err.Error())
		return
	}
	check("initramfs-unpack", true, fmt.Sprintf("%d bytes", len(initramfs)))
	reboot := make(chan uint32, 1)
	k.OnReboot = func(cmd uint32) { reboot <- cmd }
	p, err := k.SpawnInit("/init", []string{"/init"}, []string{"HOME=/", "TERM=linux"})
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
	case <-time.After(20 * time.Minute):
		check("init-poweroff", false, "timeout")
	}
	cnt := k.SyscallCounts()
	nrs := make([]int, 0, len(cnt))
	for nr := range cnt {
		nrs = append(nrs, int(nr))
	}
	sort.Ints(nrs)
	fmt.Print("COOKIE-M04 syscalls served:")
	for _, nr := range nrs {
		fmt.Printf(" %d:%d", nr, cnt[uint64(nr)])
	}
	fmt.Println()
	up, sc, fl := k.Stats()
	us := shim.ReadUserStats()
	fmt.Printf("COOKIE-M04 upcalls=%d syscalls=%d faults=%d tasks=%d\n", up, sc, fl, us.Tasks)
}
