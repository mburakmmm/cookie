package linux

import (
	"cookie/shim"
	"slices"
)

const (
	ntXstate                                              = 0x202
	ptPeekUser, ptPokeUser                                = 3, 6
	ptGetRegs, ptSetRegs, ptGetFpregs, ptSetFpregs        = 12, 13, 14, 15
	ptGetFpxregs, ptSetFpxregs, ptArchPrctl               = 18, 19, 30
	userRegs, userDebug                                   = 27 * 8, 848
	userFixed                                             = 1<<1 | 1<<9 // EFLAGS: always 1, and IF
	userMay                                        uint64 = 0x50dd5     // what a tracer may change of them
)

// callMark: a call that the tracer takes away ends with ENOSYS.
func callMark(t *Thread, enter bool) func() {
	if !enter {
		return func() {}
	}
	t.regs.SetResult(^uint64(ENOSYS - 1))
	t.regs.OrigAX = t.pt.nr
	return func() { t.pt.nr = t.regs.OrigAX }
}

// general is where struct user_regs_struct has what (nil: fixed).
func (t *Thread) general() [27]*uint64 {
	r := &t.regs
	return [27]*uint64{&r.R15, &r.R14, &r.R13, &r.R12, &r.BP, &r.BX, &r.R11, &r.R10, &r.R9, &r.R8, &r.AX, &r.CX, &r.DX, &r.SI, &r.DI,
		&r.OrigAX, &r.PC, nil, &r.Flags, &r.SP, nil, &r.FSBase, &r.GSBase}
}

func (t *Thread) readGeneral(i int) uint64 {
	switch p := t.general()[i]; {
	case i == 17:
		return 0x33 // cs
	case i == 20:
		return 0x2b // ss
	case i == 18:
		return *p | userFixed
	case p != nil:
		return *p
	}
	return 0
}

func (t *Thread) writeGeneral(i int, v uint64) int64 {
	p := t.general()[i]
	switch {
	case i == 17 && v&0xffff != 0x33, i == 20 && v&0xffff != 0x2b, (i == 21 || i == 22) && v >= userLimit:
		return -EIO
	case p == nil:
	case i == 18:
		*p = v&userMay | userFixed
	default:
		*p = v
	}
	return 0
}

func regsOf(o *Thread, kind uint64) (b []byte, unit uint64, put func([]byte) int64) {
	switch kind {
	case ntPrstatus:
		b = make([]byte, userRegs)
		for i := range 27 {
			put64(b[8*i:], o.readGeneral(i))
		}
		return b, 8, func(w []byte) int64 {
			for i := range len(w) / 8 {
				if e := o.writeGeneral(i, le64(b[8*i:])); e != 0 {
					return e
				}
			}
			return 0
		}
	case ntFpregset, ntXstate:
		b = make([]byte, fxSize)
		for i, v := range o.regs.FX {
			put64(b[8*i:], v)
		}
		if kind == ntFpregset {
			b = b[:fxLegacy]
		} else {
			clear(b[fxSW:fxLegacy])
			put64(b[fxSW:], shim.UserXFeatures())
		}
		return b, 8, func(w []byte) int64 {
			if le32(b[fxMXCSR:])&^uint32(0xffff) != 0 {
				return -EINVAL
			}
			if kind == ntXstate { // (XRSTOR faults on what it does not know)
				switch h := b[fxLegacy:]; {
				case len(w) != fxSize:
					return -EFAULT
				case le64(h)&^shim.UserXFeatures() != 0 || slices.Max(h[8:64]) != 0:
					return -EINVAL
				}
			}
			for i := range len(b) / 8 {
				o.regs.FX[i] = le64(b[8*i:])
			}
			if kind == ntFpregset {
				o.regs.FX[fxLegacy/8] |= 3 // (they are not in their first state any more)
			}
			return 0
		}
	}
	return nil, 1, nil
}

func (k *Kernel) ptraceArch(t, o *Thread, req int64, addr, data uint64) (int64, bool) {
	whole := func(kind uint64, set bool) int64 {
		b, _, put := regsOf(o, kind)
		if !set {
			return k.give(t, data, b)
		}
		if k.copyInLocked(t.p, data, b) != nil {
			return -EFAULT
		}
		return put(b)
	}
	switch req {
	case ptGetRegs, ptSetRegs:
		return whole(ntPrstatus, req == ptSetRegs), true
	case ptGetFpregs, ptSetFpregs, ptGetFpxregs, ptSetFpxregs:
		if req == ptGetFpxregs || req == ptSetFpxregs { // (of 32-bit programs)
			return -EIO, true
		}
		return whole(ntFpregset, req == ptSetFpregs), true
	case ptPeekUser:
		if addr%8 != 0 || addr >= userDebug+8*8 {
			return -EIO, true
		}
		v := uint64(0) // (the debug registers are empty)
		if addr < userRegs {
			v = o.readGeneral(int(addr / 8))
		}
		var b [8]byte
		put64(b[:], v)
		return k.give(t, data, b[:]), true
	case ptPokeUser:
		switch {
		case addr%8 != 0:
			return -EIO, true
		case addr < userRegs:
			return o.writeGeneral(int(addr/8), data), true
		case addr >= userDebug && addr < userDebug+8*8:
			if data == 0 {
				return 0, true
			}
			return -ENOSPC, true // no hardware breakpoints here
		}
		return -EIO, true
	}
	return 0, false
}
