package linux

import (
	"fmt"
	"slices"
	"time"
)

// Sound: one card with ALSA's interface, /dev/snd. Its playback device can
// be open many times (subdevices, as cards that mix by themselves have); the
// kernel adds what the programs play and gives it to the card, and gives
// every program that records the same. All of it is in one form, two
// channels of signed 16 bits at 48000 Hz: alsa-lib's "plug" converts others.
//
// A second device, which only records, has what the programs play. While
// somebody listens there, the card itself stays silent: that is how the sound
// goes to headphones over Bluetooth, whichever program plays.
//
// The card needs no interrupts. While somebody plays, a goroutine looks
// every few milliseconds where the card is, and keeps the ring ahead of it.

// SoundRing is one direction of a card: a ring of frames in memory that the
// card goes round.
type SoundRing interface {
	Pages() [][]byte  // the ring
	Start() error     // from its beginning
	Stop()            //
	Pos() (frame int) // where the card is
}

// SoundControl is an element of the mixer.
type SoundControl struct {
	Name  string
	Card  bool // not of the mixer, but of the card: a jack
	Bool  bool
	Count int // of values
	Max   int // the least is 0
	TLV   []uint32
	Get   func() []int
	Set   func([]int) // nil: only to be read. Must not wait
	numid uint32
}

type SoundCard struct {
	ID, Driver, Name, Long, Mixer, Components string
	PCM                                       string
	Path                                      []string // of the device it is on, below /sys/devices
	Play, Capture                             SoundRing
	Controls                                  []*SoundControl
}

const (
	soundMajor   = 116
	soundTick    = 4 * time.Millisecond
	soundAhead   = 20 * soundRate / 1000 // frames between the card and the mixer, at first
	soundMost    = 5 * soundAhead        // when the mixer has come late: at most
	soundFetch   = soundRate * 5 / 1000  // the card may have read this much beyond where it says it is
	soundStuck   = 10 * time.Second      // a card that does not move
	soundLinger  = 2 * time.Second       // the card goes on without a program
	playSubs     = 16
	captureSubs  = 8
	maxBufferAll = 32 << 20 // of all programs together

	pcmOpen, pcmSetup, pcmPrepared, pcmRunning, pcmXrun = 0, 1, 2, 3, 4
	pcmDraining, pcmPaused, pcmGone                     = 5, 6, 8
)

type soundCard struct {
	k     *Kernel
	d     SoundCard
	dir   [3]*soundDir // play, capture, what is played
	ctls  map[*soundCtl]bool
	bytes int // of the programs' buffers
}

type soundDir struct {
	c       *soundCard
	hw      SoundRing
	stream  int // 0 play, 1 capture
	dev     int // the number of the device
	subs    []*pcmFile
	wake    chan struct{}
	ahead   int64 // frames mixed that the card has not played yet
	started bool
}

// pcmFile is an open subdevice.
type pcmFile struct {
	d        *soundDir
	f        *openFile
	n        int // of the subdevice
	state    int
	buf      *shmObj
	size     uint64 // of the buffer, frames
	period   uint64
	appl, hw uint64 // positions, below boundary
	boundary uint64
	availMin uint64
	start    uint64
	stop     uint64
	tstamp   uint32 // mode
	clock    uint32
	trigger  time.Duration
	at       time.Duration // of the last look
	availMax uint64
	rw       bool // the buffer is not for mapping
}

// AttachSound makes a card known; there is one.
func (k *Kernel) AttachSound(d SoundCard) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.sound != nil {
		return
	}
	if m := k.soundMic; m != nil && d.Capture == nil {
		d.Capture, d.Controls = m.Capture, append(d.Controls, m.Controls...)
	}
	c := &soundCard{k: k, d: d, ctls: map[*soundCtl]bool{}}
	for i, e := range c.d.Controls {
		e.numid = uint32(i + 1)
	}
	for i, hw := range []SoundRing{d.Play, d.Capture} {
		if hw == nil {
			continue
		}
		c.start(i, hw)
	}
	if c.dir[0] != nil {
		c.dir[2] = &soundDir{c: c, stream: 1, dev: 1, subs: make([]*pcmFile, captureSubs)}
	}
	k.sound = c
	if k.devTm != nil {
		k.soundNodes(k.devTm.root)
	}
	card := c.path()
	k.sysAdd(&SysDevice{Path: card, Class: "sound", Attrs: map[string]string{"id": d.ID, "number": "0"}, Env: []string{"SOUND_INITIALIZED=1"}})
	for _, n := range c.nodes() {
		c.show(n)
	}
	fmt.Fprintf(k.log, "[linux] sound: %s\n", d.Long)
}

func (c *soundCard) start(i int, hw SoundRing) {
	c.dir[i] = &soundDir{c: c, hw: hw, stream: i, subs: make([]*pcmFile, []int{playSubs, captureSubs}[i]), wake: make(chan struct{}, 1)}
	go c.dir[i].run()
}

func (c *soundCard) path() []string { return append(slices.Clip(c.d.Path), "sound", "card0") }

func (c *soundCard) show(n soundNode) {
	c.k.sysAdd(&SysDevice{Path: append(c.path(), n.name), Class: "sound", Attrs: map[string]string{"dev": fmt.Sprintf("%d:%d", soundMajor, n.minor)},
		Env: []string{fmt.Sprintf("MAJOR=%d", soundMajor), fmt.Sprintf("MINOR=%d", n.minor), "DEVNAME=snd/" + n.name}})
}

// AddMicrophone gives the card, now or when it comes, a microphone that is
// not on it. false: it has one.
func (k *Kernel) AddMicrophone(hw SoundRing, controls []*SoundControl) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	c := k.sound
	if k.soundMic != nil || c != nil && c.dir[1] != nil {
		return false
	}
	k.soundMic = &SoundCard{Capture: hw, Controls: controls}
	if c == nil {
		return true
	}
	for _, e := range controls {
		c.d.Controls = append(c.d.Controls, e)
		e.numid = uint32(len(c.d.Controls))
	}
	c.d.Capture = hw
	c.start(1, hw)
	n := soundNode{"pcmC0D0c", 24}
	if k.devTm != nil {
		k.soundNode(k.devTm.root, n)
	}
	c.show(n)
	k.anyChangedLocked()
	return true
}

// SoundChanged tells the programs that a control has another value.
func (k *Kernel) SoundChanged(name string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.sound != nil {
		k.sound.changed(name)
	}
}

type soundNode struct {
	name  string
	minor uint32
}

func (c *soundCard) nodes() []soundNode {
	l := []soundNode{{"controlC0", 0}}
	for i, n := range []soundNode{{"pcmC0D0p", 16}, {"pcmC0D0c", 24}, {"pcmC0D1c", 25}} {
		if c.dir[i] != nil {
			l = append(l, n)
		}
	}
	return l
}

func (k *Kernel) soundNodes(root *inode) {
	for _, n := range k.sound.nodes() {
		k.soundNode(root, n)
	}
}

func (k *Kernel) soundNode(root *inode, n soundNode) {
	i := k.fs.newInode(sIFCHR|0600, 0, 0)
	i.rdev = soundMajor<<8 | n.minor
	k.fs.link(k.devDir(root, "snd"), n.name, i)
}

func (c *soundCard) open(f *openFile, minor uint32) (chardev, int64) {
	switch {
	case minor == 0:
		x := &soundCtl{c: c, f: f}
		c.ctls[x] = true
		return x, 0
	case minor == 16 && c.dir[0] != nil, minor == 24 && c.dir[1] != nil, minor == 25 && c.dir[2] != nil:
		d := c.dir[(minor-16)/8+minor&1]
		n := slices.Index(d.subs, nil)
		if n < 0 {
			return nil, -EAGAIN
		}
		p := &pcmFile{d: d, f: f, n: n}
		d.subs[n] = p
		return p, 0
	}
	return nil, -ENXIO
}

// ---------------------------------------------------------------------------
// The mixer
// ---------------------------------------------------------------------------

func (d *soundDir) busy() bool {
	return slices.ContainsFunc(d.subs, func(p *pcmFile) bool { return p != nil && (p.state == pcmRunning || p.state == pcmDraining) })
}

// kick has the card run.
func (d *soundDir) kick() {
	select {
	case d.wake <- struct{}{}:
	default:
	}
}

func (d *soundDir) run() {
	pages := d.hw.Pages()
	size := int64(len(pages) * pageSize / soundFrame)
	// copyRing moves b to or from frame at of the ring.
	copyRing := func(at int64, b []byte, out bool) {
		for o := at % size * soundFrame; len(b) > 0; o %= size * soundFrame {
			pg := pages[o/pageSize][o%pageSize:]
			n := min(len(pg), len(b))
			if out {
				copy(pg[:n], b)
			} else {
				copy(b, pg[:n])
			}
			b, o = b[n:], o+int64(n)
		}
	}
	ahead := int64(0)
	if d.stream == 0 {
		ahead = soundAhead
	}
	acc, raw := make([]int32, 2*size), make([]byte, size*soundFrame)
	for range d.wake {
		clear(raw)
		copyRing(0, raw, true)
		if err := d.hw.Start(); err != nil {
			fmt.Fprintf(d.c.k.log, "[linux] sound: %v\n", err)
			d.c.k.mu.Lock()
			d.fail()
			d.c.k.mu.Unlock()
			continue
		}
		total, last, at := int64(0), int64(0), time.Now()
		done := ahead // mixed, or taken from the ring
		used := time.Now()
		tick := time.NewTicker(soundTick)
		for time.Since(used) < soundLinger {
			<-tick.C
			pos := int64(d.hw.Pos()) % size
			step := (pos - last + size) % size
			now := time.Now()
			if gone := int64(now.Sub(at)) * soundRate / int64(time.Second); gone >= size { // away for so long that it has gone round
				step += max(0, gone-step+size/2) / size * size
			}
			last, at = pos, now
			total += step
			n := total - done
			if d.stream == 0 {
				// Little was left, or the card has fetched silence already: further
				// ahead from now on. (Before it is heard, if it goes well: a busy
				// machine lets us wait a little longer each time.)
				if left := -(n + soundFetch); left < ahead/4 && ahead < soundMost {
					ahead = min(ahead*3/2, soundMost)
					fmt.Fprintf(d.c.k.log, "[linux] sound: %d ms were left, now %d ms ahead\n", left*1000/soundRate, ahead*1000/soundRate)
				}
				if n > 0 { // the card is past what was mixed
					done, n = total, 0
				}
				n += ahead
			}
			if n > size {
				done, n = done+n-size, size
			}
			if n <= 0 {
				continue
			}
			b := raw[:n*soundFrame]
			if d.stream == 1 {
				copyRing(done, b, false)
			}
			d.c.k.mu.Lock()
			if d.stream == 0 {
				d.mix(acc[:2*n], b)
				if m := d.c.dir[2]; m.busy() {
					m.give(b)
					clear(b)
				}
			} else {
				d.give(b)
			}
			d.ahead = 0
			if d.stream == 0 {
				d.ahead = done + n - total
			}
			if d.busy() {
				used = now
			}
			d.c.k.mu.Unlock()
			if d.stream == 0 {
				copyRing(done, b, true)
				// Behind it silence, for when we come late.
				quiet := raw[:min(soundMost, size-n)*soundFrame]
				clear(quiet)
				copyRing(done+n, quiet, true)
			}
			done += n
		}
		tick.Stop()
		d.hw.Stop()
		d.c.k.mu.Lock()
		d.ahead = 0
		again := d.busy()
		d.c.k.mu.Unlock()
		if again { // somebody came in the last moment
			d.kick()
		}
	}
}

// fail ends what runs: the card does not.
func (d *soundDir) fail() {
	for _, p := range d.subs {
		if p != nil && (p.state == pcmRunning || p.state == pcmDraining) {
			p.end(pcmXrun)
		}
	}
}

// mix adds the next frames of everybody who plays.
func (d *soundDir) mix(acc []int32, out []byte) {
	clear(acc)
	n := uint64(len(out) / soundFrame)
	for _, p := range d.subs {
		if p == nil || p.state != pcmRunning && p.state != pcmDraining {
			continue
		}
		take := min(n, p.queued())
		if p.stop >= p.boundary && p.state == pcmRunning { // it goes on without new data: what the buffer has
			take = n
		}
		p.each(p.hw, take, func(i uint64, b []byte) {
			for j := 0; j+1 < len(b); j += 2 {
				acc[i*2+uint64(j/2)] += int32(int16(le16(b[j:])))
			}
		})
		if p.state == pcmDraining {
			p.advance(take)
		} else {
			p.advance(n)
		}
	}
	for i, v := range acc {
		put16(out[2*i:], uint16(int16(max(-32768, min(32767, v)))))
	}
}

// give is mix for those who record.
func (d *soundDir) give(in []byte) {
	for _, p := range d.subs {
		if p == nil || p.state != pcmRunning {
			continue
		}
		n := uint64(len(in) / soundFrame)
		b := in
		if n > p.size { // more than it can hold
			b = in[(n-p.size)*soundFrame:]
		}
		p.each(p.wrap(p.hw+n-uint64(len(b)/soundFrame)), uint64(len(b)/soundFrame), func(i uint64, to []byte) { copy(to, b[i*soundFrame:]) })
		p.advance(n)
	}
}

// ---------------------------------------------------------------------------
// A subdevice
// ---------------------------------------------------------------------------

func (p *pcmFile) wrap(v uint64) uint64 {
	if v >= p.boundary {
		v -= p.boundary
	}
	return v
}

// each calls f for the pieces of n frames of the buffer from position at.
func (p *pcmFile) each(at, n uint64, f func(i uint64, b []byte)) {
	for i := uint64(0); i < n; {
		o := (at + i) % p.size * soundFrame
		pg, in := o/pageSize, o%pageSize
		m := min((n-i)*soundFrame, pageSize-in, p.size*soundFrame-o)
		if pa := p.buf.pages[int64(pg)]; pa != 0 {
			f(i, frameBytes(pa)[in:in+m])
		}
		i += m / soundFrame
	}
}

// queued is how many frames wait: to be played, or to be read.
func (p *pcmFile) queued() uint64 {
	var n uint64
	if p.d.stream == 0 {
		n = p.wrap(p.appl + p.boundary - p.hw)
		if n > p.boundary/2 { // the card is past the program
			return 0
		}
	} else if n = p.wrap(p.hw + p.boundary - p.appl); n > p.boundary/2 {
		return 0
	}
	return n
}

// avail is how many frames the program may write or read; more than the
// buffer: the card is past it.
func (p *pcmFile) avail() uint64 {
	if p.boundary == 0 {
		return 0
	}
	if p.d.stream == 1 {
		return p.wrap(p.hw + p.boundary - p.appl)
	}
	a := p.hw + p.size + p.boundary - p.appl
	for a >= p.boundary {
		a -= p.boundary
	}
	return a
}

// advance: the card has gone n frames on.
func (p *pcmFile) advance(n uint64) {
	p.hw = p.wrap(p.hw + n%p.boundary)
	p.at = p.now()
	a := p.avail()
	p.availMax = max(p.availMax, a)
	switch {
	case p.state == pcmDraining:
		if p.d.stream == 0 && a >= p.size {
			p.end(pcmSetup)
			return
		}
	case a >= p.stop:
		p.end(pcmXrun)
		return
	}
	if a >= p.availMin {
		p.d.c.k.fileChangedLocked(p.f)
	}
}

func (p *pcmFile) end(state int) {
	p.state = state
	p.trigger = p.now()
	p.d.c.k.fileChangedLocked(p.f)
}

func (p *pcmFile) now() time.Duration {
	if p.clock == 0 {
		return time.Duration(wallNow().UnixNano())
	}
	return time.Since(bootTime)
}

func (p *pcmFile) run() {
	p.end(pcmRunning)
	p.d.kick()
}

// free gives the buffer back.
func (p *pcmFile) free() int64 {
	if p.buf != nil {
		if p.buf.refs > 1 { // still mapped
			return -EBADFD
		}
		p.d.c.bytes -= int(p.buf.size)
		p.buf.release()
		p.buf = nil
	}
	p.size = 0
	return 0
}

func (p *pcmFile) closeFile(k *Kernel) {
	p.state = pcmOpen
	if p.buf != nil { // (a mapping keeps the frames)
		p.d.c.bytes -= int(p.buf.size)
		p.buf.release()
		p.buf = nil
	}
	p.d.subs[p.n] = nil
	k.anyChangedLocked()
}

func (p *pcmFile) seekable() bool { return false }

func (p *pcmFile) ready() uint32 {
	good := uint32(epollOut | 0x100) // and EPOLLWRNORM
	if p.d.stream == 1 {
		good = epollIn | 0x40
	}
	switch p.state {
	case pcmPrepared, pcmRunning, pcmPaused:
		if p.avail() >= p.availMin {
			return good
		}
		return 0
	case pcmDraining:
		if p.d.stream == 1 && p.avail() > 0 {
			return good
		}
		return 0
	}
	return good | epollErr
}

// usable: the state in which frames may go in or out.
func (p *pcmFile) usable() int64 {
	switch p.state {
	case pcmPrepared, pcmRunning, pcmPaused:
		return 0
	case pcmXrun:
		return -EPIPE
	}
	return -EBADFD
}

// move is snd_pcm_lib_write and _read: n frames from or to the program's
// memory. It gives the frames moved, or an error if there are none.
func (p *pcmFile) move(k *Kernel, t *Thread, f *openFile, va, n uint64) int64 {
	if e := p.usable(); e != 0 {
		return e
	}
	if n > 1<<31 {
		return -EINVAL
	}
	if p.d.stream == 1 && p.state == pcmPrepared && n >= p.start {
		p.run()
	}
	if va == 0 && p.d.stream == 1 {
		return -EINVAL
	}
	done, late := uint64(0), time.Now().Add(soundStuck)
	fail := func(e int64) int64 {
		if done > 0 {
			return int64(done)
		}
		return e
	}
	for done < n {
		a := min(p.avail(), p.size)
		if p.d.stream == 0 && p.avail() > p.size { // (only without stop_threshold)
			a = p.size
		}
		if a == 0 {
			if f.flags&oNonblock != 0 {
				return fail(-EAGAIN)
			}
			woken, over := k.blockLocked(t, k.fdChange, max(0, time.Until(late)))
			if !woken && !over {
				return fail(k.restartOrEINTR(t, false))
			}
			if over && p.avail() == 0 {
				return fail(-EIO)
			}
			if e := p.usable(); e != 0 {
				return fail(e)
			}
			continue
		}
		m := min(a, n-done)
		bad := false
		p.each(p.appl, m, func(i uint64, b []byte) {
			at := va + (done+i)*soundFrame
			if va == 0 { // silence
				clear(b)
			} else if p.d.stream == 0 {
				bad = bad || k.copyInLocked(t.p, at, b) != nil
			} else {
				bad = bad || k.copyOutLocked(t.p, at, b) != nil
			}
		})
		if bad {
			return fail(-EFAULT)
		}
		p.appl = p.wrap(p.appl + m)
		done, late = done+m, time.Now().Add(soundStuck)
		if p.d.stream == 0 && p.state == pcmPrepared && p.queued() >= p.start {
			p.run()
		}
	}
	return int64(done)
}

func (p *pcmFile) write(k *Kernel, t *Thread, f *openFile, buf, n uint64) int64 {
	return p.bytes(k, t, f, buf, n, 0)
}

func (p *pcmFile) read(k *Kernel, t *Thread, f *openFile, buf, n uint64) int64 {
	return p.bytes(k, t, f, buf, n, 1)
}

func (p *pcmFile) bytes(k *Kernel, t *Thread, f *openFile, buf, n uint64, stream int) int64 {
	if p.d.stream != stream {
		return -EINVAL
	}
	if p.state == pcmOpen {
		return -EBADFD
	}
	if n%soundFrame != 0 {
		return -EINVAL
	}
	r := p.move(k, t, f, buf, n/soundFrame)
	if r > 0 {
		r *= soundFrame
	}
	return r
}

// mapFor: the buffer; the pages of status and control are not to be had, as
// on Linux on machines where devices do not see the caches: programs use
// SYNC_PTR.
func (p *pcmFile) mapFor(off, n uint64) (*shmObj, uint64, int64) {
	if off >= 0x80000000 {
		return nil, 0, -ENXIO
	}
	if p.state == pcmOpen || p.buf == nil {
		return nil, 0, -EBADFD
	}
	if p.rw || off+n > (p.size*soundFrame+pageSize-1)&^(pageSize-1) {
		return nil, 0, -EINVAL
	}
	return p.buf, off, 0
}
