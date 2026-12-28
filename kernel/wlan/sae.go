package wlan

import (
	"bytes"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"math/big"
)

// SAE, the proof of WPA3 (IEEE 802.11, 12.4): both sides make a point of a
// curve of the password, and show each other that it is the same one. Who
// listens, or takes part without knowing the password, can try one password
// at a time only. The curve is P-256 (group 19), which everybody must know.

const (
	saeGroup  = 19
	saeCommit = 2 + 32 + 64 // the group, a number and a point
	saeProof  = 2 + 32
	maxSAE    = 128 // the longest password
)

var errSAE = errors.New("the network's part of the proof is not valid")

type point struct{ x, y *big.Int }

func (p point) add(q point) (r point) {
	r.x, r.y = curve.Add(p.x, p.y, q.x, q.y)
	return
}

func (p point) times(k *big.Int) (r point) {
	r.x, r.y = curve.ScalarMult(p.x, p.y, k.FillBytes(make([]byte, 32)))
	return
}

func (p point) negative() point { return point{p.x, new(big.Int).Sub(curve.Params().P, p.y)} }
func (p point) nowhere() bool   { return p.x.Sign() == 0 && p.y.Sign() == 0 }
func (p point) bytes() []byte {
	b := make([]byte, 64)
	p.x.FillBytes(b[:32])
	p.y.FillBytes(b[32:])
	return b
}

func mac256(key []byte, parts ...[]byte) []byte {
	h := hmac.New(sha256.New, key)
	for _, p := range parts {
		h.Write(p)
	}
	return h.Sum(nil)
}

// kdf is IEEE 802.11's newer function that makes n bytes of keys.
func kdf(key []byte, label string, data []byte, n int) (out []byte) {
	le := binary.LittleEndian
	for i := uint16(1); len(out) < n; i++ {
		out = append(out, mac256(key, le.AppendUint16(nil, i), []byte(label), data, le.AppendUint16(nil, uint16(8*n)))...)
	}
	return out[:n]
}

func largerFirst(a, b [6]byte) []byte {
	if bytes.Compare(a[:], b[:]) < 0 {
		a, b = b, a
	}
	return append(a[:], b[:]...)
}

// hunted makes the point in the first way: numbers of the password are tried
// until one is on the curve. It always takes as long as 40 of them.
func hunted(password string, a, b [6]byte) point {
	key, p := largerFirst(a, b), curve.Params().P.Bytes()
	var x, y field
	var found, odd uint64
	for i := byte(1); i <= 40; i++ {
		seed := mac256(key, []byte(password), []byte{i})
		v := kdf(seed, "SAE Hunting and Pecking", p, 32)
		r := remainder(v)
		// (The first below the prime counts.)
		w := field{binary.BigEndian.Uint64(v[24:]), binary.BigEndian.Uint64(v[16:]), binary.BigEndian.Uint64(v[8:]), binary.BigEndian.Uint64(v)}
		small := r.plain().same(w)
		s, on := rise(r).root()
		use := small & on & (1 ^ found)
		x, y, odd = pick(use, r, x), pick(use, s, y), odd^-use&(odd^uint64(seed[31]&1))
		found |= use
	}
	// (That none of 40 is right happens once in 2^40 passwords: then the
	// point is not on the curve, and newSAE says so.)
	y = pick(1^y.odd()^odd, y, y.negative())
	return point{x.big(), y.big()}
}

// hashed makes it in the newer way, directly.
func hashed(password, ssid string, a, b [6]byte) (point, error) {
	seed, err := hkdf.Extract(sha256.New, []byte(password), []byte(ssid))
	if err != nil {
		return point{}, err
	}
	var t [2]point
	for i, label := range []string{"SAE Hash to Element u1 P1", "SAE Hash to Element u2 P2"} {
		v, err := hkdf.Expand(sha256.New, seed, label, 48)
		if err != nil {
			return point{}, err
		}
		x, y := onto(remainder(v))
		t[i] = point{x.big(), y.big()}
	}
	one := big.NewInt(1)
	k := new(big.Int).SetBytes(mac256(make([]byte, 32), largerFirst(a, b))) // (no secret)
	k.Mod(k, new(big.Int).Sub(curve.Params().N, one)).Add(k, one)
	return t[0].add(t[1]).times(k), nil
}

// sae is our side of it.
type sae struct {
	direct           bool // made by hashed
	secret           point
	random, number   *big.Int
	element          point
	theirNumber      *big.Int
	theirElement     point
	kck, pmk, commit []byte
}

func newSAE(password, ssid string, own, ap [6]byte, direct bool, random func([]byte)) (s *sae, err error) {
	if password == "" || len(password) > maxSAE {
		return nil, errors.New("a WPA3 password has 1 to 128 bytes")
	}
	s = &sae{direct: direct}
	if direct {
		if s.secret, err = hashed(password, ssid, own, ap); err != nil {
			return nil, err
		}
	} else {
		s.secret = hunted(password, own, ap)
	}
	if s.secret.nowhere() || !curve.IsOnCurve(s.secret.x, s.secret.y) {
		return nil, errors.New("this password does not work with WPA3")
	}
	n := curve.Params().N
	draw := func() *big.Int { // one of 2 to n-1
		for {
			var b [32]byte
			random(b[:])
			if k := new(big.Int).SetBytes(b[:]); k.BitLen() > 1 && k.Cmp(n) < 0 {
				return k
			}
		}
	}
	for s.number == nil || s.number.BitLen() < 2 {
		mask := draw()
		s.random = draw()
		s.number = new(big.Int).Add(s.random, mask)
		s.number.Mod(s.number, n)
		s.element = s.secret.times(mask).negative()
	}
	s.commit = append(s.number.FillBytes(make([]byte, 32)), s.element.bytes()...)
	return s, nil
}

// peer takes the number and the point of the other side.
func (s *sae) peer(b []byte) error {
	if len(b) < 96 {
		return errShort
	}
	n := curve.Params().N
	k, e := new(big.Int).SetBytes(b[:32]), point{new(big.Int).SetBytes(b[32:64]), new(big.Int).SetBytes(b[64:96])}
	if k.BitLen() < 2 || k.Cmp(n) >= 0 || e.nowhere() || !curve.IsOnCurve(e.x, e.y) || bytes.Equal(b[:96], s.commit) {
		return errSAE
	}
	shared := s.secret.times(k).add(e)
	if shared.nowhere() {
		return errSAE
	}
	if shared = shared.times(s.random); shared.nowhere() {
		return errSAE
	}
	s.theirNumber, s.theirElement = k, e
	seed := mac256(make([]byte, 32), shared.x.FillBytes(make([]byte, 32)))
	sum := new(big.Int).Add(s.number, k)
	keys := kdf(seed, "SAE KCK and PMK", sum.Mod(sum, n).FillBytes(make([]byte, 32)), 64)
	s.kck, s.pmk = keys[:32], keys[32:]
	return nil
}

// proof is what shows that we have the same keys; check looks at theirs.
func (s *sae) proof(count uint16) []byte {
	c := binary.LittleEndian.AppendUint16(nil, count)
	return append(c, mac256(s.kck, c, s.commit, s.theirs())...)
}

func (s *sae) theirs() []byte {
	return append(s.theirNumber.FillBytes(make([]byte, 32)), s.theirElement.bytes()...)
}

func (s *sae) check(b []byte) bool {
	return len(b) >= saeProof && hmac.Equal(b[2:saeProof], mac256(s.kck, b[:2], s.theirs(), s.commit))
}
