package linux

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	knet "cookie/kernel/net"
	"cookie/kernel/wlan"
)

// Wi-Fi for programs: Linux's nl80211, as far as it takes to find networks,
// get into one and see what became of it. The proof that one knows the
// password is done here (NL80211_EXT_FEATURE_4WAY_HANDSHAKE_STA_PSK): the
// program gives the key that belongs to the password, not the password. For
// WPA3 it gives the password itself (NL80211_EXT_FEATURE_SAE_OFFLOAD).
//
// What is not there says so (EOPNOTSUPP): to search on some channels only or
// for names, access points, monitoring. A search only listens, also
// where Linux would ask the networks to answer.
//
// Linux gives a card its own interface; here one card at a time is eth0. A
// Wi-Fi card can always be named by NL80211_ATTR_WDEV or ATTR_WIPHY, and by
// the interface's number while it is eth0.

const (
	cmdGetWiphy, cmdNewWiphy         = 1, 3
	cmdGetInterface, cmdNewInterface = 5, 7
	cmdGetStation, cmdNewStation     = 17, 19
	cmdGetScan, cmdTriggerScan       = 32, 33
	cmdNewScanResults, cmdScanAbort  = 34, 35
	cmdConnect, cmdDisconnect        = 46, 48

	nlaWiphy, nlaWiphyName      = 1, 2
	nlaIfindex, nlaIfname       = 3, 4
	nlaIftype, nlaMAC           = 5, 6
	nlaStation                  = 21
	nlaBands, nlaIftypes        = 22, 32
	nlaFreq, nlaIE              = 38, 42
	nlaMaxSSIDs, nlaScanFreqs   = 43, 44
	nlaScanSSIDs, nlaGeneration = 45, 46
	nlaBSS, nlaCommands         = 47, 50
	nlaSSID, nlaAuthType        = 52, 53
	nlaReason, nlaCiphers       = 54, 57
	nlaTimedOut, nlaMFP         = 65, 66
	nlaPrivacy, nlaByAP         = 70, 71
	nlaStatus, nlaPairwise      = 72, 73
	nlaGroupCipher, nlaVersions = 74, 75
	nlaAKM, nlaWdev             = 76, 153
	nlaWidth, nlaCentre         = 159, 160
	nlaOwner, nlaExtFeatures    = 204, 217
	nlaPMK, nlaPassword         = 254, 277
	nlaMax                      = 277

	bssBSSID, bssFreq      = 1, 2
	bssInterval, bssCaps   = 4, 5
	bssElements, bssSignal = 6, 7
	bssStatus, bssSeen     = 9, 10
	iftypeStation          = 2

	staIdle, staRx32, staTx32 = 1, 2, 3
	staSignal, staTxRate      = 7, 8
	staRxCount, staTxCount    = 9, 10
	staFailed, staRxRate      = 12, 14
	staConnected, staFlags    = 16, 17
	staRx, staTx              = 23, 24
	rate16, rateMCS, rate32   = 1, 2, 5
	rateShort                 = 4
	rateVHT, rateVHTStreams   = 6, 7
	rateHE, rateHEStreams     = 13, 14
	rateHEPause, rateHETwice  = 15, 16
	flagIn, flagClasses       = 1<<1 | 1<<5 | 1<<7, 1 << 3 // authorized, authenticated and associated
	flagProtects              = 1 << 4
	extHandshake              = 15 // 4WAY_HANDSHAKE_STA_PSK
	extSAE                    = 38 // SAE_OFFLOAD
	authSAE, mfpRequired      = 4, 1
	cipherCCMP, cipherCMAC    = 0x000fac04, 0x000fac06
	akmPSK, akmSAE            = 0x000fac02, 0x000fac08
	wpaVersion2               = 2
	wpaVersion3               = 4
	statusFailed              = 1  // of IEEE 802.11
	statusChallenge           = 15 // here: the password is wrong
	reasonLeaving             = 3
	reasonGone                = 1
	freshResults              = 30 * time.Second // as cfg80211 keeps them
	joinLimit                 = 20 * time.Second
)

var wifiOps = []genlOp{{cmdGetWiphy, opDo | opDump}, {cmdGetInterface, opDo | opDump}, {cmdGetStation, opDo | opDump}, {cmdGetScan, opDump},
	{cmdTriggerScan, opDo | opAdmin}, {cmdConnect, opDo | opAdmin}, {cmdDisconnect, opDo | opAdmin}}

// WiFiCard is a driver's card. Its methods wait, and are called one at a
// time.
type WiFiCard interface {
	Channels() []int
	Scan() ([]wlan.Network, error)
	// Join gets into n. The network that the card is in is left first.
	Join(ctx context.Context, n wlan.Network, l wlan.Login) error
	Leave()
	Up() bool // in a network
	// Info is about the network that it is in; false: none. It does not wait,
	// and is called at any time.
	Info() (wlan.Info, bool)
}

// wifi is what the kernel knows of a card. Kernel.mu guards it.
type wifi struct {
	nic      *NIC
	id       uint32
	card     WiFiCard
	channels []int
	jobs     chan func()
	gone     bool

	networks []wlan.Network // of the last search
	when     time.Time
	scanning bool
	in       *wlan.Network
	joining  context.CancelFunc
}

// AddWiFi registers a card. Its interface has a carrier while the card is in
// a network. Frames go to the NIC's Input.
func (k *Kernel) AddWiFi(link knet.Link, mac [6]byte, info NICInfo, card WiFiCard) *NIC {
	n := &NIC{k: k, link: link, mac: mac, info: info}
	// (never more waiting than a search, a way in and a way out)
	w := &wifi{nic: n, card: card, channels: card.Channels(), jobs: make(chan func(), 8)}
	n.wifi = w
	k.mu.Lock()
	defer k.mu.Unlock()
	w.id, k.nl.wiphys = k.nl.wiphys, k.nl.wiphys+1
	k.addNIC(n)
	go func() {
		for f := range w.jobs {
			f()
		}
	}()
	return n
}

// Lost is for a Wi-Fi card's driver: the card is no longer in the network,
// though nobody asked it to leave.
func (n *NIC) Lost(err error) {
	k, w := n.k, n.wifi
	k.mu.Lock()
	defer k.mu.Unlock()
	if w.gone || w.in == nil || w.card.Up() {
		return
	}
	fmt.Fprintf(k.log, "[wifi] phy%d: %v\n", w.id, err)
	k.wifiLeft(w, reasonGone, true)
}

// wifiEnd: the card is gone.
func (k *Kernel) wifiEnd(w *wifi) {
	if w.gone {
		return
	}
	w.gone = true
	if w.joining != nil {
		w.joining()
	}
	close(w.jobs)
}

func (k *Kernel) wifiLeft(w *wifi, reason uint16, byAP bool) {
	w.in = nil
	w.nic.carrier(false, 0, "")
	m := k.wifiEvent(w, cmdDisconnect)
	m.attr16(nlaReason, reason)
	if byAP {
		m.attr(nlaByAP, nil)
	}
	k.genlNotify(groupMLME, m.bytes())
}

func frequency(channel int) uint32 {
	switch {
	case channel == 14:
		return 2484
	case channel < 14:
		return uint32(2407 + 5*channel)
	}
	return uint32(5000 + 5*channel)
}

func (w *wifi) wdev() uint64 { return uint64(w.id)<<32 | 1 }

func (m *nlMsg) wifiNames(w *wifi) {
	m.attr32(nlaWiphy, w.id)
	if w.nic.active.Load() {
		m.attr32(nlaIfindex, 2)
	}
	m.attr(nlaWdev, binary.LittleEndian.AppendUint64(nil, w.wdev()))
}

func (k *Kernel) wifiEvent(w *wifi, cmd uint8) *nlMsg {
	m := newGenl(genl80211, cmd, 0, 0, 0, 0)
	m.wifiNames(w)
	return m
}

func (k *Kernel) wifis() (l []*wifi) {
	for _, n := range k.nics {
		if n.wifi != nil && !n.wifi.gone {
			l = append(l, n.wifi)
		}
	}
	return
}

// wifiOf finds the card that a request names; without a name it is EINVAL.
func (k *Kernel) wifiOf(a map[uint16][]byte) (*wifi, int64) {
	i, d, p := a[nlaIfindex], a[nlaWdev], a[nlaWiphy]
	if len(i) < 4 && len(d) < 8 && len(p) < 4 {
		return nil, -EINVAL
	}
	for _, w := range k.wifis() {
		if (len(i) < 4 || w.nic.active.Load() && le32(i) == 2) && (len(d) < 8 || binary.LittleEndian.Uint64(d) == w.wdev()) &&
			(len(p) < 4 || le32(p) == w.id) {
			return w, 0
		}
	}
	return nil, -ENODEV
}

func (k *Kernel) wifiDo(s *netlinkSock, cmd uint8, dump bool, seq uint32, a map[uint16][]byte) ([][]byte, int64) {
	var out [][]byte
	tell := map[uint8]func(w *wifi, flags uint16) []byte{
		cmdGetWiphy:     func(w *wifi, flags uint16) []byte { return w.describe(flags, seq, s.portID) },
		cmdGetInterface: func(w *wifi, flags uint16) []byte { return w.face(flags, seq, s.portID) },
	}[cmd]
	if tell != nil && dump {
		only := len(a[nlaIfindex])+len(a[nlaWdev])+len(a[nlaWiphy]) > 0
		one, _ := k.wifiOf(a)
		for _, w := range k.wifis() {
			if !only || w == one {
				out = append(out, tell(w, nlmFMulti))
			}
		}
		return out, 0
	}
	w, e := k.wifiOf(a)
	if e != 0 {
		return nil, e
	}
	if tell != nil {
		return [][]byte{tell(w, 0)}, 0
	}
	if cmd == cmdGetScan {
		for i := range w.networks {
			out = append(out, w.network(&w.networks[i], seq, s.portID))
		}
		return out, 0
	}
	if cmd == cmdGetStation { // (the access point is the only one that we talk with)
		m := a[nlaMAC]
		if !dump && len(m) != 6 {
			return nil, -EINVAL
		}
		i, ok := w.card.Info()
		if ok = ok && w.in != nil; !dump && (!ok || i.BSSID != [6]byte(m)) {
			return nil, -ENOENT
		}
		if ok {
			flags := uint16(0)
			if dump {
				flags = nlmFMulti
			}
			out = append(out, w.station(&i, flags, seq, s.portID))
		}
		return out, 0
	}
	if _, _, _, up, _ := k.net.Config(); w.nic.active.Load() && !up {
		return nil, -ENETDOWN
	}
	switch cmd {
	case cmdTriggerScan:
		return nil, k.wifiScan(w, a)
	case cmdConnect:
		return nil, k.wifiConnect(w, a)
	}
	switch { // cmdDisconnect
	case w.joining != nil:
		w.joining()
	case w.in != nil:
		k.wifiLeft(w, reasonLeaving, false)
		w.jobs <- w.card.Leave
	default:
		return nil, -ENOTCONN
	}
	return nil, 0
}

func (w *wifi) describe(flags uint16, seq, pid uint32) []byte {
	m := newGenl(genl80211, cmdNewWiphy, 0, flags, seq, pid)
	m.attr32(nlaWiphy, w.id)
	m.attrStr(nlaWiphyName, fmt.Sprintf("phy%d", w.id))
	m.attr32(nlaGeneration, 1)
	m.attr(nlaMaxSSIDs, []byte{1})
	m.nest(nlaIftypes, func() { m.attr(iftypeStation, nil) })
	m.attr(nlaCiphers, binary.LittleEndian.AppendUint32(binary.LittleEndian.AppendUint32(nil, cipherCCMP), cipherCMAC))
	m.nest(nlaBands, func() {
		for band, in := range []func(int) bool{func(c int) bool { return c <= 14 }, func(c int) bool { return c > 14 }} {
			var l []int
			for _, c := range w.channels {
				if in(c) {
					l = append(l, c)
				}
			}
			if len(l) > 0 {
				m.nest(uint16(band), func() {
					m.nest(1, func() {
						for i, c := range l {
							m.nest(uint16(i), func() { m.attr32(1, frequency(c)) })
						}
					})
				})
			}
		}
	})
	m.nest(nlaCommands, func() {
		for i, o := range wifiOps {
			m.attr32(uint16(i+1), uint32(o.id))
		}
	})
	m.attr(nlaExtFeatures, []byte{0, 1 << (extHandshake % 8), 0, 0, 1 << (extSAE % 8)})
	return m.bytes()
}

func (w *wifi) face(flags uint16, seq, pid uint32) []byte {
	m := newGenl(genl80211, cmdNewInterface, 0, flags, seq, pid)
	m.wifiNames(w)
	if w.nic.active.Load() {
		m.attrStr(nlaIfname, "eth0")
	}
	m.attr32(nlaIftype, iftypeStation)
	m.attr(nlaMAC, w.nic.mac[:])
	m.attr32(nlaGeneration, 1)
	if w.in != nil {
		m.attr(nlaSSID, []byte(w.in.SSID))
		m.attr32(nlaFreq, frequency(w.in.Channel))
		if i, ok := w.card.Info(); ok {
			if n, ok := map[int]uint32{0: 0, 20: 1, 40: 2, 80: 3, 160: 5}[i.Width]; ok {
				m.attr32(nlaWidth, n)
			}
			centre := i.Centre
			if i.Width == 0 {
				centre = w.in.Channel
			}
			m.attr32(nlaCentre, frequency(centre))
		}
	}
	return m.bytes()
}

// station tells of the access point that we are with.
func (w *wifi) station(i *wlan.Info, flags uint16, seq, pid uint32) []byte {
	le := binary.LittleEndian
	m := newGenl(genl80211, cmdNewStation, 0, flags, seq, pid)
	m.wifiNames(w)
	m.attr(nlaMAC, i.BSSID[:])
	m.attr32(nlaGeneration, 1)
	m.nest(nlaStation, func() {
		m.attr32(staConnected, uint32(time.Since(i.Since)/time.Second))
		m.attr32(staIdle, uint32(time.Since(i.Heard).Milliseconds()))
		m.attr32(staRx32, uint32(i.Got.Bytes))
		m.attr32(staTx32, uint32(i.Sent.Bytes))
		m.attr(staRx, le.AppendUint64(nil, i.Got.Bytes))
		m.attr(staTx, le.AppendUint64(nil, i.Sent.Bytes))
		m.attr32(staRxCount, uint32(i.Got.Messages))
		m.attr32(staTxCount, uint32(i.Sent.Messages))
		m.attr32(staFailed, uint32(i.Failed))
		if i.Signal != 0 {
			m.attr(staSignal, []byte{byte(int8(max(i.Signal, -128)))})
		}
		for typ, r := range map[uint16]wlan.Rate{staTxRate: i.Out, staRxRate: i.In} {
			if r.Speed != 0 {
				m.nest(typ, func() { m.rate(r) })
			}
		}
		set := uint32(flagIn)
		if i.Classes {
			set |= flagClasses
		}
		if i.Protected {
			set |= flagProtects
		}
		m.attr(staFlags, le.AppendUint32(le.AppendUint32(nil, flagIn|flagClasses|flagProtects), set))
	})
	return m.bytes()
}

func (m *nlMsg) rate(r wlan.Rate) {
	m.attr32(rate32, uint32(r.Speed))
	if r.Speed < 1<<16 {
		m.attr16(rate16, uint16(r.Speed))
	}
	coding, streams := []byte{byte(r.Coding)}, []byte{byte(r.Streams)}
	switch r.Kind {
	case wlan.RateHT:
		m.attr(rateMCS, []byte{byte(r.Coding + 8*(r.Streams-1))})
	case wlan.RateVHT:
		m.attr(rateVHT, coding)
		m.attr(rateVHTStreams, streams)
	case wlan.RateHE:
		m.attr(rateHE, coding)
		m.attr(rateHEStreams, streams)
		m.attr(rateHEPause, []byte{map[int]byte{16: 1, 32: 2}[r.Pause]})
		twice := byte(0)
		if r.Twice {
			twice = 1
		}
		m.attr(rateHETwice, []byte{twice})
	}
	if wide := map[int]uint16{40: 3, 80: 8, 160: 10}[r.Width]; wide != 0 {
		m.attr(wide, nil)
	}
	if r.Pause == 4 {
		m.attr(rateShort, nil)
	}
}

func (w *wifi) network(n *wlan.Network, seq, pid uint32) []byte {
	m := newGenl(genl80211, cmdNewScanResults, 0, nlmFMulti, seq, pid)
	m.attr32(nlaGeneration, 1)
	m.wifiNames(w)
	m.nest(nlaBSS, func() {
		m.attr(bssBSSID, n.BSSID[:])
		m.attr(bssElements, n.Elements)
		m.attr16(bssInterval, uint16(n.Interval))
		m.attr16(bssCaps, n.Caps)
		m.attr32(bssFreq, frequency(n.Channel))
		m.attr32(bssSignal, uint32(int32(n.Signal*100)))
		m.attr32(bssSeen, uint32(time.Since(w.when).Milliseconds()))
		if w.in != nil && w.in.BSSID == n.BSSID {
			m.attr32(bssStatus, 1) // we are in it
		}
	})
	return m.bytes()
}

func (k *Kernel) wifiScan(w *wifi, a map[uint16][]byte) int64 {
	if a[nlaScanFreqs] != nil || a[nlaIE] != nil {
		return -EOPNOTSUPP
	}
	for _, name := range parseAttrs(a[nlaScanSSIDs]) {
		if len(name) > 0 {
			return -EOPNOTSUPP
		}
	}
	if w.scanning || w.joining != nil {
		return -EBUSY
	}
	w.scanning = true
	w.jobs <- func() { k.wifiSearch(w) }
	k.genlNotify(groupScan, k.wifiEvent(w, cmdTriggerScan).bytes())
	return 0
}

// wifiSearch searches, without holding mu; w.scanning is set.
func (k *Kernel) wifiSearch(w *wifi) ([]wlan.Network, error) {
	l, err := w.card.Scan()
	k.mu.Lock()
	defer k.mu.Unlock()
	w.scanning = false
	if w.gone {
		return nil, errors.New("the card is gone")
	}
	if err != nil {
		fmt.Fprintf(k.log, "[wifi] phy%d: %v\n", w.id, err)
		k.genlNotify(groupScan, k.wifiEvent(w, cmdScanAbort).bytes())
		return nil, err
	}
	w.networks, w.when = l, time.Now()
	if w.in != nil { // it may have been missed: the card also has to serve it
		here := false
		for _, n := range l {
			here = here || n.BSSID == w.in.BSSID
		}
		if !here {
			w.networks = append(w.networks, *w.in)
		}
	}
	k.genlNotify(groupScan, k.wifiEvent(w, cmdNewScanResults).bytes())
	return l, nil
}

func (k *Kernel) wifiConnect(w *wifi, a map[uint16][]byte) int64 {
	ssid, key, password, bssid := string(a[nlaSSID]), a[nlaPMK], a[nlaPassword], a[nlaMAC]
	is := func(typ uint16, v uint32) bool { return a[typ] == nil || len(a[typ]) == 4 && le32(a[typ]) == v }
	var l wlan.Login
	auth, way, mfp := uint32(0), uint32(akmPSK), uint32(0)
	switch {
	case ssid == "" || len(ssid) > 32 || key != nil && len(key) != 32 || bssid != nil && len(bssid) != 6 ||
		password != nil && (len(password) == 0 || len(password) > 128 || key != nil):
		return -EINVAL
	case password != nil:
		l.Password = string(password)
		auth, way, mfp = authSAE, akmSAE, mfpRequired
	case key != nil:
		pmk := [32]byte(key)
		l.PMK = &pmk
	case a[nlaPrivacy] != nil || a[nlaVersions] != nil || a[nlaAKM] != nil:
		return -EOPNOTSUPP // the program wants to do the proof itself
	}
	switch {
	case !is(nlaAuthType, auth) || !is(nlaMFP, mfp) || !is(nlaVersions, wpaVersion2) && (password == nil || !is(nlaVersions, wpaVersion3)) || !is(nlaPairwise, cipherCCMP) ||
		!is(nlaGroupCipher, cipherCCMP) || !is(nlaAKM, way) || a[nlaIE] != nil || a[nlaFreq] != nil || a[nlaOwner] != nil:
		return -EOPNOTSUPP
	case w.in != nil || w.joining != nil:
		return -EALREADY
	}
	// Never into an open network of the same name when there is a password,
	// nor by the way of WPA2 when the program wants WPA3: then it is another
	// one.
	right := func(n *wlan.Network) bool {
		return n.SSID == ssid && l.Fits(n) && (bssid == nil || string(n.BSSID[:]) == string(bssid))
	}
	ctx, cancel := context.WithTimeout(context.Background(), joinLimit)
	w.joining = cancel
	w.jobs <- func() {
		defer cancel()
		n, err := k.wifiJoin(ctx, w, right, l)
		k.mu.Lock()
		defer k.mu.Unlock()
		w.joining = nil
		if w.gone {
			return
		}
		if err == nil && ctx.Err() != nil {
			err = ctx.Err()
			w.jobs <- w.card.Leave
		} else if err == nil && !w.card.Up() {
			err = errors.New("the network was lost at once")
		}
		m := k.wifiEvent(w, cmdConnect)
		if n != nil {
			m.attr(nlaMAC, n.BSSID[:])
		}
		switch {
		case err == nil:
			m.attr16(nlaStatus, 0)
			w.in = n
			fmt.Fprintf(k.log, "[wifi] phy%d: in a network, channel %d, %d dBm, %v\n", w.id, n.Channel, n.Signal, l)
			w.nic.carrier(true, 0, "")
		case errors.Is(err, wlan.ErrPassword):
			m.attr16(nlaStatus, statusChallenge)
		default:
			m.attr16(nlaStatus, statusFailed)
			if n == nil {
				m.attr(nlaTimedOut, nil)
			}
		}
		if err != nil {
			fmt.Fprintf(k.log, "[wifi] phy%d: not in the network: %v\n", w.id, err)
		}
		k.genlNotify(groupMLME, m.bytes())
	}
	return 0
}

// wifiJoin looks for the best access point and gets into it.
func (k *Kernel) wifiJoin(ctx context.Context, w *wifi, right func(*wlan.Network) bool, login wlan.Login) (*wlan.Network, error) {
	best := func(l []wlan.Network) (b *wlan.Network) {
		for i := range l {
			if n := &l[i]; right(n) && (b == nil || n.Worth() > b.Worth()) {
				b = n
			}
		}
		return
	}
	k.mu.Lock()
	var n *wlan.Network
	if time.Since(w.when) < freshResults {
		n = best(w.networks)
	}
	if n == nil {
		w.scanning = true
		k.mu.Unlock()
		l, err := k.wifiSearch(w)
		if err != nil {
			return nil, err
		}
		if n = best(l); n == nil {
			return nil, errors.New("no such network in reach")
		}
	} else {
		k.mu.Unlock()
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	c := *n
	return &c, w.card.Join(ctx, c, login)
}
