package shim

import (
	"unsafe"

	"cookie/arch"
)

// Per-CPU state of the x86-64 trap code: the block GS points to in ring 0,
// the GDT, the TSS with the interrupt stacks, and the control registers.
//
// Every vector switches stacks by the TSS (IST): the runtime domain runs in
// ring 0 on goroutine stacks, which are small and demand paged. IST 1 is
// the CPU's trap stack: the hardware pushes its frame at the very top, the
// entry code copies it to the thread's context, and trapDispatch runs
// trapFrameRoom below. IST 2 is for what can come at any moment, NMI and
// machine check, IST 3 for the double fault.

// cpuBlock's layout is ctx_amd64.h's PC_*.
type cpuBlock struct {
	thread   uintptr
	stack    uintptr
	scratch  uint64
	inTrap   uint32
	idle     uint32
	cpu      uint64
	pending  [4]uint64
	flush    uint32
	smap     uint32
	fs       uint64
	gsUser   uint64
	nested   uintptr
	emerg    uintptr
	armed    uint64    // what the timer is set to, 0: off
	flushAll uint32    // it was idle while others changed mappings
	_        uint32    //
	tls      [2]uint64 // FS base = &tls[1] while the shim runs for a user task
	profNext uint64
	acked    uint64 // of pending[3]: acknowledged already (ackEarly)
	_        [12]uint64
}

const (
	selKCode = 0x10
	selKData = 0x18
	selUData = 0x28 | 3
	selUCode = 0x30 | 3
	selTSS   = 0x40

	trapFrameRoom = 256
	istStackSize  = 4096
	tssSize       = 104

	flagIF = 1 << 9
	flagAC = 1 << 18
	// SYSCALL clears TF, IF, DF, IOPL, NT, RF and AC.
	syscallMask = 1<<8 | flagIF | 1<<10 | 3<<12 | 1<<14 | 1<<16 | flagAC
)

var (
	cpuBlocks [maxCPUs]cpuBlock
	gdts      [maxCPUs][10]uint64
	tsses     [maxCPUs][(tssSize + 7) / 8]uint64
	idt       [256][2]uint64
	istStacks [maxCPUs][2 * istStackSize]byte

	cpuCR4 uint64 // CR4 bits every CPU gets
	xcr0   uint64
)

// Implemented in entry_amd64.s.
func syscallEntry()
func syscallEntryPC() uintptr
func vectorsPC() uintptr

//go:nosplit
func blk(i int) *cpuBlock { return &cpuBlocks[i&(maxCPUs-1)] }

// cpuFeatures looks at what the CPU offers; false: something is missing that
// the kernel needs.
//
//go:nosplit
func cpuFeatures() bool {
	max, _, _, _ := arch.CPUID(0, 0)
	_, _, c1, d1 := arch.CPUID(1, 0)
	hwcap = uint64(d1) // AT_HWCAP, as Linux
	if max < 13 || c1&(1<<26) == 0 {
		logs("FATAL: the CPU has no XSAVE")
		return false
	}
	lo, _, _, _ := arch.CPUID(13, 0)
	xcr0 = uint64(lo) & 7 // x87, SSE, AVX
	_, b7, c7, _ := arch.CPUID(7, 0)
	cpuCR4 = arch.CR4PGE | arch.CR4OSFXSR | arch.CR4OSXMMEXCPT | arch.CR4OSXSAVE
	if c7&(1<<2) != 0 {
		cpuCR4 |= arch.CR4UMIP
	}
	if b7&(1<<7) != 0 {
		cpuCR4 |= arch.CR4SMEP
	}
	if b7&(1<<20) != 0 {
		cpuCR4 |= arch.CR4SMAP
	}
	switch {
	case b7&(1<<18) != 0:
		arch.SetRNG(true)
		haveRNDR = true
	case c1&(1<<30) != 0:
		haveRNDR = true
	}
	return true
}

// tssPut writes a 64-bit field; they lie at odd multiples of 4.
//
//go:nosplit
func tssPut(t, off uintptr, v uint64) { *(*uint64)(unsafe.Pointer(t + off)) = v }

// cpuInit sets this CPU up: descriptor tables, control and system call
// registers. stack is the top of its trap stack.
//
//go:nosplit
func cpuInit(i int, stack uintptr) {
	b := blk(i)
	b.stack = stack - trapFrameRoom
	b.nested = uintptr(unsafe.Pointer(&nestedCtxs[i&(maxCPUs-1)]))
	b.emerg = uintptr(unsafe.Pointer(&emergencyStacks)) + uintptr(i+1)*emergStackSize
	if cpuCR4&arch.CR4SMAP != 0 {
		b.smap = 1
	}
	fxInit(b.nested)

	tss := uintptr(unsafe.Pointer(&tsses[i&(maxCPUs-1)]))
	ist := uintptr(unsafe.Pointer(&istStacks[i&(maxCPUs-1)]))
	tssPut(tss, 4, uint64(stack))                   // RSP0 (every gate uses an IST)
	tssPut(tss, 36, uint64(stack))                  // IST1
	tssPut(tss, 44, uint64(ist+istStackSize)&^15)   // IST2
	tssPut(tss, 52, uint64(ist+2*istStackSize)&^15) // IST3
	*(*uint16)(unsafe.Pointer(tss + 102)) = tssSize // no I/O permission map

	g := &gdts[i&(maxCPUs-1)]
	g[selKCode/8] = 0x00af9b000000ffff
	g[selKData/8] = 0x00cf93000000ffff
	g[4] = 0x00cffb000000ffff          // 32-bit user code: only STAR's base
	g[selUData/8] = 0x00cff3000000ffff //
	g[selUCode/8] = 0x00affb000000ffff
	g[selTSS/8] = uint64(tssSize-1) | uint64(tss&0xffffff)<<16 | 0x89<<40 | uint64(tss>>24&0xff)<<56
	g[selTSS/8+1] = uint64(tss) >> 32
	arch.LoadGDT(uintptr(unsafe.Pointer(g)), uint16(unsafe.Sizeof(*g)-1))
	arch.LoadTR(selTSS)
	arch.LoadIDT(uintptr(unsafe.Pointer(&idt)), uint16(unsafe.Sizeof(idt)-1))

	arch.WriteCR0(arch.ReadCR0()&^(arch.CR0EM|arch.CR0TS|arch.CR0NW|arch.CR0CD) |
		arch.CR0MP | arch.CR0NE | arch.CR0WP | arch.CR0AM)
	arch.WriteCR4(arch.ReadCR4() | cpuCR4)
	arch.SetXCR0(xcr0)
	arch.SetPAT()
	arch.WriteMSR(arch.MSREFER, arch.ReadMSR(arch.MSREFER)|arch.EFERSCE)
	arch.WriteMSR(arch.MSRStar, selKCode<<32|(0x20|3)<<48)
	arch.WriteMSR(arch.MSRLStar, uint64(syscallEntryPC()))
	arch.WriteMSR(arch.MSRCStar, 0)
	arch.WriteMSR(arch.MSRSFMask, syscallMask)
	arch.WriteMSR(arch.MSRKernelGS, 0)
}

// idtInit fills the interrupt descriptor table: vectors() has one 16-byte
// entry per vector.
//
//go:nosplit
func idtInit(base uintptr) {
	for v := uintptr(0); v < 256; v++ {
		h := uint64(base + v*16)
		ist, dpl := uint64(1), uint64(0)
		switch v {
		case 2, 18:
			ist = 2
		case 8:
			ist = 3
		case 3, 4: // INT3 and INTO may be used by ring 3
			dpl = 3
		}
		idt[v][0] = h&0xffff | selKCode<<16 | ist<<32 | (0x8e|dpl<<5)<<40 | h>>16&0xffff<<48
		idt[v][1] = h >> 32
	}
}
