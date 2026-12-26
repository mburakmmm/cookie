package linux

import (
	"fmt"
	"runtime"
	"strings"

	"cookie/shim"
)

func procCpuinfo(k *Kernel, p *Process) string {
	var b strings.Builder
	for i := 0; i < runtime.NumCPU(); i++ {
		fmt.Fprintf(&b, "processor\t: %d\nBogoMIPS\t: 2000.00\nFeatures\t: %s\nCPU implementer\t: 0x00\n"+
			"CPU architecture: 8\nCPU variant\t: 0x0\nCPU part\t: 0x051\nCPU revision\t: 0\n\n", i, hwcapNames())
	}
	return b.String()
}

func hwcapNames() string {
	hw := shim.Snapshot().HWCAP
	names := []string{"fp", "asimd", "evtstrm", "aes", "pmull", "sha1", "sha2", "crc32", "atomics", "fphp", "asimdhp",
		"cpuid", "asimdrdm", "jscvt", "fcma", "lrcpc", "dcpop", "sha3", "sm3", "sm4", "asimddp", "sha512", "sve",
		"asimdfhm", "dit", "uscat", "ilrcpc", "flagm", "ssbs", "sb", "paca", "pacg"}
	var out []string
	for i, n := range names {
		if hw&(1<<uint(i)) != 0 && n != "cpuid" {
			out = append(out, n)
		}
	}
	return strings.Join(out, " ")
}
