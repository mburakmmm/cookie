package ps2

// Scan code set 1 (what the controller makes of the keyboard's set 2) to
// Linux's key codes, which are the same numbers up to 0x53. From the
// published scan code tables and the names in linux/input-event-codes.h.

var plain = func() (t [128]uint16) {
	for i := 1; i <= 0x53; i++ {
		t[i] = uint16(i)
	}
	for c, k := range map[int]uint16{
		0x54: 99,           // SysRq (Alt+Print)
		0x56: 86,           // the key beside the left Shift of European keyboards
		0x57: 87, 0x58: 88, // F11, F12
		0x59: 117,                                            // keypad =
		0x5c: 95, 0x5d: 183, 0x5e: 184, 0x5f: 185, 0x6e: 193, // Japanese keypad comma, F13 to F15, F23
		0x70: 93, 0x73: 89, 0x76: 85, 0x77: 91, 0x78: 90, 0x79: 92, 0x7b: 94, 0x7d: 124, 0x7e: 121, // Japanese and Brazilian keys
	} {
		t[c] = k
	}
	return
}()

// extended: after 0xe0.
var extended = [128]uint16{
	0x10: 165, 0x19: 163, 0x22: 164, 0x24: 166, 0x6d: 226, // previous, next, play, stop, media
	0x20: 113, 0x2e: 114, 0x30: 115, // mute, volume down, up
	0x1c: 96, 0x1d: 97, 0x35: 98, 0x37: 99, 0x38: 100, // keypad Enter, right Ctrl, keypad /, Print, right Alt
	0x47: 102, 0x48: 103, 0x49: 104, 0x4b: 105, 0x4d: 106, 0x4f: 107, 0x50: 108, 0x51: 109, 0x52: 110, 0x53: 111,
	0x2a: keyNone, 0x36: keyNone, 0x4c: 112, 0x4e: 118, 0x6f: 112,
	0x46: 119,                                                        // Break (Ctrl+Pause)
	0x5b: 125, 0x5c: 126, 0x5d: 127, 0x5e: 116, 0x5f: 142, 0x63: 143, // Super, Menu, power, sleep, wake
	0x21: 140, 0x32: 172, 0x65: 217, 0x66: 156, 0x67: 173, 0x68: 128, 0x69: 159, 0x6a: 158, 0x6b: 157, 0x6c: 155,
}

const (
	keyPause, scanPause = 119, 0xc5
	keyNone             = 255 // no key: the shifts the keyboard makes up around some keys
	// Korean keyboards' two keys send one byte when pressed, nothing after.
	byteHanja, byteHangul = 0xf1, 0xf2
)

// korean says whether b is such a key.
func korean(b byte) (scan int32, key uint16, ok bool) {
	switch b {
	case byteHanja:
		return 0x171, 123, true
	case byteHangul:
		return 0x172, 122, true
	}
	return 0, 0, false
}

// decoder turns bytes into keys. MSC_SCAN numbers the extended codes from
// 0x80 on.
type decoder struct {
	prefix byte // 0xe0, or 0xe1
	pause  byte // the byte before, of Pause's two after 0xe1
	skip   int
}

// next takes a byte; ok: a key (code 0: one without a name) went down or up.
func (d *decoder) next(b byte) (scan int32, key uint16, down, ok bool) {
	switch {
	case b == 0xe0 || b == 0xe1:
		d.prefix, d.pause = b, 0
		return
	case d.prefix == 0xe1: // Pause: e1 1d 45, e1 9d c5
		if d.pause == 0 {
			d.pause = b
			return
		}
		first := d.pause
		d.prefix, d.pause = 0, 0
		if first&0x7f != 0x1d || b&0x7f != 0x45 {
			return
		}
		return scanPause, keyPause, b&0x80 == 0, true
	case d.prefix == 0xe0:
		d.prefix = 0
		c := b & 0x7f
		if extended[c] == keyNone {
			return
		}
		return int32(c) | 0x80, extended[c], b&0x80 == 0, true
	}
	if b == 0 || b == 0xff { // the keyboard lost keys
		return
	}
	return int32(b & 0x7f), plain[b&0x7f], b&0x80 == 0, true
}
