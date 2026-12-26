package shim

import "cookie/arch"

func testFreq() uint64 { return arch.ReadCNTFRQ() }

var testArgs = [6]int{0, 8, 16, 24, 32, 40} // of a system call, in the context
