// Package wlan knows the messages of Wi-Fi (IEEE 802.11), whatever card
// carries them. All of them come from strangers.
package wlan

import (
	"encoding/binary"
	"errors"
	"strings"
)

// Security says how one gets into a network.
type Security uint8

const (
	Open       Security = 0
	WEP        Security = 1 << 0 // broken long ago
	WPA        Security = 1 << 1 // the first, also given up
	WPA2       Security = 1 << 2 // a password
	WPA3       Security = 1 << 3 // a password that nobody can try offline
	Enterprise Security = 1 << 4 // everyone has an account
	OWE        Security = 1 << 5 // open, but encrypted
	Other      Security = 1 << 6
)

func (s Security) String() string {
	if s == Open {
		return "open"
	}
	var l []string
	for i, n := range []string{"WEP", "WPA", "WPA2", "WPA3", "enterprise", "OWE", "other"} {
		if s>>i&1 != 0 {
			l = append(l, n)
		}
	}
	return strings.Join(l, "/")
}

// Network is an access point that was heard.
type Network struct {
	BSSID    [6]byte
	SSID     string // up to 32 bytes of anything; empty when it hides
	Channel  int
	Signal   int // dBm
	Interval int // of its beacons, in units of 1024 us
	Security Security
	Caps     uint16
	RSN      []byte // its element, as it was
	Rates    []byte // in 500 kbit/s; the high bit: everyone must know it
	DTIM     int    // every so many beacons come messages for all
	Elements []byte // all of them, up to the first broken one
	Link     Link   // how we talk with it, once we join
}

const (
	elementSSID, elementChannel = 0, 3
	elementRates, elementRates2 = 1, 50
	elementTIM                  = 5
	elementRSN, elementHT       = 48, 61
	elementVendor               = 221
)

var errShort = errors.New("a message that is too short")

// elements calls f with each element of b.
func elements(b []byte, f func(id byte, d []byte)) error {
	for len(b) > 0 {
		if len(b) < 2 || len(b) < 2+int(b[1]) {
			return errShort
		}
		f(b[0], b[2:2+int(b[1])])
		b = b[2+int(b[1]):]
	}
	return nil
}

// ParseBeacon reads a beacon or a probe response; ok is false for others.
// channel is where the card heard it: the network's own word counts more, as
// one also hears those next to it.
func ParseBeacon(b []byte, channel, signal int) (n Network, ok bool) {
	if len(b) < 24+12 || b[0] != 0x80 && b[0] != 0x50 {
		return n, false
	}
	copy(n.BSSID[:], b[16:22])
	if n.BSSID[0]&1 != 0 {
		return n, false
	}
	n.Channel, n.Signal, n.Interval = channel, signal, int(binary.LittleEndian.Uint16(b[32:]))
	n.Caps = binary.LittleEndian.Uint16(b[34:])
	private, bad, named := b[34]&0x10 != 0, false, false
	// (what follows a broken element is lost; many send rubbish at the end)
	whole := 0
	elements(b[36:], func(id byte, d []byte) {
		whole += 2 + len(d)
		switch {
		case id == elementSSID && !named:
			if named = true; len(d) > 32 {
				bad = true
			} else if strings.Trim(string(d), "\x00") != "" {
				n.SSID = string(d)
			}
		case (id == elementChannel || id == elementHT) && len(d) > 0 && d[0] != 0:
			n.Channel = int(d[0])
		case (id == elementRates || id == elementRates2) && len(n.Rates)+len(d) <= 32:
			n.Rates = append(n.Rates, d...)
		case id == elementTIM && len(d) >= 2:
			n.DTIM = int(d[1])
		case id == elementRSN && n.RSN == nil:
			n.RSN = append([]byte{}, d...)
			n.Security |= rsnSecurity(d)
		case id == elementVendor && len(d) >= 4 && string(d[:4]) == "\x00\x50\xf2\x01":
			n.Security |= WPA
		}
	})
	if private && n.Security == Open {
		n.Security = WEP
	}
	n.Elements = append([]byte{}, b[36:36+whole]...)
	return n, named && !bad
}

// rsn is the element taken apart: after the version and the group's cipher
// come two lists, of ciphers and of ways, what else the network can, a list
// of keys that one may know already, and how messages to all are proven.
type rsn struct {
	ciphers, ways []byte
	caps          uint16
	manage        []byte
}

func parseRSN(d []byte) (r rsn) {
	list := func(size int) []byte {
		if len(d) < 2 {
			d = nil
			return nil
		}
		n := int(binary.LittleEndian.Uint16(d)) * size
		if d = d[2:]; n > len(d) {
			n = len(d) / size * size
		}
		l := d[:n]
		d = d[n:]
		return l
	}
	if len(d) < 8 {
		return
	}
	d = d[6:]
	r.ciphers, r.ways = list(4), list(4)
	if len(d) >= 2 {
		r.caps = binary.LittleEndian.Uint16(d)
		d = d[2:]
	}
	if list(16); len(d) >= 4 {
		r.manage = d[:4]
	}
	return
}

// rsnSecurity finds the ways in.
func rsnSecurity(d []byte) (s Security) {
	if len(d) < 8 {
		return WPA2 // (what is left out has this meaning)
	}
	for l := parseRSN(d).ways; len(l) >= 4; l = l[4:] {
		if string(l[:3]) != "\x00\x0f\xac" {
			s |= Other
			continue
		}
		switch l[3] {
		case 2, 6:
			s |= WPA2
		case 8, 24:
			s |= WPA3
		case 1, 5, 11, 12, 13:
			s |= Enterprise
		case 18:
			s |= OWE
		default:
			s |= Other
		}
	}
	if s == 0 {
		s = Other
	}
	return s
}
