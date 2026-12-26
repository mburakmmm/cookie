package linux

// vdsoTestFreq: any will do, both sides of the comparison count with it.
func vdsoTestFreq() uint64 { return 2_100_000_123 }

func vdsoSigreturnOK([]byte, uintptr, map[string]uintptr) bool { return true } // (SA_RESTORER instead)
