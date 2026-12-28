package touchpad

import (
	"cookie/kernel/hid"
	"cookie/kernel/linux"
)

// Reports of a touchpad ("Windows Precision Touchpad", usage page 0x0d) as
// the events that Linux has for one: each finger has a slot, and the oldest
// is also told as a pointer with ABS_X and ABS_Y.

const (
	evKey, evAbs, evMsc = 1, 3, 4

	absX, absY                                         = 0x00, 0x01
	mtSlot, mtX, mtY, mtTool, mtTracking               = 0x2f, 0x35, 0x36, 0x37, 0x39
	btnLeft, btnFinger, btnFive, btnTouch              = 0x110, 0x145, 0x148, 0x14a
	btnTwo, btnThree, btnFour                          = 0x14d, 0x14e, 0x14f
	mscTimestamp                                       = 5
	toolPalm                                           = 2
	propPointer, propButtonpad                         = 0, 2
	appTouchpad                                        = 0x0d0005
	useX, useY, useButton, useTip, useSure             = 0x010030, 0x010031, 0x090001, 0x0d0042, 0x0d0047
	useID, useCount, useMax, useTime                   = 0x0d0051, 0x0d0054, 0x0d0055, 0x0d0056
	useMode, useSurface, useSwitch, useLatency, useYes = 0x0d0052, 0x0d0057, 0x0d0058, 0x0d0060, 1
	modeTouchpad                                       = 3
	maxFingers                                         = 10
)

var btnCount = [...]uint16{0, btnFinger, btnTwo, btnThree, btnFour, btnFive}

// value is where one is in the report.
type value struct {
	f *hid.Field
	i int
}

func (v value) get(rep []byte) int32 {
	if v.f == nil {
		return 0
	}
	return v.f.Value(rep, v.i)
}

type finger struct{ tip, sure, id, x, y value }

type slot struct {
	id       int32 // of the device; valid while tracking >= 0
	tracking int32
	seen     bool
	x, y     int32
}

type touch struct {
	report              uint8
	n                   int // bytes of it
	fingers             []finger
	count, time, button value
	max                 int
	slots               []slot
	want, got           int // fingers of the frame, which may take several reports
	pressed             bool
	next                int32
	last                int32 // the device's clock, and Linux's of it
	stamp               int32
	emit                func(typ, code uint16, value int32)
}

// newTouch finds the touchpad in a device's reports; nil: there is none.
func newTouch(d *hid.Desc) *touch {
	t := &touch{}
	for i := range d.Fields {
		f := &d.Fields[i]
		if f.App != appTouchpad || f.Output || f.Feature || !f.Variable || t.fingers != nil && f.Report != t.report {
			continue
		}
		for j := 0; j < f.Count; j++ {
			v := value{f, j}
			last := len(t.fingers) - 1
			// A finger begins with the first of its values that the one before has.
			put := func(of func(*finger) *value) {
				if last < 0 || of(&t.fingers[last]).f != nil {
					t.fingers = append(t.fingers, finger{})
					last++
				}
				*of(&t.fingers[last]) = v
			}
			switch f.Usage(j) {
			case useTip:
				put(func(g *finger) *value { return &g.tip })
			case useSure:
				put(func(g *finger) *value { return &g.sure })
			case useID:
				put(func(g *finger) *value { return &g.id })
			case useX:
				put(func(g *finger) *value { return &g.x })
			case useY:
				put(func(g *finger) *value { return &g.y })
			case useCount:
				t.count = v
			case useTime:
				t.time = v
			case useButton:
				t.button = v
			default:
				continue
			}
			t.report = f.Report
		}
	}
	for _, g := range t.fingers {
		if g.tip.f == nil || g.id.f == nil || g.x.f == nil || g.y.f == nil {
			return nil
		}
	}
	if len(t.fingers) == 0 || t.count.f == nil {
		return nil
	}
	t.n = d.Len(hid.Input, t.report)
	return t
}

// device is what Linux says of such a touchpad.
func (t *touch) device() linux.InputDevice {
	bit := func(b []byte, codes ...int) []byte {
		for _, c := range codes {
			b[c>>3] |= 1 << (c & 7)
		}
		return b
	}
	x, y := t.fingers[0].x.f, t.fingers[0].y.f
	ax, ay := [5]int32{x.Min, x.Max, 0, 0, x.Resolution()}, [5]int32{y.Min, y.Max, 0, 0, y.Resolution()}
	in := linux.InputDevice{Props: bit(make([]byte, 1), propPointer, propButtonpad), Bits: map[int][]byte{
		evKey: bit(make([]byte, 0x300/8), btnLeft, btnTouch, btnFinger, btnTwo, btnThree, btnFour, btnFive),
		evAbs: bit(make([]byte, 8), absX, absY, mtSlot, mtX, mtY, mtTool, mtTracking),
		evMsc: bit(make([]byte, 1), mscTimestamp)},
		Abs: map[int][5]int32{absX: ax, absY: ay, mtSlot: {0, int32(t.max) - 1}, mtX: ax, mtY: ay, mtTool: {0, toolPalm}, mtTracking: {0, 65535}}}
	for n := t.max + 1; n < len(btnCount); n++ {
		in.Bits[evKey][btnCount[n]>>3] &^= 1 << (btnCount[n] & 7)
	}
	return in
}

// ready: up to max fingers at once.
func (t *touch) ready(max_ int, emit func(typ, code uint16, value int32)) {
	t.max = min(max(max_, 1), maxFingers)
	t.slots = make([]slot, t.max)
	for i := range t.slots {
		t.slots[i].tracking = -1
	}
	t.emit = emit
}

// slotOf is the slot of the device's finger id, or a free one; -1: none.
func (t *touch) slotOf(id int32) int {
	free := -1
	for i, s := range t.slots {
		if s.tracking >= 0 && s.id == id {
			return i
		}
		if s.tracking < 0 && !s.seen && free < 0 {
			free = i
		}
	}
	return free
}

// input takes one report, without its number.
func (t *touch) input(id uint8, rep []byte) {
	if id != t.report || len(rep) < t.n {
		return
	}
	if n := t.count.get(rep); n > 0 {
		t.want, t.got = min(int(n), 255), 0
		for i := range t.slots { // (of a frame that never got whole)
			t.slots[i].seen = false
		}
	}
	for i := range t.fingers {
		if t.got >= t.want {
			break
		}
		t.got++
		g := &t.fingers[i]
		k := t.slotOf(g.id.get(rep))
		if k < 0 {
			continue
		}
		s := &t.slots[k]
		if s.seen {
			continue // told twice
		}
		if g.tip.get(rep) == 0 {
			continue // not seen: it is let go below
		}
		s.seen = true
		s.x, s.y = g.x.get(rep), g.y.get(rep)
		if s.tracking < 0 {
			s.id, s.tracking = g.id.get(rep), t.next
			t.next = (t.next + 1) & 0xffff
		}
		tool := int32(0)
		if g.sure.f != nil && g.sure.get(rep) == 0 {
			tool = toolPalm
		}
		t.emit(evAbs, mtSlot, int32(k))
		t.emit(evAbs, mtTracking, s.tracking)
		t.emit(evAbs, mtTool, tool)
		t.emit(evAbs, mtX, s.x)
		t.emit(evAbs, mtY, s.y)
	}
	t.pressed = t.pressed || t.button.get(rep) != 0
	if t.got >= t.want {
		now := t.time.get(rep)
		t.stamp += int32(uint16(now-t.last)) * 100
		t.last = now
		t.frame()
	}
}

// frame ends one: fingers that were not in it are gone.
func (t *touch) frame() {
	fingers, oldest := 0, -1
	for i := range t.slots {
		s := &t.slots[i]
		if !s.seen && s.tracking >= 0 {
			s.tracking = -1
			t.emit(evAbs, mtSlot, int32(i))
			t.emit(evAbs, mtTracking, -1)
		}
		s.seen = false
		if s.tracking >= 0 {
			fingers++
			if oldest < 0 || (s.tracking-t.slots[oldest].tracking)&0xffff >= 0x8000 {
				oldest = i
			}
		}
	}
	on := func(b bool) int32 {
		if b {
			return 1
		}
		return 0
	}
	t.emit(evKey, btnTouch, on(fingers > 0))
	for n := 1; n < len(btnCount); n++ {
		t.emit(evKey, btnCount[n], on(n == fingers))
	}
	if oldest >= 0 {
		t.emit(evAbs, absX, t.slots[oldest].x)
		t.emit(evAbs, absY, t.slots[oldest].y)
	}
	t.emit(evKey, btnLeft, on(t.pressed))
	if t.time.f != nil {
		t.emit(evMsc, mscTimestamp, t.stamp)
	}
	t.emit(0, 0, 0)
	t.got, t.pressed = 0, false
}

func (t *touch) down() bool {
	for _, s := range t.slots {
		if s.tracking >= 0 {
			return true
		}
	}
	return false
}
