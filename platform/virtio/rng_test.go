package virtio

import (
	"testing"
	"unsafe"
)

// A device that answers late: Fill gives up for now, leaves the one request
// with the device, and every answer is handed out once.
func TestFillLateAnswer(t *testing.T) {
	regs, q, buf := make([]uint64, 64), make([]uint64, 512), make([]byte, BufferBytes)
	va := func(p unsafe.Pointer) uintptr { return uintptr(p) }
	r := &RNG{t: Transport{mmio: va(unsafe.Pointer(&regs[0]))}, qVA: va(unsafe.Pointer(&q[0])), bufVA: va(unsafe.Pointer(&buf[0])), Ready: true}
	used := uint16(0)
	answer := func() { // the device completes one request
		w32(r.qVA+offUsed+4+uintptr(used%queueSize)*8+4, BufferBytes)
		used++
		w16(r.qVA+offUsed+2, used)
	}
	requests := func() uint16 { return r16(r.qVA + offAvail + 2) }
	for round := uint16(1); round <= 6; round++ {
		for i := 0; i < 3; i++ {
			if _, n := r.Fill(); n != 0 {
				t.Fatalf("round %d: %d bytes without an answer", round, n)
			}
			if requests() != round {
				t.Fatalf("round %d: %d requests", round, requests())
			}
		}
		answer()
		if a, n := r.Fill(); n != BufferBytes || a != r.bufVA {
			t.Fatalf("round %d: %d bytes after the answer", round, n)
		}
		if requests() != round {
			t.Fatalf("round %d: taking the answer sent request %d", round, requests())
		}
	}
}
