package main

// M14 guest mode: what drivers of real hardware stand on. The machine has
// QEMU's "edu" devices (docs/specs/edu.rst), some behind bridges: each
// raises an MSI and moves data by DMA.

import (
	"fmt"
	"io"
	"os"
	"sync/atomic"
	"time"
	"unsafe"

	"cookie/arch"
	"cookie/kernel/linux"
	"cookie/shim"
)

// listPCI says what the machine consists of: the first thing to know about
// one that does not work.
func listPCI(log io.Writer) {
	for _, d := range shim.PCIDevices() {
		fmt.Fprintf(log, "[pci] %v %s\n", d, pciKind(d.Class))
	}
}

// listIdle says what no driver took, after all have looked: what does not
// work on this machine. (Bridges and the like need none.)
func listIdle(log io.Writer) {
	for _, d := range shim.PCIDevices() {
		switch c := d.Class >> 16; {
		case d.InUse() || c == 5 || c == 6 || c == 8 && d.Class>>8 != 0x0805 || c == 0xff && d.Vendor == 0x1af4:
		case c == 3:
			fmt.Fprintf(log, "[pci] %v %s: no driver; the picture is the firmware's\n", d, pciKind(d.Class))
		default:
			fmt.Fprintf(log, "[pci] %v %s: NO DRIVER\n", d, pciKind(d.Class))
		}
	}
}

// pciDrivers are the drivers of what is in use, by class and by vendor
// (class 0xffffff: any).
var pciDrivers = []struct {
	class, mask uint32
	vendor      uint16
	name        string
}{
	{0, 0, 0x1af4, "virtio-pci"}, {0x010601, 0xffffff, 0, "ahci"}, {0x010802, 0xffffff, 0, "nvme"}, {0x0c0330, 0xffffff, 0, "xhci_hcd"},
	{0x020000, 0xffff00, 0x8086, "intelnet"}, {0x028000, 0xffff00, 0x8086, "iwx"}, {0x088000, 0xffff00, 0x8086, "i6300esb"},
	{0x040300, 0xffff00, 0, "hda"},
}

// tellPCI shows the machine's functions in /sys/bus/pci/devices. The names of
// the drivers of Intel's network cards are Cookie's own.
func tellPCI(k *linux.Kernel) {
	for _, d := range shim.PCIDevices() {
		hex := func(n int, v any) string { return fmt.Sprintf("0x%0*x", n, v) }
		sv, sd := uint16(d.Subsystem), uint16(d.Subsystem>>16)
		s := linux.SysDevice{Path: append([]string{"pci0000:00"}, d.Path()...), Bus: "pci",
			Attrs: map[string]string{"vendor": hex(4, d.Vendor), "device": hex(4, d.Device), "class": hex(6, d.Class), "revision": hex(2, d.Revision),
				"subsystem_vendor": hex(4, sv), "subsystem_device": hex(4, sd)},
			Env: []string{fmt.Sprintf("PCI_CLASS=%X", d.Class), fmt.Sprintf("PCI_ID=%04X:%04X", d.Vendor, d.Device), fmt.Sprintf("PCI_SUBSYS_ID=%04X:%04X", sv, sd),
				"PCI_SLOT_NAME=0000:" + d.Name(), fmt.Sprintf("MODALIAS=pci:v%08Xd%08Xsv%08Xsd%08Xbc%02Xsc%02Xi%02X", d.Vendor, d.Device, sv, sd, d.Class>>16, d.Class>>8&0xff, d.Class&0xff)}}
		for _, p := range pciDrivers {
			if d.InUse() && d.Class&p.mask == p.class && (p.vendor == 0 || p.vendor == d.Vendor) {
				s.Driver = p.name
				break
			}
		}
		k.AddDevice(s)
	}
}

// pciKind names a class of devices (class, subclass, interface).
func pciKind(c uint32) string {
	for n := 24; n >= 8; n -= 8 { // the interface, else the subclass, else the class
		if s := pciKinds[c>>(24-n)|uint32(n)<<24]; s != "" {
			return s
		}
	}
	return "device of an unknown kind"
}

var pciKinds = map[uint32]string{
	24<<24 | 0x010601: "SATA (AHCI)", 24<<24 | 0x010802: "NVMe disk", 24<<24 | 0x0c0330: "USB (xHCI)", 24<<24 | 0x0c0320: "USB 2 (EHCI)",
	24<<24 | 0x0c0310: "USB 1 (OHCI)", 24<<24 | 0x0c0300: "USB 1 (UHCI)", 24<<24 | 0x0c0340: "USB4",
	16<<24 | 0x0101: "IDE disks", 16<<24 | 0x0104: "RAID disks", 16<<24 | 0x0106: "SATA", 16<<24 | 0x0107: "SAS disks", 16<<24 | 0x0108: "NVMe",
	16<<24 | 0x0200: "Ethernet", 16<<24 | 0x0280: "network (Wi-Fi)", 16<<24 | 0x0403: "sound", 16<<24 | 0x0401: "sound", 16<<24 | 0x0480: "sound processor",
	16<<24 | 0x0600: "host bridge", 16<<24 | 0x0601: "ISA bridge", 16<<24 | 0x0604: "PCI bridge", 16<<24 | 0x0805: "SD cards", 16<<24 | 0x0806: "IOMMU",
	16<<24 | 0x0c03: "USB", 16<<24 | 0x0c05: "SMBus", 16<<24 | 0x0d11: "Bluetooth", 16<<24 | 0x1080: "encryption",
	8<<24 | 0x01: "disk controller", 8<<24 | 0x02: "network", 8<<24 | 0x03: "display", 8<<24 | 0x04: "sound or video", 8<<24 | 0x05: "memory",
	8<<24 | 0x06: "bridge", 8<<24 | 0x07: "serial or modem", 8<<24 | 0x08: "system device", 8<<24 | 0x0c: "serial bus", 8<<24 | 0x0d: "radio",
	8<<24 | 0x10: "encryption", 8<<24 | 0x11: "signal processing", 8<<24 | 0x12: "accelerator", 8<<24 | 0x13: "instrumentation",
}

func runM14() {
	listPCI(os.Stdout)
	n := 0
	for _, d := range shim.PCIDevices() {
		if d.Vendor == 0x1234 && d.Device == 0x11e8 {
			n++
			err := testEdu(d)
			check("pci-edu-"+d.Name(), err == nil, fmt.Sprintf("err=%v", err))
		}
	}
	check("pci-edu-devices", n > 0, fmt.Sprintf("n=%d", n))
}

func testEdu(d shim.PCIDev) error {
	reg, size, ok := d.Map(0)
	if !ok || size != 1<<20 {
		return fmt.Errorf("BAR 0: %#x bytes, ok=%v", size, ok)
	}
	if v := arch.MMIORead32(reg); v&0xffff != 0xed {
		return fmt.Errorf("identification %#x", v)
	}
	if arch.MMIOWrite32(reg+4, 0x12345678); arch.MMIORead32(reg+4) != ^uint32(0x12345678) {
		return fmt.Errorf("the registers do not answer")
	}
	word := d.Open()
	if word == nil {
		return fmt.Errorf("no interrupt")
	}
	if d.Open() != nil {
		return fmt.Errorf("opened twice")
	}
	// wait: exactly one interrupt more, with the status the device says.
	wait := func(seen, status uint32) error {
		for t := time.Now(); atomic.LoadUint32(word) == seen; time.Sleep(time.Millisecond) {
			if time.Since(t) > 5*time.Second {
				return fmt.Errorf("no interrupt within 5 s (status %#x)", arch.MMIORead32(reg+0x24))
			}
		}
		got := arch.MMIORead32(reg + 0x24)
		arch.MMIOWrite32(reg+0x64, got)
		time.Sleep(5 * time.Millisecond)
		if n := atomic.LoadUint32(word) - seen; got != status || n != 1 {
			return fmt.Errorf("status %#x, not %#x; %d interrupts", got, status, n)
		}
		return nil
	}
	for i := uint32(1); i <= 20; i++ {
		seen := atomic.LoadUint32(word)
		arch.MMIOWrite32(reg+0x60, i)
		if err := wait(seen, i); err != nil {
			return fmt.Errorf("interrupt %d: %v", i, err)
		}
	}
	// A page to the device and back to another one.
	apa, ava := shim.DMAAlloc()
	bpa, bva := shim.DMAAlloc()
	if apa == 0 || bpa == 0 {
		return fmt.Errorf("no memory")
	}
	defer shim.DMAFree(apa)
	defer shim.DMAFree(bpa)
	a, b := unsafe.Slice((*byte)(unsafe.Pointer(ava)), shim.PageSize), unsafe.Slice((*byte)(unsafe.Pointer(bva)), shim.PageSize)
	pattern(uint64(d.PA), 0, a)
	for _, c := range []struct{ src, dst, cmd uintptr }{{apa, 0x40000, 1 | 4}, {0x40000, bpa, 1 | 2 | 4}} {
		seen := atomic.LoadUint32(word)
		for i, v := range []uintptr{c.src, c.dst, shim.PageSize, c.cmd} {
			*(*uint64)(unsafe.Pointer(reg + 0x80 + uintptr(i)*8)) = uint64(v)
			shim.Barrier()
		}
		if err := wait(seen, 0x100); err != nil {
			return fmt.Errorf("DMA: %v", err)
		}
	}
	if string(a) != string(b) {
		return fmt.Errorf("DMA: the data differs")
	}
	return nil
}
