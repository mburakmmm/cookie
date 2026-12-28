package wlan

import "testing"

func beacon(private bool, elements ...string) []byte {
	b := make([]byte, 36)
	b[0], b[32] = 0x80, 100
	copy(b[16:], "\x02\x01\x02\x03\x04\x05")
	if private {
		b[34] = 0x10
	}
	for _, e := range elements {
		b = append(b, e...)
	}
	return b
}

const (
	name = "\x00\x04home"
	psk  = "\x30\x14\x01\x00\x00\x0f\xac\x04\x01\x00\x00\x0f\xac\x04\x01\x00\x00\x0f\xac\x02\x00\x00"
	both = "\x30\x18\x01\x00\x00\x0f\xac\x04\x01\x00\x00\x0f\xac\x04\x02\x00\x00\x0f\xac\x02\x00\x0f\xac\x08\x80\x00"
)

func TestBeacon(t *testing.T) {
	for _, c := range []struct {
		b    []byte
		ssid string
		ch   int
		s    Security
		ok   bool
	}{
		{beacon(true, name, "\x03\x01\x06", psk), "home", 6, WPA2, true},
		{beacon(true, name, both), "home", 9, WPA2 | WPA3, true},
		{beacon(true, name, both, "\xdd\x04\x00\x50\xf2\x01"), "home", 9, WPA | WPA2 | WPA3, true},
		{beacon(true, name), "home", 9, WEP, true},
		{beacon(false, name), "home", 9, Open, true},
		{beacon(false, name, "\x30\xff\x01"), "home", 9, Open, true}, // cut off: the rest does not count
		{beacon(false, "\x00\x00"), "", 9, Open, true},
		{beacon(false, "\x00\x03\x00\x00\x00"), "", 9, Open, true},
		{beacon(false, "\x00\x21"+string(make([]byte, 33))), "", 9, Open, false},
		{beacon(false), "", 9, Open, false},
		{beacon(true, name, "\x30\x0e\x01\x00\x00\x0f\xac\x04\x00\x00\xff\xff\x00\x0f\xac\x08"), "home", 9, WPA3, true},
		{beacon(true)[:35], "", 0, Open, false},
	} {
		n, ok := ParseBeacon(c.b, 9, -40)
		if ok != c.ok || ok && (n.SSID != c.ssid || n.Channel != c.ch || n.Security != c.s || n.Signal != -40 || n.Interval != 100) {
			t.Errorf("%q: %+v %v", c.b[min(36, len(c.b)):], n, ok)
		}
	}
	if s := (WPA2 | WPA3).String(); s != "WPA2/WPA3" {
		t.Error(s)
	}
}

func FuzzBeacon(f *testing.F) {
	f.Add(beacon(true, name, both))
	f.Fuzz(func(t *testing.T, b []byte) { ParseBeacon(b, 1, 0) })
}
