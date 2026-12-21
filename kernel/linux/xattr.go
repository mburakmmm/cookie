package linux

// Extended attributes, M07. None of Cookie's file systems store xattrs
// (tmpfs, procfs, sysfs, and ext2 as mounted, without the ext_attr
// feature), so every one behaves as a Linux file system with no xattr
// handlers: listing gives an empty list, reading, setting and removing fail
// with EOPNOTSUPP. The path or fd is still resolved first, so missing
// files and bad descriptors give their own errors.

const (
	nrSetxattr, nrLsetxattr, nrFsetxattr          = 5, 6, 7
	nrGetxattr, nrLgetxattr, nrFgetxattr          = 8, 9, 10
	nrListxattr, nrLlistxattr, nrFlistxattr       = 11, 12, 13
	nrRemovexattr, nrLremovexattr, nrFremovexattr = 14, 15, 16
)

func (k *Kernel) sysXattr(t *Thread, nr uint64, a0 uint64) int64 {
	op := (nr - nrSetxattr) % 3 // 0 path, 1 lpath, 2 fd
	if op == 2 {
		if e := t.p.fds.fd[int(int32(a0))]; e == nil {
			return -EBADF
		}
	} else {
		path, e := k.pathArg(t, a0)
		if e != 0 {
			return e
		}
		if _, e := k.lookupLocked(t, lookupReq{dirfd: atFDCWD, path: path, follow: op == 0}); e != 0 {
			return e
		}
	}
	switch nr {
	case nrListxattr, nrLlistxattr, nrFlistxattr:
		return 0 // no attributes
	}
	return -EOPNOTSUPP
}
