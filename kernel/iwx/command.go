package iwx

import (
	"encoding/binary"
	"errors"
	"fmt"
	"time"

	"cookie/kernel/wlan"
	"cookie/shim"
)

// The firmware's messages: a group and a code.
const (
	groupLong, groupSystem, groupPhy, groupNVM = 1, 2, 4, 12

	msgInitComplete             = 0x04
	msgScanConfig, msgScan      = 0x0c, 0x0d
	msgScanDone                 = 0x0f
	msgPower, msgAntennas       = 0x77, 0x98
	msgBluetooth, msgFrame      = 0x9b, 0xc1
	msgCountry, msgBeaconFilter = 0xc8, 0xd2
	msgSystemInit, msgSystemSoC = 0x03, 0x01
	msgPhyTemperature           = 0x04
	msgNVMDone, msgNVMInfo      = 0x00, 0x02
	failed                      = 0x40

	capCountry, capCountryV4   = 1, 89
	apiNVMInfo, apiReducedScan = 48, 56
	apiScanChannels            = 58
	regAddress                 = 0x380
	maxCommand                 = shim.PageSize - 8
	firstPart                  = 20 // the first piece of a command is this long
	channelValid               = 1 << 0
	channelWide                = 9 // the bit for 40 MHz, before those for more
	maxScanChannels            = 67
	scanSize                   = 8 + 36 + 4 + 8*maxScanChannels + 12 + 532 + 4 + 34*20 + 4*8 + 6*16
)

// channels are those of the lists that the firmware sends.
var channels = [...]uint8{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14,
	36, 40, 44, 48, 52, 56, 60, 64, 68, 72, 76, 80, 84, 88, 92, 96, 100, 104, 108, 112, 116, 120, 124, 128, 132, 136, 140, 144,
	149, 153, 157, 161, 165, 169, 173, 177, 181}

const channels2GHz = 14

func words(l ...uint32) (b []byte) {
	for _, w := range l {
		b = binary.LittleEndian.AppendUint32(b, w)
	}
	return
}

// reply is the firmware's answer to a command.
type reply struct {
	at   uint8
	data []byte
	err  error
}

// send gives the firmware a command and waits for its answer. One at a time.
func (c *Card) send(group, code uint8, data []byte) ([]byte, error) {
	if len(data) > maxCommand {
		return nil, errors.New("a command that is too long")
	}
	c.sending.Lock()
	defer c.sending.Unlock()
	if c.dead.Load() {
		return nil, errDead
	}
	at, le := uint8(c.cmdAt%cmdLen), binary.LittleEndian
	b := bytesAt(c.out, shim.PageSize)
	b[0], b[1], b[2], b[3] = code, group, at, 0
	le.PutUint32(b[4:], uint32(len(data)))
	n := 8 + copy(b[8:], data)
	d := bytesAt(c.cmd+uintptr(at)*tfdSize, tfdSize)
	clear(d)
	le.PutUint16(d, 1)
	le.PutUint16(d[2:], uint16(min(n, firstPart)))
	le.PutUint64(d[4:], uint64(c.outPA))
	if n > firstPart {
		le.PutUint16(d, 2)
		le.PutUint16(d[12:], uint16(n-firstPart))
		le.PutUint64(d[14:], uint64(c.outPA)+firstPart)
	}
	shim.Barrier()
	c.cmdAt++
	if err := c.prph(func() { c.wr(regWrite, c.cmdAt%cmdLen) }); err != nil {
		return nil, err
	}
	late := time.NewTimer(2 * time.Second)
	defer late.Stop()
	for {
		select {
		case r := <-c.replies:
			if r.err != nil {
				return nil, r.err
			}
			if r.at != at {
				continue
			}
			return r.data, nil
		case <-late.C:
			err := fmt.Errorf("the firmware does not answer command %#x:%#x", group, code)
			c.fail(err) // (it may still read the command)
			return nil, err
		}
	}
}

var errDead = errors.New("the card does not work any more")

// setup prepares the running firmware for work.
func (c *Card) setup() error {
	do := func(group, code uint8, l ...uint32) (err error) {
		_, err = c.send(group, code, words(l...))
		return
	}
	if err := errors.Join(do(groupSystem, msgSystemInit, 1<<1), do(groupNVM, msgNVMDone, 0)); err != nil {
		return err
	}
	select {
	case <-c.ready:
	case <-time.After(2 * time.Second):
		return errors.New("the firmware does not finish its start")
	}
	if err := c.identity(); err != nil {
		return err
	}
	for _, m := range []struct {
		group, code uint8
		data        []byte
	}{
		{groupLong, msgAntennas, words(c.tx)},
		{groupLong, msgBluetooth, words(3, 0)}, // the antennas are Wi-Fi's
		{groupSystem, msgSystemSoC, words(1, 0)},
		{groupPhy, msgPhyTemperature, make([]byte, 20)}, // it looks after its temperature itself
		{groupLong, msgPower, words(0)},                 // no power saving
	} {
		if _, err := c.send(m.group, m.code, m.data); err != nil {
			return err
		}
	}
	if err := c.country(); err != nil {
		return err
	}
	if !c.fw.hasAPI(apiReducedScan) {
		return errors.New("a firmware with an old way to look for networks")
	}
	if err := do(groupLong, msgScanConfig, 0, c.tx, c.rx); err != nil {
		return err
	}
	return do(groupLong, msgBeaconFilter, make([]uint32, 15)...)
}

// identity reads what is burnt into the card.
func (c *Card) identity() error {
	d, err := c.send(groupNVM, msgNVMInfo, words(0))
	if err != nil {
		return err
	}
	le := binary.LittleEndian
	if len(d) < 28 || !c.fw.hasAPI(apiNVMInfo) {
		return fmt.Errorf("the card describes itself in %d bytes", len(d))
	}
	sku := le.Uint32(d[8:])
	c.has5GHz, c.hasAX = sku>>1&1 != 0, sku>>4&1 != 0
	c.tx, c.rx = c.fw.phy>>16&0xf&le.Uint32(d[12:]), c.fw.phy>>20&0xf&le.Uint32(d[16:])
	c.regulated = le.Uint32(d[20:]) != 0 && c.fw.hasCap(capCountry)
	c.setChannels(d[28:])
	ok := false
	err = c.prph(func() {
		for _, r := range []uintptr{regAddress + 8, regAddress} { // the maker's of the computer, else the card's
			a, b := c.rd(r), c.rd(r+4)
			c.Address = [6]byte{byte(a >> 24), byte(a >> 16), byte(a >> 8), byte(a), byte(b >> 8), byte(b)}
			if ok = c.Address != [6]byte{} && c.Address[0]&1 == 0; ok {
				return
			}
		}
	})
	if err == nil && !ok {
		err = errors.New("the card has no address")
	}
	return err
}

func (c *Card) setChannels(d []byte) {
	c.allowed, c.widths = c.allowed[:0], map[uint8]int{}
	for i, n := range channels {
		if len(d) < 4*i+4 || i >= channels2GHz && !c.has5GHz {
			break
		}
		if f := binary.LittleEndian.Uint32(d[4*i:]); f&channelValid != 0 {
			c.allowed = append(c.allowed, n)
			c.widths[n] = 20
			for j := range 3 { // 40, 80 and 160 MHz
				if i >= channels2GHz && f>>(channelWide+j)&1 != 0 {
					c.widths[n] = 40 << j
				}
			}
		}
	}
}

// country asks which channels may be used where we are: the firmware listens
// to the networks around it.
func (c *Card) country() error {
	if !c.regulated {
		return nil
	}
	if !c.fw.hasCap(capCountryV4) {
		return errors.New("a firmware with an old list of countries")
	}
	d, err := c.send(groupLong, msgCountry, words('Z'<<8|'Z'|0x10<<16, 0, 0, 0, 0, 0, 0))
	if err != nil {
		return err
	}
	if le := binary.LittleEndian; len(d) < 20 || uint64(len(d)-20) < 4*uint64(le.Uint32(d[16:])) {
		return fmt.Errorf("the firmware's list of channels has %d bytes", len(d))
	}
	c.setChannels(d[20:])
	return nil
}

// Scan listens on all channels for the networks around, without sending.
func (c *Card) Scan() ([]wlan.Network, error) {
	c.scanning.Lock()
	defer c.scanning.Unlock()
	c.found.Lock()
	c.networks = map[[6]byte]wlan.Network{}
	c.found.Unlock()
	select {
	case <-c.scanned:
	default:
	}
	if _, err := c.send(groupLong, msgScan, c.scanCommand()); err != nil {
		return nil, err
	}
	select {
	case ok := <-c.scanned:
		if !ok {
			return nil, errors.New("the search was given up")
		}
	case <-time.After(20 * time.Second):
		err := errors.New("the firmware does not finish its search")
		c.fail(err)
		return nil, err
	}
	c.found.Lock()
	defer c.found.Unlock()
	l := make([]wlan.Network, 0, len(c.networks))
	for _, n := range c.networks {
		l = append(l, n)
	}
	c.networks = nil
	return l, nil
}

// scanCommand is the order to search. While we are in a network the card goes
// back to its channel after at most 120 ms, for as long.
func (c *Card) scanCommand() []byte {
	le, b := binary.LittleEndian, make([]byte, scanSize)
	const priority = 6
	le.PutUint32(b[4:], priority)
	g := b[8:]                                      // in general
	le.PutUint16(g, 1<<1|1<<2|1<<7|1<<11)           // all networks, tell of the end, adapt the time, only listen
	g[4], g[5], g[6], g[7], g[8] = 10, 10, 2, 8, 10 // ms where one asks; how many networks to expect
	le.PutUint16(g[10:], 300)
	if c.station != nil && c.station.Up() {
		le.PutUint16(g[10:], 100)
		for i := 12; i < 28; i += 4 {
			le.PutUint32(g[i:], 120)
		}
	}
	le.PutUint32(g[28:], priority)
	g[32], g[33] = 110, 110 // ms to listen on a channel
	h := g[36:]             // the channels
	h[0], h[2], h[3] = 1<<5, 10, 2
	for i, n := range c.allowed[:min(len(c.allowed), maxScanChannels)] {
		x := h[4+8*i:]
		x[4], x[6] = n, 1
		if c.fw.hasAPI(apiScanChannels) {
			if n <= channels2GHz {
				x[5] = 1
			}
		} else {
			x[5], x[6] = 1, 0
		}
		h[1]++
	}
	p := h[4+8*maxScanChannels:]
	p[2] = 1 // once
	q := p[12:]
	f := q[20:] // the question that would be sent: header, no name, rates
	f[0] = 0x40
	copy(f[4:], "\xff\xff\xff\xff\xff\xff")
	copy(f[10:], c.Address[:])
	copy(f[16:], "\xff\xff\xff\xff\xff\xff")
	at := 26
	part := func(i int, s string) {
		le.PutUint16(q[4*i:], uint16(at))
		le.PutUint16(q[4*i+2:], uint16(len(s)))
		at += copy(f[at:], s)
	}
	le.PutUint16(q[2:], 26)
	part(1, "\x01\x08\x82\x84\x8b\x96\x0c\x12\x18\x24\x32\x04\x30\x48\x60\x6c\x03\x01\x00")
	part(2, "\x01\x08\x8c\x12\x98\x24\xb0\x48\x60\x6c")
	part(4, "")
	return b
}

// frame takes a message from the air: 48 bytes about it, then itself.
func (c *Card) frame(d []byte, stripped bool) {
	const about = 48
	if len(d) < about {
		return
	}
	le := binary.LittleEndian
	n := int(le.Uint16(d))
	status := le.Uint32(d[12:])
	if status&3 != 3 || status&statusAgain != 0 || n > len(d)-about { // damaged, or heard before
		return
	}
	signal := -256
	for _, e := range d[32:34] {
		if e != 0 {
			signal = max(signal, -int(e))
		}
	}
	f := d[about : about+n]
	if d[3]&flagPad != 0 { // two bytes after the header and the cipher's number
		h := 24
		if len(f) > 0 && f[0]&0x8c == 0x88 {
			h += 2
		}
		if status&statusCipher == statusCCMP {
			h += 8
		}
		if len(f) < h+2 {
			return
		}
		copy(f[2:], f[:h])
		f = f[2:]
	}
	if c.station != nil {
		if len(f) != 0 && f[0]&0x8c == 0x88 {
			c.heard.Store(le.Uint32(d[28:]))
		}
		sorting := le.Uint32(d[16:]) // the first that may still come, this one, and whose bundles
		c.station.Receive(wlan.Heard{Frame: f, Signal: signal, Decrypted: status&(statusCipher|statusOpened) == statusCCMP|statusOpened, Stripped: stripped, Parts: d[3]&flagParts != 0,
			Bundled: sorting>>24&0x7f != 0x7f, Next: uint16(sorting & 0xfff)})
	}
	c.found.Lock()
	defer c.found.Unlock()
	if c.networks == nil {
		return
	}
	if w, ok := wlan.ParseBeacon(f, int(d[34]), signal); ok {
		if old, ok := c.networks[w.BSSID]; ok {
			w.Signal = max(w.Signal, old.Signal)
			if w.SSID == "" {
				w.SSID = old.SSID
			}
		} else if len(c.networks) >= 1024 { // (anyone can make them up)
			return
		}
		c.networks[w.BSSID] = w
	}
}

// answered passes on what came back for a command.
func (c *Card) answered(r reply) {
	select {
	case c.replies <- r:
	default: // nobody waits any more
	}
}
