package linux

import (
	"encoding/binary"
	"fmt"
	"runtime"
	"strings"

	"cookie/arch"
	"cookie/shim"
)

// The features programs can use, by Linux's names, in its order: CPUID leaf
// 1 EDX, 0x80000001 EDX and ECX, leaf 1 ECX, leaf 7 EBX and ECX. AVX-512 and
// others whose state the kernel does not switch on (XCR0) are left out.
var cpuFlags = []struct {
	word  int
	names string
}{
	{0, "0fpu 4tsc 5msr 6pae 8cx8 13pge 15cmov 16pat 19clflush 23mmx 24fxsr 25sse 26sse2 28ht"},
	{1, "11syscall 20nx 26pdpe1gb 27rdtscp 29lm"},
	{3, "0pni 1pclmulqdq 9ssse3 12fma 13cx16 19sse4_1 20sse4_2 22movbe 23popcnt 25aes 26xsave 28avx 29f16c 30rdrand 31hypervisor"},
	{2, "0lahf_lm 5abm 6sse4a"},
	{4, "3bmi1 5avx2 8bmi2 9erms 18rdseed 19adx 23clflushopt 24clwb 29sha_ni"},
	{5, "9vaes 10vpclmulqdq 22rdpid"},
}

func procCpuinfo(k *Kernel, p *Process) string {
	le := binary.LittleEndian
	_, vb, vc, vd := arch.CPUID(0, 0)
	vendor := le.AppendUint32(le.AppendUint32(le.AppendUint32(nil, vb), vd), vc)
	sig, misc, c1, d1 := arch.CPUID(1, 0)
	family, model := sig>>8&15, sig>>4&15
	if family == 15 {
		family += sig >> 20 & 0xff
	}
	if family >= 6 {
		model |= sig >> 16 & 15 << 4
	}
	var name []byte
	ext, _, _, _ := arch.CPUID(0x80000000, 0)
	for l := uint32(0x80000002); l <= 0x80000004 && l <= ext; l++ {
		a, b, c, d := arch.CPUID(l, 0)
		for _, v := range []uint32{a, b, c, d} {
			name = le.AppendUint32(name, v)
		}
	}
	_, _, ec, ed := arch.CPUID(0x80000001, 0)
	_, b7, c7, _ := arch.CPUID(7, 0)
	words := [6]uint32{d1, ed, ec, c1, b7, c7}
	var flags []string
	for _, f := range cpuFlags {
		for _, s := range strings.Fields(f.names) {
			var bit uint
			var n string
			if fmt.Sscanf(s, "%d%s", &bit, &n); n != "" && words[f.word]>>bit&1 != 0 {
				flags = append(flags, n)
			}
		}
	}
	_, freq, _ := shim.ClockParams()
	mhz := float64(freq) / 1e6
	var b strings.Builder
	for i := 0; i < runtime.NumCPU(); i++ {
		fmt.Fprintf(&b, "processor\t: %d\nvendor_id\t: %s\ncpu family\t: %d\nmodel\t\t: %d\nmodel name\t: %s\nstepping\t: %d\n"+
			"cpu MHz\t\t: %.3f\nphysical id\t: 0\nsiblings\t: %d\ncore id\t\t: %d\ncpu cores\t: %d\nfpu\t\t: yes\nfpu_exception\t: yes\n"+
			"cpuid level\t: 13\nwp\t\t: yes\nflags\t\t: %s\nbogomips\t: %.2f\nclflush size\t: %d\ncache_alignment\t: 64\n\n",
			i, vendor, family, model, strings.TrimSpace(cString(name)), sig&15, mhz, runtime.NumCPU(), i, runtime.NumCPU(),
			strings.Join(flags, " "), 2*mhz, misc>>8&0xff*8)
	}
	return b.String()
}
