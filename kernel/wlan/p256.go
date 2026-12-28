package wlan

import (
	"crypto/elliptic"
	"encoding/binary"
	"math/big"
	"math/bits"
)

// The numbers modulo the prime of P-256, as far as it takes to make a point
// of a password. The time that this takes does not depend on the numbers:
// whoever could measure it would learn about the password (Dragonblood).

type field [4]uint64 // the lowest first; times 2^256, as Montgomery has it

var (
	curve      = elliptic.P256()
	prime      = words256(curve.Params().P)
	fieldR2    = field(words256(new(big.Int).Mod(new(big.Int).Lsh(big.NewInt(1), 512), curve.Params().P)))
	fieldOne   = fieldOf(big.NewInt(1))
	fieldA     = fieldOf(new(big.Int).Sub(curve.Params().P, big.NewInt(3)))
	fieldB     = fieldOf(curve.Params().B)
	fieldZ     = fieldOf(new(big.Int).Sub(curve.Params().P, big.NewInt(10)))
	toRoot     = words256(new(big.Int).Rsh(new(big.Int).Add(curve.Params().P, big.NewInt(1)), 2))
	toInverse  = words256(new(big.Int).Sub(curve.Params().P, big.NewInt(2)))
	fieldBdivA = fieldB.mul(fieldA.power(toInverse)) // b/a
)

func words256(n *big.Int) (w [4]uint64) {
	b := n.FillBytes(make([]byte, 32))
	for i := range w {
		w[i] = binary.BigEndian.Uint64(b[24-8*i:])
	}
	return
}

func fieldOf(n *big.Int) field { return field(words256(n)).mul(fieldR2) }

// pick is a if c is 1, b if it is 0.
func pick(c uint64, a, b field) (r field) {
	for i := range r {
		r[i] = b[i] ^ -c&(a[i]^b[i])
	}
	return
}

// reduce takes the prime away if n, with the carry c, is not below it.
func reduce(n field, c uint64) field {
	var d field
	var b uint64
	for i := range d {
		d[i], b = bits.Sub64(n[i], prime[i], b)
	}
	_, b = bits.Sub64(c, 0, b)
	return pick(b, n, d)
}

func (a field) add(b field) field {
	var c uint64
	for i := range a {
		a[i], c = bits.Add64(a[i], b[i], c)
	}
	return reduce(a, c)
}

func (a field) negative() field {
	var b uint64
	d := field{}
	for i := range a {
		d[i], b = bits.Sub64(prime[i], a[i], b)
	}
	return reduce(d, 0)
}

func (a field) mul(b field) field {
	var t [6]uint64
	step := func(x uint64, y *[4]uint64) {
		var c uint64
		for j := range y {
			hi, lo := bits.Mul64(x, y[j])
			var k uint64
			lo, k = bits.Add64(lo, t[j], 0)
			hi += k
			t[j], k = bits.Add64(lo, c, 0)
			c = hi + k
		}
		var k uint64
		t[4], k = bits.Add64(t[4], c, 0)
		t[5] += k
	}
	y := [4]uint64(b)
	for i := range a {
		step(a[i], &y)
		step(t[0], &prime) // (the prime is -1 modulo 2^64: that makes t[0] zero)
		copy(t[:], t[1:])
		t[5] = 0
	}
	return reduce(field(t[:4]), t[4])
}

// power raises to n, which is no secret.
func (a field) power(n [4]uint64) field {
	r := fieldOne
	for i := 255; i >= 0; i-- {
		if r = r.mul(r); n[i/64]>>(i%64)&1 != 0 {
			r = r.mul(a)
		}
	}
	return r
}

func (a field) plain() field { return a.mul(field{1}) }

// odd is the lowest bit of the number.
func (a field) odd() uint64 { return a.plain()[0] & 1 }

func (a field) same(b field) uint64 {
	x := a[0] ^ b[0] | a[1] ^ b[1] | a[2] ^ b[2] | a[3] ^ b[3]
	return 1 ^ (x|-x)>>63
}

func (a field) big() *big.Int {
	var b [32]byte
	for i, w := range a.plain() {
		binary.BigEndian.PutUint64(b[24-8*i:], w)
	}
	return new(big.Int).SetBytes(b[:])
}

// remainder takes a longer number, in whole words, modulo the prime.
func remainder(b []byte) (r field) {
	shift := fieldOf(new(big.Int).Lsh(big.NewInt(1), 64))
	for ; len(b) >= 8; b = b[8:] {
		r = r.mul(shift).add(field{binary.BigEndian.Uint64(b)}.mul(fieldR2))
	}
	return
}

// rise is what the square of y must be at x.
func rise(x field) field { return x.mul(x).add(fieldA).mul(x).add(fieldB) }

// root gives a square root, and 1 if there is one.
func (a field) root() (field, uint64) {
	r := a.power(toRoot)
	return r, r.mul(r).same(a)
}

// onto makes a point of any number: the simplified way of Shallue, van de
// Woestijne and Ulas (RFC 9380, 6.6.2).
func onto(u field) (x, y field) {
	zu := fieldZ.mul(u.mul(u))
	m := zu.mul(zu).add(zu)
	x1 := fieldBdivA.negative().mul(fieldOne.add(m.power(toInverse)))
	x1 = pick(m.same(field{}), fieldBdivA.mul(fieldZ.power(toInverse)), x1)
	x2 := zu.mul(x1)
	y1, ok := rise(x1).root()
	y2, _ := rise(x2).root()
	x, y = pick(ok, x1, x2), pick(ok, y1, y2)
	return x, pick(1^u.odd()^y.odd(), y, y.negative())
}
