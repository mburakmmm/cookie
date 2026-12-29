package linux

import "fmt"

// ReadFirmware gives a driver a file of the system, /lib/firmware/<name>,
// as Linux's request_firmware does. The root file system must be mounted.
func (k *Kernel) ReadFirmware(name string, limit int64) ([]byte, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	p := &Process{cwd: k.fs.root, root: k.fs.root, cwdM: k.rootMnt, rootM: k.rootMnt} // (only to look for the file)
	if k.initRoot != nil {
		p.cwd, p.root, p.cwdM, p.rootM = k.initRoot.root, k.initRoot.root, k.initRoot, k.initRoot
	}
	path := "/lib/firmware/" + name
	res, e := k.lookupLocked(&Thread{p: p, cred: p.cred}, lookupReq{dirfd: atFDCWD, path: path, follow: true})
	if e != 0 || !res.ino.isReg() {
		return nil, fmt.Errorf("%s is not there", path)
	}
	n := k.isize(res.ino)
	if n > limit {
		return nil, fmt.Errorf("%s is too large (%d bytes)", path, n)
	}
	b := make([]byte, n)
	for at := int64(0); at < n; {
		c, r := k.readAt(res.ino, at, n-at)
		if r != 0 || len(c) == 0 {
			return nil, fmt.Errorf("%s: read error %d", path, -r)
		}
		at += int64(copy(b[at:], c))
	}
	return b, nil
}
