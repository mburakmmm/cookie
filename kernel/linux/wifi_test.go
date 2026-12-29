package linux

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"testing"
	"time"

	"cookie/kernel/wlan"
)

// fakeCard hears two access points of "home", an open network of the same
// name and an open one.
type fakeCard struct {
	in     chan wlan.Network // what it is asked to join
	answer chan error
	left   chan bool
	up     bool
	login  wlan.Login
	info   wlan.Info
}

func (c *fakeCard) Channels() []int         { return []int{1, 6, 14, 36} }
func (c *fakeCard) Up() bool                { return c.up }
func (c *fakeCard) Info() (wlan.Info, bool) { return c.info, c.up }
func (c *fakeCard) Leave()                  { c.up = false; c.left <- true }
func (c *fakeCard) Scan() ([]wlan.Network, error) {
	e := func(ssid string) []byte { return append([]byte{0, byte(len(ssid))}, ssid...) }
	return []wlan.Network{
		{BSSID: [6]byte{5: 1}, SSID: "home", Elements: e("home"), Channel: 6, Signal: -70, Interval: 100, Caps: 0x11, Security: wlan.WPA2},
		{BSSID: [6]byte{5: 2}, SSID: "home", Elements: e("home"), Channel: 36, Signal: -50, Security: wlan.WPA2},
		{BSSID: [6]byte{5: 3}, SSID: "home", Elements: e("home"), Channel: 1, Signal: -20},
		{BSSID: [6]byte{5: 4}, SSID: "cafe", Elements: e("cafe"), Channel: 14, Signal: -80},
		{BSSID: [6]byte{5: 5}, SSID: "vault", Elements: e("vault"), Channel: 1, Signal: -30, Security: wlan.WPA2},
		{BSSID: [6]byte{5: 6}, SSID: "vault", Elements: e("vault"), Channel: 6, Signal: -60, Security: wlan.WPA2 | wlan.WPA3},
		{BSSID: [6]byte{5: 7}, SSID: "vault", Elements: e("vault"), Channel: 6, Signal: -20, Security: wlan.WPA3},
	}, nil
}
func (c *fakeCard) Join(ctx context.Context, n wlan.Network, l wlan.Login) error {
	c.login = l
	c.in <- n
	select {
	case err := <-c.answer:
		c.up = err == nil
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

type genlMsg struct {
	typ uint16
	cmd uint8
	a   map[uint16][]byte
	err int64
}

// next waits for a socket's next messages.
func next(t *testing.T, k *Kernel, n *netlinkSock) (l []genlMsg) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		k.mu.Lock()
		d := n.take()
		k.mu.Unlock()
		if d == nil {
			continue
		}
		for _, m := range msgs(d) {
			g, b := genlMsg{typ: m[0].(uint16)}, m[1].([]byte)
			if g.typ == nlmsgError {
				g.err = int64(int32(le32(b)))
			} else if g.typ != nlmsgDone {
				g.cmd, g.a = b[0], parseAttrs(b[4:])
			}
			l = append(l, g)
		}
		return
	}
	t.Fatal("no message")
	return
}

func TestWiFi(t *testing.T) {
	k, th, _, _ := nlTestKernel(false)
	k.log = io.Discard
	n, e := k.newNetlink(th, sockRaw, netlinkGeneric)
	ev, _ := k.newNetlink(th, sockRaw, netlinkGeneric)
	if e != 0 {
		t.Fatal(e)
	}
	n.autobind(7)
	ask := func(family uint16, cmd uint8, flags uint16, attrs ...[]byte) []genlMsg {
		t.Helper()
		k.mu.Lock()
		k.genlRequest(th, n, nlReq(family, flags, 9, []byte{cmd, 0, 0, 0}, attrs...))
		k.mu.Unlock()
		return next(t, k, n)
	}
	expect := func(want int64, l []genlMsg) {
		t.Helper()
		if len(l) != 1 || l[0].typ != nlmsgError || l[0].err != want {
			t.Fatalf("%+v, want %d", l, want)
		}
	}
	event := func(cmd uint8) genlMsg {
		t.Helper()
		l := next(t, k, ev)
		if len(l) != 1 || l[0].typ != genl80211 || l[0].cmd != cmd {
			t.Fatalf("%+v, want %d", l, cmd)
		}
		return l[0]
	}
	u32 := func(v uint32) []byte { return binary.LittleEndian.AppendUint32(nil, v) }

	// The family is found by its name, with its groups.
	f := ask(genlCtrl, ctrlGetFamily, nlmFAck, at(ctrlFamilyName, []byte("nl80211\x00")))
	if binary.LittleEndian.Uint16(f[0].a[ctrlFamilyID]) != genl80211 || len(parseAttrs(f[0].a[ctrlGroups])) != 3 {
		t.Fatalf("%+v", f)
	}
	expect(0, next(t, k, n))
	expect(-ENOENT, ask(genlCtrl, ctrlGetFamily, 0, at(ctrlFamilyName, []byte("nl80\x00"))))
	if l := ask(genlCtrl, ctrlGetFamily, nlmFDump); len(l) != 3 {
		t.Fatalf("%+v", l)
	}
	for _, g := range []uint32{groupScan, groupMLME} {
		if ev.member(g, true) != 0 {
			t.Fatal(g)
		}
	}
	if ev.member(1, true) != -EINVAL || ev.member(33, true) != -EINVAL || ev.member(0, true) != -EINVAL {
		t.Fatal("groups that are not there")
	}
	eth := at(nlaIfindex, u32(2))
	expect(-ENODEV, ask(genl80211, cmdGetInterface, 0, eth))

	c := &fakeCard{in: make(chan wlan.Network, 1), answer: make(chan error, 1), left: make(chan bool, 1)}
	nic := k.AddWiFi(&nopLink{}, [6]byte{2, 0, 0, 0, 0, 9}, NICInfo{}, c)
	w := ask(genl80211, cmdGetWiphy, nlmFDump)
	bands := parseAttrs(w[0].a[nlaBands])
	if len(w) != 2 || len(bands) != 2 || len(parseAttrs(parseAttrs(bands[0])[1])) != 3 || w[0].a[nlaExtFeatures][1]&0x80 == 0 || w[0].a[nlaExtFeatures][4]&0x40 == 0 {
		t.Fatalf("%+v", w)
	}
	if i := ask(genl80211, cmdGetInterface, nlmFDump); string(i[0].a[nlaIfname]) != "eth0\x00" || i[0].a[nlaSSID] != nil {
		t.Fatalf("%+v", i)
	}

	scan, connect := at(nlaSSID, []byte("home")), at(nlaPMK, make([]byte, 32))
	expect(-ENETDOWN, ask(genl80211, cmdTriggerScan, nlmFAck, eth))
	k.net.SetUp(true)
	th.p.cred.EUID = 1000
	expect(-EPERM, ask(genl80211, cmdTriggerScan, nlmFAck, eth))
	expect(-EPERM, ask(genl80211, cmdConnect, nlmFAck, eth, scan, connect))
	th.p.cred.EUID = 0
	expect(-EINVAL, ask(genl80211, cmdTriggerScan, nlmFAck))
	expect(-EOPNOTSUPP, ask(genl80211, cmdTriggerScan, nlmFAck, eth, at(nlaScanFreqs, u32(2412))))
	expect(-EOPNOTSUPP, ask(genl80211, 99, nlmFAck, eth))
	expect(0, ask(genl80211, cmdTriggerScan, nlmFAck, eth))
	event(cmdTriggerScan)
	event(cmdNewScanResults)
	l := ask(genl80211, cmdGetScan, nlmFDump, eth)
	b := parseAttrs(l[0].a[nlaBSS])
	if len(l) != 8 || le32(b[bssFreq]) != 2437 || int32(le32(b[bssSignal])) != -7000 || string(b[bssElements]) != "\x00\x04home" || b[bssStatus] != nil {
		t.Fatalf("%+v", l)
	}

	// With a key: the strongest protected one, never the open one.
	expect(-EINVAL, ask(genl80211, cmdConnect, 0, eth, scan, at(nlaPMK, make([]byte, 31))))
	expect(-EOPNOTSUPP, ask(genl80211, cmdConnect, 0, eth, scan, connect, at(nlaAKM, u32(0x000fac08))))
	expect(-EOPNOTSUPP, ask(genl80211, cmdConnect, 0, eth, scan, at(nlaPrivacy, nil)))
	expect(-ENOTCONN, ask(genl80211, cmdDisconnect, nlmFAck, eth))
	expect(0, ask(genl80211, cmdConnect, nlmFAck, eth, scan, connect))
	if n := <-c.in; n.BSSID[5] != 2 {
		t.Fatalf("%+v", n)
	}
	expect(-EALREADY, ask(genl80211, cmdConnect, nlmFAck, eth, scan, connect))
	c.answer <- wlan.ErrPassword
	if m := event(cmdConnect); m.a[nlaStatus][0] != statusChallenge || k.net.Carrier() {
		t.Fatalf("%+v", m)
	}
	expect(0, ask(genl80211, cmdConnect, nlmFAck, eth, scan, connect))
	<-c.in
	c.answer <- nil
	if m := event(cmdConnect); m.a[nlaStatus][0] != 0 || m.a[nlaMAC][5] != 2 || !k.net.Carrier() {
		t.Fatalf("%+v", m)
	}
	l = ask(genl80211, cmdGetScan, nlmFDump, eth)
	for i, m := range l[:4] {
		if (parseAttrs(m.a[nlaBSS])[bssStatus] != nil) != (i == 1) {
			t.Errorf("%d: %+v", i, m)
		}
	}
	if i := ask(genl80211, cmdGetInterface, 0, eth); string(i[0].a[nlaSSID]) != "home" || le32(i[0].a[nlaFreq]) != 5180 {
		t.Fatalf("%+v", i)
	}

	// How it goes with it, as Linux's iw asks.
	c.info = wlan.Info{BSSID: [6]byte{5: 2}, Since: time.Now().Add(-90 * time.Second), Heard: time.Now(), Signal: -51, Classes: true, Width: 80, Centre: 42,
		Sent: wlan.Traffic{Messages: 3, Bytes: 5 << 32}, Got: wlan.Traffic{Messages: 4, Bytes: 100}, Failed: 2,
		Out: wlan.Rate{Speed: 12009, Kind: wlan.RateHE, Coding: 11, Streams: 2, Width: 80, Pause: 8}, In: wlan.Rate{Speed: 1444, Kind: wlan.RateHT, Coding: 7, Streams: 2, Width: 20, Pause: 4}}
	expect(-EINVAL, ask(genl80211, cmdGetStation, 0, eth))
	expect(-ENOENT, ask(genl80211, cmdGetStation, 0, eth, at(nlaMAC, []byte{0, 0, 0, 0, 0, 1})))
	for i, l := range [][]genlMsg{ask(genl80211, cmdGetStation, 0, eth, at(nlaMAC, []byte{0, 0, 0, 0, 0, 2})), ask(genl80211, cmdGetStation, nlmFDump, eth)} {
		x := parseAttrs(l[0].a[nlaStation])
		out, in := parseAttrs(x[staTxRate]), parseAttrs(x[staRxRate])
		if len(l) != 1+i || l[0].cmd != cmdNewStation || l[0].a[nlaMAC][5] != 2 || int8(x[staSignal][0]) != -51 || le32(x[staConnected]) != 90 || le32(x[staTx32]) != 0 ||
			binary.LittleEndian.Uint64(x[staTx]) != 5<<32 || le32(x[staRxCount]) != 4 || le32(x[staFailed]) != 2 || le32(x[staFlags][4:]) != flagIn|flagClasses {
			t.Fatalf("%+v %v", l, x)
		}
		if le32(out[rate32]) != 12009 || out[rateHE][0] != 11 || out[rateHEStreams][0] != 2 || out[8] == nil || out[rateHEPause][0] != 0 || out[rateShort] != nil ||
			in[rateMCS][0] != 15 || in[rateShort] == nil || in[rateHE] != nil || in[3] != nil {
			t.Fatalf("%v %v", out, in)
		}
	}
	if i := ask(genl80211, cmdGetInterface, 0, eth); le32(i[0].a[nlaWidth]) != 3 || le32(i[0].a[nlaCentre]) != 5210 {
		t.Fatalf("%+v", i)
	}

	// WPA3: the password itself, and only a network that has this way in.
	expect(0, ask(genl80211, cmdDisconnect, nlmFAck, eth))
	event(cmdDisconnect)
	<-c.left
	if l := ask(genl80211, cmdGetStation, nlmFDump, eth); len(l) != 1 || l[0].typ != nlmsgDone {
		t.Fatalf("%+v", l)
	}
	expect(-ENOENT, ask(genl80211, cmdGetStation, 0, eth, at(nlaMAC, make([]byte, 6))))
	vault, word := at(nlaSSID, []byte("vault")), at(nlaPassword, []byte("pw"))
	expect(-EINVAL, ask(genl80211, cmdConnect, 0, eth, vault, word, connect))
	expect(-EINVAL, ask(genl80211, cmdConnect, 0, eth, vault, at(nlaPassword, nil)))
	expect(-EINVAL, ask(genl80211, cmdConnect, 0, eth, vault, at(nlaPassword, make([]byte, 129))))
	expect(-EOPNOTSUPP, ask(genl80211, cmdConnect, 0, eth, vault, word, at(nlaMFP, u32(0))))
	expect(-EOPNOTSUPP, ask(genl80211, cmdConnect, 0, eth, vault, word, at(nlaAKM, u32(akmPSK))))
	for _, x := range []struct {
		how  [][]byte
		want byte
	}{{[][]byte{word, at(nlaAuthType, u32(authSAE)), at(nlaMFP, u32(1)), at(nlaVersions, u32(4)), at(nlaAKM, u32(akmSAE))}, 7}, {[][]byte{connect}, 5}} {
		expect(0, ask(genl80211, cmdConnect, nlmFAck, append([][]byte{eth, vault}, x.how...)...))
		if n := <-c.in; n.BSSID[5] != x.want || (c.login.Password == "pw") != (x.want == 7) || (c.login.PMK == nil) != (x.want == 7) {
			t.Fatalf("%+v", n)
		}
		c.answer <- nil
		event(cmdConnect)
		expect(0, ask(genl80211, cmdDisconnect, nlmFAck, eth))
		event(cmdDisconnect)
		<-c.left
	}
	expect(0, ask(genl80211, cmdConnect, nlmFAck, eth, scan, word)) // it was WPA3 once: not into one of the name with less
	event(cmdNewScanResults)
	if m := event(cmdConnect); m.a[nlaTimedOut] == nil {
		t.Fatalf("%+v", m)
	}
	expect(0, ask(genl80211, cmdConnect, nlmFAck, eth, scan, connect))
	<-c.in
	c.answer <- nil
	event(cmdConnect)

	// Lost, joined again and left; given up on the way.
	nic.Lost(errors.New("(not so)"))
	if !k.net.Carrier() {
		t.Fatal("lost while the card says it is there")
	}
	c.up = false
	nic.Lost(errors.New("out of reach"))
	if m := event(cmdDisconnect); m.a[nlaByAP] == nil || k.net.Carrier() {
		t.Fatalf("%+v", m)
	}
	expect(0, ask(genl80211, cmdConnect, nlmFAck, eth, at(nlaSSID, []byte("cafe"))))
	if n := <-c.in; n.BSSID[5] != 4 {
		t.Fatalf("%+v", n)
	}
	c.answer <- nil
	event(cmdConnect)
	expect(0, ask(genl80211, cmdDisconnect, nlmFAck, eth))
	event(cmdDisconnect)
	<-c.left
	expect(0, ask(genl80211, cmdConnect, nlmFAck, eth, scan, connect))
	<-c.in
	expect(0, ask(genl80211, cmdDisconnect, nlmFAck, eth))
	if m := event(cmdConnect); m.a[nlaStatus][0] != statusFailed || k.net.Carrier() {
		t.Fatalf("%+v", m)
	}
	expect(0, ask(genl80211, cmdConnect, nlmFAck, eth, at(nlaSSID, []byte("nobody"))))
	if m := event(cmdNewScanResults); m.a == nil {
		t.Fatal("it did not search again")
	}
	if m := event(cmdConnect); m.a[nlaTimedOut] == nil {
		t.Fatalf("%+v", m)
	}

	// A card with a cable is eth0 while Wi-Fi has no network, and the other
	// way round; the Wi-Fi card can still be named.
	cable := k.AddNIC(&nopLink{}, [6]byte{2, 0, 0, 0, 0, 1}, NICInfo{})
	if k.activeNIC() != cable {
		t.Fatal("the cable is not used")
	}
	expect(-ENODEV, ask(genl80211, cmdDisconnect, 0, eth))
	i := ask(genl80211, cmdGetInterface, nlmFDump)
	if i[0].a[nlaIfindex] != nil {
		t.Fatalf("%+v", i)
	}
	expect(0, ask(genl80211, cmdConnect, nlmFAck, at(nlaWdev, i[0].a[nlaWdev]), scan, connect))
	<-c.in
	c.answer <- nil
	event(cmdConnect)
	if k.activeNIC() != cable {
		t.Fatal("the cable is no longer used")
	}
	cable.Carrier(false, 0, "")
	if k.activeNIC() != nic || !k.net.Carrier() || nic.changes < 4 {
		t.Fatalf("Wi-Fi is not used, %d", nic.changes)
	}
	nic.Remove()
	if k.activeNIC() != cable || k.net.Carrier() {
		t.Fatal("after the card is gone")
	}
	expect(-ENODEV, ask(genl80211, cmdTriggerScan, 0, at(nlaWiphy, u32(0))))
}

// What nobody reads does not fill the memory.
func TestNetlinkFull(t *testing.T) {
	k, th, _, _ := nlTestKernel(false)
	n, _ := k.newNetlink(th, sockRaw, netlinkGeneric)
	for range 5 {
		n.put(make([]byte, 1<<20))
	}
	if len(n.q) != 4 || !n.lost {
		t.Fatal(len(n.q))
	}
}

func FuzzGenl(f *testing.F) {
	f.Add(uint16(genl80211), []byte{cmdConnect, 0, 0, 0, 8, 0, 3, 0, 2, 0, 0, 0})
	f.Add(uint16(genlCtrl), []byte{ctrlGetFamily, 0, 0, 0})
	f.Fuzz(func(t *testing.T, typ uint16, b []byte) {
		k, th, _, _ := nlTestKernel(false)
		k.log = io.Discard
		n, _ := k.newNetlink(th, sockRaw, netlinkGeneric)
		c := &fakeCard{in: make(chan wlan.Network, 8), answer: make(chan error, 1), left: make(chan bool, 8)}
		nic := k.AddWiFi(&nopLink{}, [6]byte{}, NICInfo{}, c)
		k.net.SetUp(true)
		k.mu.Lock()
		for _, flags := range []uint16{nlmFAck, nlmFDump} {
			k.genlRequest(th, n, nlReq(typ, flags, 1, b))
		}
		k.mu.Unlock()
		nic.Remove()
	})
}
