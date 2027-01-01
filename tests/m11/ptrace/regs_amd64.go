package main

const (
	words            = 27
	rPC, rSP         = 16, 19
	rRes, rNr, rArg0 = 10, 15, 14
	rAcc             = 10
	brkLen, brkBack  = 1, 1
	brkInsn          = 0xcc
	brkMask          = 0xff
	sysVMRead        = 310
	sysVMWrite       = 311
	restorerFlag     = 0x04000000
	sysPoll          = 271 // ppoll
	sysSeccomp       = 317
)

func setNr(pid, nr int) string {
	var r regs
	o := r.get(pid)
	r[rNr] = uint64(int64(nr))
	return o + r.set(pid)
}
