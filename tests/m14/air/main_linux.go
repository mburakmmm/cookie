// Command air tests kernel/wlan against another implementation: the access
// point of wpa_supplicant, on a radio that Linux makes up (mac80211_hwsim).
// It is the air between them, and the card. Run it as root on Linux, after
//
//	modprobe mac80211_hwsim radios=1
//
//	air INTERFACE
package main

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/subtle"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"cookie/kernel/wlan"
)

const password = "flour and sugar"

var le = binary.LittleEndian

// ccm is the counter mode with proof of 802.11 (RFC 3610 with M=8, L=2).
func ccm(key [16]byte, f []byte, header int, open bool) ([]byte, bool) {
	h, v, body := f[:header], f[header:header+8], f[header+8:]
	c, _ := aes.NewCipher(key[:])
	class := byte(0)
	aad := []byte{h[0], h[1] &^ 0x38}
	if h[0]&0x0c == 8 {
		aad[0] &^= 0x70
	} else {
		class = 1 << 4 // a management message
	}
	aad = append(append(aad, h[4:22]...), h[22]&15, 0)
	if header == 26 {
		class = h[24] & 15
		aad = append(aad, class, 0)
	}
	nonce := append([]byte{class}, h[10:16]...)
	nonce = append(nonce, v[7], v[6], v[5], v[4], v[1], v[0])
	n := len(body)
	if open {
		n -= 8
	}
	if n < 0 {
		return nil, false
	}
	pad := func(b []byte) []byte { return append(b, make([]byte, -len(b)&15)...) }
	var x, s [16]byte
	sum := func(b []byte) {
		for ; len(b) > 0; b = b[16:] {
			subtle.XORBytes(x[:], x[:], b[:16])
			c.Encrypt(x[:], x[:])
		}
	}
	count := func(i int) { c.Encrypt(s[:], append(append([]byte{1}, nonce...), byte(i>>8), byte(i))) }
	out := make([]byte, n)
	for i := 0; i < n; i += 16 {
		count(i/16 + 1)
		subtle.XORBytes(out[i:], body[i:n], s[:])
	}
	plain := body[:n]
	if open {
		plain = out
	}
	sum(append(append([]byte{0x59}, nonce...), byte(n>>8), byte(n)))
	sum(pad(append([]byte{0, byte(len(aad))}, aad...)))
	sum(pad(append([]byte{}, plain...)))
	count(0)
	subtle.XORBytes(x[:], x[:], s[:])
	if open {
		return out, bytes.Equal(x[:8], body[n:])
	}
	return append(out, x[:8]...), true
}

func attr(typ uint16, v []byte) []byte {
	b := append(le.AppendUint16(le.AppendUint16(nil, uint16(4+len(v))), typ), v...)
	return append(b, make([]byte, -len(b)&3)...)
}

func attrs(b []byte) map[uint16][]byte {
	m := map[uint16][]byte{}
	for len(b) >= 4 {
		n := int(le.Uint16(b))
		if n < 4 || n > len(b) {
			break
		}
		m[le.Uint16(b[2:])&0x3fff] = b[4:n]
		b = b[min(len(b), (n+3)&^3):]
	}
	return m
}

// air is the medium of hwsim, and our card in it.
type air struct {
	fd     int
	family uint16
	own    [6]byte
	mu     sync.Mutex
	phy    []byte // the access point's radio
	freq   []byte
	st     *wlan.Station
	keys   map[int]wlan.Key // 0: ours; 4 and more: the group's, by number
	pn     uint64
	seq    uint16
	nets   map[string]wlan.Network
	hidden map[byte]int // action messages that came encrypted, by category
	open   int          // robust ones that we sent in the open after the keys
	proven int          // goodbyes to all with a proof
	log    []string
}

func (a *air) send(typ uint16, cmd byte, attrs ...[]byte) {
	b := make([]byte, 16)
	b = append(b, cmd, 1, 0, 0)
	for _, x := range attrs {
		b = append(b, x...)
	}
	le.PutUint32(b, uint32(len(b)))
	le.PutUint16(b[4:], typ)
	le.PutUint16(b[6:], 1)
	if err := syscall.Sendto(a.fd, b, 0, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK}); err != nil {
		fmt.Println("send:", err)
	}
}

func (a *air) read(f func(typ uint16, cmd byte, at map[uint16][]byte)) error {
	b := make([]byte, 64<<10)
	n, _, err := syscall.Recvfrom(a.fd, b, 0)
	for b = b[:max(n, 0)]; len(b) >= 20; {
		l := int(le.Uint32(b))
		if l < 20 || l > len(b) {
			break
		}
		f(le.Uint16(b[4:]), b[16], attrs(b[20:l]))
		b = b[min(len(b), (l+3)&^3):]
	}
	return err
}

func start() (*air, error) {
	fd, err := syscall.Socket(syscall.AF_NETLINK, syscall.SOCK_RAW, 16)
	if err != nil {
		return nil, err
	}
	if err := syscall.Bind(fd, &syscall.SockaddrNetlink{Family: syscall.AF_NETLINK}); err != nil {
		return nil, err
	}
	a := &air{fd: fd, own: [6]byte{2, 0, 0, 0, 0x77, 9}, nets: map[string]wlan.Network{}}
	a.send(16, 3, attr(2, []byte("MAC80211_HWSIM\x00")))
	a.read(func(typ uint16, _ byte, at map[uint16][]byte) {
		if len(at[1]) == 2 {
			a.family = le.Uint16(at[1])
		}
	})
	if a.family == 0 {
		return nil, errors.New("mac80211_hwsim is not there")
	}
	a.send(a.family, 1)
	go func() {
		for {
			if err := a.read(func(typ uint16, cmd byte, at map[uint16][]byte) {
				if typ == a.family && cmd == 2 {
					a.heard(at)
				}
			}); err != nil && err != syscall.ENOBUFS && err != syscall.EINTR {
				return
			}
		}
	}()
	return a, nil
}

// heard takes what the access point sends.
func (a *air) heard(at map[uint16][]byte) {
	f := append([]byte{}, at[3]...)
	if len(f) < 24 {
		return
	}
	a.mu.Lock()
	a.phy, a.freq = append([]byte{}, at[2]...), append([]byte{}, at[19]...)
	st := a.st
	mine := [6]byte(f[4:10]) == a.own
	flags := le.Uint32(at[4])
	if mine {
		flags |= 1 << 2 // it was heard
	}
	h := wlan.Heard{Frame: f}
	if f[1]&0x40 != 0 && (mine || f[4]&1 != 0) && len(f) > 40 {
		n := 24
		if f[0]&0x8c == 0x88 {
			n = 26
		}
		id := int(f[n+3] >> 6)
		if f[4]&1 != 0 {
			id += 4
		}
		if k, ok := a.keys[id]; ok {
			if p, ok := ccm(k.Key, f, n, true); ok {
				copy(f[n+8:], p)
				if h.Decrypted = true; f[0] == 0xd0 && len(p) > 0 {
					a.hidden[p[0]]++
				}
			} else {
				a.log = append(a.log, fmt.Sprintf("a proof is wrong: % x", f[:n]))
			}
		}
	}
	if f[0] == 0xc0 && f[4]&1 != 0 && len(f) > 42 && f[len(f)-18] == 76 {
		a.proven++
	}
	if n, ok := wlan.ParseBeacon(f, 1, -40); ok {
		a.nets[n.SSID] = n
	}
	a.mu.Unlock()
	info := at[7]
	a.send(a.family, 3, attr(2, at[2]), attr(4, le.AppendUint32(nil, flags)), attr(8, at[8]), attr(6, le.AppendUint32(nil, 0xffffffd8)), attr(7, info))
	if st != nil {
		st.Receive(h)
	}
}

func (a *air) MAC() [6]byte                       { return a.own }
func (a *air) Widest(int) int                     { return 20 }
func (a *air) Newest() bool                       { return false }
func (a *air) Tune(*wlan.Network) error           { a.set(map[int]wlan.Key{}); return nil }
func (a *air) Joined(*wlan.Network, uint16) error { return nil }
func (a *air) Untune()                            { a.set(nil) }
func (a *air) Order(uint8, uint16, uint16) error  { return errors.New("no bundles here") }
func (a *air) set(k map[int]wlan.Key) {
	a.mu.Lock()
	a.keys, a.hidden, a.open = k, map[byte]int{}, 0
	a.mu.Unlock()
}
func (a *air) SetKey(k wlan.Key) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	id := int(k.ID)
	if k.Group {
		id += 4
	} else {
		a.pn = 0
	}
	a.keys[id] = k
	return nil
}

func (a *air) Transmit(f []byte, encrypt bool) error {
	f = append([]byte{}, f...)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.phy == nil {
		return errors.New("nobody is there")
	}
	a.seq += 16
	le.PutUint16(f[22:], a.seq)
	if k, ok := a.keys[0]; encrypt {
		if !ok {
			return errors.New("no key")
		}
		n := 24
		if f[0]&0x8c == 0x88 {
			n = 26
		}
		a.pn++
		p := a.pn
		f[1] |= 0x40
		v := []byte{byte(p), byte(p >> 8), 0, 0x20, byte(p >> 16), byte(p >> 24), 0, 0}
		f = append(append(append([]byte{}, f[:n]...), v...), f[n:]...)
		sealed, _ := ccm(k.Key, f, n, false)
		f = append(f[:n+8], sealed...)
	} else if ok && f[0]&0x0c == 0 && f[0] != 0xb0 && f[0] != 0 {
		a.open++
	}
	a.put(f)
	return nil
}

// put sends as it is; a.mu is held.
func (a *air) put(f []byte) {
	a.send(a.family, 2, attr(1, a.phy), attr(3, f), attr(5, le.AppendUint32(nil, 4)), attr(6, le.AppendUint32(nil, 0xffffffd8)), attr(19, a.freq))
}

var failed bool

func check(what string, ok bool, more ...any) {
	if ok {
		fmt.Println("PASS", what)
		return
	}
	failed = true
	fmt.Println("FAIL", what, fmt.Sprint(more...))
}

func until(limit time.Duration, f func() bool) bool {
	for end := time.Now().Add(limit); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if f() {
			return true
		}
	}
	return false
}

func main() {
	face := os.Args[1]
	a, err := start()
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	dir, _ := os.MkdirTemp("", "air")
	defer os.RemoveAll(dir)
	pmk := func(ssid string) wlan.Login { k, _ := wlan.PMK(password, ssid); return wlan.Login{PMK: &k} }
	for _, c := range []struct {
		name, global, network string
		login                 func(ssid string) wlan.Login
		wpa3                  bool
	}{
		{"WPA3, the older way", "sae_pwe=0", "key_mgmt=SAE ieee80211w=2", nil, true},
		{"WPA3, the newer way", "sae_pwe=1", "key_mgmt=SAE ieee80211w=2", nil, true},
		{"WPA2 and WPA3, by WPA3", "sae_pwe=2", "key_mgmt=SAE WPA-PSK ieee80211w=1", nil, true},
		{"WPA2 and WPA3, by WPA2", "sae_pwe=2", "key_mgmt=SAE WPA-PSK ieee80211w=1", pmk, false},
	} {
		ssid := "air " + c.name
		conf := filepath.Join(dir, "conf")
		lines := ""
		for _, l := range bytes.Split([]byte(c.network), []byte(" ieee")) {
			if bytes.HasPrefix(l, []byte("80211w")) {
				l = append([]byte("ieee"), l...)
			}
			lines += "\t" + string(l) + "\n"
		}
		os.WriteFile(conf, []byte(fmt.Sprintf("ctrl_interface=%s/ctl\nap_scan=2\np2p_disabled=1\n%s\nnetwork={\n\tssid=\"%s\"\n\tmode=2\n\tfrequency=2412\n%s\tproto=RSN\n\tpairwise=CCMP\n\tgroup=CCMP\n\tpsk=\"%s\"\n}\n", dir, c.global, ssid[:min(32, len(ssid))], lines, password)), 0600)
		ssid = ssid[:min(32, len(ssid))]
		out, _ := os.Create(filepath.Join(dir, "log"))
		ap := exec.Command("wpa_supplicant", "-i", face, "-c", conf, "-d")
		ap.Stdout, ap.Stderr = out, out
		if err := ap.Start(); err != nil {
			fmt.Println(err)
			os.Exit(1)
		}
		cli := func(args ...string) string {
			b, _ := exec.Command("wpa_cli", append([]string{"-p", dir + "/ctl", "-i", face}, args...)...).CombinedOutput()
			return string(bytes.TrimSpace(b))
		}
		var n wlan.Network
		if !until(10*time.Second, func() (ok bool) { a.mu.Lock(); n, ok = a.nets[ssid]; a.mu.Unlock(); return }) {
			check(c.name+": it is heard", false)
			b, _ := os.ReadFile(out.Name())
			fmt.Printf("%s\n", b[max(0, len(b)-1500):])
			ap.Process.Kill()
			ap.Wait()
			break
		}
		exec.Command("ip", "addr", "replace", "10.77.0.1/24", "dev", face).Run()
		up, down := make(chan []byte, 64), make(chan error, 1)
		st := wlan.NewStation(a, func(f []byte) {
			select {
			case up <- f:
			default:
			}
		}, func(err error) { down <- err })
		a.mu.Lock()
		a.st = st
		a.mu.Unlock()
		login := wlan.Login{Password: password}
		if c.login != nil {
			login = c.login(ssid)
		}
		join := func(l wlan.Login) (error, time.Duration) {
			ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
			defer cancel()
			t := time.Now()
			err := st.Join(ctx, n, l)
			return err, time.Since(t).Round(time.Millisecond)
		}
		if c.wpa3 {
			err, _ := join(wlan.Login{Password: "flour and salt"})
			check(c.name+": a wrong password is known as that", errors.Is(err, wlan.ErrPassword), err)
		}
		err, took := join(login)
		check(fmt.Sprintf("%s: in, after %v", c.name, took), err == nil, err)
		if err == nil {
			own := net.HardwareAddr(a.own[:])
			arp := func() bool {
				for len(up) > 0 {
					<-up
				}
				q := append(append([]byte{255, 255, 255, 255, 255, 255}, own...), "\x08\x06\x00\x01\x08\x00\x06\x04\x00\x01"...)
				q = append(append(append(q, own...), 10, 77, 0, 2, 0, 0, 0, 0, 0, 0), 10, 77, 0, 1)
				for range 5 {
					st.Send(q)
					select {
					case f := <-up:
						if string(f[12:14]) == "\x08\x06" && f[21] == 2 {
							return true
						}
					case <-time.After(400 * time.Millisecond):
					}
				}
				return false
			}
			check(c.name+": data goes both ways", arp())
			status := cli("sta", own.String())
			if c.wpa3 {
				check("it thinks so too: SAE, and protected", bytes.Contains([]byte(status), []byte("AKMSuiteSelector=00-0f-ac-8")) && bytes.Contains([]byte(status), []byte("[MFP]")), status)
				bssid := n.BSSID
				false1 := make([]byte, 26)
				false1[0], false1[24] = 0xc0, 7
				copy(false1[4:], a.own[:])
				copy(false1[10:], bssid[:])
				copy(false1[16:], bssid[:])
				st.Receive(wlan.Heard{Frame: false1})
				time.Sleep(1500 * time.Millisecond)
				a.mu.Lock()
				answers := a.hidden[8]
				a.mu.Unlock()
				check("a false goodbye does nothing: the network was asked", st.Up() && answers == 1 && arp(), answers)
				// Somebody asks to be let in with our address: the network asks us.
				req := make([]byte, 24)
				copy(req[4:], bssid[:])
				copy(req[10:], a.own[:])
				copy(req[16:], bssid[:])
				req = append(req, 0x11, 4, 10, 0, 0, byte(len(ssid)))
				req = append(append(req, ssid...), 1, 4, 0x82, 0x84, 0x8b, 0x96, 48, 26)
				req = append(req, "\x01\x00\x00\x0f\xac\x04\x01\x00\x00\x0f\xac\x04\x01\x00\x00\x0f\xac\x08\xc0\x00\x00\x00\x00\x0f\xac\x06"...)
				a.mu.Lock()
				a.seq += 16
				le.PutUint16(req[22:], a.seq)
				a.put(req)
				a.mu.Unlock()
				time.Sleep(1500 * time.Millisecond)
				a.mu.Lock()
				answers = a.hidden[8] - answers
				a.mu.Unlock()
				check("somebody with our address does nothing: we were asked", st.Up() && answers >= 1 && arp(), answers)
			}
			cli("deauthenticate", own.String())
			select {
			case err := <-down:
				check(c.name+": sent away", true, err)
			case <-time.After(3 * time.Second):
				check(c.name+": sent away", false)
			}
			err, _ = join(login)
			check(c.name+": in again", err == nil && arp(), err)
			if c.wpa3 { // it goes: a goodbye to all
				if a.mu.Lock(); a.open != 0 {
					check("nothing went in the open", false, a.open)
				}
				a.mu.Unlock()
				cli("terminate")
				select {
				case <-down:
					a.mu.Lock()
					check(c.name+": it goes, and says so to all", a.proven != 0)
					a.proven = 0
					a.mu.Unlock()
				case <-time.After(3 * time.Second):
					check(c.name+": it goes, and says so to all", false)
				}
			} else {
				st.Leave()
				check(c.name+": we leave", until(2*time.Second, func() bool { return !bytes.Contains([]byte(cli("sta", own.String())), []byte("AUTHORIZED")) }))
			}
		}
		st.Leave()
		ap.Process.Signal(syscall.SIGTERM)
		ap.Wait()
		a.mu.Lock()
		a.st, a.phy = nil, nil
		for _, l := range a.log {
			fmt.Println(l)
		}
		a.log = nil
		a.mu.Unlock()
		if failed {
			b, _ := os.ReadFile(out.Name())
			os.WriteFile("/tmp/air.log", b, 0600)
			break
		}
	}
	if failed {
		os.Exit(1)
	}
}
