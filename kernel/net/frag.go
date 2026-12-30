package net

import (
	"encoding/binary"
	"math/rand/v2"
	"slices"
	"time"
)

// Fragments. A packet that is longer than its way allows goes in pieces, and
// pieces that come are put together: at most fragMemory bytes wait, for 30
// seconds (IPv4) or 60 (IPv6), as with Linux. Pieces that overlap throw their
// packet away (RFC 5722, and Linux does so for IPv4 too).

const (
	fragMemory = 4 << 20
	fragTime4  = 30 * time.Second
	fragTime6  = 60 * time.Second
	fragCost   = 256 // what a piece takes besides its bytes
)

type fragKey struct {
	src, dst IP
	id       uint32
	proto    byte // IPv4 tells packets apart by it too
	in       int
}

type piece struct {
	at   int
	data []byte
}

type frags struct {
	pieces []piece // sorted, without overlap
	total  int     // of the whole; 0: the last did not come yet
	cost   int
	until  time.Time
	first  []byte // the packet of the first piece, for who asks where it stayed
	next   byte   // IPv6: what follows, as the first piece says
	broken bool   // overlapped: the rest is thrown away too
}

// join takes a piece; it gives the whole when that was the last one missing.
func (s *Stack) join(k fragKey, at int, more bool, data, packet []byte, next byte) ([]byte, byte) {
	f := s.frags[k]
	if f == nil {
		for s.fragUsed+len(data)+fragCost > fragMemory { // the oldest goes
			var old fragKey
			var o *frags
			for k, f := range s.frags {
				if o == nil || f.until.Before(o.until) {
					old, o = k, f
				}
			}
			if o == nil {
				return nil, 0
			}
			s.dropFrags(old)
		}
		t := fragTime6
		if k.src.Is4() {
			t = fragTime4
		}
		f = &frags{until: time.Now().Add(t)}
		s.frags[k] = f
	}
	if f.broken {
		return nil, 0
	}
	end := at + len(data)
	i, same := slices.BinarySearchFunc(f.pieces, at, func(p piece, at int) int { return p.at - at })
	if same && len(f.pieces[i].data) == len(data) {
		return nil, 0 // the same once more
	}
	bad := i < len(f.pieces) && f.pieces[i].at < end || i > 0 && f.pieces[i-1].at+len(f.pieces[i-1].data) > at ||
		f.total > 0 && (end > f.total || !more && end != f.total) ||
		!more && len(f.pieces) > 0 && i < len(f.pieces) || s.fragUsed+len(data)+fragCost > fragMemory
	if bad {
		s.Stats.RxDropped++
		s.fragUsed -= f.cost
		*f = frags{until: f.until, broken: true}
		return nil, 0
	}
	if !more {
		f.total = end
	}
	f.pieces = slices.Insert(f.pieces, i, piece{at, data})
	f.cost += len(data) + fragCost
	s.fragUsed += len(data) + fragCost
	if at == 0 {
		f.first, f.next = packet, next
	}
	if f.total == 0 {
		return nil, 0
	}
	n := 0
	for _, p := range f.pieces {
		if p.at != n {
			return nil, 0
		}
		n += len(p.data)
	}
	b := make([]byte, 0, n)
	for _, p := range f.pieces {
		b = append(b, p.data...)
	}
	next = f.next
	s.dropFrags(k)
	return b, next
}

func (s *Stack) dropFrags(k fragKey) {
	if f := s.frags[k]; f != nil {
		s.fragUsed -= f.cost
		delete(s.frags, k)
	}
}

// oldFrags gives up what did not come whole in time.
func (s *Stack) oldFrags(now time.Time) {
	for k, f := range s.frags {
		if now.Before(f.until) {
			continue
		}
		s.dropFrags(k)
		s.Stats.RxDropped++
		if f.first != nil {
			kind := byte(3)
			if k.src.Is4() {
				kind = 11
			}
			s.in = k.in
			s.complain(k.src, k.dst, f.first, kind, 1, 0) // time exceeded: in pieces
		}
	}
}

// frag4 is an IPv4 piece, whose header is right: the whole packet, or nil.
func (s *Stack) frag4(p []byte, ihl, total int) []byte {
	fo := binary.BigEndian.Uint16(p[6:])
	at, more := int(fo&0x1fff)*8, fo&0x2000 != 0
	data := p[ihl:total]
	if len(data) == 0 || more && len(data)%8 != 0 || at+len(data)+ihl > 65535 {
		s.Stats.RxDropped++
		return nil
	}
	k := fragKey{From4(p[12:]), From4(p[16:]), uint32(binary.BigEndian.Uint16(p[4:])), p[9], s.in}
	f := s.frags[k]
	var first []byte
	if f != nil {
		first = f.first
	}
	if at == 0 {
		first = p[:total]
	}
	b, _ := s.join(k, at, more, data, p[:total], 0)
	if b == nil || first == nil {
		return nil
	}
	h := int(first[0]&15) * 4
	if h+len(b) > 65535 {
		return nil
	}
	w := append(append(make([]byte, 0, h+len(b)), first[:h]...), b...)
	binary.BigEndian.PutUint16(w[2:], uint16(len(w)))
	w[6], w[7], w[10], w[11] = 0, 0, 0, 0
	binary.BigEndian.PutUint16(w[10:], checksum(w[:h], 0))
	return w
}

// split4 cuts an IPv4 packet (with a header of 20 bytes) for a way of size mtu.
func split4(p []byte, mtu int) (l [][]byte) {
	id := uint16(rand.Uint32())
	step := (mtu - 20) &^ 7
	for at := 20; at < len(p); at += step {
		end := min(len(p), at+step)
		q := append(append(make([]byte, 0, 20+end-at), p[:20]...), p[at:end]...)
		binary.BigEndian.PutUint16(q[2:], uint16(len(q)))
		binary.BigEndian.PutUint16(q[4:], id)
		fo := uint16((at - 20) / 8)
		if end < len(p) {
			fo |= 0x2000
		}
		binary.BigEndian.PutUint16(q[6:], fo)
		q[10], q[11] = 0, 0
		binary.BigEndian.PutUint16(q[10:], checksum(q[:20], 0))
		l = append(l, q)
	}
	return
}

// split6 is the same for IPv6: behind the header of 40 bytes comes one that
// says which piece it is.
func split6(p []byte, mtu int) (l [][]byte) {
	id := rand.Uint32()
	step := (mtu - 48) &^ 7
	for at := 40; at < len(p); at += step {
		end := min(len(p), at+step)
		q := append(append(make([]byte, 0, 48+end-at), p[:40]...), p[6], 0, 0, 0, 0, 0, 0, 0)
		q = append(q, p[at:end]...)
		binary.BigEndian.PutUint16(q[4:], uint16(len(q)-40))
		q[6] = protoFrag
		fo := uint16(at - 40)
		if end < len(p) {
			fo |= 1
		}
		binary.BigEndian.PutUint16(q[42:], fo)
		binary.BigEndian.PutUint32(q[44:], id)
		l = append(l, q)
	}
	return
}
