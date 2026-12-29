package usb

import (
	"encoding/binary"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"cookie/kernel/linux"
)

// Bluetooth controllers on USB (Bluetooth Core, volume 4 part B): commands go
// through the control pipe, events come from an interrupt endpoint, data goes
// both ways in bulk. What they mean is the business of the program that has
// the controller (linux.AddHCI). Voice, which wants isochronous transfers, is
// not there.
//
// Intel's controllers (8260 to AX211) begin with a loader only, which wants
// the controller's own program from /lib/firmware/intel. How that goes is
// from FreeBSD's iwmbtfw (BSD-2-Clause, see NOTICE). Written from it and
// tested on an imitated controller: not yet tried on a real one.

const (
	classWireless = 0xe0
	btCommand     = 1
	btData        = 2
	btEvent       = 4
	btLimit       = 5 * time.Second
	btFile        = 4 << 20
)

type btDev struct {
	d    function
	say  func(string, ...any)
	bulk func(p []byte) error
	read func(name string, limit int64) ([]byte, error)

	mu    sync.Mutex
	take  func([]byte) // nil until it is ready
	evs   chan []byte  // meanwhile
	event []byte       // that is not whole yet
	data  []byte
	boot  atomic.Bool // the loader: its events come in bulk too
}

func isBluetooth(f *Interface) bool { return f.Class == classWireless && f.Sub == 1 && f.Proto == 1 }

func startBluetooth(k *linux.Kernel, d *Device, f *Interface) error {
	var note, in, out *Endpoint
	for i := range f.Endpoints {
		switch e := &f.Endpoints[i]; {
		case e.Kind == epInt && e.Address&dirIn != 0:
			note = e
		case e.Kind == epBulk && e.Address&dirIn != 0:
			in = e
		case e.Kind == epBulk:
			out = e
		}
	}
	if note == nil || in == nil || out == nil {
		return nil // (the interface for voice)
	}
	b := &btDev{d: d, evs: make(chan []byte, 64), read: k.ReadFirmware, say: func(f string, a ...any) { d.h.logf(d.path+": Bluetooth: "+f, a...) }}
	if err := b.open(note, in, out); err != nil {
		return err
	}
	go func() {
		if d.Vendor == 0x8087 {
			if err := b.intel(); err != nil {
				b.say("%v", err)
				return
			}
		}
		p := d.sysPath(0)
		take, remove := k.AddHCI(linux.HCI{Path: p[:len(p):len(p)], Send: b.send})
		b.mu.Lock()
		b.take = take
		b.mu.Unlock()
		d.whenGone(remove)
	}()
	return nil
}

func (b *btDev) open(note, in, out *Endpoint) (err error) {
	if b.bulk, err = b.d.Writer(out.Address, 2048, 8); err != nil {
		return err
	}
	if err = b.d.Listen(note.Address, 512, 4, func(p []byte) { b.join(&b.event, btEvent, p) }); err != nil {
		return err
	}
	return b.d.Listen(in.Address, 2048, 8, func(p []byte) {
		if b.boot.Load() {
			b.join(&b.data, btEvent, p)
		} else {
			b.join(&b.data, btData, p)
		}
	})
}

// join puts packets together that came in pieces.
func (b *btDev) join(part *[]byte, kind byte, p []byte) {
	for l := append(*part, p...); ; {
		n := 1 << 20
		if kind == btEvent && len(l) >= 2 {
			n = 2 + int(l[1])
		} else if kind == btData && len(l) >= 4 {
			n = 4 + int(binary.LittleEndian.Uint16(l[2:]))
		}
		if len(l) < n {
			*part = append([]byte{}, l...)
			return
		}
		whole := append([]byte{kind}, l[:n]...)
		l = l[n:]
		b.mu.Lock()
		take := b.take
		b.mu.Unlock()
		if take != nil {
			take(whole)
			continue
		}
		select {
		case b.evs <- whole:
		default:
		}
	}
}

func (b *btDev) send(p []byte) {
	var err error
	switch p[0] {
	case btCommand:
		_, err = b.d.Control(0x20, 0, 0, 0, p[1:])
	case btData:
		if len(p) > 2049 {
			err = errors.New("a packet too long")
		} else {
			err = b.bulk(p[1:])
		}
	default:
		return // voice
	}
	if err != nil && !errors.Is(err, ErrGone) {
		b.say("%v", err)
	}
}

// --- Intel -----------------------------------------------------------------------------

func (b *btDev) wait(limit time.Duration, ok func(e []byte) bool) ([]byte, error) {
	for end := time.After(limit); ; {
		select {
		case e := <-b.evs:
			if e[0] == btEvent && ok(e[1:]) {
				return e[1:], nil
			}
		case <-end:
			return nil, errors.New("no answer")
		}
	}
}

// ask sends a command and gives what its completion says after the status,
// or the event of the maker's own that some commands answer with.
func (b *btDev) ask(op uint16, p ...byte) ([]byte, error) {
	c := append([]byte{byte(op), byte(op >> 8), byte(len(p))}, p...)
	if _, err := b.d.Control(0x20, 0, 0, 0, c); err != nil {
		return nil, fmt.Errorf("command %04x: %w", op, err)
	}
	e, err := b.wait(btLimit, func(e []byte) bool {
		return e[0] == 0xff && len(e) > 2 || e[0] == 0x0e && len(e) >= 6 && binary.LittleEndian.Uint16(e[3:]) == op
	})
	if err != nil {
		return nil, fmt.Errorf("command %04x: %w", op, err)
	}
	if e[0] == 0xff {
		return e[2:], nil
	}
	if e[5] != 0 {
		return nil, fmt.Errorf("command %04x: refused (%d)", op, e[5])
	}
	return e[6:], nil
}

// intelNames finds out what runs on the controller. name is its file, without
// the ending; "": it needs none any more.
func (b *btDev) intelNames() (name string, variant int, ecdsa bool, err error) {
	v, err := b.ask(0xfc05, 0xff) // (older ones do not look at the byte)
	if err != nil {
		return "", 0, false, err
	}
	if len(v) == 9 && v[0] == 0x37 { // the older form
		variant = int(v[1])
		if v[3] == 0x23 {
			return "", variant, false, nil
		}
		if v[3] != 0x06 || variant < 0x0b || variant > 0x14 {
			return "", 0, false, fmt.Errorf("a controller that is not known: % x", v)
		}
		p, err := b.ask(0xfc0d)
		if err != nil {
			return "", 0, false, err
		}
		if len(p) < 21 || p[20] != 0 {
			return "", 0, false, errors.New("it wants its program in a way that is not known")
		}
		if variant < 0x11 {
			return fmt.Sprintf("intel/ibt-%d-%d", variant, binary.LittleEndian.Uint16(p[3:])), variant, false, nil
		}
		return fmt.Sprintf("intel/ibt-%d-%d-%d", variant, v[2], v[4]), variant, false, nil
	}
	var top [2]uint32
	var image, cce, engine byte
	for ; len(v) >= 2 && len(v) >= 2+int(v[1]); v = v[2+int(v[1]):] {
		x := v[2 : 2+int(v[1])]
		switch {
		case v[0] == 0x10 && len(x) == 4:
			top[0] = binary.LittleEndian.Uint32(x)
		case v[0] == 0x11 && len(x) == 4:
			top[1] = binary.LittleEndian.Uint32(x)
		case v[0] == 0x12 && len(x) == 4:
			variant = int(x[2] & 0x3f)
		case v[0] == 0x1c && len(x) == 1:
			image = x[0]
		case v[0] == 0x2e && len(x) == 1:
			cce = x[0]
		case v[0] == 0x2f && len(x) == 1:
			engine = x[0]
		}
	}
	if image == 3 {
		return "", variant, false, nil
	}
	if image != 1 || cce != 0 || engine > 1 {
		return "", 0, false, fmt.Errorf("a controller that is not known (image %d, engine %d)", image, engine)
	}
	pack := func(v uint32) uint32 { return v&0x0f000000>>16 | v&0xf<<12 | v&0xff0>>4 }
	return fmt.Sprintf("intel/ibt-%04x-%04x", pack(top[0]), pack(top[1])), variant, engine == 1, nil
}

func (b *btDev) intel() error {
	name, variant, ecdsa, err := b.intelNames()
	if err != nil {
		return err
	}
	if name != "" {
		var fw []byte
		for i := 0; ; i++ { // (the disk with the file may come later)
			if fw, err = b.read(name+".sfi", btFile); err == nil {
				break
			}
			if i == 45 {
				return err
			}
			time.Sleep(2 * time.Second)
		}
		start, err := b.load(fw, variant, ecdsa)
		if err != nil {
			return fmt.Errorf("%s.sfi: %w", name, err)
		}
		if e, err := b.ask(0xfc01, 0, 0, 0, 1, byte(start), byte(start>>8), byte(start>>16), byte(start>>24)); err != nil {
			return err
		} else if e[0] != 2 {
			return errors.New("its program does not start")
		}
		if ddc, err := b.read(name+".ddc", 1<<16); err == nil {
			for len(ddc) > 0 && len(ddc) > int(ddc[0]) {
				n := int(ddc[0]) + 1
				if _, err := b.ask(0xfc8b, ddc[:n]...); err != nil {
					b.say("%v", err)
					break
				}
				ddc = ddc[n:]
			}
		}
		b.say("%s runs", name)
	}
	if _, err := b.ask(0xfc52, 0x87, 0x0c, 0, 0, 0, 0, 0, 0); err != nil {
		b.say("%v", err)
	}
	return nil
}

// load gives the loader the program, and returns where it begins.
func (b *btDev) load(fw []byte, variant int, ecdsa bool) (start uint32, err error) {
	const rsa, curve = 644, 320
	at := rsa
	if variant >= 0x17 {
		at += curve
	}
	if len(fw) < at || variant >= 0x17 && (fw[rsa] != 6 || binary.LittleEndian.Uint32(fw[rsa+8:]) != 0x00020000) {
		return 0, errors.New("the file is damaged")
	}
	b.boot.Store(true)
	defer b.boot.Store(false)
	loaded := false
	part := func(kind byte, p []byte) error {
		c := append([]byte{0x09, 0xfc, byte(len(p) + 1), kind}, p...)
		if err := b.bulk(c); err != nil {
			return err
		}
		e, err := b.wait(btLimit, func(e []byte) bool { return e[0] == 0x0e && len(e) >= 6 || e[0] == 0xff })
		if err == nil && e[0] == 0x0e && e[5] != 0 {
			err = fmt.Errorf("refused (%d)", e[5])
		} else if err == nil && e[0] == 0xff && len(e) > 3 && (e[2] != 6 || e[3] != 0) {
			err = fmt.Errorf("refused (% x)", e)
		}
		loaded = err == nil && e[0] == 0xff && len(e) > 2 && e[2] == 6
		return err
	}
	head := []struct {
		kind     byte
		from, to int
	}{{0, 0, 128}, {3, 128, 256}, {3, 256, 384}, {2, 388, 516}, {2, 516, 644}}
	if ecdsa {
		if variant < 0x17 {
			return 0, errors.New("the file has no signature for this controller")
		}
		head = head[:3]
		head[0].from, head[0].to = rsa, rsa+128
		head[1].from, head[1].to = rsa+128, rsa+224
		head[2].kind, head[2].from, head[2].to = 2, rsa+224, rsa+320
	}
	for _, h := range head {
		if err := part(h.kind, fw[h.from:h.to]); err != nil {
			return 0, err
		}
	}
	// The rest are commands; they go in pieces of whole words.
	for sent, ready := at, 0; len(fw)-sent-ready >= 3; {
		c := fw[sent+ready:]
		n := 3 + int(c[2])
		if n > len(c) {
			return 0, errors.New("the file is cut short")
		}
		if binary.LittleEndian.Uint16(c) == 0xfc0e && c[2] >= 4 {
			start = binary.LittleEndian.Uint32(c[3:])
		}
		ready += n
		for ready >= 252 {
			if err := part(1, fw[sent:sent+252]); err != nil {
				return 0, err
			}
			sent, ready = sent+252, ready-252
		}
		if ready > 0 && ready%4 == 0 {
			if err := part(1, fw[sent:sent+ready]); err != nil {
				return 0, err
			}
			sent, ready = sent+ready, 0
		}
	}
	if loaded { // (it was faster than the answer to the last piece)
		return start, nil
	}
	e, err := b.wait(10*time.Second, func(e []byte) bool { return e[0] == 0xff && len(e) > 2 && e[2] == 6 })
	if err != nil {
		return 0, err
	}
	if len(e) > 3 && e[3] != 0 {
		return 0, fmt.Errorf("refused (% x)", e)
	}
	return start, nil
}
