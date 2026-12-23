package main

// Release signatures are OpenSSH signatures (PROTOCOL.sshsig) so that the
// signing key can live on a hardware security key: OpenSSH's FIDO2 keys
// (ssh-keygen -t ed25519-sk) keep the private key inside the
// authenticator, and every signature needs a touch (and the PIN with
// verify-required). The release tool never sees a private key: pack runs
// "ssh-keygen -Y sign", whose -f file for a FIDO2 key is only a key
// handle. Verification is here, in the Go standard library, against a
// trusted public key given on the command line (PROTOCOL.u2f for the
// sk-ssh-ed25519@openssh.com signature layout).

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"strings"
)

const (
	sigNamespace   = "cookie-release"
	typeEd25519    = "ssh-ed25519"
	typeSKEd       = "sk-ssh-ed25519@openssh.com"
	typeSKEC       = "sk-ecdsa-sha2-nistp256@openssh.com" // FIDO2 P-256; also the macOS Secure Enclave (ssh-keychain.dylib)
	skUserPresent  = 0x01
	skUserVerified = 0x04
)

// sshPub is a parsed OpenSSH public key: ed25519, or a security-key
// (FIDO2 or Secure Enclave) ed25519 or P-256 key.
type sshPub struct {
	typ  string
	key  ed25519.PublicKey
	ec   *ecdsa.PublicKey
	app  string // security-key application ("ssh:..."); sk keys only
	blob []byte // wire encoding, compared byte for byte
}

func (p *sshPub) hardware() bool { return p.typ == typeSKEd || p.typ == typeSKEC }

// fingerprint is OpenSSH's SHA256 fingerprint (ssh-keygen -l).
func (p *sshPub) fingerprint() string {
	s := sha256.Sum256(p.blob)
	return "SHA256:" + strings.TrimRight(base64.StdEncoding.EncodeToString(s[:]), "=")
}

type reader struct {
	b   []byte
	err error
}

func (r *reader) str() []byte {
	if r.err != nil {
		return nil
	}
	if len(r.b) < 4 {
		r.err = errors.New("truncated")
		return nil
	}
	n := binary.BigEndian.Uint32(r.b)
	if uint64(n) > uint64(len(r.b)-4) {
		r.err = errors.New("truncated")
		return nil
	}
	s := r.b[4 : 4+n]
	r.b = r.b[4+n:]
	return s
}

func (r *reader) u32() uint32 {
	if r.err != nil || len(r.b) < 4 {
		r.err = errors.New("truncated")
		return 0
	}
	v := binary.BigEndian.Uint32(r.b)
	r.b = r.b[4:]
	return v
}

func (r *reader) byte1() byte {
	if r.err != nil || len(r.b) < 1 {
		r.err = errors.New("truncated")
		return 0
	}
	v := r.b[0]
	r.b = r.b[1:]
	return v
}

func (r *reader) done() error {
	if r.err == nil && len(r.b) != 0 {
		return errors.New("trailing bytes")
	}
	return r.err
}

func putStr(b *bytes.Buffer, s []byte) {
	var n [4]byte
	binary.BigEndian.PutUint32(n[:], uint32(len(s)))
	b.Write(n[:])
	b.Write(s)
}

func parsePubBlob(blob []byte) (*sshPub, error) {
	r := &reader{b: blob}
	p := &sshPub{typ: string(r.str()), blob: blob}
	switch p.typ {
	case typeEd25519:
		p.key = r.str()
	case typeSKEd:
		p.key = r.str()
		p.app = string(r.str())
	case typeSKEC:
		curve, point := string(r.str()), r.str()
		p.app = string(r.str())
		if r.err == nil {
			if curve != "nistp256" {
				return nil, fmt.Errorf("public key: curve %q", curve)
			}
			ec, err := ecdsa.ParseUncompressedPublicKey(elliptic256(), point)
			if err != nil {
				return nil, fmt.Errorf("public key: %v", err)
			}
			p.ec = ec
		}
	default:
		return nil, fmt.Errorf("key type %q (want %s, %s or %s)", p.typ, typeSKEd, typeSKEC, typeEd25519)
	}
	if err := r.done(); err != nil {
		return nil, fmt.Errorf("public key: %v", err)
	}
	if p.ec == nil && len(p.key) != ed25519.PublicKeySize {
		return nil, errors.New("public key: bad ed25519 key")
	}
	return p, nil
}

// parseAuthorizedKey reads one OpenSSH public key line ("type base64 [comment]").
func parseAuthorizedKey(b []byte) (*sshPub, error) {
	f := strings.Fields(strings.TrimSpace(string(b)))
	if len(f) < 2 || strings.Contains(strings.TrimSpace(string(b)), "\n") {
		return nil, errors.New("not a single OpenSSH public key line")
	}
	blob, err := base64.StdEncoding.DecodeString(f[1])
	if err != nil {
		return nil, fmt.Errorf("public key: %v", err)
	}
	p, err := parsePubBlob(blob)
	if err != nil {
		return nil, err
	}
	if p.typ != f[0] {
		return nil, errors.New("public key: type does not match its encoding")
	}
	return p, nil
}

// sshSig is a verified signature's facts.
type sshSig struct {
	pub   *sshPub
	flags byte   // FIDO2 flags (sk keys)
	count uint32 // FIDO2 signature counter (sk keys)
}

// verifySSHSig checks an armored SSHSIG over msg in sigNamespace by the
// trusted key, and returns what the signature says about how it was made.
func verifySSHSig(armored, msg []byte, trusted *sshPub) (*sshSig, error) {
	blk, rest := pem.Decode(armored)
	if blk == nil || blk.Type != "SSH SIGNATURE" || len(bytes.TrimSpace(rest)) != 0 {
		return nil, errors.New("not an SSH signature")
	}
	b := blk.Bytes
	if len(b) < 6 || string(b[:6]) != "SSHSIG" {
		return nil, errors.New("bad SSHSIG magic")
	}
	r := &reader{b: b[6:]}
	if v := r.u32(); v != 1 {
		return nil, fmt.Errorf("SSHSIG version %d", v)
	}
	pubBlob, ns, reserved, hashAlg, sigBlob := r.str(), r.str(), r.str(), r.str(), r.str()
	if err := r.done(); err != nil {
		return nil, fmt.Errorf("SSHSIG: %v", err)
	}
	if !bytes.Equal(pubBlob, trusted.blob) {
		return nil, errors.New("signature is not by the trusted key")
	}
	if string(ns) != sigNamespace {
		return nil, fmt.Errorf("signature namespace %q (want %q)", ns, sigNamespace)
	}
	var h []byte
	switch string(hashAlg) {
	case "sha512":
		s := sha512.Sum512(msg)
		h = s[:]
	case "sha256":
		s := sha256.Sum256(msg)
		h = s[:]
	default:
		return nil, fmt.Errorf("hash %q", hashAlg)
	}
	var signed bytes.Buffer
	signed.WriteString("SSHSIG")
	putStr(&signed, ns)
	putStr(&signed, reserved)
	putStr(&signed, hashAlg)
	putStr(&signed, h)
	sr := &reader{b: sigBlob}
	styp, sig := string(sr.str()), sr.str()
	out := &sshSig{pub: trusted}
	data := signed.Bytes()
	switch {
	case styp == typeEd25519 && trusted.typ == typeEd25519:
	case styp == typeSKEd && trusted.typ == typeSKEd, styp == typeSKEC && trusted.typ == typeSKEC:
		// The authenticator signs sha256(application) || flags ||
		// counter || sha256(message) (PROTOCOL.u2f).
		out.flags, out.count = sr.byte1(), sr.u32()
		app := sha256.Sum256([]byte(trusted.app))
		m := sha256.Sum256(data)
		var d bytes.Buffer
		d.Write(app[:])
		d.WriteByte(out.flags)
		binary.Write(&d, binary.BigEndian, out.count)
		d.Write(m[:])
		data = d.Bytes()
	default:
		return nil, fmt.Errorf("signature type %q for a %s key", styp, trusted.typ)
	}
	if err := sr.done(); err != nil {
		return nil, fmt.Errorf("signature: %v", err)
	}
	if trusted.ec != nil {
		// The ECDSA signature is (mpint r, mpint s) over sha256(data) (RFC 5656).
		er := &reader{b: sig}
		rb, sb := er.str(), er.str()
		if err := er.done(); err != nil {
			return nil, fmt.Errorf("ecdsa signature: %v", err)
		}
		h := sha256.Sum256(data)
		if !ecdsa.Verify(trusted.ec, h[:], new(big.Int).SetBytes(rb), new(big.Int).SetBytes(sb)) {
			return nil, errors.New("BAD SIGNATURE")
		}
		return out, nil
	}
	if len(sig) != ed25519.SignatureSize || !ed25519.Verify(trusted.key, data, sig) {
		return nil, errors.New("BAD SIGNATURE")
	}
	return out, nil
}

func elliptic256() elliptic.Curve { return elliptic.P256() }
