package linux

import "cookie/arch"

func vdsoTestFreq() uint64 { return arch.ReadCNTFRQ() }

func vdsoSigreturnOK(img []byte, sr uintptr, at map[string]uintptr) bool {
	return at["__kernel_rt_sigreturn"] == sr && le32(img[sr:]) == 0xd2801168 && le32(img[sr+4:]) == 0xd4000001
}
