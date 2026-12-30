package linux

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
)

// File data access shared by tmpfs (inode.data) and ext2 (page cache). Every
// read, write, size query and truncate of a regular file goes through here.

// isize is the size of a regular file (or symlink target) in bytes.
func (k *Kernel) isize(i *inode) int64 { return inodeSize(i) }

func inodeSize(i *inode) int64 {
	if i.fz != nil {
		return i.fz.size
	}
	if i.x != nil {
		return i.x.size
	}
	if i.mq != nil {
		return mqFileSize
	}
	if i.mem != nil {
		return int64(i.mem.size)
	}
	return int64(len(i.data))
}

// readAt returns up to n bytes of i at off (nil at EOF).
func (k *Kernel) readAt(i *inode, off, n int64) ([]byte, int64) {
	if i.again != nil && off == 0 { // from the start once more: what there is now
		if i.served {
			s := i.again()
			if i.readErr = genErr(s); i.readErr != 0 {
				s = ""
			}
			i.data = []byte(s)
		}
		i.served = true
	}
	if i.readErr != 0 {
		return nil, -i.readErr
	}
	if i.efv != nil {
		k.efiRefresh(i) // each read asks the firmware: end of file once the variable is gone
	}
	if i.x != nil {
		b, err := i.x.fs.readFile(i.x, off, n)
		return b, ext2Errno(err)
	}
	if i.mem != nil {
		if off+n < off {
			n = int64(i.mem.size) - off
		}
		return i.mem.read(off, n), 0
	}
	if off >= int64(len(i.data)) {
		return nil, 0
	}
	end := min(int64(len(i.data)), off+n)
	if end < off {
		end = int64(len(i.data))
	}
	return i.data[off:end], 0
}

// writeAt stores b at off, growing the file.
func (k *Kernel) writeAt(i *inode, off int64, b []byte) int64 {
	if i.x != nil {
		if i.x.swap {
			return -ETXTBSY
		}
		return ext2Errno(i.x.fs.writeFile(i.x, off, b))
	}
	end := off + int64(len(b))
	if e := k.resizeLocked(i, max(end, k.isize(i))); e != 0 {
		return e
	}
	if i.mem != nil {
		return i.mem.write(off, b)
	}
	copy(i.data[off:], b)
	return 0
}

// setSize truncates or extends (with zeros) a regular file.
func (k *Kernel) setSize(i *inode, size int64) int64 {
	if i.mq != nil {
		return 0
	}
	if i.x != nil {
		if i.x.swap {
			return -ETXTBSY
		}
		if size > i.x.size { // extension: a hole, read as zeros
			if i.x.fs.readOnly {
				return -EROFS
			}
			if size > maxFileSize(i) {
				return -EFBIG
			}
			return ext2Errno(i.x.fs.extend(i.x, size))
		}
		return ext2Errno(i.x.fs.truncate(i.x, size))
	}
	return k.resizeLocked(i, size)
}

// fileBytes returns the whole content of a regular file (execve, ld.so).
func (k *Kernel) fileBytes(i *inode) ([]byte, int64) {
	b, e := k.readAt(i, 0, k.isize(i))
	if i.x == nil {
		b = append([]byte(nil), b...)
	}
	return b, e
}

// maxFileSize is the largest size of regular file i (s_maxbytes, on ext4
// per inode format).
func maxFileSize(i *inode) int64 {
	if i.x == nil {
		return math.MaxInt64
	}
	return i.x.fs.maxFile(i.x)
}

// roAt reports whether i, reached through mount m, may not be changed: a
// read-only mount (MS_RDONLY on that mount, as a read-only bind) or a
// read-only file system.
func roAt(m *mount, i *inode) bool {
	return m != nil && (m.flags&msRdonly != 0 || m.superRO()) || i.x != nil && i.x.fs.readOnly
}

// fsKey identifies the file system of i (EXDEV checks, st_dev).
func fsKey(i *inode) uint32 {
	if i.fz != nil {
		return i.fz.c.dev
	}
	if i.x != nil {
		return i.x.fs.devID
	}
	if i.synth {
		for r := i; r != nil; r = r.parent {
			if r.dev != 0 {
				return r.dev
			}
			if r.parent == r {
				break
			}
		}
		return 0x3 // proc/sys
	}
	if i.tm != nil {
		return i.tm.dev
	}
	return tmpfsDevice
}

// dirLoad makes sure a disk directory's entries are in memory. Whoever
// decides on or changes the contents of a directory (is it empty? rewrite
// it) must call it first and refuse on an error: a directory that could
// not be read lists as empty but must never be written back as such.
func (k *Kernel) dirLoad(d *inode) int64 {
	if d.x == nil || !d.isDir() {
		return 0
	}
	if !d.x.dirLoaded {
		if err := d.x.fs.loadDir(d); err != nil {
			d.x.fs.errs++
			fmt.Fprintf(k.log, "[linux] %s-fs error: directory inode %d: %v (reads as empty)\n", d.x.fs.name, d.x.no, err)
			d.x.dirLoaded = true // reported once; the directory reads as empty
			d.x.dirErr = ext2Errno(err)
		}
	}
	return d.x.dirErr
}

// dirChanged records a modification of directory d (written at sync).
func dirChanged(d *inode) {
	if d.x != nil {
		d.x.dirDirty = true
	}
}

// linkGone is called after the last name of i went away.
func (k *Kernel) linkGone(i *inode) {
	if i.x == nil {
		k.tmpfsFree(i)
	}
	if i.x == nil || i.nlink > 0 && !i.isDir() {
		return
	}
	if i.openCount > 0 || k.inodeMapped(i) {
		i.x.fs.orphans[i.x.no] = i
		i.x.fs.orphanAdd(i)
		if i.openCount == 0 {
			k.deferRelease(i)
		}
		return
	}
	i.x.fs.release(i)
}

// A file stays alive while it is mapped, as on Linux (a mapping holds a
// reference): an unlinked ext2 inode is freed when it is neither open nor
// mapped by any address space. Until then its blocks and page cache stay,
// so a deleted shared library or a replaced running program keeps working.

// inodeMapped reports whether some live address space maps i.
func (k *Kernel) inodeMapped(i *inode) bool {
	seen := map[*addrSpace]bool{}
	for _, p := range k.procs {
		m := p.mm
		if m == nil || m.freed || seen[m] {
			continue
		}
		seen[m] = true
		for _, v := range m.vmas {
			if v.file == i {
				return true
			}
		}
	}
	return false
}

// settleShared is called before the pages of x are written back. While a
// process has x mapped MAP_SHARED and may write to it, every page counts as
// dirty: the kernel does not see those stores. Once the last such mapping
// is gone, what it left is dirty like any other data, for one more
// writeback. (A mapping that can only read never makes a page dirty.)
func (k *Kernel) settleShared(x *extInode) {
	if !x.wshared || k.mappedWritable(x) {
		return
	}
	x.wshared = false
	for _, c := range x.pages {
		c.dirty, x.dirtyPg = true, true
	}
}

// mappedWritable reports whether a live address space has a shared mapping
// of x that is writable or may become so (mprotect).
func (k *Kernel) mappedWritable(x *extInode) bool {
	for _, p := range k.procs {
		m := p.mm
		if m == nil || m.freed {
			continue
		}
		for _, v := range m.vmas {
			if v.shared && v.mayWrite && v.file != nil && v.file.x == x {
				return true
			}
		}
	}
	return false
}

func (k *Kernel) deferRelease(i *inode) {
	if k.mapOrphans == nil {
		k.mapOrphans = map[*inode]bool{}
	}
	k.mapOrphans[i] = true
}

// reapMapOrphansLocked frees the deferred inodes no longer open or mapped.
// Called after mappings go away (munmap, mremap, mmap over a range, exec,
// process death); costs nothing while none is pending.
func (k *Kernel) reapMapOrphansLocked() {
	for i := range k.mapOrphans {
		if i.openCount > 0 || k.inodeMapped(i) {
			continue
		}
		delete(k.mapOrphans, i)
		if i.x == nil {
			k.tmpfsFree(i)
		} else if i.unlinked && !i.x.freed {
			i.x.fs.release(i)
		}
	}
}

// fileClosed is called when the last open file of i closes.
func (k *Kernel) fileClosed(i *inode) {
	if i.dents = nil; i.unlinked {
		k.inodeGone(i)
	}
	k.tmpfsFree(i)
	if i.x != nil && i.unlinked && i.openCount == 0 {
		if k.inodeMapped(i) {
			k.deferRelease(i)
			return
		}
		i.x.fs.release(i)
	}
}

// syncAll writes back every ext2 mount (sync, reboot, periodic writeback).
func (k *Kernel) syncAll() int64 {
	var e int64
	for _, fs := range k.extVolumes() {
		if r := ext2Errno(fs.sync()); r != 0 {
			e = r
		}
	}
	return e
}

// extVolumes lists each mounted ext2 volume once (bind mounts share one).
func (k *Kernel) extVolumes() []*volume {
	var out []*volume
	for _, m := range k.mounts {
		if m.ext != nil && !slices.Contains(out, m.ext) {
			out = append(out, m.ext)
		}
	}
	return out
}

// writeback runs the periodic flush of dirty data, every
// /proc/sys/vm/dirty_writeback_centisecs (5 s at first; 0 or, as on Linux, a negative value: never).
func (k *Kernel) writeback() {
	every := defaultWriteback
	for {
		var tick <-chan time.Time
		if every > 0 {
			tick = time.After(time.Duration(every) * 10 * time.Millisecond)
		}
		select {
		case every = <-k.wbSet:
		case <-tick:
			k.mu.Lock()
			k.syncAll()
			k.mu.Unlock()
		}
	}
}

const defaultWriteback = 500 // hundredths of a second

func setWriteback(k *Kernel, t *Thread, b []byte) int64 {
	if t.cred.EUID != 0 {
		return -EPERM
	}
	n, err := strconv.ParseInt(strings.TrimSpace(string(b)), 10, 32)
	if err != nil {
		return -EINVAL
	}
	k.wbEvery = int(n)
	select { // (one value waits at most: the newest)
	case <-k.wbSet:
	default:
	}
	k.wbSet <- k.wbEvery
	return int64(len(b))
}
