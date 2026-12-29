package linux

import (
	"time"

	"cookie/shim"
)

// /dev/rtc0 (char 252:0 on Linux arm64 virt, here the rtc class major
// 253): the QEMU virt PL031. The PL031 counts whole seconds and has no
// alarm interrupt wired here, so only the read/set-time ioctls are
// provided; the alarm, periodic and update interrupts (RTC_AIE_ON,
// RTC_UIE_ON, RTC_ALM_*, RTC_IRQP_*, reading for interrupts) return
// ENOTTY / EINVAL as an RTC without those features does on Linux
// (rtc-pl031 without an IRQ clears RTC_FEATURE_ALARM). hwclock uses
// RTC_RD_TIME / RTC_SET_TIME and, when the update interrupt is missing,
// falls back to polling for the second change, which it handles.

const (
	rtcMajor   = 253
	rtcRdTime  = 0x80247009 // _IOR('p', 0x09, struct rtc_time)
	rtcSetTime = 0x4024700a // _IOW('p', 0x0a, struct rtc_time)
	rtcTimeLen = 36         // 9 ints
)

type rtcDev struct{}

func openRTC() (chardev, int64) {
	if _, ok := shim.RTCRead(); !ok {
		return nil, -ENODEV
	}
	return rtcDev{}, 0
}

func (rtcDev) read(k *Kernel, t *Thread, f *openFile, buf, n uint64) int64 {
	return -EINVAL // no interrupts to report
}
func (rtcDev) write(k *Kernel, t *Thread, f *openFile, buf, n uint64) int64 { return -EINVAL }
func (rtcDev) ready() uint32                                                { return 0 }
func (rtcDev) seekable() bool                                               { return false }

func (rtcDev) ioctl(k *Kernel, t *Thread, f *openFile, cmd uint32, arg uint64) int64 {
	switch cmd {
	case rtcRdTime:
		s, ok := shim.RTCRead()
		if !ok {
			return -ENODEV
		}
		tm := time.Unix(int64(s), 0).UTC()
		var b [rtcTimeLen]byte
		for i, v := range []int{tm.Second(), tm.Minute(), tm.Hour(), tm.Day(), int(tm.Month()) - 1,
			tm.Year() - 1900, int(tm.Weekday()), tm.YearDay() - 1, 0} {
			put32(b[i*4:], uint32(int32(v)))
		}
		if k.copyOutLocked(t.p, arg, b[:]) != nil {
			return -EFAULT
		}
		return 0
	case rtcSetTime:
		if !t.cred.can(capSysTime) {
			return -EACCES // CAP_SYS_TIME (rtc_dev_ioctl returns EACCES)
		}
		var b [rtcTimeLen]byte
		if k.copyInLocked(t.p, arg, b[:]) != nil {
			return -EFAULT
		}
		v := func(i int) int { return int(int32(le32(b[i*4:]))) }
		sec, min, hour, mday, mon, year := v(0), v(1), v(2), v(3), v(4), v(5)+1900
		// rtc_valid_tm: fields in range and the day within its month.
		if year < 1970 || mon < 0 || mon > 11 || mday < 1 || hour < 0 || hour > 23 ||
			min < 0 || min > 59 || sec < 0 || sec > 59 ||
			mday > time.Date(year, time.Month(mon+2), 0, 0, 0, 0, 0, time.UTC).Day() {
			return -EINVAL
		}
		u := time.Date(year, time.Month(mon+1), mday, hour, min, sec, 0, time.UTC).Unix()
		if u > 1<<32-1 {
			return -ERANGE // the PL031 counter is 32 bits (range_max)
		}
		if !shim.RTCWrite(uint32(u)) {
			return -ENODEV
		}
		return 0
	}
	return -ENOTTY
}
