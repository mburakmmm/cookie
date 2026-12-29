package linux

import (
	"strconv"
	"strings"
	"sync"
)

// Backlight is the light behind a screen, as a driver knows it: programs see
// /sys/class/backlight/NAME, with the files of Linux
// (Documentation/ABI/stable/sysfs-class-backlight).
type Backlight struct {
	Name string
	Kind string   // "raw": the chip itself; "firmware": ACPI
	Path []string // of the device it belongs to, below /sys/devices
	Max  int
	Get  func() int  // what it is, 0 to Max; -1: not known
	Set  func(v int) // may take its time; never called twice at once
	Off  bool        // Set(-1) puts it out altogether
}

type backlight struct {
	Backlight
	mu    sync.Mutex
	level int
	power int  // 0 on, 4 off
	dark  bool // the machine sleeps
	poke  chan struct{}
}

func (b *backlight) want() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	switch {
	case (b.power != 0 || b.dark) && b.Off:
		return -1
	case b.dark:
		return 0
	}
	return b.level
}

func (b *backlight) set(f func()) {
	b.mu.Lock()
	f()
	b.mu.Unlock()
	select {
	case b.poke <- struct{}{}:
	default:
	}
}

// AddBacklight makes b known.
func (k *Kernel) AddBacklight(def Backlight) {
	b := &backlight{Backlight: def, poke: make(chan struct{}, 1)}
	b.level = max(0, min(b.Max, b.Get()))
	go func() { // outside of the program's call: firmware can be slow
		now := b.level
		for range b.poke {
			if v := b.want(); v != now {
				b.Set(v)
				now = v
			}
		}
	}()
	d := SysDevice{Path: append(append([]string{}, def.Path...), "backlight", def.Name), Class: "backlight",
		Attrs: map[string]string{"max_brightness": strconv.Itoa(b.Max), "type": b.Kind, "scale": "unknown"}}
	number := func(v *int) func() string {
		return func() string {
			b.mu.Lock()
			defer b.mu.Unlock()
			return strconv.Itoa(*v)
		}
	}
	d.Live = map[string]func() string{"brightness": number(&b.level), "bl_power": number(&b.power), "actual_brightness": func() string {
		if v := b.Get(); v >= 0 {
			return strconv.Itoa(v)
		}
		return number(&b.level)()
	}}
	d.Store = map[string]func(s string) int64{
		"brightness": func(s string) int64 {
			v, err := strconv.ParseUint(s, 0, 31)
			if err != nil {
				return -EINVAL
			}
			defer k.uevent("change", &d, "SOURCE=sysfs") // (as Linux, also if it is too much)
			if int(v) > b.Max {
				return -EINVAL
			}
			b.set(func() { b.level = int(v) })
			return 0
		},
		"bl_power": func(s string) int64 {
			v, err := strconv.ParseUint(s, 0, 31)
			if err != nil || v > 4 {
				return -EINVAL
			}
			b.set(func() { b.power = int(v) })
			return 0
		},
	}
	k.mu.Lock()
	k.lights = append(k.lights, b)
	k.mu.Unlock()
	k.AddDevice(d)
}

// darken puts every light out, or on again as it was: for sleeping.
func (k *Kernel) darken(on bool) {
	for _, b := range k.lights {
		b.set(func() { b.dark = on })
	}
}

// storeFile is a file of /sys that can be written, one value at a time.
func (k *Kernel) storeFile(d *SysDevice, name string, gen func(k *Kernel, p *Process) string) *inode {
	f := d.Store[name] // (the kernel is locked while it runs)
	return k.sysctl(gen, func(k *Kernel, _ *Thread, b []byte) int64 {
		if len(b) == 0 {
			return 0
		}
		if r := f(strings.TrimSpace(string(b))); r != 0 {
			return r
		}
		return int64(len(b))
	})
}
