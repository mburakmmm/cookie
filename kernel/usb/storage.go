package usb

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"cookie/kernel/linux"
	"cookie/shim"
)

// Memory sticks and disks: SCSI commands over the Bulk-Only Transport (USB
// Mass Storage Class 1.0; SBC-3). The first unit of a device; blocks of 512
// bytes only.

const (
	classStorage   = 8
	storagePages   = 30 // 120 KiB in one command: more than some sticks take
	storageLimit   = 30 * time.Second
	sectorSize     = 512
	senseNotReady  = 2
	senseIllegal   = 5
	senseAttention = 6
)

type disk struct {
	d        *Device
	f        uint16
	in, out  uint8
	log      io.Writer
	mu       sync.Mutex
	tag      uint32
	pa, va   [storagePages + 1]uintptr // the last: command and status
	blocks   int64
	readOnly bool
	freed    bool
}

// scsiError is what the device says about a command that failed.
type scsiError struct{ key, asc, ascq uint8 }

func (e scsiError) Error() string {
	return fmt.Sprintf("usb: the disk reports %x/%02x/%02x", e.key, e.asc, e.ascq)
}

func startStorage(k *linux.Kernel, d *Device, f *Interface) error {
	s := &disk{d: d, f: uint16(f.Number), log: d.h.log}
	for _, e := range f.Endpoints {
		if e.Kind == epBulk && e.Address&dirIn != 0 && s.in == 0 {
			s.in = e.Address
		} else if e.Kind == epBulk && e.Address&dirIn == 0 && s.out == 0 {
			s.out = e.Address
		}
	}
	if s.in == 0 || s.out == 0 {
		return errors.New("usb: storage without its endpoints")
	}
	for i := range s.pa {
		if s.pa[i], s.va[i] = shim.DMAAlloc(); s.pa[i] == 0 {
			s.free()
			return errors.New("usb: out of memory")
		}
	}
	d.whenGone(s.free)
	d.h.busy.Add(1)
	go func() { // (a disk may take its time: the hub does not wait for it)
		defer d.h.busy.Add(-1)
		if err := s.start(k); err != nil && !errors.Is(err, ErrGone) {
			d.h.logf("%s: %v", d.path, err)
		}
	}()
	return nil
}

func (s *disk) free() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.freed = true
	for i, p := range s.pa {
		if p != 0 {
			shim.DMAFree(p)
			s.pa[i] = 0
		}
	}
}

func (s *disk) start(k *linux.Kernel) error {
	inq := make([]byte, 36)
	if _, err := s.command([]byte{0x12, 0, 0, 0, 36, 0}, inq, false); err != nil {
		return fmt.Errorf("INQUIRY: %w", err)
	}
	if t := inq[0] & 0x1f; t != 0 {
		return fmt.Errorf("a storage device of type %d is not supported", t)
	}
	for t := time.Now(); ; time.Sleep(200 * time.Millisecond) { // it starts, or says that it was just plugged in
		_, err := s.command(make([]byte, 6), nil, false)
		if err == nil {
			break
		}
		var e scsiError
		if !errors.As(err, &e) {
			return err
		}
		if e.asc == 0x3a {
			return errors.New("no medium in it (one put in later is not seen)")
		}
		if time.Since(t) > 20*time.Second {
			return err
		}
	}
	c := make([]byte, 8)
	if _, err := s.command([]byte{0x25, 9: 0}, c, false); err != nil {
		return fmt.Errorf("READ CAPACITY: %w", err)
	}
	last, size := uint64(binary.BigEndian.Uint32(c)), binary.BigEndian.Uint32(c[4:])
	if last == 1<<32-1 {
		c = make([]byte, 32)
		if _, err := s.command([]byte{0x9e, 0x10, 13: 32, 15: 0}, c, false); err != nil {
			return fmt.Errorf("READ CAPACITY(16): %w", err)
		}
		last, size = binary.BigEndian.Uint64(c), binary.BigEndian.Uint32(c[8:])
	}
	if size != sectorSize || last >= 1<<50 {
		return fmt.Errorf("a disk with blocks of %d bytes is not supported", size)
	}
	s.blocks = int64(last) + 1
	m := make([]byte, 192)
	if n, err := s.command([]byte{0x1a, 0, 0x3f, 0, 192, 0}, m, false); err == nil && n >= 4 {
		s.readOnly = m[2]&0x80 != 0
	}
	word := func(from, to int) string { return strings.TrimSpace(string(inq[from:to])) }
	name := k.AddSCSIDisk(s, linux.DiskInfo{Path: s.d.sysPath(uint8(s.f)), Vendor: word(8, 16), Model: word(16, 32), Rev: word(32, 36), Removable: inq[1]&0x80 != 0})
	s.d.h.logf("%s: %s: %s %s, %d MB%s", s.d.path, name, word(8, 16), word(16, 32), s.Size()/1e6,
		map[bool]string{true: ", read-only"}[s.readOnly])
	go func() {
		<-s.d.gone
		k.RemoveDisk(s)
	}()
	return nil
}

// Size is the capacity in bytes.
func (s *disk) Size() int64 { return s.blocks * sectorSize }

// IsReadOnly: a switch on it, or the device, says so.
func (s *disk) IsReadOnly() bool { return s.readOnly }

// command runs one with data in or out of p, and asks why if it failed.
func (s *disk) command(cdb, p []byte, write bool) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.freed {
		return 0, ErrGone
	}
	if len(p) > storagePages*shim.PageSize {
		return 0, errors.New("usb: storage request too long")
	}
	if write {
		s.pages(len(p), func(page []byte, at int) { copy(page, p[at:]) })
	}
	n, err := s.transport(cdb, len(p), write)
	if errors.Is(err, errFailed) {
		var e scsiError
		if m, e2 := s.transport([]byte{0x03, 0, 0, 0, 18, 0}, 18, false); e2 == nil && m >= 14 {
			b := page(s.va[0])
			e = scsiError{b[2] & 15, b[12], b[13]}
		}
		return 0, e
	}
	if err == nil && !write {
		s.pages(n, func(page []byte, at int) { copy(p[at:n], page) })
	}
	return n, err
}

func (s *disk) pages(n int, f func(p []byte, at int)) {
	for i := 0; i*shim.PageSize < n; i++ {
		f(page(s.va[i]), i*shim.PageSize)
	}
}

var errFailed = errors.New("usb: the command failed")

// transport is one command of the Bulk-Only Transport: 31 bytes out, the
// data, 13 bytes in.
func (s *disk) transport(cdb []byte, n int, write bool) (int, error) {
	s.tag++
	w := page(s.va[storagePages])
	clear(w[:31])
	copy(w, "USBC")
	binary.LittleEndian.PutUint32(w[4:], s.tag)
	binary.LittleEndian.PutUint32(w[8:], uint32(n))
	if !write {
		w[12] = 0x80
	}
	w[14] = byte(len(cdb))
	copy(w[15:31], cdb)
	at := s.pa[storagePages]
	if _, err := s.d.Transfer(s.out, []Buf{{at, 31}}, storageLimit); err != nil {
		return 0, s.reset(err)
	}
	got := 0
	if n > 0 {
		var bufs []Buf
		for i, l := 0, n; l > 0; i, l = i+1, l-shim.PageSize {
			bufs = append(bufs, Buf{s.pa[i], min(l, shim.PageSize)})
		}
		ep := s.in
		if write {
			ep = s.out
		}
		var err error
		got, err = s.d.Transfer(ep, bufs, storageLimit)
		if errors.Is(err, ErrStall) { // it ends the data early this way
			err = s.d.ClearHalt(ep)
		}
		if err != nil {
			return 0, s.reset(err)
		}
	}
	m, err := s.d.Transfer(s.in, []Buf{{at + 64, 13}}, storageLimit)
	if errors.Is(err, ErrStall) || err == nil && m == 0 {
		s.d.ClearHalt(s.in)
		m, err = s.d.Transfer(s.in, []Buf{{at + 64, 13}}, storageLimit)
	}
	if err != nil {
		return 0, s.reset(err)
	}
	r := w[64:77]
	if m != 13 || string(r[:4]) != "USBS" || binary.LittleEndian.Uint32(r[4:]) != s.tag || r[12] > 1 {
		return 0, s.reset(errors.New("usb: the disk gives no proper status"))
	}
	if r[12] == 1 {
		return 0, errFailed
	}
	if left := int(min(binary.LittleEndian.Uint32(r[8:]), uint32(n))); n-left < got || write {
		got = n - left
	}
	return got, nil
}

// reset brings the device back to waiting for a command.
func (s *disk) reset(why error) error {
	if errors.Is(why, ErrGone) || s.d.isGone() {
		return ErrGone
	}
	s.d.Control(0x21, 0xff, 0, s.f, nil)
	s.d.ClearHalt(s.in)
	s.d.ClearHalt(s.out)
	return why
}

// again runs a command, up to three times while the reason to fail passes.
func (s *disk) again(cdb, p []byte, write bool) (n int, err error) {
	for try := 0; try < 3; try++ {
		n, err = s.command(cdb, p, write)
		var e scsiError
		if err == nil || errors.Is(err, ErrGone) || errors.As(err, &e) && e.key != senseAttention && e.key != senseNotReady {
			break
		}
	}
	return
}

func (s *disk) rw(p []byte, off int64, write bool) error {
	if off < 0 || off%sectorSize != 0 || len(p)%sectorSize != 0 || off > s.Size()-int64(len(p)) {
		return fmt.Errorf("usb: access off=%d len=%d outside the disk", off, len(p))
	}
	op := byte(0x28)
	if write {
		if s.readOnly {
			return errors.New("usb: the disk is read-only")
		}
		op = 0x2a
	}
	for len(p) > 0 {
		c := p[:min(len(p), storagePages*shim.PageSize)]
		lba, n := uint64(off/sectorSize), uint32(len(c)/sectorSize)
		cdb := make([]byte, 10, 16)
		cdb[0] = op
		if lba+uint64(n) > 1<<32 {
			cdb = cdb[:16]
			cdb[0] = op | 0x80
			binary.BigEndian.PutUint64(cdb[2:], lba)
			binary.BigEndian.PutUint32(cdb[10:], n)
		} else {
			binary.BigEndian.PutUint32(cdb[2:], uint32(lba))
			binary.BigEndian.PutUint16(cdb[7:], uint16(n))
		}
		if m, err := s.again(cdb, c, write); err != nil {
			return err
		} else if m != len(c) {
			return fmt.Errorf("usb: %d of %d bytes at %d", m, len(c), off)
		}
		p, off = p[len(c):], off+int64(len(c))
	}
	return nil
}

func (s *disk) ReadAt(p []byte, off int64) error  { return s.rw(p, off, false) }
func (s *disk) WriteAt(p []byte, off int64) error { return s.rw(p, off, true) }

// Flush makes the disk write what it still has in memory.
func (s *disk) Flush() error {
	if s.readOnly {
		return nil
	}
	_, err := s.again([]byte{0x35, 9: 0}, nil, true)
	var e scsiError
	if errors.As(err, &e) && e.key == senseIllegal {
		return nil // it has no such command, so keeps nothing
	}
	return err
}
