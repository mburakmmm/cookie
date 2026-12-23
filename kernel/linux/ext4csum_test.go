package linux

import "testing"

// The kernel's crc32c with seed ~0, inverted, is standard CRC-32C.
func TestCRC32C(t *testing.T) {
	if got := ^crc32cRaw(^uint32(0), []byte("123456789")); got != 0xe3069283 {
		t.Fatalf("crc32c check value %#x", got)
	}
	// Chaining equals one pass.
	a := crc32cRaw(crc32cRaw(7, []byte("abc")), []byte("def"))
	if b := crc32cRaw(7, []byte("abcdef")); a != b {
		t.Fatalf("chained %#x, one pass %#x", a, b)
	}
}
