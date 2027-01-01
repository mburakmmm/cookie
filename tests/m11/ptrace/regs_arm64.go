package main

const (
	words            = 34
	rPC, rSP         = 32, 31
	rRes, rNr, rArg0 = 0, 8, 0
	rAcc             = 0 // what walk counts in
	brkLen, brkBack  = 4, 0
	brkInsn          = 0xd4200000
	brkMask          = 0xffffffff
	sysVMRead        = 270
	sysVMWrite       = 271
	restorerFlag     = 0
	sysPoll          = 73 // ppoll
	sysSeccomp       = 277
)

// setNr has the tracee make another system call than it wanted.
func setNr(pid, nr int) string {
	v := uint32(int32(nr))
	return regset(pid, true, 0x404, bytesOf(&v, 4))
}
