package linux

import (
	"fmt"
	"strings"
	"sync/atomic"

	knet "cookie/kernel/net"
)

// NIC is a network card that a driver has given the kernel. The kernel has
// one interface, eth0 (index 2), and one of the cards is it: the first, until
// it has no cable (or, with Wi-Fi, no network) and another has.
type NIC struct {
	k       *Kernel
	link    knet.Link
	mac     [6]byte
	info    NICInfo
	on      bool  // carrier
	wifi    *wifi // nil: it has a cable
	changes int   // of the carrier
	active  atomic.Bool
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
	n := &NIC{k: k, link: link, mac: mac, info: info, on: true, changes: 1}
	k.mu.Lock()
	defer k.mu.Unlock()
	k.addNIC(n)
	return n
}

func (k *Kernel) addNIC(n *NIC) {
	k.nics = append(k.nics, n)
	k.pickNIC()
	if !n.active.Load() {
		fmt.Fprintf(k.log, "[linux] another network card, %x: it is used when eth0 has no connection\n", n.mac)
	}
}

// pickNIC makes the right card eth0.
func (k *Kernel) pickNIC() {
	var now, best *NIC
	for _, n := range k.nics {
		if n.active.Load() {
			now = n
		}
		if n.on && (best == nil || best.wifi != nil && n.wifi == nil) {
			best = n
		}
	}
	switch {
	case now != nil && (now.on || best == nil):
		return
	case best == nil && len(k.nics) > 0:
		best = k.nics[0]
	}
	if now != nil {
		k.dropNIC(now)
	}
	if best != nil {
		k.useNIC(best)
	} else {
		k.anyChangedLocked()
	}
}

// Input takes a frame that arrived; it is only read during the call.
func (n *NIC) Input(frame []byte) {
	if n.active.Load() {
		n.k.net.Input(frame)
	}
}

// Begin says that a card has several frames at once, until End.
func (n *NIC) Begin() {
	if n.active.Load() {
		n.k.net.Begin()
	}
}

// End is the end of what Begin began. (Also if the card has changed since.)
func (n *NIC) End() { n.k.net.End() }

// Room: the card, which has answered net.ErrBusy, has room again.
func (n *NIC) Room() {
	if n.active.Load() {
		n.k.net.Room()
	}
}

// Carrier says whether the cable is plugged in, and how fast it is.
func (n *NIC) Carrier(on bool, speed int, duplex string) {
	n.k.mu.Lock()
	defer n.k.mu.Unlock()
	n.carrier(on, speed, duplex)
}

func (n *NIC) carrier(on bool, speed int, duplex string) {
	k := n.k
	changed := on != n.on
	n.on, n.info.Speed, n.info.Duplex = on, speed, duplex
	if !changed {
		return
	}
	n.changes++
	if n.active.Load() {
		k.net.SetCarrier(on)
		k.nlLinkChanged(rtmNewlink)
	}
	k.pickNIC()
	k.anyChangedLocked()
}

// Remove: the card is gone.
func (n *NIC) Remove() {
	k := n.k
	k.mu.Lock()
	defer k.mu.Unlock()
	for i, x := range k.nics {
		if x == n {
			k.nics = append(k.nics[:i:i], k.nics[i+1:]...)
			break
		}
	}
	if n.wifi != nil {
		k.wifiEnd(n.wifi)
	}
	if n.active.Load() {
		k.dropNIC(n)
		k.pickNIC()
		k.anyChangedLocked()
	}
}

func (k *Kernel) dropNIC(n *NIC) {
	n.active.Store(false)
	k.net.SetLink(nil, [6]byte{})
	k.nlLinkChanged(rtmDellink)
	k.netNIC = false
	k.sysNICs(n, nil)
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

// activeNIC is the card that is eth0, if there is one.
func (k *Kernel) activeNIC() *NIC {
	for _, n := range k.nics {
		if n.active.Load() {
			return n
		}
	}
	return nil
}
