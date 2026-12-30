// Package amdmic drives the microphones that are wired straight to the audio
// coprocessor ("ACP") in AMD's notebook processors Renoir, Lucienne and
// Cezanne: digital ones, of which the sound chip (kernel/hda) knows nothing.
// The coprocessor's own processor stays off; its DMA fills a ring with
// samples of 32 bits, and we look every few milliseconds how far it is.
//
// Registers and their order are from AMD's part of Sound Open Firmware
// (src/drivers/amd/renoir, BSD-3-Clause) and from the driver that loads it
// (sound/soc/sof/amd of Linux, offered under BSD-3-Clause too). Whether a
// machine has such microphones only its firmware can say (_WOV, kernel/acpi).
package amdmic

import (
	"errors"
	"fmt"
	"io"
	"sync/atomic"
	"time"
	"unsafe"

	"cookie/arch"
	"cookie/kernel/linux"
	"cookie/shim"
)

// Version is this driver's own: a change to it needs a new one
// (scripts/driver-versions.sh, CHANGELOG.md).
const Version = "0.1.0"

const (
	atuSize, atuBase, atuCtrl = 0xc00, 0xc04, 0xc40 // group 1 of the table of pages
	regReset, regControl      = 0x1000, 0x1004
	regPower, regPowerState   = 0x141c, 0x1420
	regClock                  = 0x1424
	regEnable, regDMA         = 0x2c04, 0x2c08
	regRing, regRingSize      = 0x2c0c, 0x2c10
	regPosition               = 0x2c1c // bytes since the start, the low half
	regWatermark, regFlush    = 0x2c20, 0x2c24
	regChannels, regDecimate  = 0x2c28, 0x2c2c
	regMisc, regMicClock      = 0x2c5c, 0x2c60
	table                     = 0x10000 // the coprocessor's memory, where we have the table

	tableInside = 0x02050000 // the same, as the coprocessor sees it
	window      = 0x04000000 // where it sees the pages of the table
	valid       = 1 << 31
	resetDone   = 1<<16 | 1
	running     = 1 << 1
	boost       = 2 << 3 // samples shifted up
	clock48k    = 7

	pageSize  = shim.PageSize
	ringPages = 32
	hwBytes   = ringPages * pageSize  // of frames of twice 32 bits
	frames    = hwBytes / 8           // and as many in the ring we give, of twice 16
	softPages = frames * 4 / pageSize //
	registers = table + ringPages*8   // what must be mapped
	patience  = 20 * time.Millisecond // it says it needs 2 at most
	loudest   = 40                    // steps of 1 dB, of which
	least     = 10                    // are below 0
	settle    = 4800                  // frames after the start that are not given: the microphones wake up
	slow      = 10                    // of the high-pass: about 7 Hz
	usual     = 20                    //
)

type regs interface {
	read(at uintptr) uint32
	write(at uintptr, v uint32)
}

type mmio uintptr

func (m mmio) read(at uintptr) uint32     { return arch.MMIORead32(uintptr(m) + at) }
func (m mmio) write(at uintptr, v uint32) { arch.MMIOWrite32(uintptr(m)+at, v) }

// Mic is the pair of microphones.
type Mic struct {
	r     regs
	pa    uint64
	hw    []uint32 // the DMA's ring
	soft  [][]byte
	base  uint32   // the counter at the start
	done  int      // frames of the ring taken
	quiet int      // that many more are silent
	mean  [2]int64 // of the samples, times 2^slow: they are not around 0
	gain  [2]atomic.Int32
	muted atomic.Bool
}

func open(r regs, pa uint64, ring []uint32) *Mic {
	m := &Mic{r: r, pa: pa, hw: ring}
	for range softPages {
		m.soft = append(m.soft, make([]byte, pageSize))
	}
	m.gain[0].Store(usual)
	m.gain[1].Store(usual)
	return m
}

func (m *Mic) until(at uintptr, f func(v uint32) bool) bool {
	for end := time.Now().Add(patience); ; time.Sleep(100 * time.Microsecond) {
		if f(m.r.read(at)) {
			return true
		}
		if time.Now().After(end) {
			return false
		}
	}
}

func zero(v uint32) bool { return v == 0 }

func (m *Mic) Pages() [][]byte { return m.soft }

// Start wakes the coprocessor each time from nothing: after the machine has
// slept it knows nothing any more.
func (m *Mic) Start() error {
	r := m.r
	if r.read(regPowerState) != 0 {
		r.write(regPower, 1)
		if !m.until(regPowerState, zero) {
			return errors.New("the audio coprocessor does not get power")
		}
	}
	r.write(regControl, 1)
	r.write(regReset, 1)
	if !m.until(regReset, func(v uint32) bool { return v&resetDone != 0 }) {
		return errors.New("the audio coprocessor does not reset")
	}
	r.write(regReset, 0)
	if !m.until(regReset, zero) {
		return errors.New("the audio coprocessor does not come out of reset")
	}
	r.write(regClock, 1)
	r.write(atuBase, tableInside|valid)
	r.write(atuSize, 2) // pages of 4 KiB
	for i := range uint64(ringPages) {
		at := m.pa + i*pageSize
		r.write(table+uintptr(i)*8, uint32(at))
		r.write(table+uintptr(i)*8+4, uint32(at>>32)|valid)
	}
	r.write(atuCtrl, 1) // forget the old ones
	r.write(regRing, window)
	r.write(regRingSize, hwBytes)
	r.write(regWatermark, hwBytes/2)
	r.write(regMicClock, clock48k)
	r.write(regChannels, 0) // two
	r.write(regDecimate, 2)
	r.write(regMisc, r.read(regMisc)|boost)
	r.write(regFlush, 1)
	m.base, m.done, m.quiet, m.mean = r.read(regPosition), 0, settle, [2]int64{}
	shim.Barrier()
	r.write(regEnable, 1)
	r.write(regDMA, 1)
	if !m.until(regDMA, func(v uint32) bool { return v&running != 0 }) {
		m.Stop()
		return errors.New("the microphones do not start")
	}
	if r.read(regPosition) < m.base { // it counts from 0 again
		m.base = 0
	}
	return nil
}

func (m *Mic) Stop() {
	m.r.write(regDMA, 0)
	m.until(regDMA, func(v uint32) bool { return v&running == 0 })
	m.r.write(regEnable, 0)
	m.r.write(regFlush, 1)
	m.r.write(regClock, 0)
}

// parts are 10^(n/20) for the steps, times 65536.
var parts = func() (l [loudest + 1]int64) {
	v := 65536.0
	for range least {
		v /= 1.1220184543019633
	}
	for i := range l {
		l[i] = int64(v + 0.5)
		v *= 1.1220184543019633
	}
	return
}()

// sample is one, without what is constant in it, and as loud as wanted.
func (m *Mic) sample(c int, v uint32, by int64) uint16 {
	n, k := int64(int32(v)), slow
	if m.quiet > 0 { // find it quickly
		k, by = slow-4, 0
	}
	d := n - m.mean[c]>>slow
	m.mean[c] += d << (slow - k)
	return uint16(max(-32768, min(32767, d*by>>32)))
}

// Pos brings over what came since the last time.
func (m *Mic) Pos() int {
	now := int((m.r.read(regPosition)-m.base)%hwBytes) / 8
	var by [2]int64
	if !m.muted.Load() {
		by = [2]int64{parts[m.gain[0].Load()], parts[m.gain[1].Load()]}
	}
	shim.Barrier()
	for ; m.done != now; m.done = (m.done + 1) % frames {
		b := m.soft[m.done/(pageSize/4)][m.done%(pageSize/4)*4:][:4]
		l, r := m.sample(0, m.hw[m.done*2], by[0]), m.sample(1, m.hw[m.done*2+1], by[1])
		m.quiet = max(m.quiet-1, 0)
		b[0], b[1], b[2], b[3] = byte(l), byte(l>>8), byte(r), byte(r>>8)
	}
	return now
}

func (m *Mic) controls() []*linux.SoundControl {
	below := int32(-least * 100)
	return []*linux.SoundControl{
		{Name: "Capture Volume", Count: 2, Max: loudest, TLV: []uint32{1, 8, uint32(below), 100},
			Get: func() []int { return []int{int(m.gain[0].Load()), int(m.gain[1].Load())} },
			Set: func(v []int) {
				for i := range m.gain {
					m.gain[i].Store(int32(max(0, min(v[i], loudest))))
				}
			}},
		{Name: "Capture Switch", Count: 1, Max: 1, Bool: true,
			Get: func() []int {
				if m.muted.Load() {
					return []int{0}
				}
				return []int{1}
			},
			Set: func(v []int) { m.muted.Store(v[0] == 0) }},
	}
}

// Attach is for a machine whose firmware says that it has the microphones.
func Attach(k *linux.Kernel, log io.Writer) {
	for _, d := range shim.PCIDevices() {
		if d.Vendor != 0x1022 || d.Device != 0x15e2 {
			continue
		}
		if rev := d.Config(8, 1); rev != 1 { // the others have other registers
			fmt.Fprintf(log, "[amdmic] %s: revision %#x is not supported\n", d.Name(), rev)
			return
		}
		reg, size, ok := d.Map(0)
		if !ok || size < registers {
			fmt.Fprintf(log, "[amdmic] %s: no registers\n", d.Name())
			return
		}
		pa, va := shim.DMARun(ringPages)
		if pa == 0 {
			fmt.Fprintf(log, "[amdmic] %s: no memory for the sound\n", d.Name())
			return
		}
		d.Master()
		m := open(mmio(reg), uint64(pa), unsafe.Slice((*uint32)(unsafe.Pointer(va)), hwBytes/4))
		if !k.AddMicrophone(m, m.controls()) {
			fmt.Fprintf(log, "[amdmic] %s: the sound card has a microphone of its own: not used\n", d.Name())
			return
		}
		k.UseDriver("amdmic", Version)
		fmt.Fprintf(log, "[amdmic] %s: built-in microphones\n", d.Name())
		return
	}
}
