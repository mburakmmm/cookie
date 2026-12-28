package wlan

import (
	"bytes"
	"encoding/hex"
	"math/big"
	"testing"
)

func number(s string) *big.Int { n, _ := new(big.Int).SetString(s, 16); return n }

func TestField(t *testing.T) {
	p := curve.Params().P
	n := number("ffffffff00000001000000000000000000000000fffffffffffffffffffffffe") // -1
	for i := range 2000 {
		var x, y [48]byte
		randomBytes(x[:])
		randomBytes(y[:])
		a, b := new(big.Int).SetBytes(x[:]), new(big.Int).SetBytes(y[:])
		fa, fb := remainder(x[:]), remainder(y[:])
		if a.Mod(a, p); i == 0 {
			a, fa = n, fieldOf(n)
		}
		b.Mod(b, p)
		z := func(x *big.Int) *big.Int { return x.Mod(x, p) }
		if fa.big().Cmp(a) != 0 || fa.mul(fb).big().Cmp(z(new(big.Int).Mul(a, b))) != 0 || fa.add(fb).big().Cmp(z(new(big.Int).Add(a, b))) != 0 ||
			fa.negative().big().Cmp(z(new(big.Int).Neg(a))) != 0 || uint(fa.odd()) != a.Bit(0) {
			t.Fatalf("%x %x", a, b)
		}
		if _, ok := fa.root(); ok == 1 != (new(big.Int).ModSqrt(a, p) != nil) {
			t.Fatalf("root of %x", a)
		}
	}
	if (field{}).negative() != (field{}) {
		t.Error("-0")
	}
	// RFC 9380, J.1.1, the empty message.
	x, y := onto(fieldOf(number("ad5342c66a6dd0ff080df1da0ea1c04b96e0330dd89406465eeba11582515009")))
	if x.big().Cmp(number("ab640a12220d3ff283510ff3f4b1953d09fad35795140b1c5d64f313967934d5")) != 0 ||
		y.big().Cmp(number("dccb558863804a881d4fff3455716c836cef230e5209594ddd33d85c565b19b1")) != 0 {
		t.Errorf("%x %x", x.big(), y.big())
	}
	if x, y := onto(field{}); !curve.IsOnCurve(x.big(), y.big()) {
		t.Error("the point of 0")
	}
}

func TestSAE(t *testing.T) {
	for _, direct := range []bool{false, true} {
		for i := range 20 {
			pw := hex.EncodeToString([]byte{byte(i), 7})
			a, _ := newSAE(pw, "home", us, bssid, direct, randomBytes)
			b, _ := newSAE(pw, "home", bssid, us, direct, randomBytes)
			c, _ := newSAE(pw+"x", "home", bssid, us, direct, randomBytes)
			if a.peer(b.commit) != nil || b.peer(a.commit) != nil || !a.check(b.proof(1)) || !b.check(a.proof(0xffff)) || !bytes.Equal(a.pmk, b.pmk) {
				t.Fatal("the same password")
			}
			if a.peer(c.commit) != nil || c.peer(a.commit) != nil || a.check(c.proof(1)) || c.check(a.proof(1)) || bytes.Equal(a.pmk, c.pmk) {
				t.Fatal("another password")
			}
			if a.peer(a.commit) == nil {
				t.Error("our own words")
			}
			for _, at := range []int{40, 0} { // a point next to the curve; a number that is too large
				bad := append([]byte{}, b.commit...)
				if bad[at] ^= 1; at == 0 {
					copy(bad, curve.Params().N.Bytes())
				}
				if a.peer(bad) == nil {
					t.Error("took a bad one")
				}
			}
			if a.peer(make([]byte, 96)) == nil || a.peer(b.commit[:95]) == nil {
				t.Error("took nothing")
			}
		}
	}
	if _, err := newSAE("", "home", us, bssid, true, randomBytes); err == nil {
		t.Error("no password")
	}
}
