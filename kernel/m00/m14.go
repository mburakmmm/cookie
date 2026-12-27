package main

// M14 guest mode: what drivers of real hardware stand on. The machine has
// QEMU's "edu" devices (docs/specs/edu.rst), some behind bridges: each
// raises an MSI and moves data by DMA.

import (
	"fmt"
	"sync/atomic"
	"time"
	"unsafe"

	"cookie/arch"
	"cookie/shim"
)

// listPCI says what the machine consists of: the first thing to know about
// one that does not work.
func listPCI() {
	for _, d := range shim.PCIDevices() {
		fmt.Printf("[pci] %v\n", d)
	}
}

func runM14() {
	listPCI()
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
