package wlan

import (
	"encoding/binary"
	"math/bits"
)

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
	Longest int       // message that it takes, header and all, if it is made of several
	HE      *HE       // 802.11ax; nil: the network or the card does not know it
}

// HE is what 802.11ax (Wi-Fi 6) adds.
type HE struct {
	Codings  [2][2]uint16   // with one and with two streams: up to 80 MHz, and at 160
	MAC      [6]byte        // what the network can, as in its element
	PHY      [11]byte       // likewise
	Padded   bool           // Padding says how long a pause it needs after a message
	Padding  [2][5][2]uint8 // for each number of streams and width: from which coding on 8 us, 16 us; 7: never
	Colour   uint8          // tells its messages from those of other networks
	Pause    uint8          // after messages that it asked for
	Guard    uint16         // from this length on they are announced, in units of 32 us
	Together *[4]Together   // background, usual, video, voice; nil: it did not say
}

// Together says how one waits for the air after the network has asked
// several to send at once.
type Together struct{ Min, Max, Slots, Time uint8 }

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

	extraHE, extraHEOp, extraTogether = 35, 36, 38 // elements of the kind elementExtra
	heFixed                           = 6 + 11     // bytes before the codings
	hePHY160                          = 1 << 3     // of the first byte
	hePHYPadding                      = 1 << 7     // of the seventh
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

// readHE takes the elements of 802.11ax apart; nil if there is nothing that
// we could use.
func readHE(caps, op, together []byte) *HE {
	le := binary.LittleEndian
	if len(caps) < heFixed+4 || len(op) < 6 {
		return nil
	}
	h := &HE{MAC: [6]byte(caps), PHY: [11]byte(caps[6:]), Colour: op[3] & 0x3f, Pause: op[0] & 7, Guard: uint16(le.Uint32(op) >> 4 & 0x3ff)}
	rest := caps[heFixed:]
	codings := func(m uint16) (l [2]uint16) {
		for i := range l {
			l[i] = [4]uint16{0xff, 0x3ff, 0xfff, 0}[m>>(2*i)&3]
		}
		return
	}
	narrow, wide := codings(le.Uint16(rest)), [2]uint16{}
	rest = rest[4:]
	if h.PHY[0]&hePHY160 != 0 {
		if len(rest) < 4 {
			return nil
		}
		wide = codings(le.Uint16(rest))
		rest = rest[4:]
	}
	if h.PHY[0]>>4&1 != 0 { // (two pieces of 80 MHz apart: we do not do that)
		rest = rest[min(4, len(rest)):]
	}
	if narrow[0] == 0 {
		return nil
	}
	for i := range h.Codings {
		h.Codings[i] = [2]uint16{narrow[i], wide[i]}
	}
	fill := func(low, high uint8) {
		h.Padded = true
		for i := range h.Padding {
			for j := range h.Padding[i] {
				h.Padding[i][j] = [2]uint8{low, high}
			}
		}
	}
	if h.PHY[6]&hePHYPadding != 0 {
		if len(rest) == 0 {
			return nil
		}
		fill(7, 7)
		at := 7
		next := func() (v uint8) {
			for i := range 3 {
				if at/8 < len(rest) {
					v |= rest[at/8] >> (at % 8) & 1 << i
				}
				at++
			}
			return
		}
		if streams := int(rest[0]&7) + 1; len(rest)*8 < 7+streams*bits.OnesCount8(rest[0]>>3&15)*6 {
			return nil
		}
		for i := range h.Padding {
			for j := range 4 {
				if i <= int(rest[0]&7) && rest[0]>>(3+j)&1 != 0 {
					h.Padding[i][j][1] = next()
					h.Padding[i][j][0] = next()
				}
			}
		}
	} else if p := h.PHY[9] >> 6; p < 3 {
		fill([3]uint8{7, 0, 7}[p], [3]uint8{7, 7, 0}[p])
	}
	if len(together) >= 13 {
		h.Together = new([4]Together)
		for i, to := range []int{1, 0, 2, 3} {
			q := together[1+3*i:]
			h.Together[to] = Together{q[1] & 15, q[1] >> 4, q[0] & 15, q[2]}
		}
	}
	return h
}

// link finds the best way to talk with n. widest gives the width that a
// channel may have here, 0 if it may not be used; ax says that our side
// knows 802.11ax.
func (n *Network) link(widest func(channel int) int, ax bool) (l Link) {
	var ht, htOp, vht, vhtOp, qos, he, heOp, together []byte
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
		case id == elementExtra && len(d) > 1 && ax:
			switch d[0] {
			case extraHE:
				he = d[1:]
			case extraHEOp:
				heOp = d[1:]
			case extraTogether:
				together = d[1:]
			}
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
	l.Longest = 3839
	if caps>>11&1 != 0 {
		l.Longest = 4095 // (7935, but not in bundles)
	}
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
			l.Longest = [4]int{3895, 7991, 11454, 3895}[c&3]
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
	l.HE = readHE(he, heOp, together)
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
	if l.HE != nil {
		// What the firmware does by itself, less what we do not want: several
		// messages in one, those to other networks, set times of sleep.
		mac := [6]byte{1 << 0, 1 << 3, 1 << 4, 1<<1 | 3<<3} // control field, 16 us to answer, short answers; working mode, long bundles
		phy := [11]byte{1: 0x3f, 2: 1<<1 | 1<<2 | 1<<3, 3: 1<<0 | 1<<3, 4: 0xfd, 5: 1<<0 | 1<<3, 6: 1<<2 | 1<<3 | hePHYPadding, 7: 1<<1 | 1<<2 | 1<<3, 8: 0x0f, 9: 0xf0, 10: 1}
		codings := "\xfa\xff\xfa\xff"
		if l.Centre > channels2GHz {
			mac[3] = 1<<1 | 1<<3
			if phy[0] = 1 << 2; l.Width == 160 {
				phy[0] |= hePHY160
				codings += codings
			}
		}
		b = append(b, elementExtra, byte(1+heFixed+len(codings)+4), extraHE)
		b = append(append(append(b, mac[:]...), phy[:]...), codings...)
		b = append(b, 0x61, 0x1c, 0xc7, 0x71) // 16 us after everything, at 80 and 160 MHz
	}
	return append(b, elementVendor, 7, 0, 0x50, 0xf2, 2, 0, 1, 0)
}

// Worth compares access points of one network: what is a good signal anyway
// does not count, a wide channel does.
func (n *Network) Worth() int {
	w := min(n.Signal, -50)
	switch l := n.link(func(int) int { return 160 }, false); {
	case l.Width >= 80:
		w += 12
	case l.Width == 40:
		w += 6
	}
	return w
}
