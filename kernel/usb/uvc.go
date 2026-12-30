package usb

import (
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
	"strings"

	"cookie/kernel/linux"
)

// Cameras (USB Device Class Definition for Video Devices, 1.0 to 1.5): those
// that send YUYV, NV12 or Motion JPEG over an isochronous endpoint, which is
// how the ones in notebooks do. What the processing unit offers (brightness
// and so on) are the camera's controls. Not there: bulk endpoints, H.264,
// still pictures, metadata.

const (
	classVideo                 = 0x0e
	videoControl, videoStreams = 1, 2
	csInterface                = 0x24

	vcHeader, vcProcessing                    = 1, 5
	vsUncompressed, vsFrame, vsJPEG, vsJFrame = 4, 5, 6, 7
	uvcSet, uvcCur, uvcMin, uvcMax            = 0x01, 0x81, 0x82, 0x83
	uvcRes, uvcDef                            = 0x84, 0x87
	vsProbe, vsCommit                         = 1, 2

	headToggle, headEnd, headError = 1 << 0, 1 << 1, 1 << 6
	uvcMost                        = 64 << 20 // of a frame
)

// cameraPipe is what the camera needs of its device.
type cameraPipe interface {
	Control(typ, req uint8, value, index uint16, data []byte) (int, error)
	SetInterface(number, setting uint8) error
	Stream(e Endpoint, begin func() error, handle func([]byte)) (stop func(), err error)
}

type camera struct {
	d       cameraPipe
	speed   int
	ctl, vs uint8 // interface numbers
	version uint16
	ways    []Interface // the settings of the streaming interface
	formats []linux.CameraFormat
	ids     []camID // the camera's own numbers for them
	stop    func()
}

type camID struct {
	format uint8
	frames []uint8
}

// blocks calls f for each class-specific descriptor.
func blocks(extra []byte, f func(kind uint8, b []byte)) {
	for b := extra; len(b) >= 3 && b[0] >= 3 && int(b[0]) <= len(b); b = b[b[0]:] {
		if b[1] == csInterface {
			f(b[2], b[:b[0]])
		}
	}
}

func parseFormats(extra []byte) (out []linux.CameraFormat, ids []camID) {
	le := binary.LittleEndian
	known := false // the last format
	blocks(extra, func(kind uint8, b []byte) {
		switch {
		case kind == vsUncompressed && len(b) >= 23:
			f := linux.CameraFormat{}
			switch string(b[5:9]) {
			case "YUY2":
				f = linux.CameraFormat{FourCC: "YUYV", Name: "YUYV 4:2:2", Line: 2}
			case "NV12":
				f = linux.CameraFormat{FourCC: "NV12", Name: "Y/UV 4:2:0", Line: 1}
			}
			if known = f.FourCC != ""; known {
				out, ids = append(out, f), append(ids, camID{format: b[3]})
			}
		case kind == vsJPEG && len(b) >= 11:
			known = true
			out, ids = append(out, linux.CameraFormat{FourCC: "MJPG", Name: "Motion-JPEG", Compressed: true}), append(ids, camID{format: b[3]})
		case (kind == vsFrame || kind == vsJFrame) && len(b) >= 26 && known:
			f, id := &out[len(out)-1], &ids[len(ids)-1]
			if f.Compressed != (kind == vsJFrame) {
				return
			}
			s := linux.CameraSize{W: uint32(le.Uint16(b[5:])), H: uint32(le.Uint16(b[7:])), Bytes: le.Uint32(b[17:]), Default: le.Uint32(b[21:])}
			if s.W == 0 || s.H == 0 {
				return
			}
			switch f.FourCC { // (some give nonsense)
			case "YUYV":
				s.Bytes = s.W * s.H * 2
			case "NV12":
				s.Bytes = s.W * s.H * 3 / 2
			default:
				s.Bytes = max(s.Bytes, s.W*s.H/2)
			}
			if s.Bytes > uvcMost {
				return
			}
			n := int(b[25])
			if n == 0 {
				n = 2 // the least and the most
			}
			for i := 0; i < n && 30+4*i <= len(b); i++ {
				if v := le.Uint32(b[26+4*i:]); v != 0 && !slices.Contains(s.Intervals, v) {
					s.Intervals = append(s.Intervals, v)
				}
			}
			if len(s.Intervals) == 0 {
				s.Intervals = []uint32{max(s.Default, 1)}
			}
			if b[25] == 0 && s.Default != 0 && !slices.Contains(s.Intervals, s.Default) || s.Default == 0 {
				if s.Default == 0 {
					s.Default = s.Intervals[0]
				} else {
					s.Intervals = append(s.Intervals, s.Default)
				}
			}
			slices.Sort(s.Intervals)
			f.Sizes, id.frames = append(f.Sizes, s), append(id.frames, b[3])
		}
	})
	for i := 0; i < len(out); {
		if len(out[i].Sizes) == 0 {
			out, ids = slices.Delete(out, i, i+1), slices.Delete(ids, i, i+1)
		} else {
			i++
		}
	}
	return
}

// startCamera takes a video function whose control interface is f.
func startCamera(k *linux.Kernel, d *Device, f *Interface) error {
	version, unit, has := uint16(0x100), uint8(0), uint32(0)
	var streams []uint8
	blocks(f.Extra, func(kind uint8, b []byte) {
		switch {
		case kind == vcHeader && len(b) >= 12:
			version, streams = binary.LittleEndian.Uint16(b[3:]), b[12:]
		case kind == vcProcessing && len(b) >= 8 && unit == 0:
			unit = b[3]
			for i := 0; i < int(b[7]) && i < 3 && 8+i < len(b); i++ {
				has |= uint32(b[8+i]) << (8 * i)
			}
		}
	})
	for _, n := range streams {
		c := &camera{d: d, speed: d.speed, ctl: f.Number, vs: n, version: version}
		for _, w := range d.Interfaces {
			if w.Number == n && w.Class == classVideo && w.Sub == videoStreams {
				if w.Setting == 0 {
					c.formats, c.ids = parseFormats(w.Extra)
				} else {
					c.ways = append(c.ways, w)
				}
			}
		}
		if len(c.formats) == 0 || len(c.ways) == 0 {
			d.h.logf("%s: camera: nothing here that we can stream (formats %d, settings %d)", d.path, len(c.formats), len(c.ways))
			continue
		}
		p := d.sysPath(f.Number)
		name := strings.TrimSpace(d.Name)
		if name == "" {
			name = "USB camera"
		}
		d.whenGone(k.AddCamera(linux.Camera{Driver: "uvcvideo", Name: name, Bus: "usb-" + d.path, Path: p[:len(p):len(p)], Formats: c.formats,
			Controls: c.controls(unit, has), Start: c.start, Stop: c.end}))
	}
	return nil
}

func (c *camera) probeLen() int {
	switch {
	case c.version >= 0x150:
		return 48
	case c.version >= 0x110:
		return 34
	}
	return 26
}

// negotiate agrees with the camera on a stream: how much comes at once.
func (c *camera) negotiate(format, size int, interval uint32) (payload int, err error) {
	le := binary.LittleEndian
	p := make([]byte, c.probeLen())
	id := c.ids[format]
	le.PutUint16(p, 1) // the time between frames is what we want to keep
	p[2], p[3] = id.format, id.frames[size]
	le.PutUint32(p[4:], interval)
	if _, err = c.d.Control(0x21, uvcSet, vsProbe<<8, uint16(c.vs), p); err != nil {
		return 0, fmt.Errorf("camera: it does not take the format: %w", err)
	}
	n, err := c.d.Control(0xa1, uvcCur, vsProbe<<8, uint16(c.vs), p)
	if err != nil || n < 26 {
		return 0, fmt.Errorf("camera: it does not say how it would send: %d bytes, %v", n, err)
	}
	if p[2] != id.format || p[3] != id.frames[size] {
		return 0, fmt.Errorf("camera: it wants another format")
	}
	if _, err = c.d.Control(0x21, uvcSet, vsCommit<<8, uint16(c.vs), p); err != nil {
		return 0, fmt.Errorf("camera: it does not keep the format: %w", err)
	}
	return int(le.Uint32(p[22:])), nil
}

// way is the setting with the least share of the bus that is enough.
func (c *camera) way(payload int) (setting uint8, e Endpoint, ok bool) {
	best := 0
	for _, w := range c.ways {
		for _, x := range w.Endpoints {
			n := x.payload(c.speed)
			if x.Kind == epIso && x.Address&dirIn != 0 && n >= payload && n > 0 && (!ok || n < best) {
				setting, e, best, ok = w.Setting, x, n, true
			}
		}
	}
	return
}

func (c *camera) start(format, size int, interval uint32, frame func([]byte)) error {
	c.end()
	payload, err := c.negotiate(format, size, interval)
	if err != nil {
		return err
	}
	setting, e, ok := c.way(payload)
	if !ok {
		return fmt.Errorf("camera: no setting for %d bytes at once", payload)
	}
	a := &assembler{frame: frame, most: int(c.formats[format].Sizes[size].Bytes), whole: !c.formats[format].Compressed}
	stop, err := c.d.Stream(e, func() error { return c.d.SetInterface(c.vs, setting) }, a.take)
	if err != nil {
		c.d.SetInterface(c.vs, 0)
		return fmt.Errorf("camera: %w", err)
	}
	c.stop = stop
	return nil
}

// end: first the controller stops asking, then the light goes out with
// setting 0. (The other way around the camera of an Acer hangs.)
func (c *camera) end() {
	if c.stop != nil {
		c.stop()
		c.stop = nil
		c.d.SetInterface(c.vs, 0)
	}
}

// assembler makes frames of the pieces that come. Each begins with a header;
// one bit in it changes with every frame.
type assembler struct {
	frame  func([]byte)
	most   int
	whole  bool // a frame has always the same length
	b      []byte
	toggle uint8
	in     bool // in a frame, or behind one that ended (done)
	done   bool
	bad    bool
}

func (a *assembler) take(p []byte) {
	if len(p) < 2 || p[0] < 2 || int(p[0]) > len(p) {
		return
	}
	info := p[1]
	if a.in && info&headToggle != a.toggle {
		a.finish()
		a.in = false
	}
	if !a.in {
		a.in, a.done, a.bad, a.toggle, a.b = true, false, false, info&headToggle, a.b[:0]
	}
	if a.done {
		return
	}
	data := p[p[0]:]
	if info&headError != 0 || len(a.b)+len(data) > a.most {
		a.bad = true
	} else {
		a.b = append(a.b, data...)
	}
	if info&headEnd != 0 {
		a.finish()
	}
}

func (a *assembler) finish() {
	if !a.done && !a.bad && len(a.b) > 0 && (!a.whole || len(a.b) == a.most) {
		a.frame(a.b)
	}
	a.done = true
}

// What a processing unit can have (table 4-13), and V4L2's numbers for it.
var camControls = []struct {
	bit, selector, size uint8
	signed              bool
	id                  uint32
	kind                uint32
	name                string
}{
	{0, 2, 2, true, 0x980900, 1, "Brightness"},
	{1, 3, 2, false, 0x980901, 1, "Contrast"},
	{3, 7, 2, false, 0x980902, 1, "Saturation"},
	{2, 6, 2, true, 0x980903, 1, "Hue"},
	{12, 11, 1, false, 0x98090c, 2, "White Balance, Automatic"},
	{5, 9, 2, false, 0x980910, 1, "Gamma"},
	{9, 4, 2, false, 0x980913, 1, "Gain"},
	{10, 5, 1, false, 0x980918, 3, "Power Line Frequency"},
	{6, 10, 2, false, 0x98091a, 1, "White Balance Temperature"},
	{4, 8, 2, false, 0x98091b, 1, "Sharpness"},
	{8, 1, 2, false, 0x98091c, 1, "Backlight Compensation"},
}

func (c *camera) controls(unit uint8, has uint32) (out []*linux.CameraControl) {
	at := uint16(unit)<<8 | uint16(c.ctl)
	for _, t := range camControls {
		if has>>t.bit&1 == 0 {
			continue
		}
		ask := func(req uint8) (int32, error) {
			b := make([]byte, t.size)
			if n, err := c.d.Control(0xa1, req, uint16(t.selector)<<8, at, b); err != nil || n < len(b) {
				return 0, errors.Join(err, errors.New("camera: no value"))
			}
			switch {
			case t.size == 1:
				return int32(b[0]), nil
			case t.signed:
				return int32(int16(binary.LittleEndian.Uint16(b))), nil
			}
			return int32(binary.LittleEndian.Uint16(b)), nil
		}
		x := &linux.CameraControl{ID: t.id, Name: t.name, Kind: t.kind, Max: 1, Step: 1}
		x.Get = func() (int32, error) { return ask(uvcCur) }
		x.Set = func(v int32) error {
			b := binary.LittleEndian.AppendUint16(nil, uint16(v))[:t.size]
			_, err := c.d.Control(0x21, uvcSet, uint16(t.selector)<<8, at, b)
			return err
		}
		var err error
		if x.Default, err = ask(uvcDef); err != nil {
			continue
		}
		switch t.kind {
		case 1:
			var e1, e2 error
			x.Min, e1 = ask(uvcMin)
			x.Max, e2 = ask(uvcMax)
			if e1 != nil || e2 != nil || x.Min > x.Max {
				continue
			}
			if s, err := ask(uvcRes); err == nil && s > 0 {
				x.Step = s
			}
		case 3:
			x.Max, x.Menu, x.Step = 2, []string{"Disabled", "50 Hz", "60 Hz"}, 0
			if c.version >= 0x150 {
				x.Max, x.Menu = 3, append(x.Menu, "Auto")
			}
		}
		out = append(out, x)
	}
	return
}
