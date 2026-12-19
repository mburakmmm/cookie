package linux

import (
	"time"
)

// File data access shared by tmpfs (inode.data) and ext2 (page cache). Every
// read, write, size query and truncate of a regular file goes through here.

// isize is the size of a regular file (or symlink target) in bytes.
func (k *Kernel) isize(i *inode) int64 {
	if i.x != nil {
		return i.x.size
	}
	return int64(len(i.data))
}

// readAt returns up to n bytes of i at off (nil at EOF).
func (k *Kernel) readAt(i *inode, off, n int64) ([]byte, int64) {
	if i.x != nil {
		b, err := i.x.fs.readFile(i.x, off, n)
		return b, ext2Errno(err)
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
		return ext2Errno(i.x.fs.writeFile(i.x, off, b))
	}
	end := off + int64(len(b))
	if e := k.resizeLocked(i, max(end, int64(len(i.data)))); e != 0 {
		return e
	}
	copy(i.data[off:], b)
	return 0
}

// setSize truncates or extends (with zeros) a regular file.
func (k *Kernel) setSize(i *inode, size int64) int64 {
	if i.x != nil {
		if size > i.x.size { // extension: a hole, read as zeros
			if i.x.fs.readOnly {
				return -EROFS
			}
			i.x.size = size
			return 0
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

// roFS reports whether i lives on a read-only mount.
func roFS(i *inode) bool { return i.x != nil && i.x.fs.readOnly }

// fsKey identifies the file system of i (EXDEV checks, st_dev).
func fsKey(i *inode) uint32 {
	if i.x != nil {
		return i.x.fs.devID
	}
	if i.synth {
		return 0x3 // proc/sys
	}
	return tmpfsDevice
}

// dirLoad makes sure an ext2 directory's entries are in memory.
func (k *Kernel) dirLoad(d *inode) {
	if d.x != nil && d.isDir() && !d.x.dirLoaded {
		if err := d.x.fs.loadDir(d); err != nil {
			d.x.fs.errs++
			d.x.dirLoaded = true // reported once; the directory reads as empty
		}
	}
}

// dirChanged records a modification of directory d (written at sync).
func dirChanged(d *inode) {
	if d.x != nil {
		d.x.dirDirty = true
	}
}

// linkGone is called after the last name of i went away.
func (k *Kernel) linkGone(i *inode) {
	if i.x == nil || i.nlink > 0 && !i.isDir() {
		return
	}
	if i.openCount > 0 {
		i.x.fs.orphans[i.x.no] = i
		return
	}
	i.x.fs.release(i)
}

// fileClosed is called when the last open file of i closes.
func (k *Kernel) fileClosed(i *inode) {
	if i.x != nil && i.unlinked && i.openCount == 0 {
		i.x.fs.release(i)
	}
}

// syncAll writes back every ext2 mount (sync, reboot, periodic writeback).
func (k *Kernel) syncAll() int64 {
	var e int64
	for _, m := range k.mounts {
		if m.ext != nil {
			if r := ext2Errno(m.ext.sync()); r != 0 {
				e = r
			}
		}
	}
	return e
}

// writeback runs the periodic flush of dirty ext2 data (as Linux's
// dirty_writeback_centisecs, 5 s).
func (k *Kernel) writeback() {
	for {
		time.Sleep(5 * time.Second)
		k.mu.Lock()
		k.syncAll()
		k.mu.Unlock()
	}
}
