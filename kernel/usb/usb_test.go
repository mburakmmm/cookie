package usb

import (
	"encoding/hex"
	"strings"
	"testing"
)

func unhex(s string) []byte {
	b, err := hex.DecodeString(strings.ReplaceAll(s, " ", ""))
	if err != nil {
		panic(err)
	}
	return b
}

func TestConfig(t *testing.T) {
	c := parseConfig(unhex("09 02 00 00 01 01 00 80 00  09 04 00 00 01 03 01 01 00  09 21 11 01 00 01 22 3f 00  07 05 81 03 08 00 0a" +
		"09 04 01 00 02 08 06 50 00  07 05 82 02 00 04 00  06 30 0f 00 00 00  07 05 02 02 00 04 00  09 04 01 01 01 08 06 62 00  07 05 83 02 00 04 00  05 01"))
	if len(c) != 3 || c[2].Setting != 1 || len(c[0].Extra) != 9 || len(c[0].Endpoints) != 1 || c[0].Endpoints[0].Interval != 10 || len(c[1].Endpoints) != 2 || c[1].Endpoints[0].Burst != 15 || c[1].Endpoints[1].Address != 2 || c[1].Endpoints[1].MaxPacket != 1024 {
		t.Errorf("%+v", c)
	}
}

// Descriptors and reports come from whatever is plugged in.
func FuzzConfig(f *testing.F) {
	f.Add(unhex("09 02 00 00 01 01 00 80 00  09 04 00 00 01 03 01 01 00  09 21 11 01 00 01 22 3f 00  07 05 81 03 08 00 0a"))
	f.Fuzz(func(t *testing.T, desc []byte) { parseConfig(desc) })
}
