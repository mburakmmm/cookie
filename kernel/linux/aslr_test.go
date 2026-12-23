package linux

import "testing"

func TestLayoutRandomization(t *testing.T) {
	k := &Kernel{randomizeVA: 2}
	p := &Process{rlim: defaultRlimits()}
	seen := map[uintptr]bool{}
	for i := 0; i < 64; i++ {
		l := k.chooseLayout(p)
		if l.stackTop > stackTop || l.stackTop < stackTop-rndRange || l.stackTop%pageSize != 0 {
			t.Fatalf("stack top %#x", l.stackTop)
		}
		if l.sigTramp != l.stackTop || l.spOff%16 != 0 || l.spOff >= pageSize {
			t.Fatalf("trampoline %#x / sp offset %#x", l.sigTramp, l.spOff)
		}
		// The mmap area stays below the lowest possible stack and its guard.
		if l.mmapTop+stackGuard > stackTop-rndRange-stackSize || l.mmapTop%pageSize != 0 {
			t.Fatalf("mmap top %#x overlaps the stack area", l.mmapTop)
		}
		if l.dynBase < dynBase || l.dynBase >= dynBase+rndRange || l.dynBase >= l.mmapTop {
			t.Fatalf("ET_DYN base %#x", l.dynBase)
		}
		if l.brkOff >= rndRange || l.brkOff%pageSize != 0 {
			t.Fatalf("brk offset %#x", l.brkOff)
		}
		seen[l.stackTop^l.mmapTop^l.dynBase] = true
	}
	if len(seen) < 60 {
		t.Fatalf("only %d distinct layouts in 64", len(seen))
	}
	k.randomizeVA = 1
	if l := k.chooseLayout(p); l.brkOff != 0 {
		t.Error("randomize_va_space=1 randomizes brk")
	}
	k.randomizeVA = 0
	if l := k.chooseLayout(p); l != fixedLayout() {
		t.Error("randomize_va_space=0 still randomizes")
	}
	k.randomizeVA = 2
	p.persona = addrNoRandomize
	if l := k.chooseLayout(p); l != fixedLayout() {
		t.Error("ADDR_NO_RANDOMIZE still randomizes")
	}
}

func TestPersonality(t *testing.T) {
	k := &Kernel{}
	th := &Thread{p: &Process{}}
	if r := k.sysPersonality(th, addrNoRandomize); r != 0 {
		t.Fatalf("set: old %d", r)
	}
	if r := k.sysPersonality(th, 0xffffffff); r != addrNoRandomize {
		t.Fatalf("query: %#x", r)
	}
	if r := k.sysPersonality(th, 0x0008); r != -EINVAL { // PER_SVR4: not provided
		t.Fatalf("other domain: %d", r)
	}
	if r := k.sysPersonality(th, 0x0400000); r != -EINVAL { // READ_IMPLIES_EXEC: not honoured
		t.Fatalf("other flag: %d", r)
	}
	if th.p.persona != addrNoRandomize {
		t.Fatal("refused value was stored")
	}
	th.p.cred.EUID = 1000
	if r := k.setRandomizeVA(th, []byte("0\n")); r != -EPERM {
		t.Fatalf("non-root sysctl write: %d", r)
	}
	th.p.cred.EUID = 0
	if r := k.setRandomizeVA(th, []byte("3")); r != -EINVAL {
		t.Fatalf("out of range: %d", r)
	}
	if r := k.setRandomizeVA(th, []byte("1\n")); r != 2 || k.randomizeVA != 1 {
		t.Fatalf("write: %d, value %d", r, k.randomizeVA)
	}
}
