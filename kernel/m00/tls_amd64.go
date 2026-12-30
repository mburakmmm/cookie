package main

import (
	"fmt"
	"unsafe"

	"cookie/arch"
	"cookie/shim"
)

const (
	sigPrivileged = 11 // SIGSEGV: what a privileged instruction earns a program
	regSpinLast   = 12 // regSpin loads seed+2 to seed+this
	sysGetrandom  = 318
)

// hasAVX has fpSpin keep values in the upper halves of the registers too.
var hasAVX = func() bool {
	_, _, c, _ := arch.CPUID(1, 0)
	return c>>28&1 != 0
}()

// testArchFault: an access to an address that is not canonical: #GP ->
// SIGSEGV that names no address, as on Linux. (Misaligned atomics, arm64's
// test here, are no fault on x86.) catch gives the address the panic names.
func testArchFault(catch func(func()) (uintptr, error)) {
	addr, err := catch(func() { _ = *(*uint64)(unsafe.Pointer(uintptr(0x1234_5678_9abc_def0))) })
	check("sigsegv-noncanonical", addr == 0, fmt.Sprintf("read of 0x123456789abcdef0: %v", err))
}

// lockedCalls take the shim's lock (testAsyncPreempt).
var lockedCalls = []func(){func() { shim.FirmwareLock() }, func() { shim.Snapshot() }}
