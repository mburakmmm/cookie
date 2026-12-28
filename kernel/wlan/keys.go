package wlan

import (
	"bytes"
	"crypto/aes"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha1"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
)

// PMK makes the network's master key of its password: 8 to 63 characters, or
// the key itself in 64 hexadecimal digits.
func PMK(password, ssid string) (k [32]byte, err error) {
	if len(password) == 64 {
		if b, err := hex.DecodeString(password); err == nil {
			copy(k[:], b)
			return k, nil
		}
	}
	if len(password) < 8 || len(password) > 63 {
		return k, errors.New("a Wi-Fi password has 8 to 63 characters")
	}
	for _, c := range []byte(password) {
		if c < 32 || c > 126 {
			return k, errors.New("a Wi-Fi password has only plain characters")
		}
	}
	b, err := pbkdf2.Key(sha1.New, password, []byte(ssid), 4096, 32)
	copy(k[:], b)
	return k, err
}

// prf is IEEE 802.11's function that makes n bytes of keys.
func prf(key []byte, label string, data []byte, n int) []byte {
	var out []byte
	for i := byte(0); len(out) < n; i++ {
		h := hmac.New(sha1.New, key)
		h.Write([]byte(label))
		h.Write([]byte{0})
		h.Write(data)
		h.Write([]byte{i})
		out = h.Sum(out)
	}
	return out[:n]
}

// session is the keys of one connection: to prove, to wrap keys, for data.
type session struct {
	kck, kek, tk [16]byte
	newer        bool // of WPA3: SHA-256 and CMAC in place of SHA-1
}

func newSession(pmk [32]byte, ap, own [6]byte, anonce, snonce [32]byte, newer bool) (s session) {
	sorted := func(a, b []byte) []byte {
		if bytes.Compare(a, b) > 0 {
			a, b = b, a
		}
		return append(append([]byte{}, a...), b...)
	}
	const label = "Pairwise key expansion"
	data := append(sorted(ap[:], own[:]), sorted(anonce[:], snonce[:])...)
	var b []byte
	if s.newer = newer; newer {
		b = kdf(pmk[:], label, data, 48)
	} else {
		b = prf(pmk[:], label, data, 48)
	}
	copy(s.kck[:], b)
	copy(s.kek[:], b[16:])
	copy(s.tk[:], b[32:])
	return
}

// unwrap opens keys that were wrapped as RFC 3394 says.
func unwrap(kek [16]byte, b []byte) ([]byte, error) {
	if len(b) < 24 || len(b)%8 != 0 {
		return nil, errShort
	}
	c, err := aes.NewCipher(kek[:])
	if err != nil {
		return nil, err
	}
	n := len(b)/8 - 1
	r := append([]byte{}, b...)
	var x [16]byte
	copy(x[:8], b)
	for j := 5; j >= 0; j-- {
		for i := n; i >= 1; i-- {
			t := uint64(n*j + i)
			binary.BigEndian.PutUint64(x[:8], binary.BigEndian.Uint64(x[:8])^t)
			copy(x[8:], r[8*i:8*i+8])
			c.Decrypt(x[:], x[:])
			copy(r[8*i:], x[8:])
		}
	}
	if subtle.ConstantTimeCompare(x[:8], bytes.Repeat([]byte{0xa6}, 8)) != 1 {
		return nil, errors.New("keys that do not open")
	}
	return r[8:], nil
}

// Key is one for the radio: of this connection (ID 0), or of the whole group.
type Key struct {
	Group   bool
	Manage  bool // it only proves management messages to all
	Protect bool // management messages to us are encrypted with it too
	ID      uint8
	Key     [16]byte
	Seq     uint64 // the last number that was used with it
}

// The words of a key message.
const (
	infoVersion   = 2 // HMAC-SHA1 and AES: that of WPA2
	infoPairwise  = 1 << 3
	infoInstall   = 1 << 6
	infoAck       = 1 << 7
	infoMIC       = 1 << 8
	infoSecure    = 1 << 9
	infoError     = 1 << 10
	infoRequest   = 1 << 11
	infoEncrypted = 1 << 12

	keyMessage = 4 + 95 // its length without data
)

// supplicant is our side of the four-way handshake, and of new group keys.
type supplicant struct {
	pmk         [32]byte
	ap, own     [6]byte
	newer       bool   // WPA3
	theirs      []byte // the RSN element of the beacons
	theirsX     []byte // and the RSNX element, with WPA3
	ours        []byte // those of our request
	random      func([]byte)
	snonce      [32]byte
	fresh       bool // snonce has not made keys yet
	keys        session
	have        bool // keys are in use
	replay      uint64
	replayValid bool
	group       [4]*Key
	manage      [2]*Key
	answered    bool // the second message was sent
}

func randomBytes(b []byte) { rand.Read(b) }

// handle takes a key message; it gives the answer and the keys to install.
// Each key comes out once only: to install one again would start its numbers
// again, and the same number twice gives away what was sent.
func (s *supplicant) handle(b []byte) (answer []byte, keys []Key, err error) {
	be := binary.BigEndian
	if len(b) < keyMessage || b[1] != 3 || b[4] != 2 {
		return nil, nil, errors.New("not a key message of WPA2")
	}
	n := 4 + int(be.Uint16(b[2:]))
	size := int(be.Uint16(b[97:]))
	if n > len(b) || keyMessage+size > n {
		return nil, nil, errShort
	}
	b = b[:n]
	info, counter, data := be.Uint16(b[5:]), be.Uint64(b[9:]), b[keyMessage:keyMessage+size]
	version := uint16(infoVersion)
	if s.newer {
		version = 0 // the network's way in says it
	}
	if info&7 != version || info&infoAck == 0 || info&(infoError|infoRequest) != 0 {
		return nil, nil, fmt.Errorf("a key message of another kind (%#x)", info)
	}
	if s.replayValid && counter <= s.replay {
		return nil, nil, errors.New("an old key message")
	}
	if info&infoMIC == 0 { // the first: its number
		if info&infoPairwise == 0 || info&(infoSecure|infoEncrypted) != 0 && !s.have {
			return nil, nil, errors.New("a key message without proof")
		}
		if !s.fresh {
			s.random(s.snonce[:])
			s.fresh = true
		}
		k := newSession(s.pmk, s.ap, s.own, [32]byte(b[17:49]), s.snonce, s.newer)
		s.answered = true
		return s.message(k, infoPairwise|infoMIC, counter, s.snonce, s.ours), nil, nil
	}
	k := s.keys
	if info&infoPairwise != 0 {
		k = newSession(s.pmk, s.ap, s.own, [32]byte(b[17:49]), s.snonce, s.newer)
	} else if !s.have {
		return nil, nil, errors.New("a group's key before ours")
	}
	if !proven(k, b) {
		return nil, nil, errors.New("a key message with a false proof")
	}
	if info&infoEncrypted == 0 || info&infoSecure == 0 {
		return nil, nil, errors.New("a key in the open")
	}
	s.replay, s.replayValid = counter, true
	if data, err = unwrap(k.kek, data); err != nil {
		return nil, nil, err
	}
	var group, manage *Key
	var rsn, rsnx []byte
	elements(data, func(id byte, d []byte) {
		switch {
		case id == elementRSN && rsn == nil:
			rsn = d
		case id == elementRSNX && rsnx == nil:
			rsnx = d
		case id == elementVendor && len(d) == 6+16 && string(d[:4]) == "\x00\x0f\xac\x01":
			group = &Key{Group: true, ID: d[4] & 3, Key: [16]byte(d[6:]), Seq: sequence(b[65:71])}
		case id == elementVendor && s.newer && len(d) == 12+16 && string(d[:4]) == "\x00\x0f\xac\x09" && d[4]&^1 == 4 && d[5] == 0:
			manage = &Key{Group: true, Manage: true, ID: d[4], Key: [16]byte(d[12:]), Seq: sequence(d[6:12])}
		}
	})
	if group == nil {
		return nil, nil, errors.New("a key message without the group's key")
	}
	if info&infoPairwise != 0 {
		if info&infoInstall == 0 || !bytes.Equal(rsn, s.theirs) || s.newer && !bytes.Equal(rsnx, s.theirsX) {
			return nil, nil, errors.New("the network's word on its security has changed")
		}
		if s.newer && manage == nil {
			return nil, nil, errors.New("the network gives no key for its messages to all")
		}
		if !s.have || k != s.keys {
			s.keys, s.have = k, true
			keys = append(keys, Key{Key: k.tk, Protect: s.newer})
		}
		s.fresh = false
		answer = s.message(k, infoPairwise|infoMIC|infoSecure, counter, [32]byte{}, nil)
	} else {
		answer = s.message(k, infoMIC|infoSecure|info&0x30, counter, [32]byte{}, nil)
	}
	if old := s.group[group.ID]; old == nil || old.Key != group.Key {
		s.group[group.ID] = group
		keys = append(keys, *group)
	}
	if manage != nil {
		if old := s.manage[manage.ID-4]; old == nil || old.Key != manage.Key {
			s.manage[manage.ID-4] = manage
			keys = append(keys, *manage)
		}
	}
	return answer, keys, nil
}

func sequence(b []byte) (n uint64) { // 48 bits
	for i := 5; i >= 0; i-- {
		n = n<<8 | uint64(b[i])
	}
	return
}

func proof(k session, b []byte) []byte {
	if k.newer {
		m := cmac(k.kck, append(append(append([]byte{}, b[:81]...), make([]byte, 16)...), b[97:]...))
		return m[:]
	}
	h := hmac.New(sha1.New, k.kck[:])
	h.Write(b[:81])
	h.Write(make([]byte, 16))
	h.Write(b[97:])
	return h.Sum(nil)[:16]
}

func proven(k session, b []byte) bool { return hmac.Equal(proof(k, b), b[81:97]) }

func (s *supplicant) message(k session, info uint16, counter uint64, nonce [32]byte, data []byte) []byte {
	be, b := binary.BigEndian, make([]byte, keyMessage+len(data))
	b[0], b[1], b[4] = 1, 3, 2
	be.PutUint16(b[2:], uint16(len(b)-4))
	if !k.newer {
		info |= infoVersion
	}
	be.PutUint16(b[5:], info)
	be.PutUint64(b[9:], counter)
	copy(b[17:], nonce[:])
	be.PutUint16(b[97:], uint16(len(data)))
	copy(b[keyMessage:], data)
	copy(b[81:], proof(k, b))
	return b
}
