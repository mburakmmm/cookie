package iwx

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"sync"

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

	actionAdd, actionModify, actionRemove = 1, 2, 3
	stationOK                             = 1

	txLen, txRoom = 256, 240
	txPayload     = 64 // where it begins in its page
	txMaxPayload  = 2304
	txTID         = 15 // that of messages without a class
	flagOwnRate   = 1 << 0
	flagPlain     = 1 << 1
	statusCCMP    = 2 << 8
	statusCipher  = 7 << 8
	statusOpened  = 1<<11 | 1<<6 // decrypted, and the proof was right
	headStripped  = 1 << 26
	flagPad       = 0x20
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
	id           uint32 // the firmware's number; 0: closed
	next, done   uint32
	rate         uint32 // for all but data
	lost         uint64
}

func (c *Card) queueMemory() bool {
	q := &c.tx1
	q.ringPA, q.ring = shim.DMARun(txLen * tfdSize / shim.PageSize)
	q.sizePA, q.size = shim.DMAAlloc()
	ok := q.ringPA != 0 && q.sizePA != 0
	for i := range q.buf {
		q.buf[i].pa, q.buf[i].va = shim.DMAAlloc()
		ok = ok && q.buf[i].pa != 0
	}
	return ok
}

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

// phy is the command about the channel that we stay on.
func phyContext(action uint32, channel uint8) []byte {
	band := uint32(0)
	if channel <= channels2GHz {
		band = 1
	}
	return words(0, action, uint32(channel), band, 0, 0, 0, 0)
}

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
	le.PutUint32(b[52:], 1<<2|1<<6) // messages to all, and beacons: they show that the network is there
	// How long to wait for the air: background, usual, video, voice.
	for i, w := range [][4]uint16{{15, 1023, 7, 0}, {15, 1023, 3, 0}, {7, 15, 2, 94 * 32}, {3, 7, 2, 47 * 32}} {
		a := b[60+8*(i+1):]
		le.PutUint16(a, w[0])
		le.PutUint16(a[2:], w[1])
		a[4], a[5] = byte(w[2]), 1<<(i+1)
		le.PutUint16(a[6:], w[3])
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

func stationCommand(modify bool, bssid [6]byte) []byte {
	b := make([]byte, 48)
	if modify {
		b[0] = 1
	} else {
		copy(b[8:], bssid[:])
	}
	binary.LittleEndian.PutUint32(b[24:], 3<<26|3<<28) // neither wide channels nor two streams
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
	channel := uint8(n.Channel)
	if err = long(msgPhyContext, phyContext(actionAdd, channel)); err != nil {
		return
	}
	later(func() error { return long(msgPhyContext, phyContext(actionRemove, channel)) })
	if c.fw.commands[[2]uint8{groupData, msgChains}] == 2 {
		if _, err = c.send(groupData, msgChains, words(0, c.rx<<1|1<<10|1<<12, 0, 0, 0, 0, 0, 0)); err != nil {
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
	if err = c.want("access point", msgStation, stationCommand(false, n.BSSID), stationOK); err != nil {
		return
	}
	later(func() error { return long(msgStationGone, words(0)) })
	if err = c.openQueue(lowest(n)); err != nil {
		return
	}
	later(c.closeQueue)
	// Stay on the channel for the time of getting in.
	_, err = c.send(groupMAC, msgProtect, words(0, actionAdd, 0, 900, 0, 0))
	return
}

// Untune leaves the channel.
func (c *Card) Untune() {
	c.scanning.Lock()
	defer c.scanning.Unlock()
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

func (c *Card) openQueue(rate uint32) error {
	q := &c.tx1
	if v := c.fw.commands[[2]uint8{groupData, msgQueue}]; v != 3 {
		return fmt.Errorf("a firmware with queues of version %d", v)
	}
	clear(bytesAt(q.ring, txLen*tfdSize))
	clear(bytesAt(q.size, shim.PageSize))
	d, err := c.send(groupData, msgQueue, words(0, 1<<0, txTID, 0, 8-3, uint32(q.sizePA), uint32(uint64(q.sizePA)>>32), uint32(q.ringPA), uint32(uint64(q.ringPA)>>32)))
	if err != nil {
		return err
	}
	le := binary.LittleEndian
	if len(d) < 8 || le.Uint16(d) == 0 || le.Uint16(d[4:]) >= txLen {
		return fmt.Errorf("the firmware refuses the queue (% x)", d)
	}
	q.mu.Lock()
	q.id, q.next, q.rate = uint32(le.Uint16(d)), uint32(le.Uint16(d[4:])), rate
	q.done = q.next
	q.mu.Unlock()
	return nil
}

func (c *Card) closeQueue() error {
	c.tx1.mu.Lock()
	c.tx1.id = 0
	c.tx1.mu.Unlock()
	if _, err := c.send(groupLong, msgFlush, words(0, 0xffff)); err != nil {
		return err
	}
	_, err := c.send(groupData, msgQueue, words(1, 1<<0, txTID, 0, 0, 0, 0, 0, 0))
	return err
}

// Transmit gives the card a message.
func (c *Card) Transmit(f []byte, encrypt bool) error {
	const header = 24
	if len(f) <= header || len(f) > header+txMaxPayload {
		return errors.New("a message of this length cannot be sent")
	}
	if c.dead.Load() {
		return errDead
	}
	q := &c.tx1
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
	le.PutUint16(b[6:], header/2<<8)
	le.PutUint32(b[8:], flags)
	le.PutUint32(b[20:], rate)
	copy(b[24:], f[:header])
	copy(b[txPayload:], f[header:])
	d := bytesAt(q.ring+uintptr(at)*tfdSize, tfdSize)
	clear(d)
	le.PutUint16(d, 3)
	for i, x := range [3][2]int{{0, firstPart}, {firstPart, 24 + header - firstPart}, {txPayload, len(f) - header}} {
		le.PutUint16(d[2+10*i:], uint16(x[1]))
		le.PutUint64(d[4+10*i:], uint64(p.pa)+uint64(x[0]))
	}
	le.PutUint16(bytesAt(q.size, 2*txLen)[2*at:], uint16((len(f)+3)/4)) // (one piece of the descriptor is enough)
	q.next = (q.next + 1) % txLen
	shim.Barrier()
	c.wr(regWrite, q.id<<16|q.next)
	return nil
}

// sent takes the card's word on what has gone out.
func (c *Card) sent(d []byte) {
	if len(d) < 48 || d[0] != 1 {
		return
	}
	le := binary.LittleEndian
	upTo := le.Uint32(d[44:]) & 0xffff
	q := &c.tx1
	q.mu.Lock()
	defer q.mu.Unlock()
	if s := d[40]; s != 1 && s != 2 {
		q.lost++
	}
	if upTo < txLen && (upTo-q.done)%txLen <= (q.next-q.done)%txLen {
		q.done = upTo
	}
}

// Joined tells the firmware that the network has let us in.
func (c *Card) Joined(n *wlan.Network, aid uint16) error {
	if err := c.want("access point", msgStation, stationCommand(true, n.BSSID), stationOK); err != nil {
		return err
	}
	buffering := []uint32{1, 4096, 4096}
	for range 10 {
		buffering = append(buffering, 1000000)
	}
	buffering = append(buffering, 2016, 320, 2016, 320, 10016, 2016, 2016, 320, 2016, 320) // us
	filter := append([]byte{1, 0, 0, 1}, n.BSSID[:]...)                                    // all groups
	known := uint16(0)
	for i, r := range rates {
		if (i >= ratesCCK || n.Channel <= channels2GHz) && (slices.Contains(n.Rates, r) || slices.Contains(n.Rates, r|0x80)) {
			known |= 1 << i
		}
	}
	if known == 0 {
		known = 1 << ratesCCK
	}
	choose := make([]byte, 28) // the firmware chooses the rate of data
	choose[6] = 1              // antenna A
	binary.LittleEndian.PutUint16(choose[10:], known)
	binary.LittleEndian.PutUint16(choose[24:], 2352)
	for _, m := range []struct {
		group, code uint8
		data        []byte
	}{
		{groupLong, msgMACContext, c.macContext(actionModify, n, aid, true)},
		{groupLong, msgBuffering, words(buffering...)},
		{groupLong, msgGroupFilter, append(filter, 0, 0)},
		{groupData, msgRates, choose},
	} {
		if _, err := c.send(m.group, m.code, m.data); err != nil {
			return err
		}
	}
	return nil
}

// SetKey gives the card a key for data.
func (c *Card) SetKey(k wlan.Key) error {
	flags := uint32(2) // AES
	if k.Group {
		flags |= 0x40
	}
	b := append(words(actionAdd, 1<<0, uint32(k.ID), flags), k.Key[:]...)
	b = append(b, make([]byte, 16+16)...)
	b = binary.LittleEndian.AppendUint64(b, k.Seq)
	b = append(b, make([]byte, 8)...)
	_, err := c.send(groupData, msgKey, b)
	return err
}
