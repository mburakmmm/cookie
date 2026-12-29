package linux

import (
	"fmt"
	"runtime"
)

// cpuFiles is /sys/devices/system/cpu. Every CPU is told as a core of its own
// in one package, as in /proc/cpuinfo: which of them are threads of one core
// is not found out.
func (k *Kernel) cpuFiles(online func(*Kernel, *Process) string) map[string]*inode {
	n := runtime.NumCPU()
	text := func(s string) *inode { return k.dynFile(func(*Kernel, *Process) string { return s + "\n" }, 0444) }
	mask := func(from, to int) string {
		s := ""
		for d := (n - 1) / 4; d >= 0; d-- {
			v := 0
			for b := range 4 {
				if c := d*4 + b; c >= from && c <= to {
					v |= 1 << b
				}
			}
			if s += fmt.Sprintf("%x", v); d%8 == 0 && d > 0 {
				s += ","
			}
		}
		return s
	}
	all := "0"
	if n > 1 {
		all = fmt.Sprintf("0-%d", n-1)
	}
	m := map[string]*inode{"online": k.dynFile(online, 0444), "possible": k.dynFile(online, 0444), "present": k.dynFile(online, 0444),
		"offline": text(""), "isolated": text(""), "kernel_max": text(fmt.Sprint(n - 1))}
	for i := range n {
		id := fmt.Sprint(i)
		t := map[string]*inode{"physical_package_id": text("0"), "core_id": text(id)}
		for _, s := range []string{"thread_siblings", "core_cpus"} {
			t[s], t[s+"_list"] = text(mask(i, i)), text(id)
		}
		for _, s := range []string{"core_siblings", "package_cpus"} {
			t[s], t[s+"_list"] = text(mask(0, n-1)), text(all)
		}
		m["cpu"+id] = k.staticDir(map[string]*inode{"topology": k.staticDir(t)})
	}
	return m
}
