package net

import (
	"encoding/binary"
	"fmt"
	"strings"
)

// IP is an IPv4 or IPv6 address. IPv4 addresses are held IPv4-mapped
// (::ffff:a.b.c.d), as an AF_INET6 socket sees them, so one connection
// table serves both families. The bytes are private: an address is built
// with V4/From4/From16 and read with As4/As16, so code written for the
// 4-byte type cannot index or copy it by mistake.
type IP struct{ b [16]byte }

var v4prefix = [12]byte{10: 0xff, 11: 0xff}

// V4 is the IPv4 address a.b.c.d.
func V4(a, b, c, d byte) IP { return IP{[16]byte{10: 0xff, 11: 0xff, 12: a, 13: b, 14: c, 15: d}} }

// From4 is the IPv4 address in b[0:4].
func From4(b []byte) IP { return V4(b[0], b[1], b[2], b[3]) }

// From16 is the IPv6 address in b[0:16] (an IPv4-mapped one is IPv4); a
// shorter b is a prefix, the rest zero.
func From16(b []byte) IP { var a IP; copy(a.b[:], b); return a }

// As4 is the IPv4 address (zero for an IPv6 one).
func (a IP) As4() [4]byte {
	if !a.Is4() {
		return [4]byte{}
	}
	return [4]byte(a.b[12:16])
}

// As16 is the 16-byte form (IPv4-mapped for IPv4).
func (a IP) As16() [16]byte { return a.b }

// Is4 reports an IPv4 (IPv4-mapped) address.
func (a IP) Is4() bool { return [12]byte(a.b[:12]) == v4prefix }

func (a IP) u32() uint32 { return binary.BigEndian.Uint32(a.b[12:]) }
func ipFrom(v uint32) IP {
	var b [4]byte
	binary.BigEndian.PutUint32(b[:], v)
	return From4(b[:])
}

var (
	// Any6 is ::, the IPv6 wildcard; Any4 is 0.0.0.0.
	Any6      = IP{}
	Any4      = V4(0, 0, 0, 0)
	Loopback6 = IP{[16]byte{15: 1}}
	bcast4    = V4(255, 255, 255, 255)
)

// IsZero reports a wildcard address of either family.
func (a IP) IsZero() bool { return a == Any6 || a == Any4 }

// IsLoopback reports 127.0.0.0/8 or ::1.
func (a IP) IsLoopback() bool { return a.Is4() && a.b[12] == 127 || a == Loopback6 }

func (a IP) isLinkLocal6() bool { return a.b[0] == 0xfe && a.b[1]&0xc0 == 0x80 }
func (a IP) isMulticast6() bool { return a.b[0] == 0xff }

// IsLinkLocal reports an IPv6 link-local unicast address (fe80::/10).
func (a IP) IsLinkLocal() bool { return !a.Is4() && a.isLinkLocal6() }

func (a IP) String() string {
	if a.Is4() {
		return fmt.Sprintf("%d.%d.%d.%d", a.b[12], a.b[13], a.b[14], a.b[15])
	}
	var g [8]string
	for i := range g {
		g[i] = fmt.Sprintf("%x", binary.BigEndian.Uint16(a.b[2*i:]))
	}
	// RFC 5952: the longest run (2 or more) of zero groups becomes "::".
	best, bl := -1, 1
	for i := 0; i < 8; {
		if g[i] != "0" {
			i++
			continue
		}
		j := i
		for j < 8 && g[j] == "0" {
			j++
		}
		if j-i > bl {
			best, bl = i, j-i
		}
		i = j
	}
	if best < 0 {
		return strings.Join(g[:], ":")
	}
	return strings.Join(g[:best], ":") + "::" + strings.Join(g[best+bl:], ":")
}

// Addr is a socket address. Scope is the interface index of an IPv6
// link-local address (sin6_scope_id).
type Addr struct {
	IP    IP
	Port  uint16
	Scope uint32
}

// accepts reports whether a socket bound to address b receives traffic for
// dst: :: takes IPv6 and, unless v6only, IPv4; 0.0.0.0 takes IPv4 only.
func accepts(b IP, v6only bool, dst IP) bool {
	switch b {
	case Any6:
		return !dst.Is4() || !v6only
	case Any4:
		return dst.Is4()
	}
	return b == dst
}

// overlap reports whether two bindings of one port would receive some
// address in common (EADDRINUSE without SO_REUSEPORT).
func overlap(a IP, aOnly bool, b IP, bOnly bool) bool {
	switch {
	case a == b:
		return true
	case a.IsZero() && b.IsZero(): // :: and 0.0.0.0
		if a == Any6 {
			return !aOnly
		}
		return !bOnly
	case a.IsZero():
		return accepts(a, aOnly, b)
	case b.IsZero():
		return accepts(b, bOnly, a)
	}
	return false
}

// Bytes is the address in its family's wire form: 4 bytes for IPv4, 16
// for IPv6.
func (a IP) Bytes() []byte {
	if a.Is4() {
		return append([]byte(nil), a.b[12:]...)
	}
	return append([]byte(nil), a.b[:]...)
}

// U32 is an IPv4 address as a big-endian number (0 for IPv6).
func (a IP) U32() uint32 {
	if !a.Is4() {
		return 0
	}
	return a.u32()
}

// FromU32 is the IPv4 address v (big-endian).
func FromU32(v uint32) IP { return ipFrom(v) }

// SameNet4 reports whether IPv4 addresses a and b share the network of mask.
func SameNet4(a, b, mask IP) bool { return a.U32()&mask.U32() == b.U32()&mask.U32() }
