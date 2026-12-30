package main

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

const testCommit = "0123456789abcdef0123456789abcdef01234567"

// fixture lays out a fake build and source tree (the image and ELF are
// stand-ins; their provenance manifest matches them as mkimage's would).
func fixture(t *testing.T) (build, root string) {
	d := t.TempDir()
	build, root = filepath.Join(d, "build"), filepath.Join(d, "src")
	os.MkdirAll(build, 0o755)
	os.MkdirAll(filepath.Join(root, "kernel/linux"), 0o755)
	img, elf := []byte("IMAGE-BYTES"), []byte("\x7fELF-KERNEL 0.1.0 "+testCommit)
	sum := func(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }
	prov, _ := json.Marshal(map[string]any{"image_sha256": sum(img), "kernel_elf_sha256": sum(elf), "go_version": "go1.27.5", "go_elf_bytes_unmodified": true, "build_settings": map[string]string{"GOARCH": "arm64"}})
	os.WriteFile(filepath.Join(build, "cookie-m00.img"), img, 0o644)
	os.WriteFile(filepath.Join(build, "kernel-m00.elf"), elf, 0o644)
	os.WriteFile(filepath.Join(build, "cookie-m00.manifest.json"), prov, 0o644)
	os.WriteFile(filepath.Join(build, "LICENSE.go"), []byte("the Go licence"), 0o644)
	os.WriteFile(filepath.Join(root, "toolchain.lock"), []byte("GO_VERSION=go1.27.5\nGO_ARCHIVE_SHA256=ab\nGOOS=linux\nGOARCH=arm64\nCGO_ENABLED=0\n"), 0o644)
	os.WriteFile(filepath.Join(root, "CHANGELOG.md"), []byte("# Changelog\n\n## 0.1.0\n\n- first\n"), 0o644)
	os.WriteFile(filepath.Join(root, "LICENSE"), []byte("BSD-3-Clause"), 0o644)
	os.WriteFile(filepath.Join(root, "NOTICE"), []byte("notice"), 0o644)
	os.WriteFile(filepath.Join(root, "kernel/linux/syscall.go"), []byte(`package linux
const (
	nrRead, nrWrite = 63, 64
	nrUnused = 999
)
type Kernel struct{}
func (k *Kernel) syscallNr(nr uint64) {
	switch nr {
	case nrRead:
	case nrWrite:
	}
}
`), 0o644)
	return build, root
}

type signer = func([]byte) ([]byte, error)

func release(t *testing.T, channel string, sign signer) (dir string, files map[string][]byte) {
	build, root := fixture(t)
	m, payload, err := pack(build, root, "0.1.0", channel, testCommit, false, 1797000000)
	if err != nil {
		t.Fatal(err)
	}
	dir = filepath.Join(t.TempDir(), "rel")
	if err := write(dir, m, payload, sign, 1797000000); err != nil {
		t.Fatal(err)
	}
	files, err = load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return dir, files
}

// softKey is an ephemeral ed25519 key made by OpenSSH's ssh-keygen (test
// only, deleted with the test's directory), signed through "ssh-keygen
// -Y sign" as pack does.
func softKey(t *testing.T) (*sshPub, signer, string) {
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("ssh-keygen (OpenSSH) not installed")
	}
	key := filepath.Join(t.TempDir(), "id")
	if out, err := exec.Command("ssh-keygen", "-q", "-t", "ed25519", "-N", "", "-C", "test", "-f", key).CombinedOutput(); err != nil {
		t.Fatalf("ssh-keygen: %v %s", err, out)
	}
	pb, _ := os.ReadFile(key + ".pub")
	pub, err := parseAuthorizedKey(pb)
	if err != nil {
		t.Fatal(err)
	}
	sign, err := sshSigner(key, "nightly")
	if err != nil {
		t.Fatal(err)
	}
	return pub, sign, key
}

func sshStr(b *bytes.Buffer, s []byte) { putStr(b, s) }

// fakeAuthenticator stands in for a FIDO2 key (no hardware in tests): an
// ed25519 key that signs the PROTOCOL.u2f message with the given flags.
// OpenSSH's own verifier checks its output (TestHardwareSignature).
type fakeAuthenticator struct {
	priv    ed25519.PrivateKey
	pub     *sshPub
	flags   byte
	counter uint32
}

func newAuthenticator(t *testing.T, flags byte) *fakeAuthenticator {
	pk, priv, _ := ed25519.GenerateKey(rand.Reader)
	var blob bytes.Buffer
	sshStr(&blob, []byte(typeSKEd))
	sshStr(&blob, pk)
	sshStr(&blob, []byte("ssh:"))
	pub, err := parsePubBlob(blob.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	return &fakeAuthenticator{priv: priv, pub: pub, flags: flags, counter: 7}
}

func (a *fakeAuthenticator) line() string {
	return typeSKEd + " " + base64.StdEncoding.EncodeToString(a.pub.blob) + " test"
}

func (a *fakeAuthenticator) sign(msg []byte) ([]byte, error) {
	h := sha512.Sum512(msg)
	var signed bytes.Buffer
	signed.WriteString("SSHSIG")
	sshStr(&signed, []byte(sigNamespace))
	sshStr(&signed, nil)
	sshStr(&signed, []byte("sha512"))
	sshStr(&signed, h[:])
	app := sha256.Sum256([]byte(a.pub.app))
	m := sha256.Sum256(signed.Bytes())
	var d bytes.Buffer
	d.Write(app[:])
	d.WriteByte(a.flags)
	binary.Write(&d, binary.BigEndian, a.counter)
	d.Write(m[:])
	var sig bytes.Buffer
	sshStr(&sig, []byte(typeSKEd))
	sshStr(&sig, ed25519.Sign(a.priv, d.Bytes()))
	sig.WriteByte(a.flags)
	binary.Write(&sig, binary.BigEndian, a.counter)
	var out bytes.Buffer
	out.WriteString("SSHSIG")
	binary.Write(&out, binary.BigEndian, uint32(1))
	sshStr(&out, a.pub.blob)
	sshStr(&out, []byte(sigNamespace))
	sshStr(&out, nil)
	sshStr(&out, []byte("sha512"))
	sshStr(&out, sig.Bytes())
	return pem.EncodeToMemory(&pem.Block{Type: "SSH SIGNATURE", Bytes: out.Bytes()}), nil
}

// opensshVerify runs OpenSSH's verifier on (sig, msg) for the key line.
func opensshVerify(t *testing.T, keyLine string, sig, msg []byte) error {
	d := t.TempDir()
	os.WriteFile(filepath.Join(d, "allowed"), []byte("rel@test "+keyLine+"\n"), 0o644)
	os.WriteFile(filepath.Join(d, "sig"), sig, 0o644)
	cmd := exec.Command("ssh-keygen", "-Y", "verify", "-f", filepath.Join(d, "allowed"), "-I", "rel@test", "-n", sigNamespace, "-s", filepath.Join(d, "sig"))
	cmd.Stdin = bytes.NewReader(msg)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%v: %s", err, out)
	}
	return nil
}

func TestPackVerify(t *testing.T) {
	pub, sign, _ := softKey(t)
	dir, files := release(t, "nightly", sign)
	m, _, err := verify(files, pub)
	if err != nil {
		t.Fatalf("verify: %v", err)
	}
	if m.Version != "0.1.0" || m.Commit != testCommit || len(m.Files) != 10 {
		t.Fatalf("manifest: %+v", m)
	}
	tarFiles, err := load(filepath.Join(filepath.Dir(dir), "cookie-kernel-0.1.0-arm64.tar"))
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := verify(tarFiles, pub); err != nil {
		t.Fatalf("verify tar: %v", err)
	}
	var abi struct {
		Syscalls []struct {
			Nr int64
			ID string
		}
	}
	json.Unmarshal(files["abi.json"], &abi)
	if len(abi.Syscalls) != 2 || abi.Syscalls[0].Nr != 63 || abi.Syscalls[1].ID != "nrWrite" {
		t.Fatalf("syscall table: %+v", abi.Syscalls)
	}
}

func TestReproducible(t *testing.T) {
	// ed25519 signatures are deterministic: the same key gives the same bytes.
	_, sign, _ := softKey(t)
	d1, _ := release(t, "nightly", sign)
	d2, _ := release(t, "nightly", sign)
	t1, _ := os.ReadFile(filepath.Join(filepath.Dir(d1), "cookie-kernel-0.1.0-arm64.tar"))
	t2, _ := os.ReadFile(filepath.Join(filepath.Dir(d2), "cookie-kernel-0.1.0-arm64.tar"))
	if len(t1) == 0 || !bytes.Equal(t1, t2) {
		t.Fatal("two packs of the same inputs differ")
	}
}

func TestTamperRejected(t *testing.T) {
	pub, sign, _ := softKey(t)
	other, _, _ := softKey(t)
	_, base := release(t, "nightly", sign)
	clone := func() map[string][]byte {
		c := map[string][]byte{}
		for k, v := range base {
			c[k] = append([]byte(nil), v...)
		}
		return c
	}
	cases := map[string]func(map[string][]byte){
		"image byte": func(f map[string][]byte) { f["Image"][0] ^= 1 },
		"manifest field": func(f map[string][]byte) {
			f["manifest.json"] = bytes.Replace(f["manifest.json"], []byte(`"nightly"`), []byte(`"stable"`), 1)
		},
		"signature":    func(f map[string][]byte) { f["manifest.json.sig"][len(f["manifest.json.sig"])/2] ^= 1 },
		"extra file":   func(f map[string][]byte) { f["evil.sh"] = []byte("#!/bin/sh") },
		"missing file": func(f map[string][]byte) { delete(f, "kernel.elf") },
		"unsigned":     func(f map[string][]byte) { delete(f, "manifest.json.sig") },
	}
	for name, mutate := range cases {
		f := clone()
		mutate(f)
		if _, _, err := verify(f, pub); err == nil {
			t.Errorf("%s: tampered release verified", name)
		}
	}
	if _, _, err := verify(clone(), other); err == nil || !strings.Contains(err.Error(), "trusted key") {
		t.Errorf("wrong key: %v", err)
	}
}

// TestHardwareSignature: the FIDO2 signature layout OpenSSH writes for an
// ed25519-sk key; OpenSSH's verifier agrees with ours in both directions.
func TestHardwareSignature(t *testing.T) {
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("ssh-keygen (OpenSSH) not installed")
	}
	msg := []byte(`{"format":"cookie-kernel-release/1"}`)
	touched := newAuthenticator(t, skUserPresent|skUserVerified)
	sig, _ := touched.sign(msg)
	if err := opensshVerify(t, touched.line(), sig, msg); err != nil {
		t.Fatalf("OpenSSH rejects the sk signature layout: %v", err)
	}
	s, err := checkSig(sig, msg, touched.pub, "stable")
	if err != nil || s.flags != skUserPresent|skUserVerified || s.count != 7 {
		t.Fatalf("our verifier: %+v %v", s, err)
	}
	if _, err := checkSig(sig, append(msg, ' '), touched.pub, "stable"); err == nil {
		t.Fatal("changed message verified")
	}
	// No touch: the signature itself is valid (ssh-keygen -Y verify does not
	// check the flags), but testing/stable require user presence.
	untouched := newAuthenticator(t, 0)
	sig0, _ := untouched.sign(msg)
	if err := opensshVerify(t, untouched.line(), sig0, msg); err != nil {
		t.Fatalf("OpenSSH: %v", err)
	}
	if _, err := checkSig(sig0, msg, untouched.pub, "nightly"); err != nil {
		t.Fatalf("nightly: %v", err)
	}
	if _, err := checkSig(sig0, msg, untouched.pub, "testing"); err == nil {
		t.Fatal("testing accepted a signature without user presence")
	}
	// A whole testing release signed by the (fake) hardware key.
	_, files := release(t, "testing", touched.sign)
	if _, s, err := verify(files, touched.pub); err != nil || s.count != 7 {
		t.Fatalf("testing release: %v", err)
	}
}

// ecAuthenticator stands in for a P-256 security key (the macOS Secure
// Enclave through ssh-keychain.dylib, or a FIDO2 P-256 key).
type ecAuthenticator struct {
	priv  *ecdsa.PrivateKey
	pub   *sshPub
	flags byte
}

func newECAuthenticator(t *testing.T, flags byte) *ecAuthenticator {
	priv, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	point, _ := priv.PublicKey.Bytes()
	var blob bytes.Buffer
	sshStr(&blob, []byte(typeSKEC))
	sshStr(&blob, []byte("nistp256"))
	sshStr(&blob, point)
	sshStr(&blob, []byte("ssh:"))
	pub, err := parsePubBlob(blob.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	return &ecAuthenticator{priv: priv, pub: pub, flags: flags}
}

func (a *ecAuthenticator) line() string {
	return typeSKEC + " " + base64.StdEncoding.EncodeToString(a.pub.blob) + " test"
}

func (a *ecAuthenticator) sign(msg []byte) ([]byte, error) {
	h := sha512.Sum512(msg)
	var signed bytes.Buffer
	signed.WriteString("SSHSIG")
	sshStr(&signed, []byte(sigNamespace))
	sshStr(&signed, nil)
	sshStr(&signed, []byte("sha512"))
	sshStr(&signed, h[:])
	app := sha256.Sum256([]byte(a.pub.app))
	m := sha256.Sum256(signed.Bytes())
	var d bytes.Buffer
	d.Write(app[:])
	d.WriteByte(a.flags)
	binary.Write(&d, binary.BigEndian, uint32(3))
	d.Write(m[:])
	dh := sha256.Sum256(d.Bytes())
	r, s, err := ecdsa.Sign(rand.Reader, a.priv, dh[:])
	if err != nil {
		return nil, err
	}
	mpint := func(b *bytes.Buffer, v []byte) { // RFC 4251 mpint: a leading 0 if the top bit is set
		if len(v) > 0 && v[0]&0x80 != 0 {
			v = append([]byte{0}, v...)
		}
		sshStr(b, v)
	}
	var rs bytes.Buffer
	mpint(&rs, r.Bytes())
	mpint(&rs, s.Bytes())
	var sig bytes.Buffer
	sshStr(&sig, []byte(typeSKEC))
	sshStr(&sig, rs.Bytes())
	sig.WriteByte(a.flags)
	binary.Write(&sig, binary.BigEndian, uint32(3))
	var out bytes.Buffer
	out.WriteString("SSHSIG")
	binary.Write(&out, binary.BigEndian, uint32(1))
	sshStr(&out, a.pub.blob)
	sshStr(&out, []byte(sigNamespace))
	sshStr(&out, nil)
	sshStr(&out, []byte("sha512"))
	sshStr(&out, sig.Bytes())
	return pem.EncodeToMemory(&pem.Block{Type: "SSH SIGNATURE", Bytes: out.Bytes()}), nil
}

// TestSecureEnclaveSignature: the P-256 security-key signature layout
// (sk-ecdsa-sha2-nistp256); OpenSSH's verifier agrees with ours.
func TestSecureEnclaveSignature(t *testing.T) {
	if _, err := exec.LookPath("ssh-keygen"); err != nil {
		t.Skip("ssh-keygen (OpenSSH) not installed")
	}
	msg := []byte(`{"format":"cookie-kernel-release/1"}`)
	for i := 0; i < 8; i++ { // r and s with and without the top bit set
		a := newECAuthenticator(t, skUserPresent|skUserVerified)
		sig, _ := a.sign(msg)
		if err := opensshVerify(t, a.line(), sig, msg); err != nil {
			t.Fatalf("OpenSSH rejects the sk-ecdsa layout: %v", err)
		}
		if s, err := checkSig(sig, msg, a.pub, "stable"); err != nil || s.count != 3 {
			t.Fatalf("our verifier: %v", err)
		}
		if _, err := checkSig(sig, append(msg, ' '), a.pub, "stable"); err == nil {
			t.Fatal("changed message verified")
		}
		other := newECAuthenticator(t, skUserPresent)
		if _, err := verifySSHSig(sig, msg, other.pub); err == nil {
			t.Fatal("another key's signature verified")
		}
	}
	a := newECAuthenticator(t, skUserPresent)
	_, files := release(t, "stable", a.sign)
	if _, _, err := verify(files, a.pub); err != nil {
		t.Fatalf("stable release signed by a P-256 security key: %v", err)
	}
}

func TestChannelKeyPolicy(t *testing.T) {
	_, _, key := softKey(t)
	if _, err := sshSigner(key, "stable"); err == nil || !strings.Contains(err.Error(), "hardware key") {
		t.Fatalf("stable with a software key: %v", err)
	}
	// A testing release that carries a software signature does not verify.
	pub, sign, _ := softKey(t)
	build, root := fixture(t)
	m, payload, _ := pack(build, root, "0.1.0", "testing", testCommit, false, 1)
	dir := filepath.Join(t.TempDir(), "rel")
	if err := write(dir, m, payload, sign, 1); err != nil {
		t.Fatal(err)
	}
	files, _ := load(dir)
	if _, _, err := verify(files, pub); err == nil {
		t.Fatal("testing release with a software-key signature verified")
	}
}

func TestPolicy(t *testing.T) {
	build, root := fixture(t)
	for _, c := range []struct{ version, channel, commit string }{
		{"1.2", "testing", testCommit},      // not SemVer
		{"0.1.0", "beta", testCommit},       // unknown channel
		{"0.2.0-rc1", "stable", testCommit}, // stable pre-release
		{"0.1.0", "testing", "abc"},         // short commit
		{"0.3.0", "testing", testCommit},    // no changelog section
	} {
		if _, _, err := pack(build, root, c.version, c.channel, c.commit, false, 1); err == nil {
			t.Errorf("pack %+v accepted", c)
		}
	}
	if _, _, err := pack(build, root, "0.1.0", "testing", strings.Repeat("f", 40), false, 1); err == nil {
		t.Error("a build of another commit accepted")
	}
	os.WriteFile(filepath.Join(build, "cookie-m00.img"), []byte("OTHER"), 0o644)
	if _, _, err := pack(build, root, "0.1.0", "testing", testCommit, false, 1); err == nil {
		t.Error("image not matching its provenance accepted")
	}
}

func TestKeyNeverInTree(t *testing.T) {
	wd, _ := os.Getwd() // cmd/cookie-release: inside the repository's go.mod tree
	if in, err := insideTree(filepath.Join(wd, "release.key")); err != nil || !in {
		t.Fatalf("a key path in the source tree not detected: %v %v", in, err)
	}
	if _, err := sshSigner(filepath.Join(wd, "id"), "nightly"); err == nil || !strings.Contains(err.Error(), "inside the source tree") {
		t.Fatalf("a key in the source tree accepted: %v", err)
	}
}

// TestPackNeedsLicences: a release without one of the texts is not made.
func TestPackNeedsLicences(t *testing.T) {
	for _, n := range []string{"LICENSE", "NOTICE", "LICENSE.go"} {
		build, root := fixture(t)
		p := filepath.Join(root, n)
		if n == "LICENSE.go" {
			p = filepath.Join(build, n)
		}
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		if _, _, err := pack(build, root, "0.1.0", "nightly", testCommit, false, 1); err == nil {
			t.Fatalf("packed without %s", n)
		}
	}
}

// The dispatcher of the kernel beside this program is found: a release
// cannot be packed otherwise, and that would only be seen when one is made.
func TestSyscallTableOfThisTree(t *testing.T) {
	for _, arch := range []string{"arm64", "amd64"} {
		l, err := syscallTable("../../kernel/linux/syscall.go", arch)
		if err != nil || len(l) < 200 {
			t.Errorf("%s: %d system calls, %v", arch, len(l), err)
		}
	}
}
