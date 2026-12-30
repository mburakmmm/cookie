package main

// M04 guest mode: the static musl/BusyBox userland. The embedded initramfs
// (scripts/mkrootfs.py) is unpacked into the root tmpfs and /init runs the
// scenarios in /tests; the same initramfs boots Linux 6.12 for the
// differential comparison (scripts/linux-ref.sh m04).

import (
	"cookie/kernel/virtio"
	"fmt"
	"os"
	"runtime"
	"slices"
	"sort"
	"strings"
	"syscall"
	"time"

	"cookie/kernel/iwx"
	"cookie/kernel/linux"
	"cookie/shim"
)

func runM04() { runRootfs("M04", initramfs, "/init") }

func runM05() { runRootfs("M05", initramfsM05, "/sbin/init") }

// initArgs are the words after "--" on the kernel's command line: init's.
func initArgs(cmdline string) []string {
	w := strings.Fields(cmdline)
	if i := slices.Index(w, "--"); i >= 0 {
		return w[i+1:]
	}
	return nil
}

// runRootfs unpacks an initramfs, starts init and waits for its poweroff.
func runRootfs(tag string, cpio []byte, initPath string) { runRootfsWith(tag, cpio, initPath, nil) }

func runRootfsWith(tag string, cpio []byte, initPath string, setup func(*linux.Kernel)) {
	k := linux.New(os.Stdout, os.Stdout)
	k.Cmdline = shim.Bootargs()
	for _, w := range strings.Fields(k.Cmdline) {
		if v, ok := strings.CutPrefix(w, "linux.trace="); ok {
			k.Trace = v
		}
	}
	if shim.EFIBooted() {
		var v linux.EFIVars // nil interface: no runtime services
		if shim.EFIAvailable() {
			v = efiVars{k}
		}
		k.SetEFI(v)
		if s := shim.EFIProblem(); s != "" {
			_, record := k.Log()
			fmt.Fprintln(record, "[efi] no UEFI variables:", s)
		}
	}
	if setup != nil {
		setup(k)
	}
	t0 := time.Now()
	if cpio != nil { // nil: setup mounted root= (the release boot, runBoot)
		if err := k.LoadInitramfs(cpio, tag == "BOOT"); err != nil {
			check("initramfs-unpack", false, err.Error())
			return
		}
		check("initramfs-unpack", true, fmt.Sprintf("%d bytes", len(cpio)))
	}
	// Hang report, for the test images and a release booted with
	// cookie.hangdump=1: while init has not powered off, at 60, 180, 420 and 900 s
	// dump every goroutine with a raw write(1) (independent of the kernel
	// lock and of os.Stdout's own lock), then the tty and process table.
	// Each dump is bracketed by "[watchdog]" lines, so log comparisons can
	// drop it exactly (a slow boot under load is not a hang).
	finished := make(chan struct{})
	defer close(finished)
	hangdump := tag != "BOOT" || os.Getenv("cookie.hangdump") == "1"
	go func() {
		if !hangdump {
			return
		}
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
	if tag == "BOOT" {
		log, _ := k.Log()
		go iwx.Attach(k, log) // (its firmware is a file of the system)
	}
	p, err := k.SpawnInit(initPath, append([]string{initPath}, initArgs(k.Cmdline)...), []string{"HOME=/", "TERM=linux"})
	if err != nil {
		check("init-spawn", false, err.Error())
		kernelPanic("No working init found. Try passing init= option to kernel.")
		return
	}
	done := make(chan linux.Status, 1)
	go func() { done <- k.Wait(p) }()
	// A test ends some time, even if it hangs (the outer QEMU timeout normally
	// comes first). A system runs until it is switched off.
	var limit <-chan time.Time
	if tag != "BOOT" {
		limit = time.After(55 * time.Minute)
	}
	select {
	case cmd := <-reboot:
		if cmd == 0x01234567 { // LINUX_REBOOT_CMD_RESTART: a system reset after the shutdown
			check("init-reboot", true, fmt.Sprintf("reboot cmd=%#x after %v", cmd, time.Since(t0).Round(time.Millisecond)))
			shim.RequestReset()
			break
		}
		check("init-poweroff", cmd == 0x4321fedc, fmt.Sprintf("reboot cmd=%#x after %v", cmd, time.Since(t0).Round(time.Millisecond)))
	case st := <-done:
		check("init-poweroff", false, fmt.Sprintf("init exited without poweroff: %v", st))
		kernelPanic(fmt.Sprintf("Attempted to kill init! %v", st))
	case <-limit:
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

// efiVars is the kernel's firmware variable store: UEFI runtime services
// through the shim (shim/efirt.go).
type efiVars struct{ k *linux.Kernel }

// said passes on st; a call that ended with a fault of the firmware is noted
// in the kernel log.
func (v efiVars) said(st uint64) uint64 {
	if st == shim.EFIAborted {
		_, record := v.k.Log()
		fmt.Fprintln(record, "[efi] no more UEFI variables:", shim.EFIProblem())
	}
	return st
}

func (v efiVars) Get(name []uint16, guid *[16]byte, buf []byte) (uint32, int, uint64) {
	attr, n, st := shim.EFIGetVariable(name, guid, buf)
	return attr, n, v.said(st)
}

func (v efiVars) Set(name []uint16, guid *[16]byte, attr uint32, data []byte) uint64 {
	return v.said(shim.EFISetVariable(name, guid, attr, data))
}

func (v efiVars) Info(attr uint32) (uint64, uint64, uint64) {
	max, remaining, _, st := shim.EFIQueryVariableInfo(attr)
	return max, remaining, v.said(st)
}

func (v efiVars) Next(prev []uint16, guid *[16]byte) ([]uint16, [16]byte, uint64) {
	name, next, st := shim.EFINextVariable(prev, guid)
	return name, next, v.said(st)
}

// kernelPanic reports a fatal boot failure as Linux does; with the panic=N
// boot argument the machine resets after N seconds (N < 0: at once), so
// the firmware boots again (A/B rollback after a failed trial boot), and
// without it (or panic=0) it powers off as before.
func kernelPanic(msg string) {
	fmt.Printf("Kernel panic - not syncing: %s\n", msg)
	var n int
	if _, err := fmt.Sscanf(os.Getenv("panic"), "%d", &n); err != nil || n == 0 {
		return
	}
	if n > 0 {
		fmt.Printf("Rebooting in %d seconds..\n", n)
		time.Sleep(time.Duration(n) * time.Second)
	}
	shim.RequestReset()
}
