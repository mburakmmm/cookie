// Package virtio is the way to virtio devices (transport.go: virtio-mmio version 2
// and PCI) and a driver for one virtio-rng (entropy, device ID 4) request queue,
// driven by polling. It is the M01 entropy source for CPUs without FEAT_RNG
// (e.g. QEMU HVF on Apple Silicon); the general VirtIO device core is M06.
// All functions are nosplit and allocation-free (trap-context safe). Memory
// for the queue and buffer is supplied by the caller as (VA, PA) pairs of
// normal cacheable RAM; QEMU's virtio-mmio devices are DMA-coherent.
package virtio

import (
	"unsafe"

	"cookie/arch/arm64"
)

const (
	regMagic          = 0x000
	regVersion        = 0x004
	regDeviceID       = 0x008
	regDeviceFeatures = 0x010
	regDevFeatSel     = 0x014
	regDriverFeatures = 0x020
	regDrvFeatSel     = 0x024
	regQueueSel       = 0x030
	regQueueNumMax    = 0x034
	regQueueNum       = 0x038
	regQueueReady     = 0x044
	regQueueNotify    = 0x050
	regStatus         = 0x070
	regQueueDescLo    = 0x080
	regQueueDescHi    = 0x084
	regQueueDriverLo  = 0x090
	regQueueDriverHi  = 0x094
	regQueueDeviceLo  = 0x0a0
	regQueueDeviceHi  = 0x0a4

	magicValue  = 0x74726976 // "virt"
	DeviceRNG   = 4
	statusAck   = 1
	statusDrv   = 2
	statusOK    = 4
	statusFeat  = 8
	statusFail  = 128
	featVersion = 1 // bit 32 = VIRTIO_F_VERSION_1, in feature word 1

	queueSize   = 4
	descWrite   = 2
	offAvail    = 64      // after 4 descriptors (16 B each)
	offUsed     = 128     // avail ring: 4 + 2*queueSize (+2 used_event)
	pollLimit   = 1 << 16 // of one Fill; the caller comes back for a slower device
	BufferBytes = 64
)

//go:nosplit
func r32(a uintptr) uint32 { return *(*uint32)(unsafe.Pointer(a)) }

//go:nosplit
func w32(a uintptr, v uint32) { *(*uint32)(unsafe.Pointer(a)) = v }

//go:nosplit
func w16(a uintptr, v uint16) { *(*uint16)(unsafe.Pointer(a)) = v }

//go:nosplit
func r16(a uintptr) uint16 { return *(*uint16)(unsafe.Pointer(a)) }

// RNG is one initialised virtio-rng device.
type RNG struct {
	t                Transport
	qVA, qPA         uintptr // one zeroed 4 KiB frame: desc | avail | used
	bufVA, bufPA     uintptr // BufferBytes of device-writable memory
	availIdx, usedIx uint16
	posted           bool // a request the device has not answered yet
	Ready            bool
}

// Probe reports the device ID at a mapped virtio-mmio window (0 = none or
// unsupported transport version).
//
//go:nosplit
func Probe(base uintptr) uint32 {
	if r32(base+regMagic) != magicValue || r32(base+regVersion) != 2 {
		return 0
	}
	return r32(base + regDeviceID)
}

// Init negotiates VIRTIO_F_VERSION_1 only and sets up request queue 0.
//
//go:nosplit
func (r *RNG) Init(t *Transport, qVA, qPA, bufVA, bufPA uintptr) bool {
	r.t, r.qVA, r.qPA, r.bufVA, r.bufPA = *t, qVA, qPA, bufVA, bufPA
	r.t.W32(regStatus, 0)
	for i := 0; i < pollLimit && r.t.R32(regStatus) != 0; i++ {
	}
	r.t.W32(regStatus, statusAck)
	r.t.W32(regStatus, statusAck|statusDrv)
	r.t.W32(regDevFeatSel, 1)
	if r.t.R32(regDeviceFeatures)&featVersion == 0 {
		r.t.W32(regStatus, statusFail)
		return false
	}
	r.t.W32(regDrvFeatSel, 1)
	r.t.W32(regDriverFeatures, featVersion)
	r.t.W32(regDrvFeatSel, 0)
	r.t.W32(regDriverFeatures, 0)
	r.t.W32(regStatus, statusAck|statusDrv|statusFeat)
	if r.t.R32(regStatus)&statusFeat == 0 {
		r.t.W32(regStatus, statusFail)
		return false
	}
	r.t.W32(regQueueSel, 0)
	if r.t.R32(regQueueReady) != 0 || r.t.R32(regQueueNumMax) < queueSize {
		r.t.W32(regStatus, statusFail)
		return false
	}
	r.t.W32(regQueueNum, queueSize)
	desc, avail, used := uint64(qPA), uint64(qPA+offAvail), uint64(qPA+offUsed)
	r.t.W32(regQueueDescLo, uint32(desc))
	r.t.W32(regQueueDescHi, uint32(desc>>32))
	r.t.W32(regQueueDriverLo, uint32(avail))
	r.t.W32(regQueueDriverHi, uint32(avail>>32))
	r.t.W32(regQueueDeviceLo, uint32(used))
	r.t.W32(regQueueDeviceHi, uint32(used>>32))
	r.t.W32(regQueueReady, 1)
	r.t.W32(regStatus, statusAck|statusDrv|statusFeat|statusOK)
	r.Ready = r.t.R32(regStatus)&statusFail == 0
	return r.Ready
}

// Fill requests up to BufferBytes of entropy and returns the device-written
// buffer VA and length. 0 means no answer yet (or a failed device): the
// request stays with the device and the next Fill waits for the same one. A
// second request for the same buffer would let a late answer pass for a new
// one, with a buffer that was already used.
//
//go:nosplit
func (r *RNG) Fill() (uintptr, int) {
	if !r.Ready {
		return 0, 0
	}
	if !r.posted {
		d := r.qVA // descriptor 0: {addr u64, len u32, flags u16, next u16}
		*(*uint64)(unsafe.Pointer(d)) = uint64(r.bufPA)
		w32(d+8, BufferBytes)
		w16(d+12, descWrite)
		w16(d+14, 0)
		w16(r.qVA+offAvail+4+uintptr(r.availIdx%queueSize)*2, 0) // ring entry -> desc 0
		arm64.DSBSY()
		r.availIdx++
		w16(r.qVA+offAvail+2, r.availIdx)
		arm64.DSBSY()
		r.t.W32(regQueueNotify, 0)
		r.posted = true
	}
	for i := 0; i < pollLimit; i++ {
		if r16(r.qVA+offUsed+2) != r.usedIx {
			arm64.DSBSY()
			e := r.qVA + offUsed + 4 + uintptr(r.usedIx%queueSize)*8
			n := int(r32(e + 4))
			r.usedIx++
			r.posted = false
			if n > BufferBytes {
				n = BufferBytes
			}
			return r.bufVA, n
		}
	}
	return 0, 0
}
