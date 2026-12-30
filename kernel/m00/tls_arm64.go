package main

import (
	"cookie/shim"
	"fmt"
	"runtime"
	"sync/atomic"
	"unsafe"
)

const (
	sigPrivileged = 4  // SIGILL: what a privileged instruction earns a program
	regSpinLast   = 26 // regSpin loads seed+2 to seed+this (without 18)
	sysGetrandom  = 278
)

// testArchFault: an atomic access crossing a 16-byte boundary: alignment
// fault -> SIGBUS. catch gives the address the panic names.
func testArchFault(catch func(func()) (uintptr, error)) {
	buf := make([]byte, 64)
	mis := (uintptr(unsafe.Pointer(&buf[0]))+15)&^15 + 14
	addr, err := catch(func() { atomic.AddUint32((*uint32)(unsafe.Pointer(mis)), 1) })
	check("sigbus-align-addr", addr == mis, fmt.Sprintf("misaligned atomic: %v", err))
	runtime.KeepAlive(buf)
}

// lockedCalls take the shim's lock (testAsyncPreempt).
var lockedCalls = []func(){func() { shim.Snapshot() }}
