package touchpad

import (
	"fmt"
	"runtime"
	"time"
)

// The I2C controller, a DesignWare APB I2C (Synopsys) as AMD builds it in:
// ACPI name AMDI0010, 150 MHz. Used as the only master, without its
// interrupt: a report takes less than half a millisecond.

const (
	icCon, icTar, icData           = 0x00, 0x04, 0x10
	icFastHigh, icFastLow          = 0x1c, 0x20
	icMask, icRaw                  = 0x30, 0x34
	icClear, icClearAbort          = 0x40, 0x54
	icEnable, icStatus             = 0x6c, 0x70
	icHold, icAbortSource          = 0x7c, 0x80
	icEnabled, icSpike             = 0x9c, 0xa0
	icParam, icType                = 0xf4, 0xfc
	icMagic                        = 0x44570140
	conMaster, conFast, conRestart = 1 << 0, 2 << 1, 1 << 5
	conNoSlave                     = 1 << 6
	dataRead, dataStop, dataAgain  = 1 << 8, 1 << 9, 1 << 10
	statTxRoom, statRx, statBusy   = 1 << 1, 1 << 3, 1 << 5
	rawAbort, rawStop              = 1 << 6, 1 << 9

	// At 150 MHz: SCL high for 0.6 µs and 0.3 µs of fall, low for 1.3 µs and
	// 0.3 µs (the I2C specification's fast mode), as the databook reckons it.
	fastHigh, fastLow = 132, 239
	holdDefault       = 1<<16 | 48 // SDA held 0.32 µs after SCL falls
	byteTime          = 9 * time.Second / 400000
)

// regs are a device's registers.
type regs interface {
	rd(r uintptr) uint32
	wr(r uintptr, v uint32)
}

type designware struct {
	r     regs
	depth int
}

func openI2C(r regs) (*designware, error) {
	if t := r.rd(icType); t != icMagic {
		return nil, fmt.Errorf("the I2C controller does not answer (%#x)", t)
	}
	b := &designware{r: r, depth: int(r.rd(icParam)>>8&0xff) + 1}
	return b, b.off()
}

func (b *designware) off() error {
	b.r.wr(icEnable, 0)
	for t := time.Now(); b.r.rd(icEnabled)&1 != 0; time.Sleep(50 * time.Microsecond) {
		if time.Since(t) > 20*time.Millisecond {
			return fmt.Errorf("the I2C controller does not stop")
		}
	}
	return nil
}

// transfer writes w to the device at addr and then reads r from it, in one go.
func (b *designware) transfer(addr uint16, w, r []byte) error {
	n := len(w) + len(r)
	if n == 0 {
		return nil
	}
	if err := b.off(); err != nil {
		return err
	}
	for _, v := range [][2]uint32{{icCon, conMaster | conFast | conRestart | conNoSlave}, {icTar, uint32(addr)},
		{icFastHigh, fastHigh}, {icFastLow, fastLow}, {icMask, 0}} {
		b.r.wr(uintptr(v[0]), v[1])
	}
	if b.r.rd(icHold)&0xffff == 0 {
		b.r.wr(icHold, holdDefault)
	}
	b.r.wr(icEnable, 1)
	b.r.rd(icClear)
	sent, got := 0, 0
	limit := time.Duration(n+2)*byteTime*4 + 50*time.Millisecond // it may hold the clock to think
	for start := time.Now(); ; {
		for sent < n && b.r.rd(icStatus)&statTxRoom != 0 && sent-len(w)-got < b.depth {
			v := uint32(0)
			if sent < len(w) {
				v = uint32(w[sent])
			} else if v = dataRead; sent == len(w) && sent > 0 {
				v |= dataAgain
			}
			if sent == n-1 {
				v |= dataStop
			}
			b.r.wr(icData, v)
			sent++
		}
		if raw := b.r.rd(icRaw); raw&rawAbort != 0 {
			why := b.r.rd(icAbortSource)
			b.r.rd(icClearAbort)
			b.off()
			return fmt.Errorf("I2C device %#x does not take part (%#x)", addr, why)
		} else if sent == n && raw&rawStop != 0 {
			for got < len(r) && b.r.rd(icStatus)&statRx != 0 {
				r[got] = byte(b.r.rd(icData))
				got++
			}
			if err := b.off(); err != nil || got == len(r) {
				return err
			}
			return fmt.Errorf("I2C device %#x: %d bytes of %d", addr, got, len(r))
		}
		for got < len(r) && b.r.rd(icStatus)&statRx != 0 {
			r[got] = byte(b.r.rd(icData))
			got++
		}
		if time.Since(start) > limit {
			b.r.wr(icEnable, 3) // gives the bus back first
			time.Sleep(100 * time.Microsecond)
			b.off()
			return fmt.Errorf("I2C device %#x: no end after %d of %d bytes", addr, sent, n)
		}
		if sent == n {
			rest := n + 1
			if got > 0 {
				rest = len(r) - got + 1
			}
			time.Sleep(max(time.Duration(rest)*byteTime/2, 20*time.Microsecond))
		} else {
			runtime.Gosched()
		}
	}
}
