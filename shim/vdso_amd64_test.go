package shim

// testFreq: any will do, both sides of the comparison count with it.
func testFreq() uint64 { return 2_100_000_123 }

var testArgs = [6]int{ctxDI, ctxSI, ctxDX, ctxR10, ctxR8, ctxR9} // of a system call, in the context
