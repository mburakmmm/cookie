package linux

import (
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"strconv"
	"strings"
)

// Address-space layout randomization, Linux 6.12 arm64 policy (4 KiB pages,
// mmap_rnd_bits = 18): the stack top moves down by up to 1 GiB (page
// granular, then a sub-page 16-byte-aligned offset of the initial sp), the
// mmap base by its own up to 1 GiB below the stack gap, the ET_DYN base
// (2/3 of TASK_SIZE) by up to 1 GiB, and brk by up to 1 GiB above the end
// of the image. The program interpreter is mapped in the mmap area (top
// down), as the Linux ELF loader does, so it moves with the mmap base.
//
// Disabled by /proc/sys/kernel/randomize_va_space = 0 (1: everything but
// brk, as Linux) or personality(ADDR_NO_RANDOMIZE) (setarch -R), which a
// set-user/group-ID exec clears (PER_CLEAR_ON_SETID).

const (
	addrNoRandomize = 0x0040000
	perLinux        = 0
	rndRange        = 1 << 30 // 18 bits of 4 KiB pages
	stackGapMin     = 128 << 20
)

// layout is an address space's randomized placement (fixed for its life,
// inherited by fork, chosen again by exec).
type layout struct {
	stackTop uintptr   // top of the main thread's stack
	sigTramp uintptr   // the signal-return trampoline page ([vdso]) above it
	mmapTop  uintptr   // top-down mmap allocations start below this
	dynBase  uintptr   // ET_DYN executable base
	brkOff   uintptr   // brk start = end of image + brkOff
	spOff    uint64    // initial sp below stackTop (sub-page, 16-byte aligned)
	args     [2]uint64 // where the program's arguments are,
	env      [2]uint64 // and its environment, right behind them
}

func fixedLayout() layout {
	return layout{stackTop: stackTop, sigTramp: sigTrampVA, mmapTop: mmapTop, dynBase: dynBase}
}

func rnd(limit uint64) uint64 {
	var b [8]byte
	rand.Read(b[:])
	return binary.LittleEndian.Uint64(b[:]) % limit
}

// chooseLayout picks the layout for a new image of p.
func (k *Kernel) chooseLayout(p *Process) layout {
	l := fixedLayout()
	mode := k.randomizeVA
	if p.persona&addrNoRandomize != 0 || mode == 0 {
		return l
	}
	l.stackTop = stackTop - uintptr(rnd(rndRange/pageSize))*pageSize
	l.sigTramp = l.stackTop
	l.spOff = rnd(pageSize) &^ 15
	// mmap_base: below the fixed stack top, the stack's rlimit (128 MiB at
	// least), the guard gap and room for the stack's own randomization, then
	// a random offset (Linux mmap_base()). Without randomization this is the
	// fixed mmapTop.
	gap := uintptr(stackGapMin) // RLIMIT_STACK is fixed at 8 MiB here, below the 128 MiB minimum
	l.mmapTop = stackTop - gap - stackGuard - rndRange - uintptr(rnd(rndRange/pageSize))*pageSize
	l.dynBase = dynBase + uintptr(rnd(rndRange/pageSize))*pageSize
	if mode >= 2 {
		l.brkOff = uintptr(rnd(rndRange/pageSize)) * pageSize
	}
	return l
}

// personality(2): PER_LINUX with ADDR_NO_RANDOMIZE is what this kernel
// honours; other execution domains and flags are refused (EINVAL) rather
// than stored without effect. 0xffffffff queries.
func (k *Kernel) sysPersonality(t *Thread, persona uint64) int64 {
	old := int64(t.p.persona)
	if uint32(persona) == 0xffffffff {
		return old
	}
	if persona&^addrNoRandomize != perLinux {
		return -EINVAL
	}
	t.p.persona = uint32(persona)
	return old
}

// /proc/sys/kernel/randomize_va_space: 0, 1 or 2; root only.
func (k *Kernel) setRandomizeVA(t *Thread, b []byte) int64 {
	if t.cred.EUID != 0 {
		return -EPERM
	}
	v, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || v < 0 || v > 2 {
		return -EINVAL
	}
	k.randomizeVA = v
	return int64(len(b))
}

func procRandomizeVA(k *Kernel, p *Process) string { return fmt.Sprintf("%d\n", k.randomizeVA) }

// /proc/sys/kernel/hostname: as sethostname(2) (a trailing newline is
// dropped, as proc_dostring does).
func setDomainname(k *Kernel, t *Thread, b []byte) int64 {
	if t.cred.EUID != 0 {
		return -EPERM
	}
	s := strings.TrimSuffix(string(b), "\n")
	if len(s) > 64 {
		return -EINVAL
	}
	k.hostOf(t.nss().uts).domain = s
	return int64(len(b))
}

func setHostname(k *Kernel, t *Thread, b []byte) int64 {
	if t.cred.EUID != 0 {
		return -EPERM
	}
	s := strings.TrimSuffix(string(b), "\n")
	if len(s) > 64 {
		return -EINVAL
	}
	k.hostOf(t.nss().uts).host = s
	return int64(len(b))
}
