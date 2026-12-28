package iwx

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math/bits"
	"slices"
	"sync"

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
	msgBundles, msgRate          = 0x16, 0xf7
	msgGaveUp, msgBundleSent     = 0xc2, 0xc5

	actionAdd, actionModify, actionRemove = 1, 2, 3
	stationOK                             = 1

	txLen, txRoom = 256, 240
	txMany        = 192 // from here on TCP waits
	txPayload     = 64  // where it begins in its page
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
		how = steps(l.Width)<<26 | uint32(l.Length)<<19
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

// Tune goes to the network's channel and makes ready to talk to it.
func (c *Card) Tune(n *wlan.Network) (err error) {
	if n.Channel <= 0 || n.Channel > 255 || !slices.Contains(c.allowed, uint8(n.Channel)) {
		return fmt.Errorf("channel %d may not be used here", n.Channel)
	}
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

// Untune leaves the channel.
func (c *Card) Untune() {
	c.scanning.Lock()
	defer c.scanning.Unlock()
	if len(c.undo) != 0 {
		lost := func(q *txQueue) uint64 { q.mu.Lock(); defer q.mu.Unlock(); return q.lost }
		c.logf("leaves the channel; at last it sent with %d Mbit/s and heard %d; %d messages were lost", speed(c.chosen.Load()), speed(c.heard.Load()), lost(&c.tx1)+lost(&c.tx2))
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
	q.lost, q.full = 0, false
	q.id, q.next, q.rate = uint32(le.Uint16(d)), uint32(le.Uint16(d[4:])), rate
	q.done = q.next
	q.mu.Unlock()
	return nil
}

func (c *Card) closeQueue(q *txQueue) error {
	q.mu.Lock()
	q.id = 0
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
	at := q.next % txLen
	if (q.next-q.done)%txLen >= txRoom {
		q.lost++
		return errors.New("too much waits to be sent")
	}
	le, p := binary.LittleEndian, q.buf[at]
	b := bytesAt(p.va, shim.PageSize)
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
	d := bytesAt(q.ring+uintptr(at)*tfdSize, tfdSize)
	clear(d)
	le.PutUint16(d, 3)
	for i, x := range [3][2]int{{0, firstPart}, {firstPart, 24 + (header+3)&^3 - firstPart}, {txPayload, len(f) - header}} {
		le.PutUint16(d[2+10*i:], uint16(x[1]))
		le.PutUint64(d[4+10*i:], uint64(p.pa)+uint64(x[0]))
	}
	le.PutUint16(bytesAt(q.size, 2*txLen)[2*at:], uint16((len(f)+3)/4)) // (one piece of the descriptor is enough)
	q.next = (q.next + 1) % txLen
	shim.Barrier()
	c.wr(regWrite, q.id<<16|q.next)
	if q == &c.tx2 && (q.next-q.done)%txLen >= txMany {
		q.full = true
		return errBusy // (this one goes)
	}
	return nil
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
	if q.advance(upTo, lost) {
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
		if most = 3839; l.VHT {
			b[5], most = 2, 3895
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
	}
	le.PutUint16(b[10:], known)
	le.PutUint16(b[24:], most)
	return b
}

// speed is what the firmware's word on a rate means, in Mbit/s.
func speed(r uint32) int {
	coding, streams, width := r&0xf, int(r>>4&1)+1, r>>11&7
	switch r >> 8 & 7 {
	case 0:
		return int(rates[min(coding, ratesCCK-1)]) / 2
	case 1:
		return int(rates[ratesCCK+min(coding, 7)]) / 2
	case 2:
		coding &= 7
	case 3:
	default:
		return 0
	}
	if width > 3 || coding > 9 {
		return 0
	}
	perSymbol := [...]int{52, 108, 234, 468}[width] * streams * [...]int{6, 12, 18, 24, 36, 48, 54, 60, 72, 80}[coding] / 12
	if r>>20&1 != 0 {
		return perSymbol * 10 / 36
	}
	return perSymbol / 4
}

// rate takes the firmware's choice.
func (c *Card) rate(d []byte) {
	if len(d) >= 12 && d[4]&1 != 0 {
		c.chosen.Store(binary.LittleEndian.Uint32(d[8:]))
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
