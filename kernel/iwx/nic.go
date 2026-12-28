package iwx

import (
	"context"
	"fmt"

	"cookie/kernel/linux"
	"cookie/kernel/wlan"
	"cookie/shim"
)

// The card as the kernel sees it (linux.WiFiCard).

func (c *Card) Channels() []int {
	l := make([]int, len(c.allowed))
	for i, n := range c.allowed {
		l[i] = int(n)
	}
	return l
}

func (c *Card) Join(ctx context.Context, n wlan.Network, pmk [32]byte) error {
	return c.station.Join(ctx, n, pmk)
}

func (c *Card) Leave()   { c.station.Leave() }
func (c *Card) Up() bool { return !c.dead.Load() && c.station.Up() }

// attach prepares the way between the card and the kernel.
func (c *Card) attach() {
	c.station = wlan.NewStation(c, func(f []byte) {
		if n := c.nic.Load(); n != nil {
			n.Input(f)
		}
	}, func(err error) {
		if n := c.nic.Load(); n != nil {
			n.Lost(err)
		}
	})
}

// register makes it one of the kernel's cards, until it breaks.
func (c *Card) register(k *linux.Kernel, d *shim.PCIDev) {
	n := k.AddWiFi(c.station, c.Address, linux.NICInfo{Path: append([]string{"pci0000:00"}, d.Path()...),
		Attrs: map[string]string{"vendor": "0x8086", "device": fmt.Sprintf("%#04x", d.Device)}}, c)
	c.nic.Store(n)
	if c.dead.Load() {
		c.unregister()
	}
}

func (c *Card) unregister() {
	if n := c.nic.Swap(nil); n != nil {
		n.Remove()
	}
}
