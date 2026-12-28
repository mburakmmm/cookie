package linux

import (
	"fmt"
	"strings"
	"sync/atomic"

	knet "cookie/kernel/net"
)

// NIC is a network card that a driver has given the kernel. The kernel has
// one interface, eth0 (index 2): the first card is it, the others wait
// until it is taken out.
type NIC struct {
	k      *Kernel
	link   knet.Link
	mac    [6]byte
	info   NICInfo
	on     bool // carrier
	active atomic.Bool
}

// NICInfo is what /sys says about a card.
type NICInfo struct {
	Path   []string          // below /sys/devices, from the bus to the device
	Attrs  map[string]string // the device's files
	Speed  int               // Mbit/s; 0: unknown
	Duplex string            // "": unknown
}

// AddNIC registers a card, whose cable is plugged in. link.Send must not
// wait for long.
func (k *Kernel) AddNIC(link knet.Link, mac [6]byte, info NICInfo) *NIC {
	n := &NIC{k: k, link: link, mac: mac, info: info, on: true}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.nics = append(k.nics, n)
	if len(k.nics) == 1 {
		k.useNIC(n)
	} else {
		fmt.Fprintf(k.log, "[linux] a second network card, %x: not used while eth0 is there\n", mac)
	}
	return n
}

// Input takes a frame that arrived; it is only read during the call.
func (n *NIC) Input(frame []byte) {
	if n.active.Load() {
		n.k.net.Input(frame)
	}
}

// Carrier says whether the cable is plugged in, and how fast it is.
func (n *NIC) Carrier(on bool, speed int, duplex string) {
	k := n.k
	k.mu.Lock()
	defer k.mu.Unlock()
	changed := on != n.on
	n.on, n.info.Speed, n.info.Duplex = on, speed, duplex
	if n.active.Load() && changed {
		k.net.SetCarrier(on)
		k.nlLinkChanged(rtmNewlink)
	}
}

// Remove: the card is gone.
func (n *NIC) Remove() {
	k := n.k
	k.mu.Lock()
	defer k.mu.Unlock()
	for i, x := range k.nics {
		if x == n {
			k.nics = append(k.nics[:i:i], k.nics[i+1:]...)
		}
	}
	if !n.active.Swap(false) {
		return
	}
	k.net.SetLink(nil, [6]byte{})
	k.nlLinkChanged(rtmDellink)
	k.netNIC = false
	k.sysNICs(n, nil)
	if len(k.nics) > 0 {
		k.useNIC(k.nics[0])
	} else {
		k.anyChangedLocked()
	}
}

func (k *Kernel) useNIC(n *NIC) {
	k.net.SetLink(n.link, n.mac)
	k.net.SetCarrier(n.on)
	k.netNIC = true
	n.active.Store(true)
	k.sysNICs(nil, n)
	k.nlLinkChanged(rtmNewlink)
	k.anyChangedLocked()
}

func (k *Kernel) nlLinkChanged(typ uint16) {
	k.nlNotify(rtmgrpLink, func(s, p uint32) []byte { return k.nlLinkMsg(typ, 0, s, p, 2) })
}

// sysNICs changes the mounted /sys: old goes, now comes.
func (k *Kernel) sysNICs(old, now *NIC) {
	for _, m := range k.mounts {
		if m.fstype != "sysfs" || m.root.ents["class"] == nil {
			continue
		}
		dev, class := m.root.ents["devices"], m.root.ents["class"].ents["net"]
		if old != nil && class.ents["eth0"] != nil {
			k.fs.unlink(class, "eth0")
			k.fs.unlink(dev, old.info.Path[0])
		}
		if now != nil && len(now.info.Path) > 0 {
			d, c := k.sysEth(now)
			k.fs.link(dev, now.info.Path[0], d)
			k.fs.link(class, "eth0", c)
		}
	}
}

// sysEth makes the card's directory below /sys/devices (the first part of
// its path) and the link to it in /sys/class/net.
func (k *Kernel) sysEth(n *NIC) (dev, class *inode) {
	link := func(to string) *inode { return k.dynLink(func(*Kernel, *Process) string { return to }) }
	p := n.info.Path
	eth := k.sysNetDev(2, map[string]*inode{"subsystem": link(strings.Repeat("../", len(p)+3) + "class/net"), "device": link("../../../" + p[len(p)-1])})
	ents := map[string]*inode{"net": k.staticDir(map[string]*inode{"eth0": eth})}
	for name, v := range n.info.Attrs {
		ents[name] = k.dynFile(func(*Kernel, *Process) string { return v + "\n" }, 0444)
	}
	dev = k.staticDir(ents)
	for i := len(p) - 1; i > 0; i-- {
		dev = k.staticDir(map[string]*inode{p[i]: dev})
	}
	return dev, link("../../devices/" + strings.Join(p, "/") + "/net/eth0")
}
