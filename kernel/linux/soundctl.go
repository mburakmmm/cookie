package linux

import (
	"fmt"
	"strings"
	"time"
)

// The ioctls of /dev/snd, by number; the layouts are those of 64-bit
// programs. Every structure has the size that its number says.

func (p *pcmFile) ioctl(k *Kernel, t *Thread, f *openFile, cmd uint32, arg uint64) int64 {
	if cmd>>8&0xff != 'A' {
		return -ENOTTY
	}
	size := cmd >> 16 & 0x3fff
	b := make([]byte, size)
	in := func() bool { return k.copyInLocked(t.p, arg, b) == nil }
	out := func() int64 {
		if k.copyOutLocked(t.p, arg, b) != nil {
			return -EFAULT
		}
		return 0
	}
	switch cmd {
	case 0x80044100: // PVERSION
		put32(b, 2<<16|0<<8|18)
		return out()
	case 0x81204101: // INFO
		p.d.info(b, p.n)
		return out()
	case 0x40044102, 0x40044103, 0x40044104: // TSTAMP, TTSTAMP, USER_PVERSION
		if !in() {
			return -EFAULT
		}
		if cmd == 0x40044103 {
			if le32(b) > 2 {
				return -EINVAL
			}
			p.clock = le32(b)
		}
		return 0
	case 0xc2604110, 0xc2604111: // HW_REFINE, HW_PARAMS
		if !in() {
			return -EFAULT
		}
		h := parseHW(b)
		r := int64(0)
		if cmd == 0xc2604110 {
			if !h.refine() {
				r = -EINVAL
			}
		} else {
			r = p.hwParams(&h)
		}
		if h.put(b); r == 0 {
			clear(b[544:560])
		}
		if out() != 0 {
			return -EFAULT
		}
		return r
	case 0x4112: // HW_FREE
		switch p.state {
		case pcmSetup, pcmPrepared:
		default:
			return -EBADFD
		}
		if e := p.free(); e != 0 {
			return e
		}
		p.state = pcmOpen
		return 0
	case 0xc0884113: // SW_PARAMS
		if !in() {
			return -EFAULT
		}
		if p.state == pcmOpen {
			return -EBADFD
		}
		if le32(b) > 1 || le32(b[4:]) == 0 || le64(b[16:]) == 0 || le32(b[76:]) > 2 {
			return -EINVAL
		}
		p.tstamp, p.availMin, p.start, p.stop = le32(b), le64(b[16:]), le64(b[32:]), le64(b[40:])
		if le32(b[72:]) >= 2<<16|12 { // (the clock came with 2.0.12)
			p.clock = le32(b[76:])
		}
		put64(b[64:], p.boundary)
		if p.state == pcmRunning {
			p.advance(0)
		}
		return out()
	case 0x80984120, 0xc0984124: // STATUS, STATUS_EXT
		p.status(b)
		return out()
	case 0x80084121: // DELAY
		if e := p.sync(); e != 0 {
			return e
		}
		put64(b, uint64(p.delay()))
		return out()
	case 0x4122: // HWSYNC
		return p.sync()
	case 0xc0884123: // SYNC_PTR
		if !in() {
			return -EFAULT
		}
		fl := le32(b) // (asked in every state: the C library does it first of all)
		if fl&1 != 0 {
			if e := p.sync(); e != 0 {
				return e
			}
		}
		if fl&2 == 0 {
			if a := le64(b[72:]); a == p.appl || a < p.boundary {
				p.appl = a
			} else {
				return -EINVAL
			}
		} else {
			put64(b[72:], p.appl)
		}
		if fl&4 == 0 {
			p.availMin = max(le64(b[80:]), 1)
		} else {
			put64(b[80:], p.availMin)
		}
		put32(b[8:], uint32(p.state))
		put32(b[12:], 0)
		put64(b[16:], p.hw)
		putTime(b[24:], p.at)
		clear(b[40:64])
		return out()
	case 0x80184132: // CHANNEL_INFO
		if !in() {
			return -EFAULT
		}
		if p.state == pcmOpen {
			return -EBADFD
		}
		c := le32(b)
		if c > 1 {
			return -EINVAL
		}
		put64(b[8:], 0)
		put32(b[16:], c*16)
		put32(b[20:], soundFrame*8)
		return out()
	case 0x4140: // PREPARE
		switch p.state {
		case pcmOpen:
			return -EBADFD
		case pcmRunning, pcmDraining:
			return -EBUSY
		}
		p.appl, p.hw, p.availMax = 0, 0, 0
		p.state = pcmPrepared
		k.fileChangedLocked(f)
		return 0
	case 0x4141: // RESET
		if p.state != pcmPrepared && p.state != pcmRunning && p.state != pcmPaused {
			return -EBADFD
		}
		p.appl = p.hw
		return 0
	case 0x4142: // START
		if p.state != pcmPrepared {
			return -EBADFD
		}
		if p.d.stream == 0 && p.queued() == 0 {
			return -EPIPE
		}
		p.run()
		return 0
	case 0x4143: // DROP
		if p.state == pcmOpen {
			return -EBADFD
		}
		if p.state != pcmSetup {
			p.end(pcmSetup)
		}
		return 0
	case 0x4144: // DRAIN
		return p.drain(k, t, f)
	case 0x40044145: // PAUSE (the value is the argument)
		if p.state == pcmOpen {
			return -ENOSYS
		}
		switch on := arg != 0; {
		case on && p.state == pcmRunning:
			p.end(pcmPaused)
		case !on && p.state == pcmPaused:
			p.run()
		default:
			return -EBADFD
		}
		return 0
	case 0x40084146, 0x40084149: // REWIND, FORWARD
		if !in() {
			return -EFAULT
		}
		if e := p.usable(); e != 0 {
			return e
		}
		n := le64(b)
		if cmd == 0x40084146 {
			back := p.queued()
			if p.d.stream == 1 {
				back = p.size - min(p.size, p.avail())
			}
			n = min(n, back)
			p.appl = p.wrap(p.appl + p.boundary - n)
		} else {
			n = min(n, p.avail(), p.size)
			p.appl = p.wrap(p.appl + n)
		}
		put64(b, n)
		if e := out(); e != 0 {
			return e
		}
		return int64(n)
	case 0x4147: // RESUME: nothing suspends it
		return -EBADFD
	case 0x4148: // XRUN
		switch p.state {
		case pcmRunning:
			p.end(pcmXrun)
		case pcmXrun:
		default:
			return -EBADFD
		}
		return 0
	case 0x40184150, 0x80184151: // WRITEI_FRAMES, READI_FRAMES
		if p.state == pcmOpen {
			return -EBADFD
		}
		put64(b, 0)
		if k.copyOutLocked(t.p, arg, b[:8]) != nil || !in() {
			return -EFAULT
		}
		r := p.move(k, t, f, le64(b[8:]), le64(b[16:]))
		if r == -ERESTARTSYS {
			return r
		}
		put64(b, uint64(r))
		if k.copyOutLocked(t.p, arg, b[:8]) != nil {
			return -EFAULT
		}
		return min(r, 0)
	case 0x40184152, 0x80184153: // the same with a buffer for each channel: not our form
		return -EINVAL
	}
	return -ENOTTY
}

func putTime(b []byte, d time.Duration) {
	put64(b, uint64(d/time.Second))
	put64(b[8:], uint64(d%time.Second))
}

func putString(b []byte, s string) { copy(b[:len(b)-1], s) }

// info is struct snd_pcm_info.
func (d *soundDir) info(b []byte, sub int) {
	used := 0
	for _, p := range d.subs {
		if p != nil {
			used++
		}
	}
	clear(b)
	put32(b, uint32(d.dev))
	put32(b[4:], uint32(sub))
	put32(b[8:], uint32(d.stream))
	name := d.c.d.PCM
	if d.dev == 1 {
		name = "What is played"
	}
	putString(b[16:80], name)
	putString(b[80:160], name)
	putString(b[160:192], fmt.Sprintf("subdevice #%d", sub))
	put32(b[200:], uint32(len(d.subs)))
	put32(b[204:], uint32(len(d.subs)-used))
}

func (p *pcmFile) hwParams(h *hwParams) int64 {
	switch p.state {
	case pcmOpen, pcmSetup, pcmPrepared:
	default:
		return -EBADFD
	}
	if p.buf != nil && p.buf.refs > 1 {
		return -EBADFD
	}
	if !h.choose() {
		return -EINVAL
	}
	p.free()
	p.state = pcmOpen
	size := uint64(h.at(hwBufferSize).min)
	n := (size*soundFrame + pageSize - 1) &^ (pageSize - 1)
	if p.d.c.bytes+int(n) > maxBufferAll {
		return -ENOMEM
	}
	o := newShm(n)
	o.refs = 1
	for pg := int64(0); pg < int64(n/pageSize); pg++ {
		if pa, _ := o.frame(pg); pa == 0 {
			o.release()
			return -ENOMEM
		}
	}
	p.d.c.bytes += int(n)
	p.buf, p.size, p.period = o, size, uint64(h.at(hwPeriodSize).min)
	p.boundary = size
	for p.boundary*2 <= 1<<63-1-size {
		p.boundary *= 2
	}
	p.appl, p.hw, p.availMax = 0, 0, 0
	p.availMin, p.start, p.stop, p.tstamp = p.period, 1, size, 0
	p.state, p.rw = pcmSetup, h.masks[hwAccess][0] == 1<<accessRW
	return 0
}

// sync is what a look at the card tells; the mixer keeps it up to date.
func (p *pcmFile) sync() int64 {
	switch p.state {
	case pcmPrepared, pcmRunning, pcmPaused:
		return 0
	case pcmDraining:
		if p.d.stream == 0 {
			return 0
		}
		return -EBADFD
	case pcmXrun:
		return -EPIPE
	}
	return -EBADFD
}

// delay: frames until what is written now is heard, or since what is read
// next was recorded.
func (p *pcmFile) delay() int64 {
	if p.d.stream == 1 {
		return int64(p.avail())
	}
	d := int64(p.size) - int64(p.avail())
	if p.state == pcmRunning || p.state == pcmDraining {
		d += p.d.ahead
	}
	return d
}

func (p *pcmFile) status(b []byte) {
	clear(b)
	put32(b, uint32(p.state))
	if p.state == pcmOpen {
		return
	}
	putTime(b[8:], p.trigger)
	at := p.now()
	if p.state == pcmRunning && p.tstamp != 0 {
		at = p.at
	}
	putTime(b[24:], at)
	put64(b[40:], p.appl)
	put64(b[48:], p.hw)
	if p.d.stream == 1 || p.state == pcmRunning || p.state == pcmDraining {
		put64(b[56:], uint64(p.delay()))
	}
	put64(b[64:], p.avail())
	p.availMax = max(p.availMax, p.avail())
	put64(b[72:], p.availMax)
	p.availMax = 0
}

// drain waits until all is played.
func (p *pcmFile) drain(k *Kernel, t *Thread, f *openFile) int64 {
	switch p.state {
	case pcmOpen:
		return -EBADFD
	case pcmPaused:
		p.run()
	}
	if p.d.stream == 1 {
		if p.state == pcmRunning {
			if p.end(pcmDraining); p.avail() == 0 {
				p.end(pcmSetup)
			}
		} else if p.state == pcmPrepared || p.state == pcmXrun {
			p.end(pcmSetup)
		}
		return 0
	}
	switch p.state {
	case pcmPrepared:
		if p.queued() == 0 {
			p.end(pcmSetup)
			return 0
		}
		p.end(pcmDraining)
		p.d.kick()
	case pcmRunning:
		p.end(pcmDraining)
	case pcmXrun:
		p.end(pcmSetup)
		return 0
	}
	if f.flags&oNonblock != 0 {
		if p.state == pcmDraining {
			return -EAGAIN
		}
		return 0
	}
	for late := time.Now().Add(time.Duration(p.size)*time.Second/soundRate + soundStuck); p.state == pcmDraining; {
		woken, over := k.blockLocked(t, k.fdChange, max(0, time.Until(late)))
		if !woken && !over {
			return k.restartOrEINTR(t, true)
		}
		if over {
			p.end(pcmSetup)
			return -EIO
		}
	}
	// What is mixed is not heard yet.
	if n := p.d.ahead; n > 0 && p.state == pcmSetup {
		k.blockLocked(t, nil, time.Duration(n)*time.Second/soundRate)
	}
	return 0
}

// ---------------------------------------------------------------------------
// controlC0
// ---------------------------------------------------------------------------

type soundCtl struct {
	c      *soundCard
	f      *openFile
	listen bool
	events []uint32 // numids whose value changed
}

func (c *soundCard) changed(name string) {
	for _, e := range c.d.Controls {
		if e.Name != name {
			continue
		}
		for x := range c.ctls {
			if !x.listen {
				continue
			}
			there := false
			for _, n := range x.events {
				there = there || n == e.numid
			}
			if !there {
				x.events = append(x.events, e.numid)
			}
			c.k.fileChangedLocked(x.f)
		}
	}
}

func (x *soundCtl) closeFile(k *Kernel) { delete(x.c.ctls, x) }
func (x *soundCtl) seekable() bool      { return false }
func (x *soundCtl) ready() uint32 {
	if x.listen && len(x.events) > 0 {
		return epollIn | 0x40
	}
	return 0
}
func (x *soundCtl) write(k *Kernel, t *Thread, f *openFile, buf, n uint64) int64 { return -EINVAL }

func (x *soundCtl) read(k *Kernel, t *Thread, f *openFile, buf, n uint64) int64 {
	const size = 72
	if !x.listen {
		return -EBADFD
	}
	if n < size {
		return -EINVAL
	}
	for len(x.events) == 0 {
		if f.flags&oNonblock != 0 {
			return -EAGAIN
		}
		if woken, _ := k.blockLocked(t, k.fdChange, -1); !woken {
			return k.restartOrEINTR(t, true)
		}
	}
	m := min(int(min(n, 1<<16)/size), len(x.events))
	b := make([]byte, m*size)
	for i, n := range x.events[:m] {
		put32(b[i*size+4:], 1) // the value
		x.c.d.Controls[n-1].id(b[i*size+8:])
	}
	if k.copyOutLocked(t.p, buf, b) != nil {
		return -EFAULT
	}
	x.events = x.events[m:]
	return int64(len(b))
}

// id is struct snd_ctl_elem_id.
func (e *SoundControl) id(b []byte) {
	clear(b[:64])
	put32(b, e.numid)
	if !e.Card {
		put32(b[4:], 2)
	}
	putString(b[16:60], e.Name)
}

// find: by number, else by name.
func (c *soundCard) find(b []byte) *SoundControl {
	if n := le32(b); n != 0 {
		if n <= uint32(len(c.d.Controls)) {
			return c.d.Controls[n-1]
		}
		return nil
	}
	name, _, _ := strings.Cut(string(b[16:60]), "\x00")
	for _, e := range c.d.Controls {
		iface := uint32(2)
		if e.Card {
			iface = 0
		}
		if e.Name == name && le32(b[4:]) == iface && le32(b[8:]) == 0 && le32(b[12:]) == 0 && le32(b[60:]) == 0 {
			return e
		}
	}
	return nil
}

func (x *soundCtl) ioctl(k *Kernel, t *Thread, f *openFile, cmd uint32, arg uint64) int64 {
	if cmd>>8&0xff != 'U' {
		return -ENOTTY
	}
	c := x.c
	b := make([]byte, cmd>>16&0x3fff)
	in := func() bool { return k.copyInLocked(t.p, arg, b) == nil }
	out := func() int64 {
		if k.copyOutLocked(t.p, arg, b) != nil {
			return -EFAULT
		}
		return 0
	}
	switch cmd {
	case 0x80045500: // PVERSION
		put32(b, 2<<16|0<<8|9)
		return out()
	case 0x81785501: // CARD_INFO
		putString(b[8:24], c.d.ID)
		putString(b[24:40], c.d.Driver)
		putString(b[40:72], c.d.Name)
		putString(b[72:152], c.d.Long)
		putString(b[168:248], c.d.Mixer)
		putString(b[248:376], c.d.Components)
		return out()
	case 0xc0505510: // ELEM_LIST
		if !in() {
			return -EFAULT
		}
		from, space, to := le32(b), le32(b[4:]), le64(b[16:])
		used := uint32(0)
		for i := from; i < uint32(len(c.d.Controls)) && used < space; i++ {
			var id [64]byte
			c.d.Controls[i].id(id[:])
			if k.copyOutLocked(t.p, to+uint64(used)*64, id[:]) != nil {
				return -EFAULT
			}
			used++
		}
		put32(b[8:], used)
		put32(b[12:], uint32(len(c.d.Controls)))
		return out()
	case 0xc1105511, 0xc4c85512, 0xc4c85513: // ELEM_INFO, ELEM_READ, ELEM_WRITE
		if !in() {
			return -EFAULT
		}
		e := c.find(b)
		if e == nil {
			return -ENOENT
		}
		r := int64(0)
		switch cmd {
		case 0xc1105511:
			clear(b[64:])
			e.id(b)
			put32(b[64:], map[bool]uint32{true: 1, false: 2}[e.Bool])
			access := uint32(1) // readable
			if e.Set != nil {
				access |= 2
			}
			if e.TLV != nil {
				access |= 1 << 4
			}
			put32(b[68:], access)
			put32(b[72:], uint32(e.Count))
			put64(b[88:], uint64(e.Max)) // after min
		case 0xc4c85512:
			e.id(b)
			clear(b[72 : 72+1024])
			for i, v := range e.Get() {
				put64(b[72+8*i:], uint64(v))
			}
		case 0xc4c85513:
			if e.Set == nil {
				return -EPERM
			}
			v, was := make([]int, e.Count), e.Get()
			changed := false
			for i := range v {
				n := int64(le64(b[72+8*i:]))
				if e.Bool && n != 0 {
					n = 1
				}
				if n < 0 || n > int64(e.Max) {
					return -EINVAL
				}
				v[i] = int(n)
				changed = changed || v[i] != was[i]
			}
			e.id(b)
			if changed {
				e.Set(v)
				c.changed(e.Name)
				r = 1
			}
		}
		if e := out(); e != 0 {
			return e
		}
		return r
	case 0xc0045516: // SUBSCRIBE_EVENTS
		if !in() {
			return -EFAULT
		}
		switch int32(le32(b)) {
		case -1:
			put32(b, map[bool]uint32{true: 1}[x.listen])
			return out()
		case 0:
			x.listen, x.events = false, nil
		default:
			x.listen = true
		}
		return 0
	case 0xc008551a: // TLV_READ
		if !in() {
			return -EFAULT
		}
		n, room := le32(b), le32(b[4:])
		if n == 0 || n > uint32(len(c.d.Controls)) {
			return -ENOENT
		}
		e := c.d.Controls[n-1]
		if e.TLV == nil {
			return -ENXIO
		}
		if int(room) < 4*len(e.TLV) {
			return -ENOMEM
		}
		v := make([]byte, 4*len(e.TLV))
		for i, w := range e.TLV {
			put32(v[4*i:], w)
		}
		if k.copyOutLocked(t.p, arg+8, v) != nil {
			return -EFAULT
		}
		return 0
	case 0x80045530, 0x80045520, 0x80045540: // the next PCM, HWDEP and RAWMIDI device
		if !in() {
			return -EFAULT
		}
		v := ^uint32(0)
		if at := int32(le32(b)); cmd == 0x80045530 && at < 0 && (c.dir[0] != nil || c.dir[1] != nil) {
			v = 0
		} else if cmd == 0x80045530 && at < 1 && c.dir[2] != nil {
			v = 1
		}
		put32(b, v)
		return out()
	case 0xc1205531: // PCM_INFO
		if !in() {
			return -EFAULT
		}
		dev, sub, stream := le32(b), le32(b[4:]), le32(b[8:])
		if dev > 1 || dev == 1 && c.dir[2] == nil {
			return -ENXIO
		}
		if stream > 1 {
			return -EINVAL
		}
		d := c.dir[stream]
		if dev == 1 {
			d = []*soundDir{nil, c.dir[2]}[stream]
		}
		if d == nil {
			return -ENOENT
		}
		if sub >= uint32(len(d.subs)) {
			return -ENXIO
		}
		d.info(b, int(sub))
		return out()
	case 0x40045532: // PCM_PREFER_SUBDEVICE: they are all alike
		if !in() {
			return -EFAULT
		}
		return 0
	case 0x800455d1: // POWER_STATE: on
		put32(b, 0)
		return out()
	}
	return -ENOTTY
}

// procSound is /proc/asound.
func (k *Kernel) procSound() *inode {
	text := func(f func(c *soundCard) string) *inode {
		return k.dynFile(func(*Kernel, *Process) string { return f(k.sound) }, 0444)
	}
	return k.staticDir(map[string]*inode{
		"version": text(func(*soundCard) string {
			return "Advanced Linux Sound Architecture Driver Version k6.12.0-cookie.\n"
		}),
		"cards": text(func(c *soundCard) string {
			if c == nil {
				return "--- no soundcards ---\n"
			}
			return fmt.Sprintf(" 0 [%-15s]: %s - %s\n                      %s\n", c.d.ID, c.d.Driver, c.d.Name, c.d.Long)
		}),
		"devices": text(func(c *soundCard) string {
			if c == nil {
				return ""
			}
			s := "  0: [ 0]   : control\n"
			for i, w := range []string{"playback", "capture"} {
				if c.dir[i] != nil {
					s += fmt.Sprintf("%3d: [ 0- 0]: digital audio %s\n", 16+8*i, w)
				}
			}
			if c.dir[2] != nil {
				s += " 25: [ 0- 1]: digital audio capture\n"
			}
			return s
		}),
		"pcm": text(func(c *soundCard) string {
			if c == nil {
				return ""
			}
			s := fmt.Sprintf("00-00: %s : %s", c.d.PCM, c.d.PCM)
			for i, w := range []string{"playback", "capture"} {
				if c.dir[i] != nil {
					s += fmt.Sprintf(" : %s %d", w, len(c.dir[i].subs))
				}
			}
			s += "\n"
			if d := c.dir[2]; d != nil {
				s += fmt.Sprintf("00-01: What is played : What is played : capture %d\n", len(d.subs))
			}
			return s
		}),
	})
}
