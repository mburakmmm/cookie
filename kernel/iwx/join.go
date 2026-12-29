package iwx

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math/bits"
	"slices"
	"sync"
	"sync/atomic"

	knet "cookie/kernel/net"
	"cookie/kernel/wlan"
	"cookie/shim"
)

const (
	groupMAC, groupData = 3, 5

	msgPhyContext, msgMACContext = 0x08, 0x28
	msgBinding                   = 0x2b
	msgStation, msgStationGone   = 0x18, 0x19
	msgTransmit, msgFlush        = 0x1c, 0x1e
	msgGroupFilter, msgBuffering = 0xd0, 0xd1
	msgProtect                   = 0x05 // of groupMAC
	msgChains, msgRates          = 0x08, 0x0f
	msgQueue, msgKey             = 0x17, 0x18
	msgNewest                    = 0x07
	msgBundles, msgRate          = 0x16, 0xf7
	msgGaveUp, msgBundleSent     = 0xc2, 0xc5

	actionAdd, actionModify, actionRemove = 1, 2, 3
	stationOK                             = 1

	txLen, txRoom = 256, 240
	txMany        = 192 // from here on TCP waits
	txPayload     = 80  // where it begins in its page; before it there is room for a part's header
	partHeader    = 14
	txHold        = 32 // while so many wait, the next one waits for others to go in it
	mostParts     = 8
	txMaxPayload  = 2304
	txTID         = 15 // that of messages without a class
	txClass       = 0  // that of data, which goes in bundles
	flagOwnRate   = 1 << 0
	flagPlain     = 1 << 1
	statusCCMP    = 2 << 8
	statusCipher  = 7 << 8
	statusOpened  = 1<<11 | 1<<6 // decrypted, and the proof was right
	headStripped  = 1 << 26
	statusAgain   = 1 << 22 // heard before
	flagPad       = 0x20
	padded        = 1 << 13
	inParts       = 1 << 14
	leastParts    = 2000 // (below this length it is not worth it)
	apiNewest     = 52
	capBundles    = 63
	flagParts     = 0x40
)

// The rates of the old kind, in 500 kbit/s: in the order that the firmware
// has them, first those of 2.4 GHz only.
var rates = []uint8{2, 4, 11, 22, 12, 18, 24, 36, 48, 72, 96, 108}

const ratesCCK = 4

// txQueue is the messages on their way out.
type txQueue struct {
	mu           sync.Mutex
	ring, ringPA uintptr // their descriptors
	size, sizePA uintptr // a table of their lengths
	buf          [txLen]struct{ pa, va uintptr }
	tid          uint32
	id           uint32 // the firmware's number; 0: closed
	next, done   uint32
	rate         uint32 // for all but data
	lost         uint64
	full         bool // it has asked to wait

	// The message at next, if it is there and waits for others.
	parts, end int  // how many are in it, and where they end in its page
	plain      bool // it is not encrypted
	together   uint64
}

func (c *Card) queueMemory() bool {
	c.tx1.tid, c.tx2.tid = txTID, txClass
	return c.tx1.memory() && c.tx2.memory()
}

func (q *txQueue) memory() bool {
	q.ringPA, q.ring = shim.DMARun(txLen * tfdSize / shim.PageSize)
	q.sizePA, q.size = shim.DMAAlloc()
	ok := q.ringPA != 0 && q.sizePA != 0
	for i := range q.buf {
		q.buf[i].pa, q.buf[i].va = shim.DMAAlloc()
		ok = ok && q.buf[i].pa != 0
	}
	return ok
}

var errBusy = fmt.Errorf("much waits to be sent: %w", knet.ErrBusy)

// MAC is the card's address.
func (c *Card) MAC() [6]byte { return c.Address }

// want sends a command whose answer is one word.
func (c *Card) want(what string, code uint8, data []byte, word uint32) error {
	d, err := c.send(groupLong, code, data)
	if err == nil && (len(d) < 4 || binary.LittleEndian.Uint32(d)&0xff != word) {
		err = fmt.Errorf("the firmware refuses the %s (% x)", what, d[:min(4, len(d))])
	}
	return err
}

// steps is how often a width of 20 MHz was doubled.
func steps(width int) uint32 { return uint32(bits.Len(uint(width/20)|1) - 1) }

// phyContext is the command about the channel that we stay on.
func phyContext(action uint32, n *wlan.Network, l wlan.Link) []byte {
	how := uint32(0)
	if n.Channel <= channels2GHz {
		how = 1
	}
	if l.Width > 20 {
		how |= steps(l.Width) << 8
		if d := n.Channel - l.Centre; d < 0 { // where the 20 MHz lie that all understand
			how |= uint32(-d/4) << 16
		} else {
			how |= uint32(4+d/4) << 16
		}
	}
	return words(0, action, uint32(n.Channel), how, 0, 0, 0, 0)
}

// chains is the command about how many antennas listen.
func (c *Card) chains(n uint32) []byte { return words(0, c.rx<<1|n<<10|n<<12, 0, 0, 0, 0, 0, 0) }

func binding(action uint32) []byte { return words(0, action, 0, ^uint32(0), ^uint32(0), 0, 0) }

// basic gives the rates for answers: those that all in the network know, and
// the lower ones that the standard always wants.
func basic(l []byte) (cck, ofdm uint32) {
	lowCCK, lowOFDM := len(rates), len(rates)
	for i, r := range rates {
		if !slices.Contains(l, r|0x80) {
			continue
		}
		if i < ratesCCK {
			cck |= 1 << i
			lowCCK = min(lowCCK, i)
		} else {
			ofdm |= 1 << (i - ratesCCK)
			lowOFDM = min(lowOFDM, i)
		}
	}
	for i := range min(lowCCK, ratesCCK) {
		cck |= 1 << i
	}
	for _, r := range []uint8{12, 24, 48} {
		if i := slices.Index(rates, r); i < lowOFDM {
			ofdm |= 1 << (i - ratesCCK)
		}
	}
	return
}

// lowest is the rate for messages that must arrive.
func lowest(n *wlan.Network) uint32 {
	for i, r := range rates {
		if i < ratesCCK && n.Channel > channels2GHz || len(n.Rates) != 0 && !slices.Contains(n.Rates, r|0x80) {
			continue
		}
		if i < ratesCCK {
			return 1<<14 | uint32(i)
		}
		return 1<<14 | 1<<8 | uint32(i-ratesCCK)
	}
	if n.Channel > channels2GHz {
		return 1<<14 | 1<<8
	}
	return 1 << 14
}

func (c *Card) macContext(action uint32, n *wlan.Network, aid uint16, joined bool) []byte {
	le := binary.LittleEndian
	b := make([]byte, 60+5*8+48)
	le.PutUint32(b[4:], action)
	if action == actionRemove {
		return b
	}
	le.PutUint32(b[8:], 5) // a station in a network
	copy(b[16:], c.Address[:])
	copy(b[24:], n.BSSID[:])
	cck, ofdm := basic(n.Rates)
	le.PutUint32(b[32:], cck)
	le.PutUint32(b[36:], ofdm)
	if n.Channel > channels2GHz || n.Caps>>10&1 != 0 {
		le.PutUint32(b[48:], 1<<4) // short slots
	}
	l := n.Link
	queues := l.Queues
	if l.Width == 0 {
		queues = [4]wlan.Queue{{Min: 15, Max: 1023, Slots: 7}, {Min: 15, Max: 1023, Slots: 3}, {Min: 7, Max: 15, Slots: 2, Hold: 94}, {Min: 3, Max: 7, Slots: 2, Hold: 47}}
	} else {
		le.PutUint32(b[56:], 1<<0|1<<1) // the network's queues; 802.11n
		if l.Guard {
			le.PutUint32(b[40:], 1<<23|1<<24)
		}
	}
	le.PutUint32(b[52:], 1<<2|1<<6) // messages to all, and beacons: they show that the network is there
	// How long to wait for the air: background, usual, video, voice.
	for i, q := range queues {
		a := b[60+8*(i+1):]
		le.PutUint16(a, q.Min)
		le.PutUint16(a[2:], q.Max)
		a[4], a[5] = q.Slots, 1<<(i+1)
		le.PutUint16(a[6:], uint16(min(int(q.Hold)*32, 0xffff)))
	}
	if l.HE != nil {
		le.PutUint32(b[52:], 1<<2|1<<6|1<<14)
	}
	s := b[100:]
	if joined {
		s[0] = 1
	}
	le.PutUint32(s[16:], uint32(n.Interval))
	le.PutUint32(s[24:], uint32(n.Interval*max(n.DTIM, 1)))
	le.PutUint32(s[32:], 10)
	le.PutUint32(s[36:], uint32(aid))
	return b
}

// stationCommand is about the access point; l is how it is talked to.
func stationCommand(modify bool, bssid [6]byte, l wlan.Link) []byte {
	b := make([]byte, 48)
	if modify {
		b[0] = 1
	} else {
		copy(b[8:], bssid[:])
	}
	how, about := uint32(0), uint32(3<<26|3<<28)
	if l.Width != 0 {
		size := uint32(l.Length)
		if l.HE != nil { // (4 MiB is the firmware's most)
			size = min(size+uint32(l.HE.MAC[3]>>3&3), 9)
		}
		how = steps(l.Width)<<26 | size<<19
		if l.Spacing >= 4 {
			how |= uint32(l.Spacing) << 23
		}
		if l.Codings[1] != 0 {
			how |= 1 << 28
		}
		about |= 0xf<<19 | 7<<23
	}
	binary.LittleEndian.PutUint32(b[20:], how)
	binary.LittleEndian.PutUint32(b[24:], about)
	return b
}

// Newest says whether the card, its firmware and its owner's rules know 802.11ax.
func (c *Card) Newest() bool {
	return c.hasAX && c.fw.hasAPI(apiNewest) && c.fw.commands[[2]uint8{groupData, msgNewest}] == 2 && c.fw.commands[[2]uint8{groupData, msgRates}] == 4
}

// newest is the command about how the access point does 802.11ax.
func newest(h *wlan.HE) []byte {
	le, b := binary.LittleEndian, make([]byte, 88)
	b[1] = 8                      // (classes in one bundle)
	flags := uint32(1<<13 | 1<<8) // we do not answer without being asked; the pauses are known
	flags |= uint32(h.MAC[2]>>4&1)<<7 | uint32(h.MAC[2]>>6&1)<<11
	// What it understands in the control field.
	control := uint32(h.MAC[0] & 1)
	if how := h.MAC[2]&1<<1 | h.MAC[1]>>7; how >= 2 {
		control |= uint32(how) << 1
	}
	control |= uint32(h.MAC[2]>>3&1)<<4 | uint32(h.MAC[3]>>1&1)<<5 | uint32(h.MAC[4]>>2&1)<<6
	le.PutUint32(b[16:], control)
	for i := range 2 {
		for j := range 4 {
			copy(b[24+8*i+2*j:], []byte{7, 7})
			if h.Padded {
				copy(b[24+8*i+2*j:], h.Padding[i][j][:])
			}
		}
	}
	b[40], b[41] = h.Colour, h.Pause
	le.PutUint16(b[42:], h.Guard)
	if h.Together != nil {
		flags |= 1 << 12
		for i, q := range h.Together {
			for j, v := range []uint8{q.Min, q.Max, q.Slots, q.Time} {
				b[48+8*i+2*j] = v
			}
		}
	}
	le.PutUint32(b[4:], flags)
	return b
}

// Tune goes to the network's channel and makes ready to talk to it.
func (c *Card) Tune(n *wlan.Network) (err error) {
	if n.Channel <= 0 || n.Channel > 255 || !slices.Contains(c.allowed, uint8(n.Channel)) {
		return fmt.Errorf("channel %d may not be used here", n.Channel)
	}
	c.together.Store(0)
	c.chosen.Store(noRate)
	c.heard.Store(noRate)
	c.scanning.Lock() // (no search while we get in)
	defer c.scanning.Unlock()
	if len(c.undo) != 0 {
		return errors.New("still in another network")
	}
	defer func() {
		if err != nil {
			c.untune()
		}
	}()
	later := func(f func() error) { c.undo = append(c.undo, f) }
	long := func(code uint8, d []byte) error { _, err := c.send(groupLong, code, d); return err }
	// (Until it has let us in we talk in the old way, which everyone knows.)
	if err = long(msgPhyContext, phyContext(actionAdd, n, wlan.Link{})); err != nil {
		return
	}
	later(func() error { return long(msgPhyContext, phyContext(actionRemove, n, wlan.Link{})) })
	if c.fw.commands[[2]uint8{groupData, msgChains}] == 2 {
		if _, err = c.send(groupData, msgChains, c.chains(1)); err != nil {
			return
		}
	}
	if err = long(msgMACContext, c.macContext(actionAdd, n, 0, false)); err != nil {
		return
	}
	later(func() error { return long(msgMACContext, c.macContext(actionRemove, n, 0, false)) })
	if err = c.want("channel", msgBinding, binding(actionAdd), 0); err != nil {
		return
	}
	later(func() error { return c.want("channel's end", msgBinding, binding(actionRemove), 0) })
	if err = c.want("access point", msgStation, stationCommand(false, n.BSSID, wlan.Link{}), stationOK); err != nil {
		return
	}
	later(func() error { return long(msgStationGone, words(0)) })
	later(func() (err error) {
		for tid := range uint8(8) {
			if c.ordered>>tid&1 != 0 {
				err = errors.Join(err, c.Order(tid, 0, 0))
			}
		}
		return
	})
	if err = c.openQueue(&c.tx1, lowest(n)); err != nil {
		return
	}
	later(func() error { return c.closeQueue(&c.tx1) })
	// Stay on the channel for the time of getting in.
	_, err = c.send(groupMAC, msgProtect, words(0, actionAdd, 0, 900, 0, 0))
	return
}

// lost says how many messages did not reach the network.
func (c *Card) lost() (n uint64) {
	for _, q := range []*txQueue{&c.tx1, &c.tx2} {
		q.mu.Lock()
		n += q.lost
		q.mu.Unlock()
	}
	return
}

// Untune leaves the channel.
func (c *Card) Untune() {
	c.scanning.Lock()
	defer c.scanning.Unlock()
	if len(c.undo) != 0 {
		c.tx2.mu.Lock()
		several := c.tx2.together
		c.tx2.mu.Unlock()
		c.logf("leaves the channel; at last it sent with %d Mbit/s and heard %d; %d messages were lost, %d were made of several", c.rateOf(&c.chosen).Speed/10, c.rateOf(&c.heard).Speed/10, c.lost(), several)
	}
	c.untune()
}

func (c *Card) untune() {
	for len(c.undo) > 0 {
		f := c.undo[len(c.undo)-1]
		c.undo = c.undo[:len(c.undo)-1]
		if err := f(); err != nil && !c.dead.Load() {
			c.fail(err) // it is in a state that we do not know
		}
	}
}

func (c *Card) openQueue(q *txQueue, rate uint32) error {
	if v := c.fw.commands[[2]uint8{groupData, msgQueue}]; v != 3 {
		return fmt.Errorf("a firmware with queues of version %d", v)
	}
	clear(bytesAt(q.ring, txLen*tfdSize))
	clear(bytesAt(q.size, shim.PageSize))
	d, err := c.send(groupData, msgQueue, words(0, 1<<0, q.tid, 0, 8-3, uint32(q.sizePA), uint32(uint64(q.sizePA)>>32), uint32(q.ringPA), uint32(uint64(q.ringPA)>>32)))
	if err != nil {
		return err
	}
	le := binary.LittleEndian
	if len(d) < 8 || le.Uint16(d) == 0 || le.Uint16(d[4:]) >= txLen {
		return fmt.Errorf("the firmware refuses the queue (% x)", d)
	}
	q.mu.Lock()
	q.lost, q.full, q.parts, q.together = 0, false, 0, 0
	q.id, q.next, q.rate = uint32(le.Uint16(d)), uint32(le.Uint16(d[4:])), rate
	q.done = q.next
	q.mu.Unlock()
	return nil
}

func (c *Card) closeQueue(q *txQueue) error {
	q.mu.Lock()
	q.id, q.parts = 0, 0
	q.mu.Unlock()
	if _, err := c.send(groupLong, msgFlush, words(0, 1<<q.tid)); err != nil {
		return err
	}
	_, err := c.send(groupData, msgQueue, words(1, 1<<0, q.tid, 0, 0, 0, 0, 0, 0))
	return err
}

// Transmit gives the card a message.
func (c *Card) Transmit(f []byte, encrypt bool) error {
	q, header, extra := &c.tx1, 24, uint16(0)
	if len(f) > 0 && f[0]&0x8c == 0x88 { // it has a class
		q, header, extra = &c.tx2, 26, padded // (two bytes after it: the rest begins at a multiple of four)
	}
	if len(f) <= header || len(f) > header+txMaxPayload {
		return errors.New("a message of this length cannot be sent")
	}
	if c.dead.Load() {
		return errDead
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.id == 0 {
		return errors.New("the way out is closed")
	}
	if q.parts != 0 {
		if q.plain != encrypt && q.add(f, header, int(c.together.Load())) {
			return nil
		}
		c.ship(q)
	}
	at := q.next % txLen
	if (q.next-q.done)%txLen >= txRoom {
		q.lost++
		return errors.New("too much waits to be sent")
	}
	le := binary.LittleEndian
	b := bytesAt(q.buf[at].va, shim.PageSize)
	clear(b[:txPayload])
	b[0], b[2], b[3] = msgTransmit, byte(at), byte(q.id)
	flags, rate := uint32(0), uint32(0)
	if f[0]&0x0c == 0 {
		flags, rate = flagOwnRate, q.rate
	}
	if !encrypt {
		flags |= flagPlain
	}
	le.PutUint16(b[4:], uint16(len(f)))
	le.PutUint16(b[6:], uint16(header/2)<<8|extra)
	le.PutUint32(b[8:], flags)
	le.PutUint32(b[20:], rate)
	copy(b[24:], f[:header])
	copy(b[txPayload:], f[header:])
	q.parts, q.end, q.plain = 1, txPayload+len(f)-header, !encrypt
	if most := int(c.together.Load()); q == &c.tx2 && most != 0 && len(f) <= most/2 && (q.next-q.done)%txLen >= txHold {
		return nil // (freed sends it at the latest)
	}
	c.ship(q)
	if q == &c.tx2 && (q.next-q.done)%txLen >= txMany {
		q.full = true
		return errBusy // (this one goes)
	}
	return nil
}

// add puts a message for the access point into the one that waits, most
// bytes long at the most: an A-MSDU, whose parts each have a header of their
// own. The card sends it as one, which is what it can do only so often in a
// second. q.mu is held.
func (q *txQueue) add(f []byte, header, most int) bool {
	b := bytesAt(q.buf[q.next%txLen].va, shim.PageSize)
	part := func(at, n int, from, to []byte) {
		copy(b[at:], to)
		copy(b[at+6:], from)
		binary.BigEndian.PutUint16(b[at+12:], uint16(n))
	}
	at, n := q.end+-(q.end-txPayload+partHeader)&3, len(f)-header
	if end := at + partHeader + n; q.parts == mostParts || end > len(b) || header+end-(txPayload-partHeader)+16 > most { // (16: for the cipher)
		return false
	}
	clear(b[q.end:at])
	if h := b[24:]; q.parts == 1 {
		part(txPayload-partHeader, q.end-txPayload, h[10:16], h[16:22])
		copy(h[16:22], h[4:10])
		h[24] |= 1 << 7
	}
	part(at, n, f[10:16], f[16:22])
	copy(b[at+partHeader:], f[header:])
	q.parts, q.end = q.parts+1, at+partHeader+n
	return true
}

// ship gives the card the message at q.next. q.mu is held.
func (c *Card) ship(q *txQueue) {
	le, at := binary.LittleEndian, q.next%txLen
	p := q.buf[at]
	b := bytesAt(p.va, shim.PageSize)
	header := int(b[7]&0x1f) * 2 // (as Transmit wrote it)
	start, pad := txPayload, (header+3)&^3
	if q.parts > 1 { // (the parts' headers bring it to a multiple of four)
		start, pad = txPayload-partHeader, header
		le.PutUint16(b[6:], uint16(header/2)<<8|inParts)
		q.together++
	}
	n := header + q.end - start
	le.PutUint16(b[4:], uint16(n))
	d := bytesAt(q.ring+uintptr(at)*tfdSize, tfdSize)
	clear(d)
	le.PutUint16(d, 3)
	for i, x := range [3][2]int{{0, firstPart}, {firstPart, 24 + pad - firstPart}, {start, q.end - start}} {
		le.PutUint16(d[2+10*i:], uint16(x[1]))
		le.PutUint64(d[4+10*i:], uint64(p.pa)+uint64(x[0]))
	}
	le.PutUint16(bytesAt(q.size, 2*txLen)[2*at:], uint16((n+3)/4)) // (one piece of the descriptor is enough)
	q.next, q.parts = (q.next+1)%txLen, 0
	shim.Barrier()
	c.wr(regWrite, q.id<<16|q.next)
}

// sent takes the card's word on what has gone out.
func (c *Card) sent(d []byte) {
	if len(d) < 48 || d[0] != 1 { // (of a bundle the network's answer tells more)
		return
	}
	le := binary.LittleEndian
	if q := c.queue(le.Uint16(d[36:])); q != nil {
		c.freed(q, le.Uint32(d[44:])&0xffff, d[40] != 1 && d[40] != 2)
	}
}

// bundleSent takes the network's answer to a bundle, as the card reports it.
func (c *Card) bundleSent(d []byte) {
	const about = 32
	if len(d) < about {
		return
	}
	le := binary.LittleEndian
	for n, l := int(le.Uint16(d[28:])), d[about:]; n > 0 && len(l) >= 8; n, l = n-1, l[8:] {
		if q := c.queue(le.Uint16(l)); q != nil {
			c.freed(q, uint32(le.Uint16(l[2:])), false)
		}
	}
}

func (c *Card) queue(id uint16) *txQueue {
	for _, q := range []*txQueue{&c.tx1, &c.tx2} {
		q.mu.Lock()
		it := id != 0 && q.id == uint32(id)
		q.mu.Unlock()
		if it {
			return q
		}
	}
	return nil
}

// advance frees the places before upTo; room says that it has asked to wait, and need not any more.
func (q *txQueue) advance(upTo uint32, lost bool) (room bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if lost {
		q.lost++
	}
	if upTo < txLen && (upTo-q.done)%txLen <= (q.next-q.done)%txLen {
		q.done = upTo
	}
	if q.full && (q.next-q.done)%txLen <= txMany*3/4 {
		q.full = false
		return true
	}
	return false
}

// freed is advance; and whoever waits for room hears of it.
func (c *Card) freed(q *txQueue, upTo uint32, lost bool) {
	room := q.advance(upTo, lost)
	q.mu.Lock()
	if q.parts != 0 && (q.next-q.done)%txLen < txHold { // (nor is there much to wait for any more)
		c.ship(q)
	}
	q.mu.Unlock()
	if room {
		if n := c.nic.Load(); n != nil {
			n.Room()
		}
	}
}

// Widest is the width that a channel may have here, in MHz.
func (c *Card) Widest(channel int) int {
	if channel <= 0 || channel > 255 {
		return 0
	}
	return c.widths[uint8(channel)]
}

// Order prepares for the network's bundles of a class, or for their end.
func (c *Card) Order(tid uint8, start, size uint16) error {
	if tid > 7 || !c.fw.hasCap(capBundles) || c.fw.commands[[2]uint8{groupData, msgBundles}] != 2 {
		return errors.New("a firmware with another way to receive bundles")
	}
	if size == 0 {
		c.ordered &^= 1 << tid
		_, err := c.send(groupData, msgBundles, words(2, 1<<0, uint32(tid), 0))
		return err
	}
	d, err := c.send(groupData, msgBundles, words(0, 1<<0, uint32(tid), uint32(start)|uint32(size)<<16))
	if err != nil {
		return err
	}
	if len(d) < 4 || binary.LittleEndian.Uint32(d) >= 32 {
		return fmt.Errorf("the firmware does not receive bundles (% x)", d)
	}
	c.ordered |= 1 << tid
	return nil
}

// choose is the command by which the firmware finds the best rate for data.
func choose(n *wlan.Network) []byte {
	b, le, l := make([]byte, 28), binary.LittleEndian, n.Link
	known, most := uint16(0), uint16(2352)
	for i, r := range rates {
		if (i >= ratesCCK || n.Channel <= channels2GHz) && (slices.Contains(n.Rates, r) || slices.Contains(n.Rates, r|0x80)) {
			known |= 1 << i
		}
	}
	if known == 0 {
		known = 1 << ratesCCK
	}
	b[6] = 1 // antenna A
	if l.Width != 0 {
		b[4], b[5], b[6], b[7] = byte(steps(l.Width)), 1, 3, l.Short&(2<<steps(l.Width)-1)
		if most = uint16(l.Longest); l.VHT {
			b[5] = 2
		}
		if l.STBC {
			b[8] |= 1 << 0
		}
		if l.LDPC {
			b[8] |= 1 << 1
		}
		for i, m := range l.Codings {
			le.PutUint16(b[12+6*i:], m)
			if l.Width == 160 {
				le.PutUint16(b[14+6*i:], m)
			}
		}
		if h := l.HE; h != nil {
			b[5], b[7], b[8] = 3, 0, b[8]&^1|h.PHY[2]>>3&1|h.PHY[1]>>5&1<<1
			if h.PHY[3]>>3&3 != 0 { // one carrier repeats another
				b[8] |= 1 << 3
			}
			for i, m := range h.Codings {
				le.PutUint16(b[12+6*i:], m[0])
				le.PutUint16(b[14+6*i:], m[1])
			}
		}
	}
	le.PutUint16(b[10:], known)
	le.PutUint16(b[24:], most)
	return b
}

// readRate reads the firmware's way to write a rate; the zero Rate: it is
// not one that there is.
func readRate(r uint32) (x wlan.Rate) {
	coding, streams, width := int(r&0xf), int(r>>4&1)+1, r>>11&7
	kind := r >> 8 & 7
	switch kind {
	case 0:
		return wlan.Rate{Speed: int(rates[min(coding, ratesCCK-1)]) * 5, Coding: coding, Streams: 1, Width: 20}
	case 1:
		return wlan.Rate{Speed: int(rates[ratesCCK+min(coding, 7)]) * 5, Coding: coding, Streams: 1, Width: 20}
	case 2:
		coding &= 7
	}
	if kind > 4 || width > 3 || coding > 11 || kind == 3 && coding > 9 {
		return
	}
	x = wlan.Rate{Kind: int(kind) - 1, Coding: coding, Streams: streams, Width: 20 << width, Pause: 8}
	twelfths := streams * [...]int{6, 12, 18, 24, 36, 48, 54, 60, 72, 80, 90, 100}[coding]
	if kind == 4 {
		x.Pause = [...]int{8, 8, 16, 32, 8, 8, 8, 8}[r>>20&7]
		x.Speed = [...]int{234, 468, 980, 1960}[width] * twelfths / 12 * 100 / (128 + x.Pause)
		if x.Twice = r>>18&1 != 0; x.Twice {
			x.Speed /= 2
		}
		return
	}
	if r>>20&1 != 0 {
		x.Pause = 4
	}
	x.Speed = [...]int{52, 108, 234, 468}[width] * twelfths / 12 * 100 / (32 + x.Pause)
	return
}

const noRate = ^uint32(0) // (of a kind that there is not)

func (c *Card) rateOf(v *atomic.Uint32) wlan.Rate { return readRate(v.Load()) }

// rate takes the firmware's choice.
func (c *Card) rate(d []byte) {
	if len(d) >= 12 && d[4]&1 != 0 {
		c.chosen.Store(binary.LittleEndian.Uint32(d[8:]))
	}
	if len(d) >= 20 && d[4]&2 != 0 { // how long a message of several parts may be, and for which classes
		n := binary.LittleEndian.Uint32(d[12:])
		if n < leastParts || d[16]>>txClass&1 == 0 {
			n = 0
		}
		c.together.Store(min(n, uint32(c.longest.Load())))
	}
}

// Joined tells the firmware that the network has let us in.
func (c *Card) Joined(n *wlan.Network, aid uint16) error {
	l := n.Link
	if l.Width != 0 {
		if _, err := c.send(groupLong, msgPhyContext, phyContext(actionModify, n, l)); err != nil {
			return err
		}
		if c.fw.commands[[2]uint8{groupData, msgChains}] == 2 {
			if _, err := c.send(groupData, msgChains, c.chains(2)); err != nil {
				return err
			}
		}
	}
	if err := c.want("access point", msgStation, stationCommand(true, n.BSSID, l), stationOK); err != nil {
		return err
	}
	c.longest.Store(uint32(l.Longest))
	if l.HE != nil {
		if _, err := c.send(groupData, msgNewest, newest(l.HE)); err != nil {
			return err
		}
	}
	buffering := []uint32{1, 4096, 4096}
	for range 10 {
		buffering = append(buffering, 1000000)
	}
	buffering = append(buffering, 2016, 320, 2016, 320, 10016, 2016, 2016, 320, 2016, 320) // us
	filter := append([]byte{1, 0, 0, 1}, n.BSSID[:]...)                                    // all groups
	for _, m := range []struct {
		group, code uint8
		data        []byte
	}{
		{groupLong, msgMACContext, c.macContext(actionModify, n, aid, true)},
		{groupLong, msgBuffering, words(buffering...)},
		{groupLong, msgGroupFilter, append(filter, 0, 0)},
		{groupData, msgRates, choose(n)},
	} {
		if _, err := c.send(m.group, m.code, m.data); err != nil {
			return err
		}
	}
	if l.Width == 0 {
		return nil
	}
	if err := c.openQueue(&c.tx2, 0); err != nil {
		return err
	}
	c.undo = append(c.undo, func() error { return c.closeQueue(&c.tx2) })
	return nil
}

// SetKey gives the card a key for data.
func (c *Card) SetKey(k wlan.Key) error {
	flags := uint32(2) // AES
	if k.Group {
		flags |= 0x40
	}
	if k.Protect {
		flags |= 0x20
	}
	b := append(words(actionAdd, 1<<0, uint32(k.ID), flags), k.Key[:]...)
	b = append(b, make([]byte, 16+16)...)
	b = binary.LittleEndian.AppendUint64(b, k.Seq)
	b = append(b, make([]byte, 8)...)
	_, err := c.send(groupData, msgKey, b)
	return err
}
