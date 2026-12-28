package linux

import "fmt"

// UseDriver says that a driver has found a device of its own. Each has a
// version, which changes with it (scripts/driver-versions.sh). As on Linux
// it is in /sys/module/<name>/version; only the ones in use are there, as
// where Linux loads its drivers when a device wants them.
func (k *Kernel) UseDriver(name, version string) {
	if k.useDriver(name, version) {
		fmt.Fprintf(k.log, "[driver] %s %s\n", name, version)
	}
}

func (k *Kernel) useDriver(name, version string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.drivers[name] != "" {
		return false
	}
	if k.drivers == nil {
		k.drivers = map[string]string{}
	}
	k.drivers[name] = version
	for _, m := range k.mounts {
		if m.fstype == "sysfs" && m.root.ents["module"] != nil {
			k.fs.link(m.root.ents["module"], name, k.sysDriver(version))
		}
	}
	return true
}

func (k *Kernel) sysDriver(version string) *inode {
	return k.staticDir(map[string]*inode{"version": k.dynFile(func(*Kernel, *Process) string { return version + "\n" }, 0444)})
}

// sysModules is /sys/module.
func (k *Kernel) sysModules() *inode {
	l := map[string]*inode{}
	for name, version := range k.drivers {
		l[name] = k.sysDriver(version)
	}
	return k.staticDir(l)
}
