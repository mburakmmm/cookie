package usb

import (
	"encoding/binary"
	"errors"
	"fmt"
	"strings"

	"cookie/kernel/linux"
)

// Keyboards, mice and tablets: what they say is made input by
// linux.AddHID.

const classHID = 3

func startHID(k *linux.Kernel, d *Device, f *Interface) error {
	version, length := uint16(0), 0
	for x := f.Extra; len(x) >= 2 && int(x[0]) >= 2 && int(x[0]) <= len(x); x = x[x[0]:] {
		if x[1] == 0x21 && x[0] >= 9 {
			version, length = binary.LittleEndian.Uint16(x[2:]), int(binary.LittleEndian.Uint16(x[7:]))
		}
	}
	if length == 0 || length > 4096 {
		return errors.New("usb: HID without a report descriptor")
	}
	b := make([]byte, length)
	n, err := d.Control(0x81, reqDescriptor, 0x22<<8, uint16(f.Number), b)
	if err != nil {
		return err
	}
	in := linux.InputDevice{Name: strings.TrimSpace(d.Maker + " " + d.Name), Phys: fmt.Sprintf("usb-0000:%s/input%d", d.path, f.Number),
		Uniq: d.Serial, ID: [4]uint16{3, d.Vendor, d.Product, version}}
	if in.Name == "" {
		in.Name = fmt.Sprintf("HID %04x:%04x", d.Vendor, d.Product)
	}
	ep := uint8(0)
	most := 0
	for _, e := range f.Endpoints {
		if ep == 0 && e.Kind == epInt && e.Address&dirIn != 0 {
			ep, most = e.Address, e.MaxPacket&0x7ff
		}
	}
	if ep == 0 {
		return errors.New("usb: HID without an interrupt endpoint")
	}
	if f.Sub == 1 {
		d.Control(0x21, 11, 1, uint16(f.Number), nil) // reports as described, not the BIOS's
	}
	d.Control(0x21, 10, 0, uint16(f.Number), nil) // a report only when something changes (few obey, none must)
	handle, remove, longest, err := k.AddHID(b[:n], in, func(report uint8, b []byte) error {
		_, err := d.Control(0x21, 9, 2<<8|uint16(report), uint16(f.Number), b)
		return err
	})
	if err != nil {
		return fmt.Errorf("usb: %w", err)
	}
	d.whenGone(remove)
	return d.Listen(ep, max(most, longest), 4, handle)
}
