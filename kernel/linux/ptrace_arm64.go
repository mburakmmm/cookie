package linux

import "cookie/shim"

// callMark: x7 says whether the stop is the one before the call or the one
// after it, as Linux has it.
func callMark(t *Thread, enter bool) func() {
	was := t.regs.X[7]
	t.regs.X[7] = uint64(b2i(!enter))
	return func() { t.regs.X[7] = was }
}

// regsOf is a register set of o: its bytes, the size of its parts, and what
// puts (the first part of) another in its place.
func regsOf(o *Thread, kind uint64) (b []byte, unit uint64, put func([]byte) int64) {
	r := &o.regs
	switch kind {
	case ntPrstatus:
		b = make([]byte, 34*8)
		for i, v := range r.X {
			put64(b[8*i:], v)
		}
		put64(b[31*8:], r.SP)
		put64(b[32*8:], r.PC)
		put64(b[33*8:], r.PSTATE&pstateNZCV)
		return b, 8, func([]byte) int64 {
			if le64(b[33*8:])&0x1f != 0 { // (not EL0, or AArch32)
				return -EINVAL
			}
			for i := range r.X {
				r.X[i] = le64(b[8*i:])
			}
			r.SP, r.PC, r.PSTATE = le64(b[31*8:]), le64(b[32*8:]), le64(b[33*8:])&pstateNZCV
			return 0
		}
	case ntFpregset:
		b = make([]byte, 528)
		for i, v := range r.V {
			put64(b[8*i:], v)
		}
		put32(b[512:], uint32(r.FPSR))
		put32(b[516:], uint32(r.FPCR))
		return b, 4, func([]byte) int64 {
			for i := range r.V {
				r.V[i] = le64(b[8*i:])
			}
			r.FPSR, r.FPCR = uint64(le32(b[512:])), uint64(le32(b[516:]))
			return 0
		}
	case ntArmTLS:
		b = make([]byte, 8)
		put64(b, r.TPIDR)
		return b, 8, func([]byte) int64 { r.TPIDR = le64(b); return 0 }
	case ntArmBreak, ntArmWatch: // none (an 8-bit number of them, and the version above it)
		b = make([]byte, 8)
		b[1] = 6
		return b, 4, func(w []byte) int64 {
			if len(w) > 8 {
				return -ENOSPC
			}
			return 0
		}
	case ntArmCall:
		b = make([]byte, 4)
		n := uint32(0xffffffff)
		if o.pt.at == 1 || o.pt.at == 3 {
			n = uint32(o.pt.nr)
		} else if o.regs.Kind == shim.UpSyscall {
			n = uint32(r.X[8])
		}
		put32(b, n)
		return b, 4, func([]byte) int64 { o.pt.nr = uint64(int64(int32(le32(b)))); return 0 }
	}
	return nil, 1, nil
}

const pstateNZCV = 0xf << 28

func (k *Kernel) ptraceArch(t, o *Thread, req int64, addr, data uint64) (int64, bool) {
	return 0, false
}
