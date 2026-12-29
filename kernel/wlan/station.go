package wlan

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"sync"
	"time"
)

// Radio is the card, as far as belonging to a network needs it. Its methods
// may wait for the card.
type Radio interface {
	MAC() [6]byte
	Widest(channel int) int              // MHz that one may use there; 0: none
	Newest() bool                        // it knows 802.11ax
	Tune(n *Network) error               // go to its channel, to talk to it
	Joined(n *Network, aid uint16) error // it has let us in
	SetKey(k Key) error
	// Order: from message start on, those of the class come in bundles, up to
	// size on their way at a time; 0: no longer.
	Order(class uint8, start, size uint16) error
	// Transmit sends a message; with encrypt the card does that, with the
	// connection's key. It does not wait.
	Transmit(frame []byte, encrypt bool) error
	Untune()
}

// Heard is a message that the radio received.
type Heard struct {
	Frame     []byte // only valid during the call
	Decrypted bool   // the card has opened it, and its proof was right
	Stripped  bool   // the proof is no longer at the end
	Parts     bool   // it was one of several in one message
	Bundled   bool   // it belongs to those that Order was called for
	Next      uint16 // then: the first message that may still come
	Signal    int    // dBm; 0: not known
}

// The kinds of management messages (the first byte).
const (
	mgmtJoin, mgmtJoined    = 0x00, 0x10
	mgmtBye, mgmtAuth       = 0xa0, 0xb0
	mgmtLeave               = 0xc0
	mgmtBeacon, mgmtAction  = 0x80, 0xd0
	headerLen               = 24
	classed                 = 0x80 // of data messages: two more bytes say of which class
	etherKeys               = 0x888e
	silence                 = 10 * time.Second // then the network is gone
	flagToAP, flagFromAP    = 1, 2
	flagMore, flagProtected = 4, 0x40
)

// ErrPassword: the network broke off when we had to prove the password.
var ErrPassword = errors.New("the network does not take the password")

var errMoved = errors.New("the network goes to another channel")

// Station is a computer in one network at a time.
type Station struct {
	radio Radio
	up    func(frame []byte) // takes Ethernet frames
	down  func(err error)    // the network is gone

	join sync.Mutex

	rx     sync.Mutex // held while messages go up, before mu
	orders [16]order  // one for each class
	late   *time.Timer

	mu       sync.Mutex
	net      *Network // joined, or trying to
	secure   bool
	open     bool // data may pass
	keyed    bool
	pn       [18]uint64 // the last numbers of messages to us, for each kind
	groupPN  [4]uint64
	groupHas [4]bool
	protect  bool    // management messages are protected
	allKeys  [2]*Key // that prove those to all
	heard    time.Time
	since    time.Time // data may pass
	signal   int       // dBm
	sent     Traffic
	got      Traffic
	question [2]byte // of doubt; it and asked belong to the station's goroutine
	asked    int     // so many times
	moved    int     // so many beacons spoke of another channel
	in       chan message
	cancel   context.CancelFunc
	done     chan struct{}
}

type message struct {
	keys   bool // a key message; else a management message
	sealed bool // it came encrypted
	doubt  bool // it should have been protected: anyone can have sent it
	data   []byte
}

// NewStation makes one; both functions are called from the radio's side and
// from the station's own goroutine.
func NewStation(r Radio, up func([]byte), down func(error)) *Station {
	return &Station{radio: r, up: up, down: down}
}

// ourRSN is what we ask for: AES for everything, and the password; ourRSN3
// is that with WPA3, where management messages must be protected.
const (
	ourRSN  = "\x01\x00\x00\x0f\xac\x04\x01\x00\x00\x0f\xac\x04\x01\x00\x00\x0f\xac\x02\x00\x00"
	ourRSN3 = "\x01\x00\x00\x0f\xac\x04\x01\x00\x00\x0f\xac\x04\x01\x00\x00\x0f\xac\x08\xc0\x00\x00\x00\x00\x0f\xac\x06"

	capMustProtect, capProtect = 1 << 6, 1 << 7
)

// Login is what we know of a network's password: for WPA2 the key that
// belongs to it, for WPA3 the password itself. Which of them there is
// decides about the way in; neither is for an open network.
type Login struct {
	PMK      *[32]byte
	Password string
}

// Fits says whether the network has the way in that belongs to the login.
func (l Login) Fits(n *Network) bool {
	switch {
	case l.Password != "":
		return n.Security&WPA3 != 0
	case l.PMK != nil:
		return n.Security&^WPA3 != Open
	}
	return n.Security == Open
}

// (Never the password.)
func (l Login) String() string {
	switch {
	case l.Password != "":
		return WPA3.String()
	case l.PMK != nil:
		return WPA2.String()
	}
	return Open.String()
}

// GoString is for %#v.
func (l Login) GoString() string { return l.String() }

// usable says whether we can get into the network in this way.
func (n *Network) usable(l Login) error {
	if !l.Fits(n) {
		return fmt.Errorf("the network is of another kind: %v", n.Security)
	}
	if n.Security == Open {
		return nil
	}
	way := "\x00\x0f\xac\x02"
	if l.Password != "" {
		way = "\x00\x0f\xac\x08"
	} else if n.Security&WPA2 == 0 {
		return fmt.Errorf("networks with %v are not supported yet", n.Security)
	}
	if len(n.RSN) < 6 {
		return errShort
	}
	if string(n.RSN[2:6]) != "\x00\x0f\xac\x04" {
		return errors.New("the network still uses an old, broken cipher (TKIP)")
	}
	r := parseRSN(n.RSN)
	if !has(r.ciphers, "\x00\x0f\xac\x04") || !has(r.ways, way) {
		return errors.New("the network asks for more than we can do yet")
	}
	if l.Password == "" && r.caps&capMustProtect != 0 {
		return errors.New("the network asks for more than we can do yet")
	}
	if l.Password != "" && (r.caps&capProtect == 0 || r.manage != nil && string(r.manage) != "\x00\x0f\xac\x06") {
		return errors.New("the network does not protect its messages in a way that we know")
	}
	return nil
}

func has(list []byte, one string) bool {
	for ; len(list) >= 4; list = list[4:] {
		if string(list[:4]) == one {
			return true
		}
	}
	return false
}

// Join gets us into n. It returns when data can pass, or with the reason why
// not; the network that we were in is left first.
func (s *Station) Join(ctx context.Context, n Network, l Login) error {
	s.join.Lock()
	defer s.join.Unlock()
	s.leave()
	if err := n.usable(l); err != nil {
		return err
	}
	n.Link = n.link(s.radio.Widest, s.radio.Newest())
	keys := &supplicant{newer: l.Password != "", ap: n.BSSID, own: s.radio.MAC(), theirs: n.RSN, random: randomBytes}
	ours := ourRSN
	if l.PMK != nil {
		keys.pmk = *l.PMK
	}
	if keys.newer {
		ours = ourRSN3
		elements(n.Elements, func(id byte, d []byte) {
			if id == elementRSNX && keys.theirsX == nil {
				keys.theirsX = d
			}
		})
	}
	keys.ours = append([]byte{elementRSN, byte(len(ours))}, ours...)
	if keys.direct() {
		keys.ours = append(keys.ours, elementRSNX, 1, rsnxDirect)
	}
	life, cancel := context.WithCancel(context.Background())
	attached := context.AfterFunc(ctx, cancel) // (ctx is only about the way in)
	s.mu.Lock()
	s.net, s.secure, s.open, s.keyed, s.pn = &n, n.Security != Open, false, false, [18]uint64{}
	s.groupPN, s.groupHas = [4]uint64{}, [4]bool{}
	s.protect, s.allKeys, s.asked = keys.newer, [2]*Key{}, 0
	s.in, s.done, s.cancel, s.heard = make(chan message, 32), make(chan struct{}), cancel, time.Now()
	s.moved, s.signal, s.sent, s.got = 0, 0, Traffic{}, Traffic{}
	in, done := s.in, s.done
	s.mu.Unlock()
	err := s.enter(life, &n, in, keys, l.Password)
	if !attached() && err == nil {
		err = ctx.Err()
	}
	if err != nil {
		cancel()
		close(done)
		s.end(mgmtLeave)
		return err
	}
	go func() {
		err := s.stay(life, &n, in, keys)
		left := life.Err() != nil
		s.end(mgmtLeave)
		cancel()
		close(done)
		if !left {
			s.down(err)
		}
	}()
	return nil
}

// Leave says goodbye.
func (s *Station) Leave() {
	s.join.Lock()
	defer s.join.Unlock()
	s.leave()
}

func (s *Station) leave() {
	s.mu.Lock()
	cancel, done := s.cancel, s.done
	s.cancel, s.done = nil, nil
	s.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

// end closes the way for data and turns the radio away.
func (s *Station) end(kind byte) {
	s.mu.Lock()
	n, sealed := s.net, s.protect && s.keyed
	s.net, s.open, s.keyed = nil, false, false
	s.mu.Unlock()
	if n == nil {
		return
	}
	s.rx.Lock()
	s.orders = [16]order{}
	s.rx.Unlock()
	s.manage(append(s.header(n, kind), 3, 0), sealed) // reason 3: we go
	time.Sleep(20 * time.Millisecond)
	s.radio.Untune()
}

// manage sends a management message; sealed is for those that need it.
func (s *Station) manage(f []byte, sealed bool) error {
	if sealed {
		f[1] |= flagProtected
	}
	return s.radio.Transmit(f, sealed)
}

func (s *Station) header(n *Network, kind byte) []byte {
	own := s.radio.MAC()
	b := make([]byte, headerLen, 256)
	b[0] = kind
	copy(b[4:], n.BSSID[:])
	copy(b[10:], own[:])
	copy(b[16:], n.BSSID[:])
	return b
}

// ask sends a request until its answer comes: a message of that kind that
// right takes.
func (s *Station) ask(ctx context.Context, in chan message, frame []byte, kind byte, right func([]byte) bool) ([]byte, error) {
	for try := 0; try < 4; try++ {
		if err := s.radio.Transmit(frame, false); err != nil {
			return nil, err
		}
		late := time.NewTimer(300 * time.Millisecond)
	wait:
		for {
			select {
			case m := <-in:
				if m.keys { // (too early; the network says it again)
					continue
				}
				if k := m.data[0]; k == mgmtBye || k == mgmtLeave {
					late.Stop()
					return nil, farewell(m.data)
				} else if k == kind && right(m.data[headerLen:]) {
					late.Stop()
					return m.data[headerLen:], nil
				}
			case <-late.C:
				break wait
			case <-ctx.Done():
				late.Stop()
				return nil, ctx.Err()
			}
		}
	}
	return nil, errSilent
}

var errSilent = errors.New("the network does not answer")

func farewell(f []byte) error {
	if len(f) < headerLen+2 {
		return errors.New("the network has sent us away")
	}
	return fmt.Errorf("the network has sent us away (reason %d)", binary.LittleEndian.Uint16(f[headerLen:]))
}

// direct says whether the point of the password is made in the newer way.
func (s *supplicant) direct() bool {
	return s.newer && len(s.theirsX) > 0 && s.theirsX[0]&rsnxDirect != 0
}

const (
	authOpen, authSAE = 0, 3

	statusChallenge = 15 // the proof was wrong
	statusLater     = 30
	statusToken     = 76
	statusDirect    = 126
	elementLater    = 56
	elementExtra    = 255 // the next byte says more
	extraToken      = 93
)

// know is WPA3's proof that both sides know the password, before anything
// else; it gives the key for the rest.
func (s *Station) know(ctx context.Context, n *Network, in chan message, keys *supplicant, password string) error {
	le := binary.LittleEndian
	p, err := newSAE(password, n.SSID, keys.own, n.BSSID, keys.direct(), keys.random)
	if err != nil {
		return err
	}
	status := uint16(0)
	if p.direct {
		status = statusDirect
	}
	message := func(seq, status uint16, body ...[]byte) []byte {
		b := le.AppendUint16(le.AppendUint16(le.AppendUint16(s.header(n, mgmtAuth), authSAE), seq), status)
		for _, x := range body {
			b = append(b, x...)
		}
		return b
	}
	is := func(seq uint16) func([]byte) bool {
		return func(d []byte) bool { return len(d) >= 6 && le.Uint16(d) == authSAE && le.Uint16(d[2:]) == seq }
	}
	group, ours := []byte{saeGroup, 0}, p.commit
	var token []byte
	for tries := 0; ; tries++ {
		m := message(1, status, group, token, ours)
		if p.direct && token != nil {
			m = append(message(1, status, group, ours), append([]byte{elementExtra, byte(1 + len(token)), extraToken}, token...)...)
		}
		d, err := s.ask(ctx, in, m, mgmtAuth, is(1))
		if err != nil {
			return err
		}
		st, b := le.Uint16(d[4:]), d[6:]
		if st == statusToken && tries < 3 && len(b) > 2 && len(b) <= 2+254 { // it has much to do: first we show that we hear it
			if token = b[2:]; p.direct {
				if len(b) < 6 || b[2] != elementExtra || int(b[3]) != len(b)-4 || b[4] != extraToken {
					return errSAE
				}
				token = b[5:]
			}
			continue
		}
		if st != status {
			return fmt.Errorf("the network refuses to know us (status %d)", st)
		}
		if len(b) < saeCommit || le.Uint16(b) != saeGroup {
			return errSAE
		}
		if err := p.peer(b[2:]); err != nil {
			return err
		}
		break
	}
	d, err := s.ask(ctx, in, message(2, 0, p.proof(1)), mgmtAuth, is(2))
	switch {
	case err != nil: // (some say nothing to a wrong proof, some send us away)
		if ctx.Err() == nil {
			return fmt.Errorf("%w: %w", ErrPassword, err)
		}
		return err
	case le.Uint16(d[4:]) == statusChallenge:
		return ErrPassword
	case le.Uint16(d[4:]) != 0:
		return fmt.Errorf("the network refuses to know us (status %d)", le.Uint16(d[4:]))
	case !p.check(d[6:]):
		return ErrPassword
	}
	keys.pmk = [32]byte(p.pmk)
	return nil
}

// enter goes through the door: the question of who we are, which is empty
// but for WPA3, the request, and the keys.
func (s *Station) enter(ctx context.Context, n *Network, in chan message, keys *supplicant, password string) error {
	if err := s.radio.Tune(n); err != nil {
		return err
	}
	le := binary.LittleEndian
	if keys.newer {
		if err := s.know(ctx, n, in, keys, password); err != nil {
			return err
		}
	} else {
		d, err := s.ask(ctx, in, append(s.header(n, mgmtAuth), authOpen, 0, 1, 0, 0, 0), mgmtAuth, func(d []byte) bool { return len(d) >= 6 })
		if err != nil {
			return err
		}
		if le.Uint16(d) != authOpen || le.Uint16(d[2:]) != 2 || le.Uint16(d[4:]) != 0 {
			return fmt.Errorf("the network refuses to know us (status %d)", le.Uint16(d[4:]))
		}
	}
	var d []byte
	for tries := 0; ; tries++ {
		var err error
		if d, err = s.ask(ctx, in, s.request(n, keys.ours), mgmtJoined, func(d []byte) bool { return len(d) >= 6 }); err != nil {
			return err
		}
		st := le.Uint16(d[2:])
		if st == 0 {
			break
		}
		// It believes that we are still in it, and asks us; nobody answers.
		wait := time.Duration(0)
		elements(d[6:], func(id byte, d []byte) {
			if id == elementLater && len(d) == 5 && d[0] == 3 {
				wait = time.Duration(le.Uint32(d[1:])) * 1024 * time.Microsecond
			}
		})
		if st != statusLater || tries == 3 || wait > 5*time.Second {
			return fmt.Errorf("the network does not let us in (status %d)", st)
		}
		select {
		case <-time.After(wait + 10*time.Millisecond):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	fast, newest := false, false
	elements(d[6:], func(id byte, d []byte) {
		fast = fast || id == elementHTCaps
		newest = newest || id == elementExtra && len(d) > 0 && d[0] == extraHE
	})
	if !fast || !newest {
		s.mu.Lock()
		if n.Link.HE = nil; !fast {
			n.Link = Link{} // it treats us as an old one
		}
		s.mu.Unlock()
	}
	if err := s.radio.Joined(n, le.Uint16(d[4:])&0x3fff); err != nil {
		return err
	}
	if n.Security != Open {
		late := time.NewTimer(6 * time.Second)
		defer late.Stop()
		for !keys.have {
			select {
			case m := <-in:
				if err := s.take(m, n, keys); err != nil {
					if keys.answered && !m.keys && !keys.newer {
						return fmt.Errorf("%w: %w", ErrPassword, err)
					}
					return err
				}
			case <-late.C:
				if keys.answered && !keys.newer {
					return ErrPassword
				}
				return errors.New("the network does not begin with the keys")
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	s.mu.Lock()
	s.open, s.since = true, time.Now()
	s.mu.Unlock()
	return nil
}

func (s *Station) request(n *Network, rsn []byte) []byte {
	b := s.header(n, mgmtJoin)
	caps := byte(1)
	if n.Security != Open {
		caps |= 1 << 4
	}
	b = append(b, caps, 4, 10, 0, elementSSID, byte(len(n.SSID)))
	b = append(b, n.SSID...)
	if n.Channel <= 14 {
		b = append(b, "\x01\x08\x82\x84\x8b\x96\x0c\x12\x18\x24\x32\x04\x30\x48\x60\x6c"...)
	} else {
		b = append(b, "\x01\x08\x8c\x12\x98\x24\xb0\x48\x60\x6c"...)
	}
	if n.Security != Open {
		b = append(b, rsn...)
	}
	return append(b, n.Link.abilities()...)
}

// take handles a message of the network we are in; an error ends that.
func (s *Station) take(m message, n *Network, keys *supplicant) error {
	if !m.keys {
		if m.doubt {
			s.doubt(n)
			return nil
		}
		switch m.data[0] {
		case mgmtBye, mgmtLeave:
			return farewell(m.data)
		case mgmtBeacon:
			return errMoved
		case mgmtAction:
			b := m.data[headerLen:]
			if len(b) >= 4 && b[0] == categoryStillYou && s.protect {
				if b[1] == stillAsk {
					s.manage(append(s.header(n, mgmtAction), categoryStillYou, stillYes, b[2], b[3]), true)
				} else if b[1] == stillYes && [2]byte(b[2:]) == s.question {
					s.asked = 0
				}
				return nil
			}
			return s.bundles(n, b)
		}
		return nil
	}
	if n.Security == Open {
		return nil
	}
	answer, install, err := keys.handle(m.data)
	if err != nil {
		return nil // (anyone can send such things)
	}
	// (A network that has not got our last answer has no keys yet, and asks
	// again in the open: then it cannot read an encrypted one.)
	eth := append(append(append([]byte{}, n.BSSID[:]...), keys.own[:]...), etherKeys>>8, etherKeys&0xff)
	if err := s.radio.Transmit(dataFrame(n, append(eth, answer...), false), m.sealed); err != nil {
		return err
	}
	for _, k := range install {
		if k.Manage {
			s.mu.Lock()
			s.allKeys[k.ID-4] = &k
			s.mu.Unlock()
			continue
		}
		if err := s.radio.SetKey(k); err != nil {
			return err
		}
		s.mu.Lock()
		if k.Group {
			s.groupPN[k.ID], s.groupHas[k.ID] = k.Seq, true
		} else {
			s.asked = 0
			s.pn, s.keyed = [18]uint64{}, true
		}
		s.mu.Unlock()
	}
	return nil
}

// doubt: somebody says that we are out, and it may be the network, if it has
// started anew and no longer knows us. So we ask it, in a way that only the
// network can answer; stay counts the seconds.
func (s *Station) doubt(n *Network) {
	if s.asked == 0 {
		randomBytes(s.question[:])
		s.asked = 1
		s.still(n)
	}
}

func (s *Station) still(n *Network) {
	s.manage(append(s.header(n, mgmtAction), categoryStillYou, stillAsk, s.question[0], s.question[1]), true)
}

// bundles handles the network's wish to send us its data in bundles.
func (s *Station) bundles(n *Network, b []byte) error {
	if len(b) < 6 || b[0] != categoryBundles || n.Link.Width == 0 {
		return nil
	}
	le := binary.LittleEndian
	switch b[1] {
	case bundleAsk:
		if len(b) < 9 {
			return nil
		}
		how := le.Uint16(b[3:])
		class, size := uint8(how>>2&15), how>>6
		if size == 0 || size > window {
			size = window
		}
		status := byte(statusDeclined)
		if class < 8 && how&2 != 0 { // (each bundle is answered at once)
			s.order(class, 0, 0)
			start := le.Uint16(b[7:]) >> 4
			if err := s.radio.Order(class, start, size); err == nil {
				s.order(class, start, size)
				status = 0
			}
		}
		// (Nor do we take several messages in one: nothing proves that they are that.)
		a := append(s.header(n, mgmtAction), categoryBundles, bundleSay, b[2], status, 0)
		a = le.AppendUint16(a, 2|uint16(class)<<2|size<<6)
		s.manage(append(a, 0, 0), s.protect) // (it asks again if that is lost)
	case bundleNo:
		if how := le.Uint16(b[2:]); how>>11&1 != 0 && how>>12 < 8 { // the sender's word
			s.order(uint8(how>>12), 0, 0)
		}
	}
	return nil
}

// order begins to sort the messages of a class, or ends it.
func (s *Station) order(class uint8, start, size uint16) {
	s.rx.Lock()
	o := &s.orders[class]
	had := o.size != 0
	if had {
		o.release((o.head+window)&(numbers-1), s.pass)
	}
	*o = order{size: size, head: start}
	s.rx.Unlock()
	if had && size == 0 {
		s.radio.Order(class, 0, 0)
	}
}

func (s *Station) stay(ctx context.Context, n *Network, in chan message, keys *supplicant) error {
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		select {
		case m := <-in:
			if err := s.take(m, n, keys); err != nil {
				return err
			}
		case <-tick.C:
			s.mu.Lock()
			quiet := time.Since(s.heard)
			s.mu.Unlock()
			if quiet > silence {
				return errors.New("the network is out of reach")
			}
			if s.asked > 3 {
				return errors.New("the network no longer knows us")
			} else if s.asked > 0 {
				s.asked++
				s.still(n)
			}
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

const snap = "\xaa\xaa\x03\x00\x00\x00"

// dataFrame makes the message to the access point of an Ethernet frame. Only
// one with a class can go in a bundle.
func dataFrame(n *Network, eth []byte, class bool) []byte {
	h := headerLen
	if class {
		h += 2 // (class 0, the usual)
	}
	b := make([]byte, h+6+len(eth)-12)
	b[0], b[1] = 0x08, flagToAP
	if class {
		b[0] |= classed
	}
	copy(b[4:], n.BSSID[:])
	copy(b[10:], eth[6:12])
	copy(b[16:], eth[:6])
	copy(b[h:], snap)
	copy(b[h+6:], eth[12:])
	return b
}

// Send takes an Ethernet frame; what cannot go is lost, as with a cable.
func (s *Station) Send(eth []byte) error {
	if len(eth) < 14 {
		return errShort
	}
	s.mu.Lock()
	n, open, secure := s.net, s.open, s.secure
	fast := n != nil && n.Link.Width != 0
	s.mu.Unlock()
	if n == nil || !open {
		return errors.New("not in a network")
	}
	err := s.radio.Transmit(dataFrame(n, eth, fast), secure)
	if err == nil {
		s.mu.Lock()
		s.sent.add(len(eth))
		s.mu.Unlock()
	}
	return err
}

// Up says whether data may pass.
func (s *Station) Up() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.open
}

// Receive takes everything that the radio hears. It does not wait.
func (s *Station) Receive(h Heard) {
	s.rx.Lock()
	defer s.rx.Unlock()
	f := h.Frame
	if h.Bundled && len(f) >= headerLen+2 && f[0]&0xcf == 0x88 && f[4]&1 == 0 && (h.Decrypted || !s.sealed()) {
		if o := &s.orders[f[headerLen]&15]; o.size != 0 {
			o.put(h, binary.LittleEndian.Uint16(f[22:])>>4, h.Next&(numbers-1), s.pass)
			s.wait()
			return
		}
	}
	s.pass(h)
}

func (s *Station) sealed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.secure
}

// Release says that the messages of a class before next will not come any
// more: the network has given up.
func (s *Station) Release(class uint8, next uint16) {
	s.rx.Lock()
	defer s.rx.Unlock()
	if o := &s.orders[class&15]; o.size != 0 && before(o.head, next) {
		o.release(next, s.pass)
		o.follow(s.pass)
	}
}

// wait sees to it that nobody waits for ever for a message that is missing.
// s.rx is held.
func (s *Station) wait() {
	if s.late != nil {
		return
	}
	for i := range s.orders {
		if s.orders[i].kept != 0 {
			s.late = time.AfterFunc(patience, func() {
				s.rx.Lock()
				defer s.rx.Unlock()
				for i := range s.orders {
					s.orders[i].giveUp(time.Now(), s.pass)
				}
				s.late = nil
				s.wait()
			})
			return
		}
	}
}

// pass takes a message whose turn it is.
func (s *Station) pass(h Heard) {
	f := h.Frame
	if len(f) < headerLen || f[0]&3 != 0 {
		return
	}
	s.mu.Lock()
	n := s.net
	if n == nil || [6]byte(f[10:16]) != n.BSSID {
		s.mu.Unlock()
		return
	}
	s.heard = time.Now()
	if h.Signal != 0 {
		s.signal = h.Signal
	}
	own := s.radio.MAC()
	mine, group := [6]byte(f[4:10]) == own, f[4]&1 != 0
	switch f[0] & 0x0c {
	case 0:
		k := f[0]
		if k == mgmtBeacon {
			if s.open && s.moves(f) {
				s.queue(message{data: append([]byte{}, f[:headerLen]...)})
			}
			break
		}
		bye := k == mgmtBye || k == mgmtLeave
		if [6]byte(f[16:22]) != n.BSSID || f[1]&flagMore != 0 || f[22]&15 != 0 || !(mine && (k == mgmtAuth || k == mgmtJoined || k == mgmtAction) || (mine || group) && bye) {
			break
		}
		m := message{sealed: f[1]&flagProtected != 0}
		if m.sealed {
			if !s.protect || !mine {
				break
			}
			if m.data = s.private(h); m.data == nil {
				break
			}
		} else {
			if m.data = append([]byte{}, f...); s.protect && s.keyed && (bye || k == mgmtAction && (len(f) == headerLen || protectedAction(f[headerLen]))) {
				if group && !s.broadcast(f) || !group && !bye {
					break
				}
				m.doubt = !group
			}
		}
		s.queue(m)
	case 8:
		if mine || group {
			if eth, keys := s.data(h, group, own); keys {
				s.queue(message{keys: true, sealed: f[1]&flagProtected != 0, data: eth[14:]})
			} else if eth != nil && s.open {
				s.got.add(len(eth))
				s.mu.Unlock()
				s.up(eth)
				return
			}
		}
	}
	s.mu.Unlock()
}

// moves says whether the network's beacons no longer fit to what we joined.
// s.mu is held.
func (s *Station) moves(f []byte) bool {
	w, ok := ParseBeacon(f, s.net.Channel, 0)
	if !ok {
		return false
	}
	soon := false
	elements(w.Elements, func(id byte, _ []byte) { soon = soon || id == elementSwitch || id == elementSwitch2 })
	if l := s.net.Link; soon || w.Channel != s.net.Channel || l.Width != 0 && w.link(s.radio.Widest, false).Width < l.Width {
		s.moved++
	} else {
		s.moved = 0
	}
	return s.moved == 3
}

func (s *Station) queue(m message) {
	select {
	case s.in <- m:
	default:
	}
}

// data makes an Ethernet frame of a data message, if it is one that may pass;
// keys says that it is one of the key messages. s.mu is held.
func (s *Station) data(h Heard, group bool, own [6]byte) (eth []byte, keys bool) {
	f, n := h.Frame, headerLen
	kind := 16
	if f[1]&3 != flagFromAP || f[0]&0x40 != 0 || f[1]&flagMore != 0 || f[22]&15 != 0 || h.Parts {
		return nil, false // (nobody sends us pieces, nor several in one: we have not offered to take them)
	}
	if f[0]&0x80 != 0 {
		if len(f) < n+2 || f[n]&0x80 != 0 {
			return nil, false
		}
		kind = int(f[n] & 15)
		if n += 2; f[1]&0x80 != 0 {
			n += 4
		}
	}
	protected := f[1]&flagProtected != 0
	var pn uint64
	var last *uint64
	if protected {
		if !s.secure || !s.keyed || !h.Decrypted || len(f) < n+8 || f[n+3]&0x20 == 0 {
			return nil, false
		}
		pn = cipherNumber(f[n:])
		id := f[n+3] >> 6
		if last = &s.pn[kind]; group {
			if last = &s.groupPN[id]; !s.groupHas[id] {
				return nil, false
			}
		} else if id != 0 {
			return nil, false
		}
		if pn <= *last { // heard before
			return nil, false
		}
		if n += 8; !h.Stripped {
			f = f[:max(n, len(f)-8)]
		}
	}
	if len(f) < n+8 || string(f[n:n+3]) != snap[:3] {
		return nil, false
	}
	if last != nil {
		*last = pn
	}
	if o := string(f[n+3 : n+6]); o != "\x00\x00\x00" && o != "\x00\x00\xf8" {
		return nil, false
	}
	keys = binary.BigEndian.Uint16(f[n+6:]) == etherKeys
	if keys && group || !keys && s.secure && !protected || group && [6]byte(f[16:22]) == own {
		return nil, false // (the last: our own, sent on to all)
	}
	eth = make([]byte, 12+len(f)-n-6)
	copy(eth, f[4:10])
	copy(eth[6:], f[16:22])
	copy(eth[12:], f[n+6:])
	return eth, keys
}
