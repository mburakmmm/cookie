package linux

import (
	"fmt"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	knet "cookie/kernel/net"
)

// /sys/class/net and the network devices below /sys/devices, where the
// links of the class point. All files are read-only here (on Linux root
// can also write mtu, flags, ifalias and others); netlink and the ioctls
// change the interfaces.

// netAttrErr marks a file whose read fails, as Linux's carrier, dormant,
// speed and duplex do with EINVAL while the interface is down.
const netAttrErr = "\x00EINVAL"

func (k *Kernel) sysNet(w *netNS, devices map[string]*inode) *inode {
	class := map[string]*inode{}
	link := func(to string) *inode { return k.dynLink(func(*Kernel, *Process) string { return to }) }
	devices["virtual"] = k.staticDir(map[string]*inode{"net": k.staticDir(map[string]*inode{
		"lo": k.sysNetDev(w, 1, map[string]*inode{"subsystem": link("../../../../class/net")})})})
	class["lo"] = link("../../devices/virtual/net/lo")
	classDir := k.staticDir(class)
	for _, d := range w.tuns {
		k.sysTunAt(devices["virtual"].ents["net"], classDir, d)
	}
	return classDir
}

func (k *Kernel) sysNetDev(w *netNS, idx int, ents map[string]*inode) *inode {
	lo := idx == 1
	tun := w.tunAt(idx)
	file := func(name, format string, get func(up bool) any) {
		ents[name] = k.dynFile(func(k *Kernel, _ *Process) string {
			_, _, _, up, loUp := w.Config()
			if lo {
				up = loUp
			}
			if tun != nil {
				up = tun.State().Up
			}
			v := get(up)
			if v == nil {
				return netAttrErr
			}
			return fmt.Sprintf(format+"\n", v)
		}, 0444)
	}
	is := func(name, format string, v any) { file(name, format, func(bool) any { return v }) }
	pick := func(a, b any) any { // for lo, for eth0
		if lo {
			return a
		}
		return b
	}
	whenUp := func(name, format string, v any) {
		file(name, format, func(up bool) any {
			if !up {
				return nil
			}
			return v
		})
	}
	mac, brd := "00:00:00:00:00:00", "00:00:00:00:00:00"
	if !lo {
		m := w.MAC
		mac, brd = fmt.Sprintf("%02x:%02x:%02x:%02x:%02x:%02x", m[0], m[1], m[2], m[3], m[4], m[5]), "ff:ff:ff:ff:ff:ff"
	}
	is("address", "%s", mac)
	is("broadcast", "%s", brd)
	is("addr_len", "%d", 6)
	is("addr_assign_type", "%d", 0)
	is("type", "%d", pick(arphrdLoopback, arphrdEther))
	is("mtu", "%d", pick(65536, 1500))
	is("tx_queue_len", "%d", 1000)
	is("ifindex", "%d", idx)
	is("iflink", "%d", idx)
	is("dev_id", "0x%x", 0)
	is("dev_port", "%d", 0)
	is("link_mode", "%d", 0)
	is("netdev_group", "%d", 0)
	is("uevent", "%s", fmt.Sprintf("INTERFACE=%s\nIFINDEX=%d", pick("lo", "eth0"), idx))
	nic := func() (speed any, duplex string) { // of the card at the time of the question
		n := k.activeNIC()
		if n == nil || n.info.Speed == 0 || !w.Carrier() {
			return -1, "unknown"
		}
		return n.info.Speed, n.info.Duplex
	}
	file("carrier_changes", "%d", func(bool) any {
		if n := k.activeNIC(); idx == 2 && n != nil {
			return n.changes
		}
		return 0
	})
	file("carrier", "%d", func(up bool) any {
		if !up {
			return nil
		}
		if idx == 2 && !w.Carrier() || tun != nil && !tun.State().Carrier {
			return 0
		}
		return 1
	})
	whenUp("dormant", "%d", 0)
	file("speed", "%d", func(up bool) any {
		if lo || !up {
			return nil
		}
		v, _ := nic()
		return v
	})
	file("duplex", "%s", func(up bool) any {
		if lo || !up {
			return nil
		}
		_, d := nic()
		return d
	})
	file("flags", "0x%x", func(up bool) any {
		f := pick(iffLoopback, iffBroadcast|iffMulticast).(int)
		if up {
			f |= iffUp
		}
		return f
	})
	file("operstate", "%s", func(up bool) any {
		if tun != nil {
			switch {
			case !up || !tun.State().Carrier:
				return "down"
			case tun.oper() == ifOperUp:
				return "up"
			}
			return "unknown"
		}
		if !up || !lo && !w.Carrier() {
			return "down"
		}
		return pick("unknown", "up")
	})
	stats := map[string]*inode{}
	for _, n := range []string{"collisions", "multicast", "rx_bytes", "rx_compressed", "rx_crc_errors", "rx_dropped", "rx_errors",
		"rx_fifo_errors", "rx_frame_errors", "rx_length_errors", "rx_missed_errors", "rx_nohandler", "rx_over_errors", "rx_packets",
		"tx_aborted_errors", "tx_bytes", "tx_carrier_errors", "tx_compressed", "tx_dropped", "tx_errors", "tx_fifo_errors",
		"tx_heartbeat_errors", "tx_packets", "tx_window_errors"} {
		stats[n] = k.dynFile(func(k *Kernel, _ *Process) string { // what is not counted here is 0
			eth, l := w.Traffic()
			c := eth
			if lo {
				c = l
			}
			if tun != nil {
				c = tun.State().Count
			}
			return fmt.Sprintln(map[string]uint64{"rx_bytes": c.RxBytes, "rx_dropped": c.RxDropped, "rx_packets": c.RxPackets,
				"tx_bytes": c.TxBytes, "tx_packets": c.TxPackets}[n])
		}, 0444)
	}
	ents["statistics"] = k.staticDir(stats)
	if tun != nil {
		put := func(name, format string, get func() any) {
			ents[name] = k.dynFile(func(*Kernel, *Process) string { return fmt.Sprintf(format, get()) }, 0444)
		}
		put("address", "%s\n", func() any { return "" }) // (it has none)
		put("broadcast", "%s\n", func() any { return "" })
		put("addr_len", "%d\n", func() any { return 0 })
		put("type", "%d\n", func() any { return tun.typ })
		put("mtu", "%d\n", func() any { return tun.State().MTU })
		put("tx_queue_len", "%d\n", func() any { return 500 })
		put("uevent", "%s\n", func() any { return fmt.Sprintf("INTERFACE=%s\nIFINDEX=%d", tun.name, idx) })
		put("flags", "0x%x\n", func() any { return tun.iff() &^ (iffRunning | iffLowerUp) })
		put("tun_flags", "0x%x\n", func() any {
			if tun.persist {
				return tun.flags | iffPersist
			}
			return tun.flags
		})
		put("owner", "%d\n", func() any { return tun.owner })
		put("group", "%d\n", func() any { return tun.group })
	}
	return k.staticDir(ents)
}

// procNetDev is /proc/net/dev.
func procNetDev(k *Kernel, p *Process) string {
	s := "Inter-|   Receive                                                |  Transmit\n" +
		" face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed\n"
	w := p.netw(k)
	line := func(name string, c knet.Counters) {
		s += fmt.Sprintf("%6s: %7d %7d    0 %4d    0     0          0         0 %8d %7d    0    0    0     0       0          0\n",
			name, c.RxBytes, c.RxPackets, c.RxDropped, c.TxBytes, c.TxPackets)
	}
	eth, lo := w.Traffic()
	line("lo", lo)
	if w.nic {
		line("eth0", eth)
	}
	for _, d := range w.tuns {
		line(d.name, d.State().Count)
	}
	return s
}

// sysctlIPv6 is /proc/sys/net/ipv6: conf has a directory for each interface
// that IPv6 is on, and it is on wherever its packets of 1280 bytes fit.
// "default" is what TUN interfaces begin with, and its secret the card's
// while that has none of its own; "all" sets every one.
func (k *Kernel) sysctlIPv6() *inode {
	num := func(n int) *inode {
		return k.dynFile(func(*Kernel, *Process) string { return fmt.Sprintln(n) }, 0444)
	}
	set := func(get func(w *netNS) int, put func(w *netNS, n int) int64) *inode {
		return k.sysctl(func(k *Kernel, p *Process) string { return fmt.Sprintln(get(p.netw(k))) }, func(k *Kernel, t *Thread, b []byte) int64 {
			n, err := strconv.Atoi(strings.TrimSpace(string(b)))
			if err != nil {
				return -EINVAL
			}
			if e := put(t.netw(k), n); e != 0 {
				return e
			}
			return int64(len(b))
		})
	}
	card := func(w *netNS) knet.Conf6 { c, _, _ := w.Conf6(); return c }
	mode := func(w *netNS, n int) { // eth0's
		w.SetConf6(func(c *knet.Conf6) {
			if n == knet.GenRandom && !w.own6 {
				c.Secret, w.own6 = knet.Any6, true // made by chance
			}
			c.GenMode = n
		})
	}
	list := func(k *Kernel, p *Process) []string {
		w := p.netw(k)
		l := []string{"all", "default", "lo"}
		if w.nic {
			l = append(l, "eth0")
		}
		for _, d := range w.tuns {
			if d.State().MTU >= knet.MinMTU6 {
				l = append(l, d.name)
			}
		}
		return l
	}
	conf := k.staticDir(nil)
	conf.dyn = &dynDir{list, func(k *Kernel, p *Process, name string) *inode {
		if !slices.Contains(list(k, p), name) {
			return nil
		}
		w := p.netw(k)
		_, hop, mtu := w.Conf6()
		l := map[string]*inode{"disable_policy": num(0), "forwarding": num(0), "use_tempaddr": num(0), "accept_ra": num(1), "autoconf": num(1), // (the policy is IPsec's, which there is none of)
			"hop_limit": num(64), "mtu": num(knet.MinMTU6)}
		for _, d := range w.tuns {
			if d.name == name {
				l["mtu"], l["addr_gen_mode"] = num(d.State().MTU), num(knet.GenRandom)
				l["disable_ipv6"] = set(func(*netNS) int { return b2i(d.off6) }, func(_ *netNS, n int) int64 { d.setOff6(n != 0); return 0 })
				return k.staticDir(l)
			}
		}
		switch name {
		case "all":
			l["disable_ipv6"] = set(func(w *netNS) int { return b2i(w.all6) }, func(w *netNS, n int) int64 {
				w.all6, w.def6.Off = n != 0, n != 0
				w.SetConf6(func(c *knet.Conf6) { c.Off, c.LoOff = n != 0, n != 0 })
				for _, d := range w.tuns {
					d.setOff6(n != 0)
				}
				return 0
			})
			return k.staticDir(l)
		case "lo":
			l["mtu"] = num(65536)
			l["disable_ipv6"] = set(func(w *netNS) int { return b2i(card(w).LoOff) }, func(w *netNS, n int) int64 {
				w.SetConf6(func(c *knet.Conf6) { c.LoOff = n != 0 })
				return 0
			})
			return k.staticDir(l)
		case "eth0":
			l["hop_limit"], l["mtu"] = num(hop), num(mtu)
			l["disable_ipv6"] = set(func(w *netNS) int { return b2i(card(w).Off) }, func(w *netNS, n int) int64 {
				w.SetConf6(func(c *knet.Conf6) { c.Off = n != 0 })
				return 0
			})
			l["addr_gen_mode"] = set(func(w *netNS) int { return card(w).GenMode }, func(w *netNS, n int) int64 {
				if n < 0 || n > knet.GenRandom || n == knet.GenStable && !w.own6 && w.def6.Secret.IsZero() {
					return -EINVAL
				}
				mode(w, n)
				return 0
			})
		case "default":
			l["disable_ipv6"] = set(func(w *netNS) int { return b2i(w.def6.Off) }, func(w *netNS, n int) int64 { w.def6.Off = n != 0; return 0 })
			l["addr_gen_mode"] = set(func(w *netNS) int { return w.def6.GenMode }, func(w *netNS, n int) int64 {
				if n < 0 || n > knet.GenRandom {
					return -EINVAL
				}
				w.def6.GenMode = n
				return 0
			})
		}
		l["stable_secret"] = k.sysctl(func(k *Kernel, p *Process) string {
			w := p.netw(k)
			x := w.def6.Secret
			if name == "eth0" {
				if x = card(w).Secret; !w.own6 {
					x = knet.Any6
				}
			}
			if x.IsZero() {
				return sysIO // none was given
			}
			return netip.AddrFrom16(x.As16()).StringExpanded() + "\n"
		}, func(k *Kernel, t *Thread, b []byte) int64 {
			a, err := netip.ParseAddr(strings.TrimSpace(string(b)))
			if err != nil || !a.Is6() || a.Zone() != "" || a.IsUnspecified() {
				return -EIO // (as Linux says it)
			}
			x, w := a.As16(), t.netw(k)
			if name == "eth0" {
				w.own6 = true
			} else {
				w.def6.Secret = knet.From16(x[:])
			}
			w.SetConf6(func(c *knet.Conf6) {
				if c.GenMode = knet.GenStable; name == "eth0" || !w.own6 {
					c.Secret = knet.From16(x[:])
				}
			})
			return int64(len(b))
		})
		l["stable_secret"].mode = sIFREG | 0600
		return k.staticDir(l)
	}, nil}
	return k.staticDir(map[string]*inode{"conf": conf})
}
