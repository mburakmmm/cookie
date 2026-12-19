package main

// M06 guest modes (persistent I/O and networking).
//
//	m06blk write SEED   write a pattern over the disk, flush
//	m06blk verify SEED  read it back after a reboot (persistence)

import (
	"fmt"
	"os"
	"time"

	"cookie/kernel/virtio"
	"cookie/shim"
)

func pattern(seed uint64, off int64, p []byte) {
	for i := range p {
		x := uint64(off+int64(i)) ^ seed
		x ^= x >> 13
		x *= 0x9e3779b97f4a7c15
		p[i] = byte(x >> 56)
	}
}

func runM06Blk() {
	if len(os.Args) < 4 {
		check("m06blk-args", false, "usage: m06blk write|verify SEED")
		return
	}
	var seed uint64
	fmt.Sscan(os.Args[3], &seed)
	devs := virtio.Find(virtio.DeviceBlock)
	if len(devs) == 0 {
		check("virtio-blk-present", false, "no virtio-blk device (DISK=...)")
		return
	}
	b, err := virtio.OpenBlk(devs[0])
	check("virtio-blk-open", err == nil, fmt.Sprintf("err=%v sectors=%d ro=%v features=%#x", err, b.Sectors, b.ReadOnly, devFeatures(b)))
	if err != nil {
		return
	}
	// Spread writes over the disk: 64 KiB chunks at 1 MiB strides plus the
	// last sector, then misaligned and out-of-range accesses.
	t0 := time.Now()
	buf := make([]byte, 64<<10)
	var n, bad int
	for off := int64(0); off+int64(len(buf)) <= b.Size(); off += 1 << 20 {
		if os.Args[2] == "write" {
			pattern(seed, off, buf)
			if err := b.WriteAt(buf, off); err != nil {
				check("virtio-blk-write", false, err.Error())
				return
			}
		} else {
			if err := b.ReadAt(buf, off); err != nil {
				check("virtio-blk-read", false, err.Error())
				return
			}
			want := make([]byte, len(buf))
			pattern(seed, off, want)
			if string(want) != string(buf) {
				bad++
			}
		}
		n++
	}
	if os.Args[2] == "write" {
		err := b.Flush()
		check("virtio-blk-write-flush", err == nil, fmt.Sprintf("chunks=%d bytes=%d flush=%v in %v", n, n*len(buf), err, time.Since(t0).Round(time.Millisecond)))
	} else {
		check("virtio-blk-persistence", bad == 0 && n > 0, fmt.Sprintf("chunks=%d mismatched=%d in %v", n, bad, time.Since(t0).Round(time.Millisecond)))
	}
	e1 := b.ReadAt(make([]byte, 100), 0)
	e2 := b.ReadAt(make([]byte, 512), b.Size())
	e3 := b.WriteAt(make([]byte, 512), -512)
	check("virtio-blk-bounds", e1 != nil && e2 != nil && e3 != nil, fmt.Sprintf("unaligned=%v beyond-end=%v negative=%v", e1 != nil, e2 != nil, e3 != nil))
	check("dma-accounted", shim.DMAPages() > 0, fmt.Sprintf("dma_pages=%d reads=%d writes=%d flushes=%d", shim.DMAPages(), b.Reads, b.Writes, b.Flushes))
}

func devFeatures(b *virtio.Blk) uint64 {
	if b == nil {
		return 0
	}
	return b.Features()
}
