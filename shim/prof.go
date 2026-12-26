package shim

// ---------------------------------------------------------------------------
// Sampling profiler (M07.5, boot argument shim.prof=1).
//
// A timer interrupts every CPU at profHz (prof_<arch>.go). Each sample records
// where the CPU was: idle (WFI in the shim's idle loop), user mode (a Linux
// task) or the runtime domain (the interrupted PC, counted in a fixed hash
// table, symbolised on the host with the kernel ELF). Shim code runs with
// interrupts masked, so its time is not sampled directly: it shows in the
// STATS lock and trap counters instead.
// ---------------------------------------------------------------------------

const (
	profHz    = 1000
	profSlots = 1 << 14
)

var (
	profOn                                   bool
	profPeriod                               uint64
	profCtx                                  uintptr // the interrupted context of the IRQ being handled (0: idle)
	profIdle, profUser, profKernel, profLost uint64
	profPC                                   [profSlots]uint64
	profN                                    [profSlots]uint64
)

// profCount counts a sample at pc in the runtime domain; its lowest align
// bits are always 0.
//
//go:nosplit
func profCount(pc uint64, align uint) {
	profKernel++
	h := (pc >> align) * 0x9e3779b97f4a7c15 >> 50 // 14 bits
	for i := uint64(0); i < 16; i++ {
		s := (h + i) & (profSlots - 1)
		if profPC[s] == pc || profPC[s] == 0 {
			profPC[s] = pc
			profN[s]++
			return
		}
	}
	profLost++
}

// profReport prints the samples ([prof] lines; scripts/prof.py symbolises).
//
//go:nosplit
func profReport() {
	if !profOn {
		return
	}
	puts("[prof] hz=")
	putDec(profHz)
	puts(" idle=")
	putDec(profIdle)
	puts(" user=")
	putDec(profUser)
	puts(" kernel=")
	putDec(profKernel)
	puts(" lost=")
	putDec(profLost)
	putc('\n')
	for s := 0; s < profSlots; s++ {
		if profN[s] != 0 {
			puts("[prof] pc=")
			putHex(profPC[s])
			puts(" n=")
			putDec(profN[s])
			putc('\n')
		}
	}
}
