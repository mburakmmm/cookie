package linux

// Classic BPF: the small programs that seccomp filters are made of. The
// checks are those of Linux's bpf_check_classic and check_load_and_stores,
// so that a program that was let in ends, and reads nothing it did not write.

type bpfInsn struct {
	code   uint16
	jt, jf uint8
	k      uint32
}

const (
	bpfMaxInsns = 4096

	bpfLD, bpfLDX, bpfST, bpfSTX, bpfALU, bpfJMP, bpfRET, bpfMISC = 0, 1, 2, 3, 4, 5, 6, 7

	bpfW, bpfH, bpfB                               = 0x00, 0x08, 0x10
	bpfIMM, bpfABS, bpfIND, bpfMEM, bpfLEN, bpfMSH = 0x00, 0x20, 0x40, 0x60, 0x80, 0xa0
	bpfADD, bpfSUB, bpfMUL, bpfDIV, bpfOR, bpfAND  = 0x00, 0x10, 0x20, 0x30, 0x40, 0x50
	bpfLSH, bpfRSH, bpfNEG, bpfMOD, bpfXOR         = 0x60, 0x70, 0x80, 0x90, 0xa0
	bpfJA, bpfJEQ, bpfJGT, bpfJGE, bpfJSET         = 0x00, 0x10, 0x20, 0x30, 0x40
	bpfK, bpfX, bpfA                               = 0x00, 0x08, 0x10
	bpfTAX, bpfTXA                                 = 0x00, 0x80
	bpfScratch                                     = 16
)

// bpfKnown: is this an instruction at all (chk_code_allowed)?
func bpfKnown(code uint16) bool {
	switch code & 7 {
	case bpfLD:
		switch code {
		case bpfLD | bpfIMM, bpfLD | bpfMEM, bpfLD | bpfLEN,
			bpfLD | bpfABS | bpfW, bpfLD | bpfABS | bpfH, bpfLD | bpfABS | bpfB,
			bpfLD | bpfIND | bpfW, bpfLD | bpfIND | bpfH, bpfLD | bpfIND | bpfB:
			return true
		}
	case bpfLDX:
		return code == bpfLDX|bpfIMM || code == bpfLDX|bpfMEM || code == bpfLDX|bpfLEN || code == bpfLDX|bpfMSH|bpfB
	case bpfST:
		return code == bpfST
	case bpfSTX:
		return code == bpfSTX
	case bpfALU:
		return code&0xff0f == bpfALU && code>>4 <= bpfXOR>>4 && code != bpfALU|bpfNEG|bpfX || code&^0xf0 == bpfALU|bpfX && code>>4 <= bpfXOR>>4 && code&0xf0 != bpfNEG
	case bpfJMP:
		op := code & 0xf0
		return code == bpfJMP|bpfJA || code&0xff07 == bpfJMP && op >= bpfJEQ && op <= bpfJSET
	case bpfRET:
		return code == bpfRET|bpfK || code == bpfRET|bpfA
	case bpfMISC:
		return code == bpfMISC|bpfTAX || code == bpfMISC|bpfTXA
	}
	return false
}

// bpfCheck: may p run?
func bpfCheck(p []bpfInsn) bool {
	if len(p) == 0 || len(p) > bpfMaxInsns {
		return false
	}
	for pc, in := range p {
		if !bpfKnown(in.code) {
			return false
		}
		left := uint32(len(p) - pc - 1)
		switch in.code {
		case bpfALU | bpfDIV, bpfALU | bpfMOD:
			if in.k == 0 {
				return false
			}
		case bpfALU | bpfLSH, bpfALU | bpfRSH:
			if in.k >= 32 {
				return false
			}
		case bpfLD | bpfMEM, bpfLDX | bpfMEM, bpfST, bpfSTX:
			if in.k >= bpfScratch {
				return false
			}
		case bpfJMP | bpfJA:
			if in.k >= left {
				return false
			}
		default:
			if in.code&7 == bpfJMP && (uint32(in.jt) >= left || uint32(in.jf) >= left) {
				return false
			}
		}
	}
	if p[len(p)-1].code&7 != bpfRET {
		return false
	}
	// Nobody reads a word of the scratch memory that was not written on every
	// way there.
	valid, ways := uint16(0), make([]uint16, len(p))
	for i := range ways {
		ways[i] = 0xffff
	}
	for pc, in := range p {
		valid &= ways[pc]
		switch in.code {
		case bpfST, bpfSTX:
			valid |= 1 << in.k
		case bpfLD | bpfMEM, bpfLDX | bpfMEM:
			if valid&(1<<in.k) == 0 {
				return false
			}
		case bpfJMP | bpfJA:
			ways[pc+1+int(in.k)] &= valid
			valid = 0xffff
		default:
			if in.code&7 == bpfJMP {
				ways[pc+1+int(in.jt)] &= valid
				ways[pc+1+int(in.jf)] &= valid
				valid = 0xffff
			}
		}
	}
	return true
}

// bpfRun runs a checked program whose loads are words at multiples of four
// within d (seccompCheck).
func bpfRun(p []bpfInsn, d *[seccompDataSize / 4]uint32) uint32 { return bpfRunOn(p, d, nil) }

// bpfRunOn runs p on a packet when there is one (SO_ATTACH_FILTER): a load
// from behind its end refuses it.
func bpfRunOn(p []bpfInsn, d *[seccompDataSize / 4]uint32, pkt []byte) uint32 {
	var a, x uint32
	var m [bpfScratch]uint32
	for pc := 0; pc < len(p); pc++ {
		in := &p[pc]
		switch in.code & 7 {
		case bpfLD, bpfLDX:
			v := in.k
			switch in.code & 0xe0 {
			case bpfABS, bpfIND:
				if d != nil {
					v = d[in.k/4]
					break
				}
				at := uint64(in.k)
				if in.code&0xe0 == bpfIND {
					at = uint64(in.k + x)
				}
				n := uint64(4) >> (in.code >> 3 & 3)
				if at+n > uint64(len(pkt)) {
					return 0
				}
				for v = 0; n > 0; at, n = at+1, n-1 {
					v = v<<8 | uint32(pkt[at])
				}
			case bpfMSH:
				if uint64(in.k) >= uint64(len(pkt)) {
					return 0
				}
				v = uint32(pkt[in.k]&15) * 4
			case bpfMEM:
				v = m[in.k&(bpfScratch-1)]
			case bpfLEN:
				if v = seccompDataSize; d == nil {
					v = uint32(len(pkt))
				}
			}
			if in.code&7 == bpfLD {
				a = v
			} else {
				x = v
			}
		case bpfST:
			m[in.k&(bpfScratch-1)] = a
		case bpfSTX:
			m[in.k&(bpfScratch-1)] = x
		case bpfALU:
			v := in.k
			if in.code&bpfX != 0 {
				v = x
			}
			switch in.code & 0xf0 {
			case bpfADD:
				a += v
			case bpfSUB:
				a -= v
			case bpfMUL:
				a *= v
			case bpfDIV:
				if v == 0 {
					return 0
				}
				a /= v
			case bpfMOD:
				if v == 0 {
					return 0
				}
				a %= v
			case bpfOR:
				a |= v
			case bpfAND:
				a &= v
			case bpfLSH:
				a <<= v & 31
			case bpfRSH:
				a >>= v & 31
			case bpfNEG:
				a = -a
			case bpfXOR:
				a ^= v
			}
		case bpfJMP:
			if in.code == bpfJMP|bpfJA {
				pc += int(in.k)
				continue
			}
			v, yes := in.k, false
			if in.code&bpfX != 0 {
				v = x
			}
			switch in.code & 0xf0 {
			case bpfJEQ:
				yes = a == v
			case bpfJGT:
				yes = a > v
			case bpfJGE:
				yes = a >= v
			case bpfJSET:
				yes = a&v != 0
			}
			if yes {
				pc += int(in.jt)
			} else {
				pc += int(in.jf)
			}
		case bpfRET:
			if in.code&0x18 == bpfA {
				return a
			}
			return in.k
		case bpfMISC:
			if in.code == bpfMISC|bpfTAX {
				x = a
			} else {
				a = x
			}
		}
	}
	return 0
}
