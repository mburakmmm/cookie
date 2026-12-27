package net

import (
	"bytes"
	"encoding/binary"
	"math/rand"
	"testing"
)

func slowChecksum(b []byte, sum uint32) uint16 {
	t := uint64(sum)
	for ; len(b) >= 2; b = b[2:] {
		t += uint64(binary.BigEndian.Uint16(b))
	}
	if len(b) == 1 {
		t += uint64(b[0]) << 8
	}
	for t>>16 != 0 {
		t = t&0xffff + t>>16
	}
	return ^uint16(t)
}

func TestChecksumWide(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	for i := 0; i < 20000; i++ {
		b := make([]byte, r.Intn(300))
		r.Read(b)
		if i%3 == 0 { // carries everywhere
			for k := range b {
				b[k] = 0xff
			}
		}
		if s := r.Uint32() >> 12; checksum(b, s) != slowChecksum(b, s) {
			t.Fatalf("len %d sum %#x: %#x, want %#x", len(b), s, checksum(b, s), slowChecksum(b, s))
		}
	}
	b := bytes.Repeat([]byte{0xff}, 65535)
	if checksum(b, 0xfffff) != slowChecksum(b, 0xfffff) {
		t.Fatal("64 KiB of ones")
	}
}

func TestByteq(t *testing.T) {
	r := rand.New(rand.NewSource(2))
	var q byteq
	var want []byte
	for i := 0; i < 50000; i++ {
		switch p := make([]byte, r.Intn(3000)); r.Intn(5) {
		case 0, 1:
			if len(want) < 100000 {
				r.Read(p)
				q.add(p)
				want = append(want, p...)
			}
		case 2, 3:
			n := min(len(p), len(want))
			q.drop(n)
			want = want[n:]
		default:
			q.idle()
		}
		if q.len() != len(want) || !bytes.Equal(q.b, want) {
			t.Fatalf("step %d: %d bytes, want %d", i, q.len(), len(want))
		}
	}
	if len(q.mem) > 4*100000+12000 {
		t.Fatalf("%d bytes of memory", len(q.mem))
	}
}
