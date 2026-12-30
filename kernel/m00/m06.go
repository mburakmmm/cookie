package main

// M06 guest modes (persistent I/O and networking).
//
//	m06blk write SEED   write a pattern over the disk, flush
//	m06blk verify SEED  read it back after a reboot (persistence)

import (
	"fmt"
	"os"
	"sync/atomic"
	"time"

	"cookie/kernel/acpi"
	"cookie/kernel/amdmic"
	"cookie/kernel/amdtemp"
	"cookie/kernel/backlight"
	"cookie/kernel/disks"
	"cookie/kernel/hda"
	"cookie/kernel/intelnet"
	"cookie/kernel/linux"
	knet "cookie/kernel/net"
	"cookie/kernel/ps2"
	"cookie/kernel/screen"
	"cookie/kernel/touchpad"
	"cookie/kernel/usb"
	"cookie/kernel/virtio"
	"cookie/platform/amdfch"
	"cookie/platform/i6300esb"
	"cookie/shim"
)

func pattern(seed uint64, off int64, p []byte) {
	for i := range p {
		x := uint64(off+int64(i)) ^ seed
		x ^= x >> 13
		x *= 0x9e3779b97f4a7c15
		p[i] = byte(x >> 56)
	}
}

func runM06Blk() {
	if len(os.Args) < 4 {
		check("m06blk-args", false, "usage: m06blk write|verify SEED")
		return
	}
	var seed uint64
	fmt.Sscan(os.Args[3], &seed)
	devs := virtio.Find(virtio.DeviceBlock)
	if len(devs) == 0 {
		check("virtio-blk-present", false, "no virtio-blk device (DISK=...)")
		return
	}
	b, err := virtio.OpenBlk(devs[0])
	check("virtio-blk-open", err == nil, fmt.Sprintf("err=%v sectors=%d ro=%v features=%#x", err, b.Sectors, b.ReadOnly, devFeatures(b)))
	if err != nil {
		return
	}
	// Spread writes over the disk: 64 KiB chunks at 1 MiB strides plus the
	// last sector, then misaligned and out-of-range accesses.
	t0 := time.Now()
	buf := make([]byte, 64<<10)
	var n, bad int
	for off := int64(0); off+int64(len(buf)) <= b.Size(); off += 1 << 20 {
		if os.Args[2] == "write" {
			pattern(seed, off, buf)
			if err := b.WriteAt(buf, off); err != nil {
				check("virtio-blk-write", false, err.Error())
				return
			}
		} else {
			if err := b.ReadAt(buf, off); err != nil {
				check("virtio-blk-read", false, err.Error())
				return
			}
			want := make([]byte, len(buf))
			pattern(seed, off, want)
			if string(want) != string(buf) {
				bad++
			}
		}
		n++
	}
	if os.Args[2] == "write" {
		err := b.Flush()
		check("virtio-blk-write-flush", err == nil, fmt.Sprintf("chunks=%d bytes=%d flush=%v in %v", n, n*len(buf), err, time.Since(t0).Round(time.Millisecond)))
	} else {
		check("virtio-blk-persistence", bad == 0 && n > 0, fmt.Sprintf("chunks=%d mismatched=%d in %v", n, bad, time.Since(t0).Round(time.Millisecond)))
	}
	e1 := b.ReadAt(make([]byte, 100), 0)
	e2 := b.ReadAt(make([]byte, 512), b.Size())
	e3 := b.WriteAt(make([]byte, 512), -512)
	check("virtio-blk-bounds", e1 != nil && e2 != nil && e3 != nil, fmt.Sprintf("unaligned=%v beyond-end=%v negative=%v", e1 != nil, e2 != nil, e3 != nil))
	check("dma-accounted", shim.DMAPages() > 0, fmt.Sprintf("dma_pages=%d reads=%d writes=%d flushes=%d", shim.DMAPages(), b.Reads, b.Writes, b.Flushes))
}

func devFeatures(b *virtio.Blk) uint64 {
	if b == nil {
		return 0
	}
	return b.Features()
}

// runM06 attaches the virtio disks and boots the M06 rootfs (BusyBox init).
func runM06() { runVirtio("M06", initramfsM06, "/sbin/init") }

// runM07 boots the stage-1 initramfs that switches to the Alpine root.
func runM07() { runVirtio("M07", initramfsM07, "/init") }

// runBoot is the release boot (M08): no initramfs; the kernel mounts
// root= (vda3, PARTUUID=<guid>) of rootfstype= (default ext4), read-only
// unless "rw" is given, and starts init= (default /sbin/init) in it, as
// Linux does with the same arguments. Without root= it is the only
// partition of the arm64 root type (FindRoot): firmware that starts the
// default program of a disk, \EFI\BOOT\BOOTAA64.EFI, gives no arguments.
// /proc/cmdline then shows the arguments that this stands for.
//
// A live system (shim/initrd.go) has its root in memory instead.
func runBoot() {
	root := os.Getenv("root")
	fstype := os.Getenv("rootfstype")
	if fstype == "" {
		fstype = "ext4"
	}
	initPath := os.Getenv("init")
	if initPath == "" {
		initPath = "/sbin/init"
	}
	rw := false
	for _, a := range os.Args[1:] {
		switch a {
		case "rw":
			rw = true
		case "ro":
			rw = false
		}
	}
	if live := shim.Initrd(); live != nil { // the medium of a live system: everything runs from memory
		t0, n := time.Now(), len(live)
		cpio, err := linux.Gunzip(live)
		if err == nil && len(cpio) > 0 && &cpio[0] == &live[0] {
			cpio = append([]byte(nil), live...) // (it was not compressed)
		}
		check("live-system", err == nil, fmt.Sprintf("%d of %d bytes in %v err=%v", len(cpio), n, time.Since(t0).Round(time.Millisecond), err))
		if err == nil {
			shim.ReleaseInitrd()
			runVirtioWith("BOOT", cpio, initPath, func(k *linux.Kernel) {
				if k.Cmdline == "" {
					k.Cmdline = "boot"
				}
			})
			return
		}
	}
	runVirtioWith("BOOT", nil, initPath, func(k *linux.Kernel) {
		var err error
		if root == "" {
			if root, err = k.FindRoot(); err == nil {
				if k.Cmdline == "" {
					k.Cmdline = "boot"
				}
				k.Cmdline += " root=" + root
			}
		}
		if err == nil {
			err = k.MountRoot(root, fstype, rw)
		}
		check("root-mount", err == nil, fmt.Sprintf("root=%s rootfstype=%s rw=%v err=%v", root, fstype, rw, err))
	})
}

// runVirtio attaches the virtio disks and NIC, then boots cpio's init.
func runVirtio(tag string, cpio []byte, initPath string) { runVirtioWith(tag, cpio, initPath, nil) }

// virtioPath names a VirtIO device as Linux's /sys/devices does.
func virtioPath(pa uint64) []string {
	for i, d := range shim.Devices() {
		if uint64(d.PA) == pa {
			if p := d.PCIPath(); p != nil {
				return append(append([]string{"pci0000:00"}, p...), fmt.Sprintf("virtio%d", i))
			}
			return []string{"platform", fmt.Sprintf("%x.virtio_mmio", d.PA), fmt.Sprintf("virtio%d", i)}
		}
	}
	return nil
}

// attachDesktop gives the kernel its display and input devices, if any. One
// that does not work is left out: the system runs without it.
func attachDesktop(k *linux.Kernel) {
	log, _ := k.Log()
	for _, d := range virtio.Find(virtio.DeviceGPU) {
		g, err := virtio.OpenGPU(d)
		if err == nil {
			err = k.AttachDisplay(g)
		}
		if err == nil {
			break // one display
		}
		fmt.Fprintf(log, "[virtio] gpu %#x: %v\n", d.PA, err)
	}
	if s, ok := screen.Open(); ok && !k.HasDisplay() {
		if err := k.AttachDisplay(s); err != nil {
			fmt.Fprintf(log, "[screen] %v\n", err)
		} else {
			k.UseDriver("screen", screen.Version)
			k.SetConsoleScreen(s.Console)
		}
	}
	if ok, err := ps2.Start(k, log); ok && err != nil {
		fmt.Fprintf(log, "[ps2] %v\n", err)
	} else if ok {
		k.UseDriver("ps2", ps2.Version)
	}
	if ok, err := touchpad.Start(k, log); ok && err != nil {
		fmt.Fprintf(log, "[touchpad] %v\n", err)
	} else if ok {
		k.UseDriver("touchpad", touchpad.Version)
	}
	if os.Getenv("cookie.acpi") != "off" {
		lit := backlight.Attach(k, log)
		acpi.Native = func() bool { return lit }
		acpi.Microphones = func() { amdmic.Attach(k, log) }
		acpi.Start(k, log, func() { k.UseDriver("acpi", acpi.Version) })
	}
	for n, d := range shim.Devices() {
		if d.ID != virtio.DeviceInput {
			continue
		}
		in, err := virtio.OpenInput(d)
		if err == nil {
			abs := map[int][5]int32{}
			for a, v := range in.Abs {
				abs[a] = [5]int32{v.Min, v.Max, v.Fuzz, v.Flat, v.Res}
			}
			err = in.Start(k.AddInput(linux.InputDevice{Name: in.Name, Phys: fmt.Sprintf("virtio%d/input0", n), Uniq: in.Serial,
				ID: in.ID, Props: in.Props, Bits: in.Bits, Abs: abs, Status: in.Status}))
		}
		if err != nil {
			fmt.Fprintf(log, "[virtio] input %#x: %v\n", d.PA, err)
		}
	}
}

func runVirtioWith(tag string, cpio []byte, initPath string, after func(*linux.Kernel)) {
	listPCI(os.Stdout)
	vds := virtio.Find(virtio.DeviceBlock)
	var blks []*virtio.Blk
	for _, d := range vds {
		b, err := virtio.OpenBlk(d)
		if err != nil {
			check("virtio-blk-open", false, err.Error())
			return
		}
		blks = append(blks, b)
	}
	check("virtio-blk-open", len(blks) > 0 || len(vds) == 0, fmt.Sprintf("disks=%d", len(blks)))
	var nic *virtio.Net
	var card atomic.Pointer[linux.NIC]
	drop, nets0 := 0, uintptr(0)
	if nets := virtio.Find(virtio.DeviceNet); len(nets) > 0 {
		nets0 = uintptr(nets[0].PA)
		var err error
		nic, err = virtio.OpenNet(nets[0], func(frame []byte) {
			if c := card.Load(); c != nil {
				c.Input(frame)
			}
		})
		check("virtio-net-open", err == nil, fmt.Sprintf("err=%v", err))
		if err == nil {
			// net.drop=N (a k=v boot argument, so an environment variable):
			// lose every N-th outbound TCP segment (retransmission test).
			if _, e := fmt.Sscanf(os.Getenv("net.drop"), "%d", &drop); e == nil && drop > 0 {
				fmt.Printf("COOKIE-M06 net: dropping every %d-th outbound TCP segment\n", drop)
			}
		}
	}
	powerDown := func() {}
	var st *knet.Stack
	runRootfsWith(tag, cpio, initPath, func(k *linux.Kernel) {
		log, record := k.Log()
		listPCI(record)
		st = k.Net()
		st.DropEvery = max(drop, 0)
		if nic != nil {
			card.Store(k.AddNIC(nic, nic.MAC, linux.NICInfo{Path: virtioPath(uint64(nets0)), Attrs: map[string]string{"device": "0x0001", "vendor": "0x554d4551"}}))
		}
		limit, _ := time.ParseDuration(os.Getenv("cookie.disk_timeout"))
		powerDown = disks.Attach(k, log, os.Getenv("cookie.disks") == "rw", limit)
		if len(shim.Devices()) > 0 {
			k.UseDriver("virtio", virtio.Version)
		}
		intelnet.Attach(k, log)
		hosts := usb.Attach(k, log)
		if len(hosts) > 0 {
			k.UseDriver("usb", usb.Version)
		}
		hda.Attach(k, log)
		usb.Settle(hosts, 5*time.Second)
		for i, b := range blks {
			k.AddDisk(b, linux.DiskInfo{Path: virtioPath(uint64(vds[i].PA))})
		}
		attachDesktop(k)
		attachPowerButton(k)
		if w, ok := shim.WatchdogInfo(); ok {
			k.UseDriver(w.Driver, map[string]string{"i6300esb": i6300esb.Version, "amdfch": amdfch.Version}[w.Driver])
		}
		if amdtemp.Attach(k, log) {
			k.UseDriver("amdtemp", amdtemp.Version)
		}
		listIdle(log)
		tellPCI(k)
		k.AddClock()
		if after != nil {
			after(k)
		}
	})
	powerDown()
	for _, d := range shim.Devices() {
		fmt.Printf("COOKIE-%s virtio %#x id=%d intid=%d irqs=%d\n", tag, d.PA, d.ID, d.INTID, shim.DevIRQs(d.PA))
	}
	if st != nil {
		fmt.Printf("COOKIE-%s net rx=%d tx=%d retransmits=%d resets=%d dropped=%d bad_checksum=%d arp=%d\n",
			tag, st.Stats.RxFrames, st.Stats.TxFrames, st.Stats.TCPRetransmits, st.Stats.TCPResets, st.Stats.Dropped, st.Stats.BadChecksum, st.Stats.ARPRequests)
	}
	for i, b := range blks {
		fmt.Printf("COOKIE-%s disk%d reads=%d writes=%d flushes=%d dma_pages=%d\n", tag, i, b.Reads, b.Writes, b.Flushes, shim.DMAPages())
	}
}
