package amdfch

import (
	"testing"
	"unsafe"
)

// Registers that are plain memory: what is written there and what is asked.
func TestRegisters(t *testing.T) {
	r := new([Size / 4]uint32)
	d := Dev(unsafe.Pointer(r))
	r[regDecode/4] = 0x03000b10 | 3<<26 // switched off, no decoding
	r[regReset/4] = resetWDT | 1<<16 | 0x0800
	r[regCtl/4] = 0
	expired, ok := d.Init()
	if !expired || !ok {
		t.Fatalf("Init: expired %v, ok %v", expired, ok)
	}
	if got := r[regDecode/4]; got != 0x03000b90 {
		t.Errorf("PMx00 = %#x", got)
	}
	if got := r[regReset/4]; got != resetWDT|0x0800 {
		t.Errorf("PMxC0 = %#x: only this timer's flag is to be cleared", got)
	}
	if r[regCtl/4]&ctlRun != 0 {
		t.Error("runs after Init")
	}
	d.Start(60)
	if r[regCount/4] != 60 || r[regCtl/4] != ctlRun|ctlTrigger {
		t.Errorf("Start: count %d, control %#x", r[regCount/4], r[regCtl/4])
	}
	d.Stop()
	if r[regCtl/4]&ctlRun != 0 {
		t.Error("runs after Stop")
	}
	r[regReset/4] = 1 << 19 // a normal restart
	if expired, ok = d.Init(); expired || !ok {
		t.Errorf("after a normal restart: expired %v, ok %v", expired, ok)
	}
}

func TestNone(t *testing.T) {
	r := new([Size / 4]uint32)
	d := Dev(unsafe.Pointer(r))
	r[regCtl/4] = ctlDisabled
	if _, ok := d.Init(); ok {
		t.Error("a disabled timer is taken for one that works")
	}
	for i := range r {
		r[i] = 0xffffffff
	}
	if _, ok := d.Init(); ok {
		t.Error("no chip is taken for one")
	}
	if r[regDecode/4] != 0xffffffff {
		t.Error("written where nothing answers")
	}
}
