// Package pc contains the devices every x86-64 PC has at fixed I/O ports or
// at ports ACPI names: the 16550 console, the CMOS clock, the ACPI power
// management timer, power-off and reset. All functions are nosplit and
// allocation-free (trap-context safe).
package pc

import (
	"cookie/arch"
	"cookie/platform/acpi"
)

// 16550 registers, from the base port.
const (
	uartData = 0
	uartIER  = 1
	uartLSR  = 5
	lsrDR    = 1 << 0
	lsrTHRE  = 1 << 5
	ierRx    = 1 << 0

	// UARTISALine is the ISA interrupt line of the first port.
	UARTISALine = 4
	uartSpins   = 1 << 20
)

// UARTPutc writes one byte (polled). A port without a device never says it
// is ready: then the byte is lost, not the machine, and the result is false.
//
//go:nosplit
func UARTPutc(base uint16, c byte) bool {
	i := 0
	for ; i < uartSpins && arch.In8(base+uartLSR)&lsrTHRE == 0; i++ {
	}
	arch.Out8(base+uartData, c)
	return i < uartSpins
}

// UARTPresent: some device answers at base.
//
//go:nosplit
func UARTPresent(base uint16) bool { return arch.In8(base+uartLSR) != 0xff }

//go:nosplit
func UARTGetc(base uint16) (byte, bool) {
	if s := arch.In8(base + uartLSR); s&lsrDR == 0 || s == 0xff {
		return 0, false
	}
	return arch.In8(base + uartData), true
}

// UARTSetRxIRQ enables or masks the receive interrupt.
//
//go:nosplit
func UARTSetRxIRQ(base uint16, on bool) {
	v := uint8(0)
	if on {
		v = ierRx
	}
	arch.Out8(base+uartIER, v)
}

// ---------------------------------------------------------------------------
// CMOS clock (MC146818)
// ---------------------------------------------------------------------------

const (
	cmosIndex = 0x70
	cmosData  = 0x71
	rtcUIP    = 1 << 7 // status A: an update is in progress
	rtcSet    = 1 << 7 // status B: updates stopped
	rtcBinary = 1 << 2
	rtc24h    = 1 << 1
)

//go:nosplit
func cmos(i uint8) uint8 { arch.Out8(cmosIndex, i|0x80); return arch.In8(cmosData) }

//go:nosplit
func cmosSet(i, v uint8) { arch.Out8(cmosIndex, i|0x80); arch.Out8(cmosData, v) }

type clock struct{ s, m, h, day, mon, year, cent uint8 }

//go:nosplit
func readClock(c *clock, century uint8) {
	for i := 0; i < 1<<20 && cmos(0x0a)&rtcUIP != 0; i++ {
	}
	c.s, c.m, c.h, c.day, c.mon, c.year = cmos(0), cmos(2), cmos(4), cmos(7), cmos(8), cmos(9)
	c.cent = 0
	if century != 0 {
		c.cent = cmos(century)
	}
}

//go:nosplit
func bcd(v uint8) uint8 { return v&15 + v>>4*10 }

//go:nosplit
func toBCD(v uint8) uint8 { return v/10<<4 | v%10 }

// RTCSeconds is the clock (UTC) in seconds since the epoch; false: there is
// none, or it holds nonsense. century is the CMOS index of the century (0:
// the years are those of 1970-2069).
//
//go:nosplit
func RTCSeconds(century uint8) (uint64, bool) {
	var a, b clock
	readClock(&a, century)
	for i := 0; ; i++ { // two equal readings: no update came between
		readClock(&b, century)
		if a == b {
			break
		}
		if a = b; i > 100 {
			return 0, false
		}
	}
	st := cmos(0x0b)
	pm := a.h&0x80 != 0
	a.h &= 0x7f
	if st&rtcBinary == 0 {
		a.s, a.m, a.h, a.day, a.mon, a.year, a.cent = bcd(a.s), bcd(a.m), bcd(a.h), bcd(a.day), bcd(a.mon), bcd(a.year), bcd(a.cent)
	}
	if st&rtc24h == 0 {
		a.h %= 12
		if pm {
			a.h += 12
		}
	}
	y := uint64(a.year)
	switch {
	case a.cent >= 19 && a.cent < 30:
		y += uint64(a.cent) * 100
	case y < 70:
		y += 2000
	default:
		y += 1900
	}
	if a.s > 60 || a.m > 59 || a.h > 23 || a.day < 1 || a.day > 31 || a.mon < 1 || a.mon > 12 || y < 1970 {
		return 0, false
	}
	return days(y, uint64(a.mon), uint64(a.day))*86400 + uint64(a.h)*3600 + uint64(a.m)*60 + uint64(a.s), true
}

// days since 1970-01-01 of a date of the Gregorian calendar.
//
//go:nosplit
func days(y, m, d uint64) uint64 {
	if m <= 2 { // the year begins in March: the leap day is its last
		y--
		m += 12
	}
	return 365*y + y/4 - y/100 + y/400 + (153*(m-3)+2)/5 + d - 1 - 719468
}

// RTCSet sets the clock.
//
//go:nosplit
func RTCSet(sec uint64, century uint8) {
	dn, r := sec/86400, sec%86400
	// The date of a day number (the inverse of days).
	z := dn + 719468
	era := z / 146097
	doe := z - era*146097
	yoe := (doe - doe/1460 + doe/36524 - doe/146096) / 365
	doy := doe - (365*yoe + yoe/4 - yoe/100)
	mp := (5*doy + 2) / 153
	d := uint8(doy - (153*mp+2)/5 + 1)
	y := yoe + era*400
	mon := uint8(mp + 3)
	if mon > 12 {
		mon -= 12
		y++
	}
	c := clock{uint8(r % 60), uint8(r / 60 % 60), uint8(r / 3600), d, mon, uint8(y % 100), uint8(y / 100)}
	st := cmos(0x0b)
	if st&rtcBinary == 0 {
		c = clock{toBCD(c.s), toBCD(c.m), toBCD(c.h), toBCD(c.day), toBCD(c.mon), toBCD(c.year), toBCD(c.cent)}
	}
	cmosSet(0x0b, st|rtcSet|rtc24h)
	cmosSet(0, c.s)
	cmosSet(2, c.m)
	cmosSet(4, c.h)
	cmosSet(7, c.day)
	cmosSet(8, c.mon)
	cmosSet(9, c.year)
	if century != 0 {
		cmosSet(century, c.cent)
	}
	cmosSet(0x0b, st&^rtcSet|rtc24h)
}

// ---------------------------------------------------------------------------
// ACPI fixed hardware
// ---------------------------------------------------------------------------

const (
	// PMTimerHz is the power management timer's frequency.
	PMTimerHz = 3579545
	sciEnable = 1 << 0
	slpEnable = 1 << 13
)

// PMTimer waits until n ticks of the timer at port have passed; it returns
// how many did, 0 if the timer does not run. (24 bits: at most 2^23.)
//
//go:nosplit
func PMTimer(port uint16, n uint32) uint32 {
	t0 := arch.In32(port)
	for i := 0; i < 1<<28; i++ {
		if d := (arch.In32(port) - t0) & 0xffffff; d >= n {
			return d
		}
	}
	return 0
}

// ACPIMode takes the power hardware over from the firmware, if it has it
// still; false: it does not let go.
//
//go:nosplit
func ACPIMode(f *acpi.FADT) bool {
	if arch.In16(f.PM1aCnt)&sciEnable == 0 && f.SMICmd != 0 && f.Enable != 0 {
		arch.Out8(f.SMICmd, f.Enable)
		for i := 0; i < 1<<20 && arch.In16(f.PM1aCnt)&sciEnable == 0; i++ {
		}
	}
	return arch.In16(f.PM1aCnt)&sciEnable != 0
}

// powerButton is the button's bit in the status and enable registers.
const powerButton = 1 << 8

// ButtonOn makes the chipset note presses of the power button. The interrupt
// this asks for (SCI) stays masked: ButtonPressed has to be asked.
//
//go:nosplit
func ButtonOn(f *acpi.FADT) {
	for _, r := range [2]uint16{f.PM1aEvt, f.PM1bEvt} {
		if r != 0 {
			arch.Out16(r, powerButton) // (writing 1 clears it)
			arch.Out16(r+2, arch.In16(r+2)|powerButton)
		}
	}
}

// ButtonPressed: the button was pressed since the last call.
//
//go:nosplit
func ButtonPressed(f *acpi.FADT) (pressed bool) {
	for _, r := range [2]uint16{f.PM1aEvt, f.PM1bEvt} {
		if r != 0 {
			if s := arch.In16(r); s != 0xffff && s&powerButton != 0 {
				arch.Out16(r, powerButton)
				pressed = true
			}
		}
	}
	return pressed
}

// PowerOff enters the sleep state S5 with the types of \_S5; returns only on
// failure.
//
//go:nosplit
func PowerOff(f *acpi.FADT, a, b uint8) {
	if f.PM1aCnt == 0 {
		return
	}
	ACPIMode(f)
	const keep = 0xffff &^ (7<<10 | slpEnable)
	va := arch.In16(f.PM1aCnt)&keep | uint16(a&7)<<10
	if f.PM1bCnt != 0 {
		arch.Out16(f.PM1bCnt, arch.In16(f.PM1bCnt)&keep|uint16(b&7)<<10|slpEnable)
	}
	arch.Out16(f.PM1aCnt, va|slpEnable)
	for i := 0; i < 1<<24; i++ {
		arch.Pause()
	}
}

// Reset resets the machine: ACPI's reset register if it is a port, then the
// chipset's (0xcf9), then the keyboard controller's line. Returns only on
// failure.
//
//go:nosplit
func Reset(f *acpi.FADT) {
	if f.ResetReg != 0 && f.ResetSpace == 1 {
		arch.Out8(uint16(f.ResetReg), f.ResetValue)
		wait()
	}
	arch.Out8(0xcf9, 0x02)
	arch.Out8(0xcf9, 0x06)
	wait()
	arch.Out8(0x64, 0xfe)
	wait()
}

//go:nosplit
func wait() {
	for i := 0; i < 1<<22; i++ {
		arch.Pause()
	}
}

// DisablePIC masks both 8259s: every interrupt comes through the APICs.
//
//go:nosplit
func DisablePIC() {
	arch.Out8(0x21, 0xff)
	arch.Out8(0xa1, 0xff)
}
