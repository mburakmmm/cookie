package linux

import (
	"errors"
	"fmt"
	"slices"
	"sync"
)

// Block devices as files: read, write, lseek, fsync, the size ioctls and
// BLKRRPART, as Linux's block special files behave. There is no cache: a
// write is on its way to the disk when it returns, and fsync makes it
// durable. What a mounted file system has not written back yet is not seen
// here, as on Linux.
//
// A device with a mounted file system on it cannot be opened for writing
// (EPERM), nor be mounted while it is (EBUSY): Linux built without
// CONFIG_BLK_DEV_WRITE_MOUNTED.
//
// Not provided: mmap, sendfile from a device (EINVAL: callers fall back to
// read), and the ioctls that change single partitions.

const (
	blkRoSet      = 0x125d
	blkRoGet      = 0x125e
	blkRrPart     = 0x125f
	blkFlsBuf     = 0x1261
	blkGetSize    = 0x1260
	blkSszGet     = 0x1268
	blkPbszGet    = 0x127b
	blkBszGet     = 0x80081270
	blkGetSize64  = 0x80081272
	blkReadChunk  = 256 << 10 // disk bytes in one kernel buffer
	blkSoftSector = pageSize  // the block size of an unmounted device
)

// blkRange gives the sectors that hold [off, off+n) of a device of the
// given size, and where off is in them; n is cut at the end and at one chunk.
func blkRange(size, off, n int64) (first int64, length int, skip, count int64) {
	if off < 0 || off >= size || n <= 0 {
		return 0, 0, 0, 0
	}
	n = min(n, size-off, blkReadChunk)
	first = off &^ (sectorSize - 1)
	end := min((off+n+sectorSize-1)&^(sectorSize-1), size)
	return first, int(end - first), off - first, n
}

// blkReadLocked reads at off into the user's buffer. The disk is read
// without k.mu; the caller holds a reference to the open file.
func (k *Kernel) blkReadLocked(t *Thread, b *blockDev, off int64, buf, n uint64) int64 {
	var done int64
	for uint64(done) < n {
		first, length, skip, count := blkRange(b.dev.Size(), off+done, int64(n)-done)
		if count == 0 {
			break // the end
		}
		p := make([]byte, length)
		k.mu.Unlock()
		err := b.dev.ReadAt(p, first)
		if err != nil && length > pageSize { // a part that cannot be read does not take the pages before it along
			good := 0
			for ; good < length; good += pageSize {
				if e := b.dev.ReadAt(p[good:min(good+pageSize, length)], first+int64(good)); e != nil {
					err = e
					break
				}
			}
			if n := int64(good) - skip; n > 0 { // (the next round meets the error)
				err, count = nil, min(count, n)
			}
		}
		k.mu.Lock()
		e := int64(0)
		if err != nil {
			fmt.Fprintf(k.log, "[linux] %s: read at %d: %v\n", b.name, first, err)
			e = -EIO
		} else if k.copyOutLocked(t.p, buf+uint64(done), p[skip:skip+count]) != nil {
			e = -EFAULT
		}
		if e != 0 {
			if done > 0 {
				return done
			}
			return e
		}
		done += count
		if t.p.exiting || t.exit {
			break // (a signal that is handled does not cut a disk read short)
		}
	}
	return done
}

// blkOpenLocked counts the open files of a device; closed is its end. With
// O_EXCL the device is the opener's alone: not mounted, not opened so by
// anybody else, nor another part of the same bytes; and it cannot be mounted.
func (k *Kernel) blkOpenLocked(b *blockDev, write, excl bool) int64 {
	if excl && (k.blockMounted(b.dev) || k.blockClaimed(b)) {
		return -EBUSY
	}
	if write && k.blockMounted(b.dev) {
		return -EPERM
	}
	b.opens++
	b.claimed = b.claimed || excl
	if write {
		b.writers++
	}
	return 0
}

func (k *Kernel) blockClaimed(b *blockDev) bool {
	return slices.ContainsFunc(k.blocks, func(x *blockDev) bool { return x.claimed && x.overlaps(b) })
}

func (b *blockDev) closed(write, excl bool) {
	b.opens--
	if excl {
		b.claimed = false
	}
	if write {
		b.writers--
	}
}

// blkWriteLocked writes the user's buffer at off, as blkReadLocked reads.
func (k *Kernel) blkWriteLocked(t *Thread, b *blockDev, off int64, buf, n uint64) int64 {
	if readOnlyDev(b.dev) {
		return -EPERM
	}
	if n == 0 {
		return 0
	}
	if off >= b.dev.Size() {
		return -ENOSPC
	}
	var done int64
	for uint64(done) < n {
		first, length, skip, count := blkRange(b.dev.Size(), off+done, int64(n)-done)
		if count == 0 {
			break // the end
		}
		p := make([]byte, length)
		e := int64(0)
		if k.copyInLocked(t.p, buf+uint64(done), p[skip:skip+count]) != nil {
			e = -EFAULT
		} else {
			k.mu.Unlock()
			err := b.writeAt(p, first, skip, count)
			k.mu.Lock()
			if err != nil {
				fmt.Fprintf(k.log, "[linux] %s: write at %d: %v\n", b.name, first, err)
				e = -EIO
			}
		}
		if e != 0 {
			if done > 0 {
				return done
			}
			return e
		}
		done += count
		if t.p.exiting || t.exit {
			break
		}
	}
	return done
}

// writeAt writes whole sectors of which only [skip, skip+count) is new.
func (b *blockDev) writeAt(p []byte, first, skip, count int64) error {
	if skip == 0 && count == int64(len(p)) {
		return b.dev.WriteAt(p, first)
	}
	b.rmw.Lock() // two writers of one sector
	defer b.rmw.Unlock()
	old := make([]byte, sectorSize)
	if skip > 0 {
		if err := b.dev.ReadAt(old, first); err != nil {
			return err
		}
		copy(p[:skip], old)
	}
	if end := skip + count; end < int64(len(p)) {
		last := int64(len(p)) - sectorSize
		if err := b.dev.ReadAt(old, first+last); err != nil {
			return err
		}
		copy(p[end:], old[end-last:])
	}
	return b.dev.WriteAt(p, first)
}

// addPartitions registers the partitions of a disk.
func (k *Kernel) addPartitions(w *blockDev, parts []*partition) {
	if len(parts) == 0 {
		return
	}
	at := len(k.blocks)
	for i, b := range k.blocks {
		if b == w {
			at = i + 1
		}
	}
	var l []*blockDev
	sep := ""
	if c := w.name[len(w.name)-1]; c >= '0' && c <= '9' { // nvme0n1p1
		sep = "p"
	}
	for _, p := range parts {
		l = append(l, &blockDev{rdev: w.rdev + uint32(p.index), name: fmt.Sprintf("%s%s%d", w.name, sep, p.index), dev: p, part: p, disk: w.dev, rmw: w.rmw})
	}
	k.blocks = append(k.blocks[:at:at], append(l, k.blocks[at:]...)...)
	fmt.Fprintf(k.log, "[linux] %s: %s, %d partitions\n", w.name, map[bool]string{true: "MBR", false: "GPT"}[parts[0].typ == ""], len(parts))
}

// rereadPartitions is BLKRRPART: the partitions as the disk has them now.
func (k *Kernel) rereadPartitions(w *blockDev) int64 {
	if w.part != nil {
		return -EINVAL
	}
	k.mu.Unlock() // (a disk that does not answer holds up nobody else)
	parts, err := readPartitions(w.dev)
	k.mu.Lock()
	if err != nil && !errors.Is(err, errNoGPT) {
		return -EIO
	}
	if k.blockMounted(w.dev) {
		return -EBUSY
	}
	if k.blockByDev(w.dev) != w {
		return -ENODEV
	}
	var keep, gone []*blockDev
	for _, b := range k.blocks {
		if b.disk != w.dev || b.part == nil {
			keep = append(keep, b)
		} else if b.opens > 0 {
			return -EBUSY
		} else {
			gone = append(gone, b)
		}
	}
	k.blocks = keep
	k.addPartitions(w, parts)
	k.diskNodes(w.dev, gone)
	k.sysDiskGone(gone)
	k.sysDisk(w)
	return 0
}

// blockNode makes the device's node in the devtmpfs d.
func (k *Kernel) blockNode(d *inode, b *blockDev) {
	i := k.fs.newInode(sIFBLK|0600, 0, 0) // as devtmpfs on Linux: brw------- root root
	i.rdev = b.rdev
	k.fs.link(d, b.name, i)
}

func newDisk(rdev uint32, name string, d BlockDevice) *blockDev {
	return &blockDev{rdev: rdev, name: name, dev: d, disk: d, rmw: &sync.Mutex{}}
}

func (k *Kernel) blkIoctl(t *Thread, b *blockDev, cmd uint32, arg uint64) int64 {
	var v [8]byte
	out := v[:4]
	switch cmd {
	case blkRrPart, blkFlsBuf:
		if !t.cred.can(capSysAdmin) {
			return -EACCES
		}
		if cmd == blkRrPart {
			return k.rereadPartitions(b)
		}
		return 0 // nothing is kept
	case blkRoSet:
		if !t.cred.can(capSysAdmin) {
			return -EACCES
		}
		if k.copyInLocked(t.p, arg, out) != nil {
			return -EFAULT
		}
		if v != [8]byte{} { // what is mounted for writing goes on, as on Linux
			softReadOnly.Store(b.dev, true)
		} else {
			softReadOnly.Delete(b.dev)
			unlock(b.dev, "BLKROSET")
		}
		return 0
	case blkGetSize64:
		out = v[:]
		put64(out, uint64(b.dev.Size()))
	case blkGetSize:
		out = v[:]
		put64(out, uint64(b.dev.Size()/sectorSize))
	case blkSszGet, blkPbszGet:
		put32(out, sectorSize)
	case blkBszGet:
		put32(out, blkSoftSector)
	case blkRoGet:
		if readOnlyDev(b.dev) {
			put32(out, 1)
		}
	default:
		return -ENOTTY
	}
	if k.copyOutLocked(t.p, arg, out) != nil {
		return -EFAULT
	}
	return 0
}
