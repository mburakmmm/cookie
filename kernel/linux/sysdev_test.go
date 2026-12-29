package linux

import (
	"slices"
	"strings"
	"testing"

	knet "cookie/kernel/net"
)

func TestDevices(t *testing.T) {
	k, th := testKernel(t)
	root := k.sysRoot(k.net)
	k.mounts = append(k.mounts, &mount{fstype: "sysfs", root: root})
	n, e := k.newNetlink(th, sockDgram, netlinkUevent)
	if e != 0 || n.bind(th, []byte{afNetlink, 0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0}) != 0 {
		t.Fatal("no socket", e)
	}
	told := func() (l []string) {
		for _, d := range n.q {
			l = append(l, strings.Split(string(d), "\x00")[0])
		}
		n.q, n.held = nil, 0
		return
	}
	at := func(root *inode, p string) *inode {
		for _, c := range strings.Split(p, "/") {
			if root = root.ents[c]; root == nil {
				return nil
			}
		}
		return root
	}
	usb := []string{"pci0000:00", "0000:00:03.0", "usb1", "1-3"}
	k.AddDevice(SysDevice{Path: usb, Bus: "usb", Driver: "usb", Attrs: map[string]string{"product": "a\nb\x00c\xff"}})
	if s := at(root, "devices/pci0000:00/0000:00:03.0/usb1/1-3/product").gen(k, nil); s != "abc\n" {
		t.Errorf("product %q", s)
	}
	d := &ramDisk{make([]byte, 1<<20)}
	if n := k.AddSCSIDisk(d, DiskInfo{Path: append(slices.Clone(usb), "1-3:1.0"), Vendor: "V", Model: "M", Removable: true}); n != "sda" {
		t.Fatal(n)
	}
	disk := "devices/pci0000:00/0000:00:03.0/usb1/1-3/1-3:1.0/host0/target0:0:0/0:0:0:0/block/sda"
	if l := told(); len(l) != 3 || l[0] != "add@/devices/pci0000:00/0000:00:03.0/usb1/1-3" || l[2] != "add@/"+disk {
		t.Errorf("told %q", l)
	}
	for _, r := range []*inode{root, k.sysRoot(k.net)} { // the live one and a new one
		for p, want := range map[string]string{disk + "/size": "2048\n", disk + "/removable": "1\n", disk + "/ro": "0\n", disk + "/dev": "8:0\n"} {
			if i := at(r, p); i == nil || i.gen(k, nil) != want {
				t.Errorf("%s: %v", p, i)
			}
		}
		for p, want := range map[string]string{"block/sda": "../" + disk, "class/block/sda": "../../" + disk, "dev/block/8:0": "../../" + disk,
			disk + "/subsystem": strings.Repeat("../", 11) + "class/block", disk + "/device": "../../../0:0:0:0"} {
			if i := at(r, p); i == nil || i.genLink(k, nil) != want {
				t.Errorf("%s: %v", p, i)
			}
		}
	}
	k.RemoveDevice(usb)
	k.RemoveDisk(d) // the driver of the disk notices later
	if l := told(); len(l) != 3 || l[0] != "remove@/"+disk || l[2] != "remove@/devices/pci0000:00/0000:00:03.0/usb1/1-3" {
		t.Errorf("told %q", l)
	}
	for _, p := range []string{"block/sda", "class/block/sda", "dev/block/8:0", "bus/usb/devices/1-3", "bus/scsi/devices/0:0:0:0", "devices/pci0000:00"} {
		if at(root, p) != nil {
			t.Errorf("%s is still there", p)
		}
	}
	if at(root, "bus/usb/devices") == nil || len(k.sysDevs) != 0 {
		t.Error("too much or too little is gone", len(k.sysDevs))
	}
	if n.send(th, []byte("x"), nil) != -EOPNOTSUPP {
		t.Error("a program may send")
	}
	// A disk alone goes with what was made for it.
	k.AddNVMeDisk(d, 0, 1, DiskInfo{Path: []string{"pci0000:00", "0000:01:00.0"}, Model: "N"})
	if at(root, "class/nvme/nvme0") == nil || at(root, "block/nvme0n1") == nil {
		t.Error("no NVMe disk")
	}
	k.RemoveDisk(d)
	if len(k.sysDevs) != 0 || at(root, "class/nvme/nvme0") != nil {
		t.Error("the NVMe controller is still there")
	}
}

// A network card lies among the other devices of its bus: neither its coming
// nor its going may touch them.
func TestDevicesNIC(t *testing.T) {
	for _, first := range []string{"device", "card"} { // what goes first
		k, _ := testKernel(t)
		k.net = &netNS{k: k, Stack: knet.New(&nopLink{}, [6]byte{})}
		root := k.sysRoot(k.net)
		k.mounts = append(k.mounts, &mount{fstype: "sysfs", root: root})
		hub := []string{"pci0000:00", "0000:00:03.0", "usb1"}
		dev := append(slices.Clone(hub), "1-3")
		itf := append(slices.Clone(dev), "1-3:1.0")
		k.AddDevice(SysDevice{Path: hub[:2], Bus: "pci"})
		k.AddDevice(SysDevice{Path: dev, Bus: "usb"})
		k.AddDevice(SysDevice{Path: itf, Bus: "usb", Attrs: map[string]string{"own": "1"}})
		n := k.AddNIC(&nopLink{}, [6]byte{2, 0, 0, 0, 0, 1}, NICInfo{Path: itf, Attrs: map[string]string{"own": "2", "more": "3"}})
		at := "devices/" + strings.Join(itf, "/")
		for _, r := range []*inode{root, k.sysRoot(k.net)} {
			if sysAt(r, at+"/net/eth0/address") == nil || sysAt(r, "class/net/eth0") == nil || sysAt(r, at+"/more") == nil || sysAt(r, at+"/own").gen(k, nil) != "1\n" {
				t.Error("the card is not where it belongs")
			}
		}
		if first == "device" {
			k.RemoveDevice(dev)
			n.Remove()
		} else {
			n.Remove()
			if sysAt(root, at+"/own") == nil || sysAt(root, at+"/more") != nil || sysAt(root, at+"/net") != nil {
				t.Error("the device did not stay as it was")
			}
			k.RemoveDevice(dev)
		}
		if sysAt(root, "class/net/eth0") != nil || sysAt(root, "devices/pci0000:00/0000:00:03.0/usb1") != nil || sysAt(root, "devices/pci0000:00/0000:00:03.0/uevent") == nil {
			t.Error(first, "first: wrong things are left")
		}
	}
}
