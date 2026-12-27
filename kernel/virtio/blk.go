package virtio

import (
	"errors"
	"fmt"
	"sync"
	"time"
	"unsafe"

	"cookie/shim"
)

// virtio-blk (virtio 1.2 §5.2): 512-byte sectors, read, write, flush.
// Requests are staged through DMA bounce frames owned by the driver.

const (
	blkFeatSegMax   = 1 << 2
	blkFeatRO       = 1 << 5
	blkFeatBlkSize  = 1 << 6
	blkFeatFlush    = 1 << 9
	blkTIn, blkTOut = 0, 1
	blkTFlush       = 4
	blkSOK          = 0
	blkSIOErr       = 1
	blkSUnsupp      = 2

	SectorSize  = 512
	maxReqPages = 62 // 248 KiB per request: a queue of 64 less header and status...
	minReqPages = 16 // ...or 64 KiB if the device does not say that it takes as much
	blkTimeout  = 10 * time.Second
)

var ErrIO = errors.New("virtio-blk: I/O error")

// Blk is a virtio block device.
type Blk struct {
	d        *Device
	q        *Queue
	Sectors  uint64
	ReadOnly bool
	flush    bool
	mu       sync.Mutex // one request in flight at a time (bounce frames)
	hdrPA    uintptr
	hdrVA    uintptr
	reqPages int
	dataPA   [maxReqPages]uintptr
	dataVA   [maxReqPages]uintptr

	Reads, Writes, Flushes uint64
}

// IsReadOnly reports whether the device refuses writes (VIRTIO_BLK_F_RO).
func (b *Blk) IsReadOnly() bool { return b.ReadOnly }

// OpenBlk initialises a virtio-blk device.
func OpenBlk(info shim.Dev) (*Blk, error) {
	d, err := Open(info, blkFeatSegMax|blkFeatRO|blkFeatFlush|blkFeatBlkSize)
	if err != nil {
		return nil, err
	}
	q, err := d.Queue(0, 64)
	if err != nil {
		return nil, err
	}
	b := &Blk{d: d, q: q, Sectors: d.Config64(0), ReadOnly: d.Features&blkFeatRO != 0, flush: d.Features&blkFeatFlush != 0}
	if b.hdrPA, b.hdrVA = shim.DMAAlloc(); b.hdrPA == 0 {
		return nil, errors.New("virtio-blk: out of DMA memory")
	}
	b.reqPages = minReqPages
	if d.Features&blkFeatSegMax != 0 && d.Config32(12) >= maxReqPages && q.size >= maxReqPages+2 {
		b.reqPages = maxReqPages
	}
	for i := range b.dataPA[:b.reqPages] {
		if b.dataPA[i], b.dataVA[i] = shim.DMAAlloc(); b.dataPA[i] == 0 {
			return nil, errors.New("virtio-blk: out of DMA memory")
		}
	}
	d.Ready()
	return b, nil
}

// Size is the capacity in bytes.
func (b *Blk) Size() int64 { return int64(b.Sectors) * SectorSize }

// request runs one request of n bytes at sector (n <= reqPages pages, sector aligned).
func (b *Blk) request(typ uint32, sector uint64, n int) error {
	put32(b.hdrVA, typ)
	put32(b.hdrVA+4, 0)
	put64(b.hdrVA+8, sector)
	*(*byte)(unsafe.Pointer(b.hdrVA + 16)) = 0xff // status, written by the device
	bufs := []Buf{{PA: b.hdrPA, Len: 16}}
	for i := 0; n > 0; i++ {
		l := min(n, shim.PageSize)
		bufs = append(bufs, Buf{PA: b.dataPA[i], Len: uint32(l), Write: typ == blkTIn})
		n -= l
	}
	bufs = append(bufs, Buf{PA: b.hdrPA + 16, Len: 1, Write: true})
	if _, err := b.q.Do(bufs, blkTimeout); err != nil {
		return err
	}
	switch st := *(*byte)(unsafe.Pointer(b.hdrVA + 16)); st {
	case blkSOK:
		return nil
	case blkSUnsupp:
		return fmt.Errorf("%w: request type %d unsupported", ErrIO, typ)
	default:
		return fmt.Errorf("%w: status %d at sector %d", ErrIO, st, sector)
	}
}

func (b *Blk) check(off int64, n int) error {
	if off < 0 || off%SectorSize != 0 || n%SectorSize != 0 || off+int64(n) > b.Size() || off+int64(n) < off {
		return fmt.Errorf("%w: unaligned or out-of-range access off=%d len=%d", ErrIO, off, n)
	}
	return nil
}

// ReadAt reads len(p) bytes at off (both multiples of 512).
func (b *Blk) ReadAt(p []byte, off int64) error {
	if err := b.check(off, len(p)); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for len(p) > 0 {
		n := min(len(p), b.reqPages*shim.PageSize)
		if err := b.request(blkTIn, uint64(off/SectorSize), n); err != nil {
			return err
		}
		for i, done := 0, 0; done < n; i++ {
			l := min(n-done, shim.PageSize)
			copy(p[done:done+l], unsafe.Slice((*byte)(unsafe.Pointer(b.dataVA[i])), l))
			done += l
		}
		b.Reads++
		p, off = p[n:], off+int64(n)
	}
	return nil
}

// WriteAt writes len(p) bytes at off (both multiples of 512).
func (b *Blk) WriteAt(p []byte, off int64) error {
	if b.ReadOnly {
		return fmt.Errorf("%w: device is read-only", ErrIO)
	}
	if err := b.check(off, len(p)); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for len(p) > 0 {
		n := min(len(p), b.reqPages*shim.PageSize)
		for i, done := 0, 0; done < n; i++ {
			l := min(n-done, shim.PageSize)
			copy(unsafe.Slice((*byte)(unsafe.Pointer(b.dataVA[i])), l), p[done:done+l])
			done += l
		}
		if err := b.request(blkTOut, uint64(off/SectorSize), n); err != nil {
			return err
		}
		b.Writes++
		p, off = p[n:], off+int64(n)
	}
	return nil
}

// Flush makes completed writes durable (no-op without VIRTIO_BLK_F_FLUSH:
// the device then has no volatile cache to flush).
func (b *Blk) Flush() error {
	if !b.flush {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	put32(b.hdrVA, blkTFlush)
	put32(b.hdrVA+4, 0)
	put64(b.hdrVA+8, 0)
	*(*byte)(unsafe.Pointer(b.hdrVA + 16)) = 0xff
	if _, err := b.q.Do([]Buf{{PA: b.hdrPA, Len: 16}, {PA: b.hdrPA + 16, Len: 1, Write: true}}, blkTimeout); err != nil {
		return err
	}
	if st := *(*byte)(unsafe.Pointer(b.hdrVA + 16)); st != blkSOK {
		return fmt.Errorf("%w: flush status %d", ErrIO, st)
	}
	b.Flushes++
	return nil
}

// Features returns the negotiated feature bits.
func (b *Blk) Features() uint64 { return b.d.Features }
