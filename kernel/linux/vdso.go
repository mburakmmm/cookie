package linux

import (
	"sync/atomic"
	"time"
	"unsafe"

	"cookie/shim"
)

// The vDSO of Linux processes: __kernel_clock_gettime, gettimeofday,
// clock_getres and rt_sigreturn (LINUX_2.6.39), one ELF page of code
// ([vdso]) and one data page ([vvar]) after it, both the kernel's own
// frames, mapped read-only in every process.
//
// It computes exactly what the system calls do. CLOCK_REALTIME is
// answered there only while the clock runs at its plain rate: during an
// adjtime slew or with a frequency correction the data page says so and
// the code makes the system call.

func uvdsoText()
func uvdsoTextPC() uintptr
func uvdsoCall(fn, a0, a1 uintptr) int64

const (
	vdsoCode = 0x400
	vdsoMark = 0xd4224680
)

var vdsoNames = []string{"__kernel_clock_gettime", "__kernel_gettimeofday", "__kernel_clock_getres", "__kernel_rt_sigreturn"}

var vdso struct {
	code, data uintptr // frames
	page       *[pageSize / 8]uint64
	sigreturn  uintptr // offset of __kernel_rt_sigreturn in the code page
}

// monoBase is the shim's clock when bootTime was taken. Both read one
// counter; the smallest difference seen from below keeps CLOCK_MONOTONIC
// from ever being behind the clock the kernel's own timeouts use.
var monoBase = func() int64 {
	best := int64(-1 << 62)
	for i := 0; i < 64; i++ {
		a := int64(shim.MonoNs())
		best = max(best, a-int64(time.Since(bootTime)))
	}
	return best
}()

// monoNow is CLOCK_MONOTONIC (since the kernel's start).
func monoNow() time.Duration {
	if _, freq, _ := shim.ClockParams(); freq == 0 {
		return time.Since(bootTime) // host tests: no shim clock
	}
	return time.Duration(int64(shim.MonoNs()) - monoBase)
}

func sysvHash(s string) (h uint32) {
	for i := 0; i < len(s); i++ {
		h = h<<4 + uint32(s[i])
		g := h & 0xf0000000
		h = (h ^ g>>24) &^ g
	}
	return
}

// vdsoImage builds the code page; sigreturn is the offset of that function.
func vdsoImage() (img [pageSize]byte, sigreturn uintptr) {
	const dyn, hash, versym, strtab, symtab, verdef = 0x100, 0x1c0, 0x200, 0x218, 0x2b0, 0x330
	p16 := func(o int, v uint16) { img[o], img[o+1] = byte(v), byte(v>>8) }
	p32 := func(o int, v uint32) { put32(img[o:], v) }
	p64 := func(o int, v uint64) { put64(img[o:], v) }
	strs := []byte{0}
	str := func(s string) uint32 {
		n := len(strs)
		strs = append(append(strs, s...), 0)
		return uint32(n)
	}
	copy(img[:], "\x7fELF\x02\x01\x01")
	p16(16, 3) // ET_DYN
	p16(18, emAArch64)
	p32(20, 1)
	p64(32, 64)
	p16(52, 64)
	p16(54, 56)
	p16(56, 2)
	p16(58, 64)
	p32(64, 1) // PT_LOAD: the page at 0, R|X
	p32(68, 5)
	p64(64+32, pageSize)
	p64(64+40, pageSize)
	p64(64+48, pageSize)
	p32(120, 2) // PT_DYNAMIC
	p32(124, 4)
	for _, o := range []int{8, 16, 24} {
		p64(120+o, dyn)
	}
	p64(120+32, 11*16)
	p64(120+40, 11*16)
	p64(120+48, 8)

	n := uint32(len(vdsoNames))
	p32(hash, 1) // one bucket: 1 -> 2 -> ... -> 0
	p32(hash+4, n+1)
	p32(hash+8, 1)
	src := unsafe.Slice((*uint32)(unsafe.Pointer(uvdsoTextPC())), (pageSize-vdsoCode)/4)
	at := 0
	for i, name := range vdsoNames {
		start := at
		for ; src[at] != vdsoMark; at++ {
			p32(vdsoCode+at*4, src[at])
		}
		p32(vdsoCode+at*4, vdsoMark)
		at++
		sigreturn = uintptr(vdsoCode + start*4)
		if i+1 < len(vdsoNames) {
			p32(hash+12+(i+1)*4, uint32(i+2))
		}
		s := symtab + (i+1)*24
		p32(s, str(name))
		img[s+4] = 1<<4 | 2 // GLOBAL FUNC
		p16(s+6, 1)
		p64(s+8, uint64(sigreturn))
		p64(s+16, uint64(at-1-start)*4)
		p16(versym+(i+1)*2, 2)
	}
	so, ver := str("linux-vdso.so.1"), str("LINUX_2.6.39")
	for i, v := range []struct {
		flags, ndx uint16
		name       uint32
		s          string
		next       uint32
	}{{1, 1, so, "linux-vdso.so.1", 28}, {0, 2, ver, "LINUX_2.6.39", 0}} {
		o := verdef + i*28
		p16(o, 1)
		p16(o+2, v.flags)
		p16(o+4, v.ndx)
		p16(o+6, 1)
		p32(o+8, sysvHash(v.s))
		p32(o+12, 20)
		p32(o+16, v.next)
		p32(o+20, v.name)
	}
	copy(img[strtab:symtab], strs)
	for i, d := range [][2]uint64{{14, uint64(so)}, {4, hash}, {5, strtab}, {6, symtab}, {10, uint64(len(strs))}, {11, 24},
		{0x6ffffff0, versym}, {0x6ffffffc, verdef}, {0x6ffffffd, 2}, {0, 0}} {
		p64(dyn+i*16, d[0])
		p64(dyn+i*16+8, d[1])
	}
	return img, sigreturn
}

// vdsoInit makes the two frames (once); false when there is no memory.
func vdsoInit() bool {
	if vdso.code != 0 {
		return true
	}
	cpa, cva := shim.DMAAlloc()
	dpa, dva := shim.DMAAlloc()
	if cpa == 0 || dpa == 0 {
		return false
	}
	img, sr := vdsoImage()
	*(*[pageSize]byte)(unsafe.Pointer(cva)) = img
	d := (*[pageSize / 8]uint64)(unsafe.Pointer(dva))
	vdsoFillData(d)
	wall.Lock()
	vdso.page, vdso.sigreturn, vdso.data = d, sr, dpa
	wall.Unlock()
	wallNow() // publishes the realtime offset
	vdso.code = cpa
	return true
}

func vdsoFillData(d *[pageSize / 8]uint64) {
	boot, freq, _ := shim.ClockParams()
	d[1], d[2], d[3] = boot, freq, uint64(-monoBase)
}

// vdsoWallLocked publishes CLOCK_REALTIME's offset (wall locked).
func vdsoWallLocked() {
	d := vdso.page
	if d == nil {
		return
	}
	_, _, base := shim.ClockParams()
	off, ok := uint64(int64(base)+int64(wall.off)), uint32(0)
	if wall.freq == 0 && wall.slew == 0 {
		ok = 1
	}
	head := (*[2]uint32)(unsafe.Pointer(&d[0]))
	if atomic.LoadUint32(&head[1]) == ok && atomic.LoadUint64(&d[4]) == off {
		return
	}
	atomic.AddUint32(&head[0], 1)
	atomic.StoreUint32(&head[1], ok)
	atomic.StoreUint64(&d[4], off)
	atomic.AddUint32(&head[0], 1)
}

// mapVDSO gives m its [vdso] and [vvar] pages.
func (k *Kernel) mapVDSO(m *addrSpace) int {
	if !vdsoInit() {
		return 3
	}
	rx, at := shim.ProtRead|shim.ProtExec, m.lay.sigTramp
	m.insert(vma{start: at, end: at + pageSize, prot: rx, kind: vmaVDSO, name: "[vdso]"})
	m.insert(vma{start: at + pageSize, end: at + 2*pageSize, prot: shim.ProtRead, kind: vmaVDSO, name: "[vvar]"})
	if r := shim.MapFrame(m.id, at, vdso.code, rx); r != 0 {
		return r
	}
	return shim.MapFrame(m.id, at+pageSize, vdso.data, shim.ProtRead)
}
