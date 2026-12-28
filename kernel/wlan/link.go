package wlan

import "encoding/binary"

// Link is the way in which we talk with a network: what both sides can.
type Link struct {
	Width   int       // of the channel, MHz; 0: the old kind, 20 MHz with old rates
	Centre  int       // the middle of the channel, as a channel number
	VHT     bool      // 802.11ac, else 802.11n
	Codings [2]uint16 // that the network hears with one and with two streams
	Short   uint8     // widths at which a short pause between symbols is enough: bit 0 is 20 MHz
	Length  uint8     // it takes bundles of 8 KiB << Length
	Spacing uint8     // the time that it needs between their parts, as in its element
	LDPC    bool      // it knows the better code against errors
	STBC    bool      // it hears one stream that comes from two antennas
	Guard   bool      // others near it do not understand us: warn them
	Queues  [4]Queue  // background, usual, video, voice
}

// Queue says how long one kind of data waits for the air.
type Queue struct {
	Min, Max uint16 // a random time up to Min, which grows to Max
	Slots    uint8
	Hold     uint16 // how long one may keep the air, in units of 32 us
}

const (
	elementHTCaps, elementVHTCaps  = 45, 191
	elementVHT                     = 192
	elementSwitch, elementSwitch2  = 37, 60
	channels2GHz                   = 14
	wmm                            = "\x00\x50\xf2\x02"
	window                         = 64 // so many messages may be on their way at a time
	above, below                   = 1, 3
	mhz40                          = 1 << 1
	vhtMHz160                      = 1 << 2
	categoryBundles                = 3
	bundleAsk, bundleSay, bundleNo = 0, 1, 2
	statusDeclined                 = 37
)

// centre is the middle of the channel of the width in which channel lies:
// the wide ones have fixed places.
func centre(channel, width int) int {
	first, size := 36, width/5
	if channel >= 149 {
		first = 149
	}
	return first + (channel-first)/size*size + size/2 - 2
}

// link finds the best way to talk with n. widest gives the width that a
// channel may have here, 0 if it may not be used.
func (n *Network) link(widest func(channel int) int) (l Link) {
	var ht, htOp, vht, vhtOp, qos []byte
	elements(n.Elements, func(id byte, d []byte) {
		switch {
		case id == elementHTCaps && len(d) >= 26:
			ht = d
		case id == elementHT && len(d) >= 22:
			htOp = d
		case id == elementVHTCaps && len(d) >= 12:
			vht = d
		case id == elementVHT && len(d) >= 5:
			vhtOp = d
		case id == elementVendor && len(d) >= 24 && string(d[:6]) == wmm+"\x01\x01":
			qos = d[8:24]
		}
	})
	if ht == nil || htOp == nil || qos == nil || ht[3] == 0 {
		return
	}
	le := binary.LittleEndian
	for i, to := range []int{1, 0, 2, 3} {
		q := qos[4*i:]
		l.Queues[to] = Queue{1<<(q[1]&15) - 1, 1<<(q[1]>>4) - 1, q[0] & 15, le.Uint16(q[2:])}
	}
	caps := le.Uint16(ht)
	l.Width, l.Centre = 20, n.Channel
	l.Codings = [2]uint16{uint16(ht[3]), uint16(ht[4])}
	l.Short = uint8(caps >> 5 & 3)
	l.Length, l.Spacing = ht[2]&3, ht[2]>>2&7
	l.LDPC, l.STBC = caps&1 != 0, caps>>8&3 != 0
	if n.Channel > channels2GHz { // (below, there is no room for wide ones)
		offered := 20
		if c := centre(n.Channel, 40); caps&mhz40 != 0 && htOp[1]&4 != 0 && (htOp[1]&3 == above && c > n.Channel || htOp[1]&3 == below && c < n.Channel) {
			offered = 40
		}
		if vht != nil && vhtOp != nil {
			l.VHT = true
			c := le.Uint32(vht)
			l.Short |= uint8(c >> 5 & 3 << 2)
			l.Length = uint8(c >> 23 & 7)
			l.LDPC, l.STBC = c>>4&1 != 0, c>>8&7 != 0
			for i := range l.Codings {
				l.Codings[i] = [4]uint16{0xff, 0x1ff, 0x3ff, 0}[vht[4]>>(2*i)&3]
			}
			a, b := int(vhtOp[1]), int(vhtOp[2])
			c80, c160 := centre(n.Channel, 80), centre(n.Channel, 160)
			switch w := vhtOp[0]; {
			case offered < 40 || w == 0 || w > 3:
			case w == 1 && a == c80 && b == c160 || w == 2 && a == c160:
				offered = 160
			case a == c80:
				offered = 80
			}
			if l.Codings[0] == 0 {
				return Link{}
			}
		}
		for w := offered; w > 20 && l.Width == 20; w /= 2 {
			c := centre(n.Channel, w)
			d := n.Channel - c
			ok := d&3 == 2 && max(d, -d) < w/10 // (it is one of those that lie there)
			for i := 0; i < w/20; i++ {
				ok = ok && widest(c-w/10+2+4*i) >= w
			}
			if ok {
				l.Width, l.Centre = w, c
			}
		}
		if l.VHT && l.Width == 20 { // (the last coding does not fit there)
			l.Codings[0] &= 0x1ff
			l.Codings[1] &= 0x1ff
		}
	}
	p := htOp[2] & 3
	l.Guard = p&1 != 0 || p == 2 && l.Width > 20
	return
}

// abilities are the elements that say what we can.
func (l Link) abilities() (b []byte) {
	if l.Width == 0 {
		return nil
	}
	caps := uint16(1 | 3<<2 | 1<<5 | 1<<7 | 1<<8) // LDPC, all antennas always on, short pauses, one stream over two antennas
	if l.Width > 20 {
		caps |= mhz40 | 1<<6
	}
	b = append(b, elementHTCaps, 26, byte(caps), byte(caps>>8), 3|5<<2, 0xff, 0xff)
	b = append(b, make([]byte, 26-5)...)
	if l.VHT {
		caps := uint32(1<<4 | 1<<5 | 1<<7 | 1<<8 | 7<<23)
		if l.Width == 160 {
			caps |= vhtMHz160 | 1<<6
		}
		b = append(b, elementVHTCaps, 12)
		b = binary.LittleEndian.AppendUint32(b, caps)
		b = append(b, 0xfa, 0xff, 0, 0, 0xfa, 0xff, 0, 0) // two streams, all codings
	}
	return append(b, elementVendor, 7, 0, 0x50, 0xf2, 2, 0, 1, 0)
}

// Worth compares access points of one network: what is a good signal anyway
// does not count, a wide channel does.
func (n *Network) Worth() int {
	w := min(n.Signal, -50)
	switch l := n.link(func(int) int { return 160 }); {
	case l.Width >= 80:
		w += 12
	case l.Width == 40:
		w += 6
	}
	return w
}
