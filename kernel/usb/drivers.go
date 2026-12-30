package usb

import (
	"io"

	"cookie/kernel/linux"
)

// Attach starts the machine's controllers; what is on them, now or later,
// becomes the kernel's.
func Attach(k *linux.Kernel, log io.Writer) []*Host {
	return Start(log, func(d *Device) func() {
		d.tell(k)
		p := d.sysPath(0)
		return func() { k.RemoveDevice(p[:len(p)-1]) }
	}, func(d *Device, f *Interface) bool {
		var err error
		switch {
		case f.Class == classHID:
			err = startHID(k, d, f)
		case isBluetooth(f):
			err = startBluetooth(k, d, f)
		case isStorage(f):
			err = startStorage(k, d, f)
		case f.Class == classVideo:
			if f.Sub == videoControl {
				err = startCamera(k, d, f)
			}
		case f.Class == classComm || f.Class == classData:
			ctl, data := findNet(d.Interfaces)
			if ctl == nil || f != ctl && f.Number != data.Number {
				return false
			}
			if f == ctl {
				err = startNet(k, d)
			}
		default:
			return false
		}
		if err != nil {
			d.h.logf("%s: %v", d.path, err)
		}
		return true
	})
}
