package linux

import (
	"fmt"

	"cookie/shim"
)

// The terminals as devices (/sys/class/tty): what udev and the programs that
// put a login on every console look for.

// serialTTY is the serial line that is the console, by its name on Linux.
func serialTTY() (string, uint32) {
	if !shim.SerialPort() {
		return "", 0
	}
	return serialName, serialRdev
}

func (k *Kernel) ttyDevices() {
	add := func(path []string, name string, rdev uint32, live map[string]func() string) {
		env := []string{fmt.Sprintf("MAJOR=%d", rdev>>8), fmt.Sprintf("MINOR=%d", rdev&0xff), "DEVNAME=" + name}
		if name == "tty" || name == "ptmx" {
			env = append(env, "DEVMODE=0666")
		}
		k.AddDevice(SysDevice{Path: append(path, "tty", name), Class: "tty", Live: live, Attrs: map[string]string{"dev": fmt.Sprintf("%d:%d", rdev>>8, rdev&0xff)}, Env: env})
	}
	virtual := []string{"virtual"}
	name, rdev := serialTTY()
	add(virtual[:1:1], "console", 5<<8|1, map[string]func() string{"active": func() string {
		if name == "" {
			return sysEmpty
		}
		return name
	}})
	add(virtual[:1:1], "tty", 5<<8, nil)
	add(virtual[:1:1], "ptmx", 5<<8|2, nil)
	for _, d := range []struct {
		name  string
		minor int
		mode  string
	}{{"null", 3, "0666"}, {"zero", 5, "0666"}, {"full", 7, "0666"}, {"random", 8, "0666"}, {"urandom", 9, "0666"}} {
		k.AddDevice(SysDevice{Path: []string{"virtual", "mem", d.name}, Class: "mem", Attrs: map[string]string{"dev": fmt.Sprintf("1:%d", d.minor)},
			Env: []string{"MAJOR=1", fmt.Sprintf("MINOR=%d", d.minor), "DEVNAME=" + d.name, "DEVMODE=" + d.mode}})
	}
	if name != "" {
		add([]string{"platform", "serial0"}, name, rdev, nil)
	}
}
