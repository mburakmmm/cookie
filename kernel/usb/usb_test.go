package usb

import (
	"encoding/hex"
	"fmt"
	"strings"
	"testing"

	"cookie/kernel/hid"
)

func unhex(s string) []byte {
	b, err := hex.DecodeString(strings.ReplaceAll(s, " ", ""))
	if err != nil {
		panic(err)
	}
	return b
}

// The boot keyboard and mouse of HID 1.11 appendix B, a mouse with numbered
// reports, 12-bit axes and a wheel, and a volume key.
var (
	keyboardDesc = unhex("05 01 09 06 a1 01 05 07 19 e0 29 e7 15 00 25 01 75 01 95 08 81 02 95 01 75 08 81 01 95 05 75 01 05 08 19 01 29 05 91 02 95 01 75 03 91 01 95 06 75 08 15 00 25 65 05 07 19 00 29 65 81 00 c0")
	mouseDesc    = unhex("05 01 09 02 a1 01 85 02 09 01 a1 00 05 09 19 01 29 05 15 00 25 01 95 05 75 01 81 02 95 01 75 03 81 01 05 01 09 30 09 31 16 01 f8 26 ff 07 75 0c 95 02 81 06 09 38 15 81 25 7f 75 08 95 01 81 06 c0 c0" +
		"05 0c 09 01 a1 01 85 03 15 00 26 ff 03 19 00 2a ff 03 75 10 95 01 81 00 c0")
)

func reports(desc []byte, in ...string) string {
	var s strings.Builder
	h := &hidDev{old: map[*hid.Field][]int32{}, emit: func(t, c uint16, v int32) {
		if t != evMsc {
			fmt.Fprintf(&s, "%d/%d/%d ", t, c, v)
		}
	}}
	parsed := hid.Parse(desc)
	h.fields, h.numbered = parsed.Fields, parsed.Numbered
	for i := range h.fields {
		h.old[&h.fields[i]] = make([]int32, h.fields[i].Count)
	}
	for _, r := range in {
		h.report(unhex(r))
	}
	return strings.TrimSpace(s.String())
}

func TestReports(t *testing.T) {
	for _, c := range []struct {
		desc []byte
		in   []string
		want string
	}{
		{keyboardDesc, []string{"02 00 04 00 00 00 00 00", "00 00 05 04 00 00 00 00", "00 00 00 00 00 00 00 00"},
			"1/42/1 1/30/1 0/0/0 1/42/0 1/48/1 0/0/0 1/48/0 1/30/0 0/0/0"},
		{keyboardDesc, []string{"00 00 04 00 00 00 00 00", "00 00 01 01 01 01 01 01", "00 00 04 00 00 00 00 00"}, "1/30/1 0/0/0 0/0/0 0/0/0"}, // too many keys: nothing changes
		{keyboardDesc, []string{"00 00"}, "0/0/0"}, // cut short
		{mouseDesc, []string{"02 01 ff 0f 00 01", "02 00 01 f8 7f ff"}, "1/272/1 2/0/-1 2/1/0 2/8/1 2/11/120 0/0/0 1/272/0 2/0/-2047 2/1/2047 2/8/-1 2/11/-120 0/0/0"},
		{mouseDesc, []string{"03 e9 00", "03 00 00", "04 01", ""}, "1/115/1 0/0/0 1/115/0 0/0/0"},
	} {
		if got := reports(c.desc, c.in...); got != c.want {
			t.Errorf("%v:\n%s\nnot\n%s", c.in, got, c.want)
		}
	}
}

func TestConfig(t *testing.T) {
	c := parseConfig(unhex("09 02 00 00 01 01 00 80 00  09 04 00 00 01 03 01 01 00  09 21 11 01 00 01 22 3f 00  07 05 81 03 08 00 0a" +
		"09 04 01 00 02 08 06 50 00  07 05 82 02 00 04 00  06 30 0f 00 00 00  07 05 02 02 00 04 00  09 04 01 01 01 08 06 62 00  07 05 83 02 00 04 00  05 01"))
	if len(c) != 3 || c[2].Setting != 1 || len(c[0].Extra) != 9 || len(c[0].Endpoints) != 1 || c[0].Endpoints[0].Interval != 10 || len(c[1].Endpoints) != 2 || c[1].Endpoints[0].Burst != 15 || c[1].Endpoints[1].Address != 2 || c[1].Endpoints[1].MaxPacket != 1024 {
		t.Errorf("%+v", c)
	}
}

// Descriptors and reports come from whatever is plugged in.
func FuzzDescriptors(f *testing.F) {
	f.Add(keyboardDesc, []byte("\x02\x00\x04\x00\x00\x00\x00\x00"))
	f.Add(mouseDesc, []byte("\x02\x01\xff\x0f\x00\x01"))
	f.Fuzz(func(t *testing.T, desc, rep []byte) {
		parseConfig(desc)
		h := &hidDev{old: map[*hid.Field][]int32{}, emit: func(uint16, uint16, int32) {}}
		parsed := hid.Parse(desc)
		h.fields, h.numbered = parsed.Fields, parsed.Numbered
		for i := range h.fields {
			h.fields[i].Resolution()
			h.old[&h.fields[i]] = make([]int32, h.fields[i].Count)
		}
		if h.longest() > 4096 {
			t.Error("a report too long")
		}
		h.report(rep)
		h.report(rep[:len(rep)/2])
	})
}
