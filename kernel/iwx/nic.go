package iwx

import (
	"context"
	"errors"
	"fmt"

	"cookie/kernel/linux"
	"cookie/kernel/wlan"
	"cookie/shim"
)

// Connect gets the machine into the network of this name: into its access
// point that is heard best. The card is then the kernel's network card, until
// the network is lost or left.
func (c *Card) Connect(ctx context.Context, ssid, password string) error {
	l, err := c.Scan()
	if err != nil {
		return err
	}
	var best *wlan.Network
	for i, n := range l {
		if n.SSID == ssid && ssid != "" && (best == nil || n.Signal > best.Signal) {
			best = &l[i]
		}
	}
	if best == nil {
		return errors.New("no such network in reach")
	}
	var pmk [32]byte
	if best.Security != wlan.Open {
		if pmk, err = wlan.PMK(password, ssid); err != nil {
			return err
		}
	}
	c.Disconnect()
	if err := c.station.Join(ctx, *best, pmk); err != nil {
		return err
	}
	c.nicMu.Lock()
	defer c.nicMu.Unlock()
	c.logf("in a network, channel %d, %d dBm, %v", best.Channel, best.Signal, best.Security)
	if c.nic == nil && c.k != nil {
		c.nic = c.k.AddNIC(c.station, c.Address, c.info)
		c.input.Store(c.nic)
		if !c.station.Up() { // lost already
			c.removeNIC()
		}
	}
	return nil
}

// Disconnect leaves the network.
func (c *Card) Disconnect() {
	c.station.Leave()
	c.nicMu.Lock()
	defer c.nicMu.Unlock()
	c.removeNIC()
}

func (c *Card) removeNIC() {
	if c.nic != nil {
		c.input.Store(nil)
		c.nic.Remove()
		c.nic = nil
	}
}

func (c *Card) attach(k *linux.Kernel, d *shim.PCIDev) {
	c.k = k
	c.info = linux.NICInfo{Path: append([]string{"pci0000:00"}, d.Path()...),
		Attrs: map[string]string{"vendor": "0x8086", "device": fmt.Sprintf("%#04x", d.Device)}}
	c.station = wlan.NewStation(c, func(f []byte) {
		if n := c.input.Load(); n != nil {
			n.Input(f)
		}
	}, func(err error) {
		c.logf("%v", err)
		c.nicMu.Lock()
		defer c.nicMu.Unlock()
		if !c.station.Up() {
			c.removeNIC()
		}
	})
}
