package iwx

import (
	"bytes"
	"encoding/binary"
	"testing"
)

func record(typ uint32, d []byte) []byte {
	b := binary.LittleEndian.AppendUint32(nil, typ)
	b = append(binary.LittleEndian.AppendUint32(b, uint32(len(d))), d...)
	return append(b, make([]byte, -len(d)&3)...)
}

func words(l ...uint32) (b []byte) {
	for _, w := range l {
		b = binary.LittleEndian.AppendUint32(b, w)
	}
	return
}

func file(records ...[]byte) []byte {
	b := append(words(0, fileMagic), make([]byte, fileHeader-8)...)
	copy(b[8:], "test")
	return append(b, bytes.Join(records, nil)...)
}

func sample() []byte {
	return file(record(tlvPhy, words(0x330018)), record(tlvCapabilities, words(2, 1<<5)), record(tlvVersions, []byte{0x0d, 0x01, 14, 2}),
		record(tlvSection, words(0x404000, 1, 2)), record(0x1000008, []byte{1, 2, 3}), record(tlvSection, words(cpuSeparator, 0)),
		record(tlvSection, words(0x80404000, 3)), record(tlvSection, words(pagingSeparator, 0)), record(tlvSection, words(0x1000000, 4)))
}

func TestFirmware(t *testing.T) {
	f, err := parseFirmware(sample())
	if err != nil {
		t.Fatal(err)
	}
	if f.name != "test" || len(f.lmac) != 1 || len(f.umac) != 1 || len(f.paging) != 1 || f.lmac[0].at != 0x404000 || !bytes.Equal(f.lmac[0].data, words(1, 2)) ||
		f.phy != 0x330018 || !f.hasCap(69) || f.hasCap(68) || f.hasCap(1<<20) || f.commands[[2]uint8{1, 0x0d}] != 14 || f.notifiers[[2]uint8{1, 0x0d}] != 2 {
		t.Fatalf("%+v", f)
	}
	for name, b := range map[string][]byte{
		"empty":       nil,
		"magic":       make([]byte, 200),
		"no sections": file(),
		"one part":    file(record(tlvSection, words(1, 2))),
		"short":       file(record(tlvSection, []byte{1, 2})),
		"too large":   file(record(tlvSection, make([]byte, maxSection+5))),
		"parts":       file(bytes.Repeat(record(tlvSection, words(cpuSeparator)), 3)),
		"length":      file(words(tlvSection, 1<<31)),
	} {
		if _, err := parseFirmware(b); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
	b := sample()
	for n := range b {
		parseFirmware(b[:n]) // (must not panic)
	}
}

func FuzzFirmware(f *testing.F) {
	f.Add(sample())
	f.Fuzz(func(t *testing.T, b []byte) { parseFirmware(b) })
}
