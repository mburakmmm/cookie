// Command touchpad runs the kernel's touchpad driver as a program on Linux,
// on the real hardware: through /dev/mem, after Linux's own driver was told
// to let go of the I2C controller. What needs the kernel, the interrupt, is
// replaced by asking the pin; the GPIO controller stays Linux's and is only
// read. For root:
//
//	echo i2c-ELAN0504:01 > /sys/bus/i2c/drivers/i2c_hid_acpi/unbind
//	echo AMDI0010:03 > /sys/bus/platform/drivers/i2c_designware/unbind
//	touchpad [seconds]
package main

import (
	"fmt"
	"os"
	"strconv"
	"syscall"
	"time"
	"unsafe"

	"cookie/kernel/touchpad"
)

func main() {
	dsdt, err := os.ReadFile("/sys/firmware/acpi/tables/DSDT")
	if err != nil {
		fmt.Println("FAIL", err)
		os.Exit(1)
	}
	place, ok := touchpad.Find(dsdt)
	fmt.Printf("%v %+v\n", ok, place)
	if !ok || len(os.Args) < 2 {
		return
	}
	seconds, _ := strconv.Atoi(os.Args[1])
	mem, err := syscall.Open("/dev/mem", syscall.O_RDWR|syscall.O_SYNC, 0)
	if err != nil {
		fmt.Println("FAIL", err)
		os.Exit(1)
	}
	start := time.Now()
	p, err := touchpad.Open(place, func(pa, size uintptr) (uintptr, bool) {
		base := pa &^ 4095
		b, err := syscall.Mmap(mem, int64(base), int((pa+size-base+4095)&^4095), syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED)
		if err != nil {
			fmt.Println("mmap", err)
			return 0, false
		}
		return uintptr(unsafe.Pointer(&b[0])) + pa - base, true
	}, os.Stdout)
	if err != nil {
		fmt.Println("FAIL", err)
		os.Exit(1)
	}
	fmt.Printf("open after %v: %+v\n", time.Since(start).Round(time.Millisecond), p.Device())
	line, packets, reads := "", 0, 0
	var busy time.Duration
	p.Listen(func(typ, code uint16, v int32) {
		if typ != 0 {
			line += fmt.Sprintf(" %d/%x/%d", typ, code, v)
			return
		}
		if packets++; packets <= 400 {
			fmt.Printf("%7.3f%s\n", time.Since(start).Seconds(), line)
		}
		line = ""
	})
	last := time.Now()
	for time.Since(start) < time.Duration(seconds)*time.Second {
		if t := time.Now(); p.Take() {
			last = time.Now()
			busy += last.Sub(t)
			reads++
		} else if time.Since(last) > 100*time.Millisecond {
			p.Quiet()
		}
		time.Sleep(time.Millisecond)
	}
	fmt.Printf("RES packets=%d reads=%d bad=%d each=%v\n", packets, reads, p.Bad, busy/time.Duration(max(reads, 1)))
}
