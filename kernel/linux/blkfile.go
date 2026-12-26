package linux

import "fmt"

// Block devices as files: open(2) for reading, read, pread, lseek and the
// size ioctls, as Linux's block special files behave for a reader. What a
// mounted file system has not written back yet is not seen here, as on
// Linux, whose buffer cache of the device is not the files' page cache.
//
// Not provided: opening for writing (ENXIO, as every open was before),
// mmap, sendfile from a device (EINVAL: callers fall back to read), and
// the partitioning ioctls.

const (
	blkRoGet      = 0x125e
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

func (k *Kernel) blkIoctl(t *Thread, b *blockDev, cmd uint32, arg uint64) int64 {
	var v [8]byte
	out := v[:4]
	switch cmd {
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
