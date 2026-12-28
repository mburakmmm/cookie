package touchpad

import (
	"errors"
	"fmt"
	"time"
)

// HID over I2C (Microsoft's protocol specification 1.0): what USB does with
// endpoints and control requests, over registers of the device.

type transferer interface {
	transfer(addr uint16, w, r []byte) error
}

type hidI2C struct {
	bus       transferer
	addr      uint16
	report    uint16 // registers
	command   uint16
	data      uint16
	reportLen uint16
	maxInput  uint16
	vendor    uint16
	product   uint16
	version   uint16
}

const (
	cmdReset, cmdGet, cmdSet, cmdPower = 1, 2, 3, 8
	kindFeature                        = 3
)

// openHID reads the HID descriptor.
func openHID(bus transferer, addr, reg uint16) (*hidI2C, error) {
	b := make([]byte, 30)
	if err := bus.transfer(addr, []byte{byte(reg), byte(reg >> 8)}, b); err != nil {
		return nil, err
	}
	v := func(i int) uint16 { return le.Uint16(b[2*i:]) }
	h := &hidI2C{bus: bus, addr: addr, reportLen: v(2), report: v(3), maxInput: v(5), command: v(8), data: v(9), vendor: v(10), product: v(11), version: v(12)}
	if v(0) != 30 || v(1) != 0x100 || h.reportLen == 0 || h.reportLen > 4096 || h.maxInput < 3 || h.maxInput > 4096 {
		return nil, fmt.Errorf("I2C device %#x is no HID device (% x)", addr, b[:8])
	}
	return h, nil
}

func (h *hidI2C) do(op byte, kind, id byte, more ...byte) []byte {
	low := kind<<4 | min(id, 15)
	w := []byte{byte(h.command), byte(h.command >> 8), low, op}
	if id >= 15 {
		w = append(w, id)
	}
	return append(w, more...)
}

// start wakes the device up, resets it and returns its report descriptor.
func (h *hidI2C) start() ([]byte, error) {
	if err := h.bus.transfer(h.addr, h.do(cmdPower, 0, 0), nil); err != nil {
		return nil, err
	}
	time.Sleep(60 * time.Millisecond)
	if err := h.bus.transfer(h.addr, h.do(cmdReset, 0, 0), nil); err != nil {
		return nil, err
	}
	time.Sleep(100 * time.Millisecond) // (it says so with an empty report, which nobody waits for)
	b := make([]byte, h.reportLen)
	return b, h.bus.transfer(h.addr, []byte{byte(h.report), byte(h.report >> 8)}, b)
}

// input reads a report with its number; nil: it had nothing to say. Only for
// when it interrupts.
func (h *hidI2C) input() ([]byte, error) {
	b := make([]byte, h.maxInput)
	if err := h.bus.transfer(h.addr, nil, b); err != nil {
		return nil, err
	}
	n := le.Uint16(b)
	if n == 0 || n == 0xffff {
		return nil, nil
	}
	if n < 2 || int(n) > len(b) {
		return nil, fmt.Errorf("a report of %d bytes, longer than %d", n, len(b))
	}
	return b[2:n], nil
}

// feature reads feature report id of n bytes, without its number.
func (h *hidI2C) feature(id byte, n int) ([]byte, error) {
	b := make([]byte, 2+1+n)
	if err := h.bus.transfer(h.addr, h.do(cmdGet, kindFeature, id, byte(h.data), byte(h.data>>8)), b); err != nil {
		return nil, err
	}
	if got := int(le.Uint16(b)); got < len(b) || b[2] != id {
		return nil, errors.New("another report than the one asked for")
	}
	return b[3:], nil
}

func (h *hidI2C) setFeature(id byte, v []byte) error {
	w := h.do(cmdSet, kindFeature, id, byte(h.data), byte(h.data>>8), byte(3+len(v)), byte((3+len(v))>>8), id)
	return h.bus.transfer(h.addr, append(w, v...), nil)
}
