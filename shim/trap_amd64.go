package shim

// Exceptions of the runtime domain.
const (
	vecDE = 0
	vecDB = 1
	vecBP = 3
	vecUD = 6
	vecSS = 12
	vecGP = 13
	vecPF = 14
	vecMF = 16
	vecAC = 17
	vecXM = 19

	// Error code of a page fault.
	pfPresent = 1 << 0
	pfWrite   = 1 << 1
	pfUser    = 1 << 2
	pfRsvd    = 1 << 3
	pfExec    = 1 << 4
)

//go:nosplit
func handleSync(ctx uintptr) {
	switch ctxField(ctx, ctxVec) {
	case vecSyscall:
		handleSyscall(ctx)
		return
	case vecPF:
		if copyFaultFixup(ctx) {
			return // CopyIn/CopyOut hit a bad or absent user address: EFAULT path
		}
		if e := ctxField(ctx, ctxErr); e&(pfPresent|pfRsvd) == 0 {
			ok, oom := faultIn(uintptr(ctxField(ctx, ctxCR2)), e&pfWrite != 0)
			if ok {
				return
			}
			if oom {
				fatalCtx("out of physical memory while demand-paging the runtime domain", ctx)
			}
		}
	case vecGP:
		if copyFaultFixup(ctx) {
			return // an address that is not canonical
		}
	}
	faultSignal(ctx) // signal_amd64.go
}

// lockedDemandFault services a runtime-domain translation fault taken with
// bigLock held by this CPU (shim APIs touching an untouched goroutine stack
// page). False if it is anything else.
//
//go:nosplit
func lockedDemandFault(ctx uintptr) bool {
	e := ctxField(ctx, ctxErr)
	if ctxField(ctx, ctxVec) != vecPF || e&(pfPresent|pfRsvd) != 0 {
		return false
	}
	ok, _ := faultIn(uintptr(ctxField(ctx, ctxCR2)), e&pfWrite != 0)
	if ok {
		lockedFaults++
	}
	return ok
}

//go:nosplit
func dumpCtx(ctx uintptr) {
	puts("[shim]   tid=")
	putDec(uint64(th(cur).tid))
	puts(" vector=")
	putDec(ctxField(ctx, ctxVec))
	puts(" error=")
	putHex(ctxField(ctx, ctxErr))
	puts(" RIP=")
	putHex(ctxField(ctx, ctxPC))
	puts(" CR2=")
	putHex(ctxField(ctx, ctxCR2))
	puts("\n[shim]   RFLAGS=")
	putHex(ctxField(ctx, ctxFlags))
	puts(" RSP=")
	putHex(ctxField(ctx, ctxSP))
	puts(" FS=")
	putHex(ctxField(ctx, ctxTLS))
	const names = "axbxcxdxsidibp8 9 101112131415"
	for r := uintptr(0); r < 15; r++ {
		if r%4 == 0 {
			puts("\n[shim]  ")
		}
		puts(" r")
		putc(names[(r*2)%30])
		if c := names[(r*2+1)%30]; c != ' ' {
			putc(c)
		}
		putc('=')
		putHex(ctxField(ctx, r*8))
	}
	putc('\n')
}
