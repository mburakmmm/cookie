package wlan

import (
	"bytes"
	"crypto/aes"
	"crypto/subtle"
	"encoding/binary"
)

// Protected management messages (802.11w), which WPA3 wants: without them
// anybody can send people out of a network. Those to us are encrypted like
// data; those to all carry a proof, made with a key of their own.

const (
	elementProof     = 76 // MMIE
	elementRSNX      = 244
	rsnxDirect       = 1 << 5 // SAE hash-to-element
	categoryStillYou = 8      // SA Query
	stillAsk         = 0
	stillYes         = 1
)

// Category says which action messages need no protection (table 9-79).
func protectedAction(category byte) bool {
	switch category {
	case 4, 7, 11, 15, 20, 21, 127:
		return false
	}
	return true
}

// cmac is AES-CMAC (RFC 4493).
func cmac(key [16]byte, m []byte) (x [16]byte) {
	c, _ := aes.NewCipher(key[:]) // (fails only for other lengths)
	double := func(b *[16]byte) {
		hi, lo := binary.BigEndian.Uint64(b[:]), binary.BigEndian.Uint64(b[8:])
		binary.BigEndian.PutUint64(b[:], hi<<1|lo>>63)
		binary.BigEndian.PutUint64(b[8:], lo<<1^-(hi>>63)&0x87)
	}
	var last [16]byte
	c.Encrypt(last[:], last[:])
	double(&last)
	for len(m) > 16 {
		subtle.XORBytes(x[:], x[:], m[:16])
		c.Encrypt(x[:], x[:])
		m = m[16:]
	}
	if len(m) < 16 {
		double(&last)
		m = append(append([]byte{}, m...), 0x80)
	}
	subtle.XORBytes(last[:], last[:], m)
	subtle.XORBytes(x[:], x[:], last[:])
	c.Encrypt(x[:], x[:])
	return
}

const proofLen = 18

// broadcastProof is the proof of a management message to all, and the number
// and the key that it names; ok is false if it has none.
func broadcastProof(f []byte) (key uint16, number uint64, ok bool) {
	if len(f) < headerLen+proofLen {
		return
	}
	e := f[len(f)-proofLen:]
	return binary.LittleEndian.Uint16(e[2:]), sequence(e[4:10]), e[0] == elementProof && e[1] == proofLen-2
}

func broadcastMAC(key [16]byte, f []byte) []byte {
	b := append([]byte{f[0], f[1] &^ 0x38}, f[4:22]...)
	b = append(append(b, f[headerLen:len(f)-8]...), make([]byte, 8)...)
	m := cmac(key, b)
	return m[:8]
}

// broadcast says whether a message to all is from the network. s.mu is held.
func (s *Station) broadcast(f []byte) bool {
	id, n, ok := broadcastProof(f)
	if !ok || id != 4 && id != 5 {
		return false
	}
	k := s.allKeys[id-4]
	if k == nil || n <= k.Seq || !bytes.Equal(broadcastMAC(k.Key, f), f[len(f)-8:]) {
		return false
	}
	k.Seq = n
	return true
}

// private opens a management message to us that came encrypted. s.mu is held.
func (s *Station) private(h Heard) []byte {
	const kind = 17
	f := h.Frame
	if !s.keyed || !h.Decrypted || len(f) < headerLen+8 || f[headerLen+3]&0xe0 != 0x20 {
		return nil
	}
	pn := cipherNumber(f[headerLen:])
	if pn <= s.pn[kind] {
		return nil
	}
	s.pn[kind] = pn
	end := len(f)
	if !h.Stripped {
		end -= 8
	}
	if end < headerLen+8 {
		return nil
	}
	return append(append([]byte{}, f[:headerLen]...), f[headerLen+8:end]...)
}

func cipherNumber(v []byte) uint64 {
	return uint64(v[0]) | uint64(v[1])<<8 | uint64(v[4])<<16 | uint64(v[5])<<24 | uint64(v[6])<<32 | uint64(v[7])<<40
}
