package usb

import (
	"io"

	"cookie/kernel/linux"
)

// Attach starts the machine's controllers; what is on them, now or later,
// becomes the kernel's.
func Attach(k *linux.Kernel, log io.Writer) []*Host {
	return Start(log, func(d *Device, f *Interface) bool {
		var err error
		switch {
		case f.Class == classHID:
			err = startHID(k, d, f)
		case f.Class == classStorage && f.Sub == 6 && f.Proto == 0x50:
			err = startStorage(k, d, f)
		default:
			return false
		}
		if err != nil {
			d.h.logf("%s: %v", d.path, err)
		}
		return true
	})
}
