package usb

import (
	"encoding/binary"
	"fmt"
	"maps"

	"cookie/kernel/linux"
)

// What /sys/devices says about USB devices, with Linux's names. Not there:
// the controllers' own hubs (usb1...), and the numbers of nodes in
// /dev/bus/usb, as there are none.

// linuxDrivers are Linux's names for the drivers of interface f.
func linuxDriver(d *Device, f *Interface) string {
	switch {
	case f.Class == classHub:
		return "hub"
	case f.Class == classHID:
		return "usbhid"
	case isStorage(f):
		return "usb-storage"
	case f.Class == classVideo:
		return "uvcvideo"
	}
	if ctl, data := findNet(d.Interfaces); ctl != nil && (f.Number == ctl.Number || f.Number == data.Number) {
		if ctl.Sub == 0x0d {
			return "cdc_ncm"
		}
		return "cdc_ether"
	}
	return ""
}

var speeds = map[int]string{speedLow: "1.5", speedFull: "12", speedHigh: "480", speedSuper: "5000", speedSuper + 1: "10000", speedSuper + 2: "10000", speedSuper + 3: "20000"}

// tell makes the device known, with its interfaces.
func (d *Device) tell(k *linux.Kernel) {
	h, b := d.h, d.desc
	h.mu.Lock()
	bus, _ := d.bus()
	h.numbers[bus&1] = max(h.numbers[bus&1], 1) + 1 // (1: the controller's own hub)
	number := h.numbers[bus&1]
	h.mu.Unlock()
	usb := binary.LittleEndian.Uint16(b[2:])
	bcd := func(v uint16) string { return fmt.Sprintf("%x.%02x", v>>8, v&0xff) }
	p := d.sysPath(0)
	p = p[:len(p)-1]
	name := p[len(p)-1]
	product, typ := fmt.Sprintf("PRODUCT=%x/%x/%x", d.Vendor, d.Product, d.Release), fmt.Sprintf("TYPE=%d/%d/%d", b[4], b[5], b[6])
	a := map[string]string{
		"idVendor": fmt.Sprintf("%04x", d.Vendor), "idProduct": fmt.Sprintf("%04x", d.Product), "bcdDevice": fmt.Sprintf("%04x", d.Release),
		"bDeviceClass": fmt.Sprintf("%02x", b[4]), "bDeviceSubClass": fmt.Sprintf("%02x", b[5]), "bDeviceProtocol": fmt.Sprintf("%02x", b[6]),
		"bMaxPacketSize0": fmt.Sprint(b[7]), "bNumConfigurations": fmt.Sprint(b[17]), "version": fmt.Sprintf("%5s", bcd(usb)), "speed": speeds[d.speed],
		"busnum": fmt.Sprint(bus), "devnum": fmt.Sprint(number), "devpath": name[len(fmt.Sprint(bus))+1:],
	}
	maps.DeleteFunc(a, func(_, v string) bool { return v == "" })
	for n, v := range map[string]string{"manufacturer": d.Maker, "product": d.Name, "serial": d.Serial} {
		if v != "" {
			a[n] = v
		}
	}
	k.AddDevice(linux.SysDevice{Path: p, Bus: "usb", Driver: "usb", Attrs: a,
		Env: []string{"DEVTYPE=usb_device", product, typ, fmt.Sprintf("BUSNUM=%03d", bus), fmt.Sprintf("DEVNUM=%03d", number)}})
	for i := range d.Interfaces {
		f := &d.Interfaces[i]
		if f.Setting != 0 {
			continue
		}
		x := func(v uint8) string { return fmt.Sprintf("%02x", v) }
		k.AddDevice(linux.SysDevice{Path: d.sysPath(f.Number), Bus: "usb", Driver: linuxDriver(d, f),
			Attrs: map[string]string{"bInterfaceNumber": x(f.Number), "bInterfaceClass": x(f.Class), "bInterfaceSubClass": x(f.Sub), "bInterfaceProtocol": x(f.Proto),
				"bAlternateSetting": fmt.Sprintf("%2d", f.Setting), "bNumEndpoints": x(uint8(len(f.Endpoints)))},
			Env: []string{"DEVTYPE=usb_interface", product, typ, fmt.Sprintf("INTERFACE=%d/%d/%d", f.Class, f.Sub, f.Proto),
				fmt.Sprintf("MODALIAS=usb:v%04Xp%04Xd%04Xdc%02Xdsc%02Xdp%02Xic%02Xisc%02Xip%02Xin%02X", d.Vendor, d.Product, d.Release, b[4], b[5], b[6], f.Class, f.Sub, f.Proto, f.Number)}})
	}
}
