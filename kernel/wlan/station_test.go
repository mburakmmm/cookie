package wlan

import (
	"bytes"
	"context"
	"crypto/aes"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"sync"
	"testing"
	"time"
)

func TestKeyVectors(t *testing.T) {
	x := func(s string) []byte { b, _ := hex.DecodeString(s); return b }
	if k, err := PMK("password", "IEEE"); err != nil || !bytes.Equal(k[:], x("f42c6fc52df0ebef9ebb4b90b38a5f902e83fe1b135a70e23aed762e9710a12e")) { // IEEE 802.11, J.4.2
		t.Errorf("%x %v", k, err)
	}
	if b := prf(bytes.Repeat([]byte{0x0b}, 20), "prefix", []byte("Hi There"), 16); !bytes.Equal(b, x("bcd4c650b30b9684951829e0d75f9d54")) { // J.3.2
		t.Errorf("%x", b)
	}
	kek := [16]byte(x("000102030405060708090a0b0c0d0e0f")) // RFC 3394, 4.1
	c := x("1fa68b0a8112b447aef34bd8fb5a7b829d3e862371d2cfe5")
	if b, err := unwrap(kek, c); err != nil || !bytes.Equal(b, x("00112233445566778899aabbccddeeff")) {
		t.Errorf("%x %v", b, err)
	}
	if !bytes.Equal(wrap(kek, x("00112233445566778899aabbccddeeff")), c) {
		t.Error("the test's wrap")
	}
	c[3]++
	if _, err := unwrap(kek, c); err == nil {
		t.Error("opened a changed one")
	}
	for _, p := range []string{"short", string(make([]byte, 10)), string(bytes.Repeat([]byte{'x'}, 64))} {
		if _, err := PMK(p, "x"); err == nil {
			t.Errorf("%q", p)
		}
	}
}

func wrap(kek [16]byte, p []byte) []byte {
	c, _ := aes.NewCipher(kek[:])
	b := append(bytes.Repeat([]byte{0xa6}, 8), p...)
	n := len(p) / 8
	var x [16]byte
	copy(x[:8], b)
	for j := 0; j < 6; j++ {
		for i := 1; i <= n; i++ {
			copy(x[8:], b[8*i:])
			c.Encrypt(x[:], x[:])
			binary.BigEndian.PutUint64(x[:8], binary.BigEndian.Uint64(x[:8])^uint64(n*j+i))
			copy(b[8*i:8*i+8], x[8:])
		}
	}
	copy(b, x[:8])
	return b
}

// access is a network, and the radio that brings us to it.
type access struct {
	t      *testing.T
	st     *Station
	net    Network
	pmk    [32]byte
	mu     sync.Mutex
	anonce [32]byte
	snonce [32]byte
	keys   session
	count  uint64
	got    []Key
	data   [][]byte // Ethernet-like data that came from us
	acks   int      // fourth messages
	joined uint16
	tuned  bool
	mute   bool
	rsn    []byte // what the third message says
	gtk    Key
	deaf   int // so many requests are not heard
	orders [][3]int
	fast   int      // so many of data have a class
	said   [][]byte // our action messages
	old    bool     // it lets us in as one of the old kind
	sae    *sae     // with WPA3
	direct bool
	token  bool // it first wants a word back
	later  bool // it first believes that we are still in it
	pw     string
	igtk   Key
	still  int // so often it said that we are in it
	quiet  bool
	begun  int
	ax     bool
}

var (
	bssid = [6]byte{2, 0, 0, 0, 0, 1}
	us    = [6]byte{2, 0, 0, 0, 0, 9}
)

func (a *access) MAC() [6]byte          { return us }
func (a *access) Tune(n *Network) error { a.tuned = true; return nil }
func (a *access) Untune()               { a.tuned = false }
func (a *access) Widest(int) int        { return 80 }
func (a *access) Newest() bool          { return a.ax }
func (a *access) Order(class uint8, start, size uint16) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.orders = append(a.orders, [3]int{int(class), int(start), int(size)})
	if class == 7 {
		return errShort
	}
	return nil
}
func (a *access) SetKey(k Key) error {
	a.mu.Lock()
	a.got = append(a.got, k)
	a.mu.Unlock()
	return nil
}
func (a *access) Joined(n *Network, aid uint16) error {
	a.joined = aid
	if n.Security != Open {
		go a.first()
	}
	return nil
}

func (a *access) air(kind, flags byte, to [6]byte, body []byte) []byte {
	b := make([]byte, 24)
	b[0], b[1] = kind, flags
	copy(b[4:], to[:])
	copy(b[10:], bssid[:])
	copy(b[16:], bssid[:])
	return append(b, body...)
}

func (a *access) eapol(b []byte) {
	a.st.Receive(Heard{Frame: a.air(0x08, flagFromAP, us, append([]byte(snap+"\x88\x8e"), b...))})
}

func (a *access) key(k *session, info uint16, nonce [32]byte, data []byte) []byte {
	a.count++
	s := &supplicant{}
	b := s.message(session{newer: a.net.Security == WPA3}, info, a.count, nonce, data)
	copy(b[81:97], make([]byte, 16))
	if k != nil {
		copy(b[81:], proof(*k, b))
	}
	return b
}

func (a *access) first() { a.eapol(a.key(nil, infoPairwise|infoAck, a.anonce, nil)) }

func (a *access) groupData(rsn []byte) []byte {
	var b []byte
	if rsn != nil {
		b = append([]byte{elementRSN, byte(len(rsn))}, rsn...)
	}
	b = append(b, "\xdd\x16\x00\x0f\xac\x01"...)
	b = append(append(b, a.gtk.ID, 0), a.gtk.Key[:]...)
	if a.net.Security == WPA3 {
		if a.direct && rsn != nil {
			b = append(b, elementRSNX, 1, rsnxDirect)
		}
		b = append(append(b, "\xdd\x1c\x00\x0f\xac\x09"...), a.igtk.ID, 0, byte(a.igtk.Seq), 0, 0, 0, 0, 0)
		b = append(b, a.igtk.Key[:]...)
	}
	if n := len(b) % 8; n != 0 {
		b = append(append(b, 0xdd), make([]byte, 7-n)...)
	}
	return wrap(a.keys.kek, b)
}

func (a *access) third() []byte {
	return a.key(&a.keys, infoPairwise|infoAck|infoMIC|infoInstall|infoSecure|infoEncrypted, a.anonce, a.groupData(a.rsn))
}

func (a *access) Transmit(f []byte, encrypt bool) error {
	f = append([]byte{}, f...)
	if !a.tuned || [6]byte(f[4:10]) != bssid || [6]byte(f[10:16]) != us {
		a.t.Errorf("sent % x", f)
	}
	if a.mute {
		return nil
	}
	if a.net.Security == WPA3 && len(a.got) != 0 && f[0]&0x0c == 0 && (!encrypt || f[1]&flagProtected == 0) {
		a.t.Errorf("sent in the open % x", f)
	}
	switch f[0] {
	case mgmtAuth:
		if a.deaf > 0 {
			a.deaf--
			return nil
		}
		if a.net.Security == WPA3 {
			a.auth(f[24:])
			return nil
		}
		go a.st.Receive(Heard{Frame: a.air(mgmtAuth, 0, us, []byte{0, 0, 2, 0, 0, 0})})
	case mgmtJoin:
		if a.net.Security != Open && !bytes.HasSuffix(f, append(a.wants(), a.net.link(a.Widest, a.ax).abilities()...)) {
			a.t.Errorf("request % x", f)
		}
		if a.later {
			a.later = false
			go a.st.Receive(Heard{Frame: a.air(mgmtJoined, 0, us, []byte{0x11, 0, statusLater, 0, 0, 0, elementLater, 5, 3, 20, 0, 0, 0})})
			return nil
		}
		b := []byte{0x11, 0, 0, 0, 5, 0xc0}
		if !a.old {
			b = append(b, a.net.Elements...)
		}
		go a.st.Receive(Heard{Frame: a.air(mgmtJoined, 0, us, b)})
	case mgmtAction:
		if b := f[24:]; b[0] == categoryStillYou {
			a.mu.Lock()
			if a.said = append(a.said, append([]byte{}, b...)); b[1] == stillAsk && !a.quiet {
				a.still++
				go a.st.Receive(a.hidden(mgmtAction, uint64(100+a.still), []byte{categoryStillYou, stillYes, b[2], b[3]}))
			}
			a.mu.Unlock()
			return nil
		}
		a.mu.Lock()
		a.said = append(a.said, f[24:])
		a.mu.Unlock()
	case 0x88:
		if f[24] != 0 || f[25] != 0 {
			a.t.Errorf("class % x", f[24:26])
		}
		a.mu.Lock()
		a.data = append(a.data, append(append([]byte{}, f[16:22]...), f[32:]...))
		a.fast++
		a.mu.Unlock()
	case 0x08:
		b := f[24+8:]
		if string(f[24:32]) != snap+"\x88\x8e" {
			a.mu.Lock()
			a.data = append(a.data, append(append([]byte{}, f[16:22]...), f[30:]...))
			a.mu.Unlock()
			return nil
		}
		if info := binary.BigEndian.Uint16(b[5:]); info&infoPairwise != 0 && info&infoSecure == 0 { // the second
			a.snonce = [32]byte(b[17:49])
			a.keys = newSession(a.pmk, bssid, us, a.anonce, a.snonce, a.net.Security == WPA3)
			if !proven(a.keys, b) {
				go a.st.Receive(Heard{Frame: a.air(mgmtLeave, 0, us, []byte{15, 0})})
				return nil
			}
			go a.eapol(a.third())
		} else if proven(a.keys, b) {
			a.mu.Lock()
			a.acks++
			a.mu.Unlock()
		}
	}
	return nil
}

// wants is what the request must have.
func (a *access) wants() []byte {
	b := append([]byte{48, 20}, ourRSN...)
	if a.net.Security == WPA3 {
		if b = append([]byte{48, 26}, ourRSN3...); a.direct {
			b = append(b, elementRSNX, 1, rsnxDirect)
		}
	}
	return b
}

// auth is the network's side of SAE.
func (a *access) auth(b []byte) {
	say := func(seq, status byte, body []byte) {
		go a.st.Receive(Heard{Frame: a.air(mgmtAuth, 0, us, append([]byte{authSAE, 0, seq, 0, status, 0}, body...))})
	}
	if b[2] == 2 {
		if !a.sae.check(b[6:]) {
			say(2, statusChallenge, nil)
			return
		}
		a.pmk = [32]byte(a.sae.pmk)
		say(2, 0, a.sae.proof(1))
		return
	}
	a.begun++
	word, status, m := []byte("a word"), byte(0), b[8:]
	if a.direct {
		status = statusDirect
	}
	if a.token {
		var got []byte
		if a.direct {
			if got = m[96:]; len(got) > 3 {
				got = got[3:]
			}
		} else if len(m) > 96 {
			got, m = m[:len(m)-96], m[len(m)-96:]
		}
		if string(got) != string(word) {
			if a.direct {
				word = append([]byte{elementExtra, byte(1 + len(word)), extraToken}, word...)
			}
			say(1, statusToken, append([]byte{19, 0}, word...))
			return
		}
	}
	a.sae, _ = newSAE(a.pw, "home", bssid, us, a.direct, randomBytes)
	if b[4] != status || a.sae.peer(m) != nil {
		a.t.Errorf("SAE % x", b)
	}
	say(1, status, append([]byte{19, 0}, a.sae.commit...))
}

// hidden is a management message that only we can read.
func (a *access) hidden(kind byte, pn uint64, body []byte) Heard {
	b := []byte{byte(pn), byte(pn >> 8), 0, 0x20, 0, 0, 0, 0}
	return Heard{Frame: a.air(kind, flagProtected, us, append(append(b, body...), "12345678"...)), Decrypted: true}
}

// toAll is one with a proof.
func (a *access) toAll(kind byte, pn uint64, body []byte) Heard {
	e := []byte{elementProof, 16, a.igtk.ID, 0, byte(pn), 0, 0, 0, 0, 0}
	f := a.air(kind, 0, [6]byte{255, 255, 255, 255, 255, 255}, append(append(append([]byte{}, body...), e...), make([]byte, 8)...))
	copy(f[len(f)-8:], broadcastMAC(a.igtk.Key, f))
	return Heard{Frame: f}
}

func newAccess(t *testing.T, s Security) *access {
	a := &access{t: t, net: Network{BSSID: bssid, SSID: "home", Channel: 6, Security: s}, anonce: [32]byte{1, 2, 3}, gtk: Key{Group: true, ID: 1, Key: [16]byte{7}}}
	if s != Open {
		a.net.RSN = []byte(ourRSN)
	}
	if s == WPA3 {
		a.net.RSN = []byte(ourRSN3)
		a.igtk, a.pw = Key{Group: true, Manage: true, ID: 4, Seq: 5, Key: [16]byte{9}}, "right password"
	}
	a.rsn = a.net.RSN
	a.pmk, _ = PMK("right password", "home")
	return a
}

func (a *access) station() (up chan []byte, down chan error) {
	up, down = make(chan []byte, 8), make(chan error, 1)
	a.st = NewStation(a, func(b []byte) { up <- b }, func(err error) { down <- err })
	return
}

func wait(t *testing.T, what string, f func() bool) {
	t.Helper()
	for i := 0; !f(); i++ {
		if i == 400 {
			t.Fatal(what)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// sealed is a data message as the card gives it after opening it.
func (a *access) sealed(to [6]byte, id byte, pn byte, body string) Heard {
	b := append([]byte{pn, 0, 0, 0x20 | id<<6, 0, 0, 0, 0}, body...)
	return Heard{Frame: a.air(0x08, flagFromAP|flagProtected, to, append(b, "12345678"...)), Decrypted: true}
}

func TestJoin(t *testing.T) {
	a := newAccess(t, WPA2)
	a.deaf = 1
	up, down := a.station()
	if err := a.st.Join(context.Background(), a.net, Login{PMK: &a.pmk}); err != nil {
		t.Fatal(err)
	}
	if a.joined != 5 || len(a.got) != 2 || a.got[0].Key != a.keys.tk || a.got[0].Group || a.got[1] != a.gtk {
		t.Fatalf("%d %+v", a.joined, a.got)
	}
	eth := "\x02\x00\x00\x00\x00\x07" + string(us[:]) + "\x08\x00hello"
	if err := a.st.Send([]byte(eth)); err != nil || len(a.data) != 1 || string(a.data[0]) != eth[:6]+eth[12:] {
		t.Errorf("%v %q", err, a.data)
	}

	// The third message again: our answer was lost. The keys stay as they are.
	a.eapol(a.third())
	wait(t, "no second answer", func() bool { a.mu.Lock(); defer a.mu.Unlock(); return a.acks == 2 })
	if len(a.got) != 2 {
		t.Error("the keys were installed again")
	}

	all := [6]byte{255, 255, 255, 255, 255, 255}
	body := snap + "\x08\x00hi"
	inOpen := Heard{Frame: a.air(0x08, flagFromAP, us, []byte(body))}
	undone := a.sealed(us, 0, 9, body)
	undone.Decrypted = false
	parts := a.sealed(us, 0, 9, body)
	parts.Parts = true
	stripped := a.sealed(us, 0, 3, body)
	stripped.Frame, stripped.Stripped = stripped.Frame[:len(stripped.Frame)-8], true
	for i, c := range []struct {
		h    Heard
		pass bool
	}{
		{a.sealed(us, 0, 1, body), true},
		{a.sealed(us, 0, 1, body), false}, // again
		{a.sealed(us, 0, 2, body), true},
		{stripped, true},
		{inOpen, false},
		{undone, false},
		{parts, false},
		{a.sealed(us, 1, 9, body), false},  // to us with the group's key
		{a.sealed(all, 1, 1, body), true},  // to all
		{a.sealed(all, 1, 1, body), false}, // again
		{a.sealed(all, 2, 5, body), false}, // with a key that nobody gave
		{a.sealed([6]byte{2, 5}, 0, 9, body), false},
		{a.sealed(us, 0, 10, "rubbish."), false},
	} {
		a.st.Receive(c.h)
		select {
		case b := <-up:
			if !c.pass || string(b[14:]) != "hi" || b[12] != 8 {
				t.Errorf("%d: passed %q", i, b)
			}
		default:
			if c.pass {
				t.Errorf("%d: lost", i)
			}
		}
	}

	// A new key for the group; then the same again.
	a.gtk = Key{Group: true, ID: 2, Key: [16]byte{8}}
	for n := 3; n <= 4; n++ {
		a.eapol(a.key(&a.keys, infoAck|infoMIC|infoSecure|infoEncrypted, [32]byte{}, a.groupData(nil)))
		wait(t, "no answer to the new key", func() bool { a.mu.Lock(); defer a.mu.Unlock(); return a.acks == n })
	}
	if len(a.got) != 3 || a.got[2] != a.gtk {
		t.Errorf("%+v", a.got)
	}
	if a.st.Receive(a.sealed(all, 2, 5, body)); len(up) != 1 {
		t.Error("the new key does not work")
	}

	a.st.Receive(Heard{Frame: a.air(mgmtLeave, 0, us, []byte{2, 0})})
	select {
	case <-down:
	case <-time.After(2 * time.Second):
		t.Fatal("still there")
	}
	if a.tuned || a.st.Send([]byte(eth)) == nil {
		t.Error("not over")
	}
}

func TestJoinOpen(t *testing.T) {
	a := newAccess(t, Open)
	up, down := a.station()
	ctx, cancel := context.WithCancel(context.Background())
	if err := a.st.Join(ctx, a.net, Login{}); err != nil {
		t.Fatal(err)
	}
	cancel() // it was only about the way in
	time.Sleep(20 * time.Millisecond)
	if a.st.Receive(Heard{Frame: a.air(0x08, flagFromAP, us, []byte(snap+"\x08\x00hi"))}); len(up) != 1 {
		t.Error("lost")
	}
	a.st.Leave()
	if a.tuned || len(down) != 0 {
		t.Error("left badly")
	}
}

func TestJoinRefused(t *testing.T) {
	a := newAccess(t, WPA2)
	a.station()
	wrong, _ := PMK("wrong password", "home")
	if err := a.st.Join(context.Background(), a.net, Login{PMK: &wrong}); !errors.Is(err, ErrPassword) || len(a.got) != 0 {
		t.Error(err)
	}
	// Another network of the same name that says it is weaker than it is.
	a = newAccess(t, WPA2)
	a.rsn = append([]byte{}, a.rsn...)
	a.rsn[len(a.rsn)-2] = 0x80
	a.station()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if err := a.st.Join(ctx, a.net, Login{PMK: &a.pmk}); err == nil || len(a.got) != 0 || a.tuned {
		t.Error(err)
	}
	a = newAccess(t, WPA2)
	a.mute = true
	a.station()
	if err := a.st.Join(context.Background(), a.net, Login{PMK: &a.pmk}); err == nil || a.tuned {
		t.Error(err)
	}
	for _, n := range []Network{{Security: WPA3}, {Security: WEP}, {Security: WPA2, RSN: []byte("\x01\x00\x00\x0f\xac\x02" + ourRSN[6:])},
		{Security: WPA2, RSN: []byte(ourRSN[:18] + "\xc0\x00")}} {
		if n.usable(Login{PMK: &wrong}) == nil {
			t.Errorf("%+v", n)
		}
	}
}

func FuzzReceive(f *testing.F) {
	a := &access{net: Network{BSSID: bssid}}
	f.Add(a.sealed(us, 0, 1, snap+"\x08\x00hi").Frame)
	f.Add(a.air(0x08, flagFromAP, us, []byte(snap+"\x88\x8e....")))
	f.Fuzz(func(t *testing.T, b []byte) {
		s := NewStation(a, func([]byte) {}, func(error) {})
		for _, protect := range []bool{false, true} {
			s.net, s.open, s.secure, s.keyed, s.in = &a.net, true, true, true, make(chan message, 1)
			s.protect, s.allKeys[0] = protect, &Key{}
			s.Receive(Heard{Frame: b, Decrypted: true})
			s.Receive(Heard{Frame: b, Decrypted: true, Stripped: true})
		}
	})
}

func FuzzKeys(f *testing.F) {
	a := &access{}
	f.Add(a.key(nil, infoPairwise|infoAck, a.anonce, nil))
	f.Add(a.third())
	f.Fuzz(func(t *testing.T, b []byte) {
		s := &supplicant{random: func([]byte) {}, have: true}
		s.handle(b)
		s.newer = true
		s.handle(b)
	})
}

func TestProofs(t *testing.T) { // RFC 4493, 4
	x := func(s string) []byte { b, _ := hex.DecodeString(s); return b }
	key := [16]byte(x("2b7e151628aed2a6abf7158809cf4f3c"))
	m := x("6bc1bee22e409f96e93d7e117393172aae2d8a571e03ac9c9eb76fac45af8e5130c81c46a35ce411")
	for n, want := range map[int]string{0: "bb1d6929e95937287fa37d129b756746", 16: "070a16b46b4d4144f79bdd9dd04a287c", 40: "dfa66747de9ae63030ca32611497c827"} {
		if c := cmac(key, m[:n]); !bytes.Equal(c[:], x(want)) {
			t.Errorf("%d: %x", n, c)
		}
	}
}

func TestJoinWPA3(t *testing.T) {
	for _, how := range []struct{ direct, token, later bool }{{false, false, false}, {true, false, false}, {false, true, false}, {true, true, true}} {
		a := newAccess(t, WPA3)
		a.direct, a.token, a.later = how.direct, how.token, how.later
		if a.direct {
			a.net.Elements = append(append([]byte{}, a.net.Elements...), elementRSNX, 1, rsnxDirect)
		}
		up, down := a.station()
		if err := a.st.Join(context.Background(), a.net, Login{Password: a.pw}); err != nil {
			t.Fatal(how, err)
		}
		if len(a.got) != 2 || !a.got[0].Protect || a.got[0].Key != a.keys.tk || a.got[1] != a.gtk {
			t.Errorf("%+v", a.got)
		}
		if a.st.Receive(a.sealed(us, 0, 1, snap+"\x08\x00hi")); len(up) != 1 {
			t.Error("lost")
		}
		out := func(what string, h Heard, want bool) {
			t.Helper()
			a.st.Receive(h)
			select {
			case err := <-down:
				if !want {
					t.Fatalf("%v: %s: out: %v", how, what, err)
				}
			case <-time.After(30 * time.Millisecond):
				if want {
					t.Fatalf("%v: %s: still in", how, what)
				}
			}
		}
		bye := []byte{2, 0}
		// Anyone can say goodbye for the network: then we ask it.
		out("a false goodbye", Heard{Frame: a.air(mgmtLeave, 0, us, bye)}, false)
		wait(t, "the network was not asked", func() bool { a.mu.Lock(); defer a.mu.Unlock(); return a.still == 1 })
		out("one to all", Heard{Frame: a.air(mgmtLeave, 0, [6]byte{255, 255, 255, 255, 255, 255}, bye)}, false)
		old := a.toAll(mgmtLeave, 5, bye)
		out("an old one to all", old, false)
		bad := a.toAll(mgmtLeave, 6, bye)
		bad.Frame[headerLen] ^= 1
		out("a changed one to all", bad, false)
		undone := a.hidden(mgmtLeave, 200, bye)
		undone.Decrypted = false
		out("one that did not open", undone, false)
		out("an old one", a.hidden(mgmtLeave, 50, bye), false)
		// It asks us.
		a.st.Receive(a.hidden(mgmtAction, 201, []byte{categoryStillYou, stillAsk, 7, 8}))
		wait(t, "no answer", func() bool {
			a.mu.Lock()
			defer a.mu.Unlock()
			return len(a.said) != 0 && string(a.said[len(a.said)-1]) == "\x08\x01\x07\x08"
		})
		if how.direct {
			out("the network's goodbye to all", a.toAll(mgmtLeave, 6, bye), true)
		} else {
			out("the network's goodbye", a.hidden(mgmtLeave, 202, bye), true)
		}
		if a.tuned {
			t.Error("not over")
		}
	}
}

func TestWPA3Refused(t *testing.T) {
	a := newAccess(t, WPA3)
	a.station()
	if err := a.st.Join(context.Background(), a.net, Login{Password: "wrong password"}); !errors.Is(err, ErrPassword) || len(a.got) != 0 {
		t.Error(err)
	}
	if err := a.st.Join(context.Background(), a.net, Login{PMK: &a.pmk}); err == nil {
		t.Error("in with the key of WPA2")
	}
	// It says in the beacons that it knows only the older way, and it is not so.
	a = newAccess(t, WPA3)
	a.station()
	a.net.Elements = append(append([]byte{}, a.net.Elements...), elementRSNX, 1, 0)
	ctx, cancel := context.WithTimeout(context.Background(), 400*time.Millisecond)
	defer cancel()
	if err := a.st.Join(ctx, a.net, Login{Password: a.pw}); err == nil || len(a.got) != 0 {
		t.Error("the network's word on its security has changed")
	}
	// The network has started anew: it does not answer our question.
	a = newAccess(t, WPA3)
	a.quiet = true
	_, down := a.station()
	if err := a.st.Join(context.Background(), a.net, Login{Password: a.pw}); err != nil {
		t.Fatal(err)
	}
	a.st.Receive(Heard{Frame: a.air(mgmtLeave, 0, us, []byte{6, 0})})
	select {
	case <-down:
	case <-time.After(6 * time.Second):
		t.Error("still there")
	}
	l := Login{Password: "x"}
	for i, rsn := range []string{ourRSN3[:18] + "\x00\x00", ourRSN3[:18] + "\xc0\x00\x00\x00\x00\x0f\xac\x0c", ourRSN} {
		if n := (Network{Security: WPA3, RSN: []byte(rsn)}); n.usable(l) == nil {
			t.Error(i)
		}
	}
	if n := (Network{Security: WPA2 | WPA3, RSN: []byte(ourRSN3[:20])}); n.usable(l) != nil {
		t.Error("one that leaves out the usual")
	}
}
