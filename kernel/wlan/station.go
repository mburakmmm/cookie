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
	pn       [17]uint64 // the last numbers of messages to us, for each kind
	groupPN  [4]uint64
	groupHas [4]bool
	heard    time.Time
	moved    int // so many beacons spoke of another channel
	in       chan message
	cancel   context.CancelFunc
	done     chan struct{}
}

type message struct {
	keys   bool // a key message; else a management message
	sealed bool // it came encrypted
	data   []byte
}

// NewStation makes one; both functions are called from the radio's side and
// from the station's own goroutine.
func NewStation(r Radio, up func([]byte), down func(error)) *Station {
	return &Station{radio: r, up: up, down: down}
}

// ourRSN is what we ask for: AES for everything, and the password.
const ourRSN = "\x01\x00\x00\x0f\xac\x04\x01\x00\x00\x0f\xac\x04\x01\x00\x00\x0f\xac\x02\x00\x00"

// usable says whether we can get into the network.
func (n *Network) usable() error {
	if n.Security == Open {
		return nil
	}
	if n.Security&WPA2 == 0 || len(n.RSN) < 6 {
		return fmt.Errorf("networks with %v are not supported yet", n.Security)
	}
	if string(n.RSN[2:6]) != "\x00\x0f\xac\x04" {
		return errors.New("the network still uses an old, broken cipher (TKIP)")
	}
	aes, psk := false, false
	pairwise, ways, caps := rsnLists(n.RSN)
	for ; len(pairwise) >= 4; pairwise = pairwise[4:] {
		aes = aes || string(pairwise[:4]) == "\x00\x0f\xac\x04"
	}
	for ; len(ways) >= 4; ways = ways[4:] {
		psk = psk || string(ways[:4]) == "\x00\x0f\xac\x02"
	}
	if !aes || !psk || caps&(1<<6) != 0 {
		return errors.New("the network asks for more than we can do yet")
	}
	return nil
}

// Join gets us into n. It returns when data can pass, or with the reason why
// not; the network that we were in is left first.
func (s *Station) Join(ctx context.Context, n Network, pmk [32]byte) error {
	s.join.Lock()
	defer s.join.Unlock()
	s.leave()
	if err := n.usable(); err != nil {
		return err
	}
	n.Link = n.link(s.radio.Widest)
	life, cancel := context.WithCancel(context.Background())
	attached := context.AfterFunc(ctx, cancel) // (ctx is only about the way in)
	s.mu.Lock()
	s.net, s.secure, s.open, s.keyed, s.pn = &n, n.Security != Open, false, false, [17]uint64{}
	s.groupPN, s.groupHas = [4]uint64{}, [4]bool{}
	s.in, s.done, s.cancel, s.heard = make(chan message, 32), make(chan struct{}), cancel, time.Now()
	s.moved = 0
	in, done := s.in, s.done
	s.mu.Unlock()
	keys := &supplicant{pmk: pmk, ap: n.BSSID, own: s.radio.MAC(), theirs: n.RSN, ours: append([]byte{elementRSN, byte(len(ourRSN))}, ourRSN...), random: randomBytes}
	err := s.enter(life, &n, in, keys)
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
	n := s.net
	s.net, s.open, s.keyed = nil, false, false
	s.mu.Unlock()
	if n == nil {
		return
	}
	s.rx.Lock()
	s.orders = [16]order{}
	s.rx.Unlock()
	s.radio.Transmit(append(s.header(n, kind), 3, 0), false) // reason 3: we go
	time.Sleep(20 * time.Millisecond)
	s.radio.Untune()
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

// ask sends a request until its answer comes.
func (s *Station) ask(ctx context.Context, in chan message, frame []byte, kind byte, least int) ([]byte, error) {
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
				} else if k == kind && len(m.data) >= headerLen+least {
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
	return nil, errors.New("the network does not answer")
}

func farewell(f []byte) error {
	if len(f) < headerLen+2 {
		return errors.New("the network has sent us away")
	}
	return fmt.Errorf("the network has sent us away (reason %d)", binary.LittleEndian.Uint16(f[headerLen:]))
}

// enter goes through the door: the old, empty question of who we are, the
// request, and the proof that both sides know the password.
func (s *Station) enter(ctx context.Context, n *Network, in chan message, keys *supplicant) error {
	if err := s.radio.Tune(n); err != nil {
		return err
	}
	le := binary.LittleEndian
	d, err := s.ask(ctx, in, append(s.header(n, mgmtAuth), 0, 0, 1, 0, 0, 0), mgmtAuth, 6)
	if err != nil {
		return err
	}
	if le.Uint16(d) != 0 || le.Uint16(d[2:]) != 2 || le.Uint16(d[4:]) != 0 {
		return fmt.Errorf("the network refuses to know us (status %d)", le.Uint16(d[4:]))
	}
	d, err = s.ask(ctx, in, s.request(n, keys.ours), mgmtJoined, 6)
	if err != nil {
		return err
	}
	if st := le.Uint16(d[2:]); st != 0 {
		return fmt.Errorf("the network does not let us in (status %d)", st)
	}
	fast := false
	elements(d[6:], func(id byte, d []byte) { fast = fast || id == elementHTCaps })
	if !fast {
		s.mu.Lock()
		n.Link = Link{} // it treats us as an old one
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
					if keys.answered && !m.keys {
						return fmt.Errorf("%w: %w", ErrPassword, err)
					}
					return err
				}
			case <-late.C:
				if keys.answered {
					return ErrPassword
				}
				return errors.New("the network does not begin with the keys")
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
	s.mu.Lock()
	s.open = true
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
		switch m.data[0] {
		case mgmtBye, mgmtLeave:
			return farewell(m.data)
		case mgmtBeacon:
			return errMoved
		case mgmtAction:
			return s.bundles(n, m.data[headerLen:])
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
		if err := s.radio.SetKey(k); err != nil {
			return err
		}
		s.mu.Lock()
		if k.Group {
			s.groupPN[k.ID], s.groupHas[k.ID] = k.Seq, true
		} else {
			s.pn, s.keyed = [17]uint64{}, true
		}
		s.mu.Unlock()
	}
	return nil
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
		s.radio.Transmit(append(a, 0, 0), false) // (it asks again if that is lost)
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
	return s.radio.Transmit(dataFrame(n, eth, fast), secure)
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
	own := s.radio.MAC()
	mine, group := [6]byte(f[4:10]) == own, f[4]&1 != 0
	switch f[0] & 0x0c {
	case 0:
		if k := f[0]; [6]byte(f[16:22]) == n.BSSID && f[1]&(flagProtected|flagMore) == 0 && f[22]&15 == 0 &&
			(mine && (k == mgmtAuth || k == mgmtJoined || k == mgmtAction) || (mine || group) && (k == mgmtBye || k == mgmtLeave)) {
			s.queue(message{data: append([]byte{}, f...)})
		} else if k == mgmtBeacon && s.open && s.moves(f) {
			s.queue(message{data: append([]byte{}, f[:headerLen]...)})
		}
	case 8:
		if mine || group {
			if eth, keys := s.data(h, group, own); keys {
				s.queue(message{keys: true, sealed: f[1]&flagProtected != 0, data: eth[14:]})
			} else if eth != nil && s.open {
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
	if l := s.net.Link; soon || w.Channel != s.net.Channel || l.Width != 0 && w.link(s.radio.Widest).Width < l.Width {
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
		v := f[n:]
		pn = uint64(v[0]) | uint64(v[1])<<8 | uint64(v[4])<<16 | uint64(v[5])<<24 | uint64(v[6])<<32 | uint64(v[7])<<40
		id := v[3] >> 6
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
