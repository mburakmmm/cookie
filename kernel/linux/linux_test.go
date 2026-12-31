package linux

import (
	"errors"
	"testing"
)

// Host tests for the parts of the Linux personality that do not touch the
// shim: ELF validation, VMA bookkeeping, credentials, wait status, fds and
// epoll readiness. Guest behaviour is tested by the m03 suite.

type phdr struct {
	typ, flags              uint32
	off, vaddr, filesz, mem uint64
}

func mkELF(machine uint16, typ uint16, ph []phdr, size int) []byte {
	b := make([]byte, size)
	copy(b, "\x7fELF")
	b[4], b[5], b[6] = 2, 1, 1
	b[16], b[17] = byte(typ), byte(typ>>8)
	b[18], b[19] = byte(machine), byte(machine>>8)
	put64(b[24:], 0x400100) // entry
	put64(b[32:], 64)       // phoff
	b[54], b[56] = 56, byte(len(ph))
	for i, p := range ph {
		o := b[64+i*56:]
		put32(o, p.typ)
		put32(o[4:], p.flags)
		put64(o[8:], p.off)
		put64(o[16:], p.vaddr)
		put64(o[32:], p.filesz)
		put64(o[40:], p.mem)
	}
	return b
}

func TestParseELF(t *testing.T) {
	text := phdr{ptLoad, pfR | pfX, 0, 0x400000, 0x1000, 0x1000}
	data := phdr{ptLoad, pfR | pfW, 0x1000, 0x411000, 0x100, 0x2000}
	good := mkELF(emNative, 2, []phdr{text, data}, 0x2000)
	im, err := parseELF(good)
	if err != nil || len(im.segs) != 2 || im.dyn || im.entry != 0x400100 {
		t.Fatalf("valid ELF: %v %+v", err, im)
	}
	bad := map[string][]byte{
		"magic":          append([]byte("\x7fELX"), good[4:]...),
		"machine":        mkELF(3, 2, []phdr{text}, 0x2000),
		"type":           mkELF(emNative, 1, []phdr{text}, 0x2000),
		"interp-no-nul":  withBytes(mkELF(emNative, 2, []phdr{{ptInterp, pfR, 0x100, 0, 7, 7}, text}, 0x2000), 0x100, "/lib/ld"),
		"interp-twice":   withBytes(mkELF(emNative, 2, []phdr{{ptInterp, pfR, 0x100, 0, 8, 8}, {ptInterp, pfR, 0x100, 0, 8, 8}, text}, 0x2000), 0x100, "/lib/ld\x00"),
		"interp-outside": mkELF(emNative, 2, []phdr{{ptInterp, pfR, 0x1ffc, 0, 8, 8}, text}, 0x2000),
		"filesz>mem":     mkELF(emNative, 2, []phdr{{ptLoad, pfR, 0, 0x400000, 0x200, 0x100}}, 0x2000),
		"outside":        mkELF(emNative, 2, []phdr{{ptLoad, pfR, 0x1800, 0x401800, 0x1000, 0x1000}}, 0x2000),
		"congruence":     mkELF(emNative, 2, []phdr{{ptLoad, pfR, 0x10, 0x400000, 0x100, 0x100}}, 0x2000),
		"kernel-half":    mkELF(emNative, 2, []phdr{{ptLoad, pfR, 0, 0x800000000000, 0x100, 0x100}}, 0x2000),
		"wrap":           mkELF(emNative, 2, []phdr{{ptLoad, pfR, 0, 0xfffffffffffff000, 0x100, 0x2000}}, 0x2000),
		"overlap":        mkELF(emNative, 2, []phdr{text, {ptLoad, pfR, 0x1000, 0x400800, 0x100, 0x100}}, 0x2000),
		"no-load":        mkELF(emNative, 2, []phdr{{ptGNUStack, pfR | pfW, 0, 0, 0, 0}}, 0x2000),
		"short":          good[:40],
		"phnum":          mkELF(emNative, 2, nil, 0x2000),
	}
	for name, b := range bad {
		if _, err := parseELF(b); !errors.Is(err, ErrNoExec) {
			t.Errorf("%s: want ENOEXEC, got %v", name, err)
		}
	}
	if _, err := parseELF(mkELF(emNative, 2, []phdr{{ptLoad, pfR | pfW | pfX, 0, 0x400000, 0x100, 0x100}}, 0x2000)); err != nil {
		t.Errorf("writable and executable: %v", err) // as Linux
	}
	if im, err := parseELF(mkELF(emNative, 3, []phdr{text}, 0x2000)); err != nil || !im.dyn {
		t.Errorf("static-pie ET_DYN: %v", err)
	}
	dyn := withBytes(mkELF(emNative, 3, []phdr{{ptInterp, pfR, 0x100, 0, 8, 8}, text}, 0x2000), 0x100, "/lib/ld\x00")
	if im, err := parseELF(dyn); err != nil || im.interp != "/lib/ld" {
		t.Errorf("PT_INTERP path: %v %+v", err, im)
	}
}

func TestVMAs(t *testing.T) {
	m := &addrSpace{}
	m.insert(vma{start: 0x400000, end: 0x402000, prot: 5, kind: vmaImage})
	m.insert(vma{start: 0x10000000, end: 0x10004000, prot: 3, kind: vmaAnon})
	m.insert(vma{start: 0x200000, end: 0x201000, prot: 1, kind: vmaImage})
	if m.vmas[0].start != 0x200000 || m.vmas[2].start != 0x10000000 {
		t.Fatalf("not sorted: %+v", m.vmas)
	}
	if m.find(0x401fff) != 1 || m.find(0x402000) != -1 || m.find(0x1ff000) != -1 {
		t.Error("find")
	}
	if m.rangeFree(0x401000, 0x403000) || !m.rangeFree(0x402000, 0x403000) || m.rangeFree(0, 0x1000) || m.rangeFree(userLimit-0x1000, userLimit+0x1000) {
		t.Error("rangeFree")
	}
	g, ok := m.findGap(0x3000, 0x10004000)
	if !ok || g+0x3000 > 0x10000000 || !m.rangeFree(g, g+0x3000) {
		t.Errorf("findGap below an occupied top: %#x %v", g, ok)
	}
	g, ok = m.findGap(0x1000, mmapTop)
	if !ok || g != mmapTop-0x1000 {
		t.Errorf("findGap top-down: %#x", g)
	}
}

func TestCredentials(t *testing.T) {
	root := Cred{}
	u := Cred{UID: 1000, EUID: 1000, SUID: 1000}
	v := Cred{UID: 1001, EUID: 1001, SUID: 1001}
	setuidProg := Cred{UID: 1000, EUID: 0, SUID: 0}
	if !mayKill(root, u) || !mayKill(u, u) || mayKill(u, v) || mayKill(u, root) || !mayKill(setuidProg, v) {
		t.Error("check_kill_permission rules")
	}
	if (Status{Exited: true, Code: 42}).waitStatus() != 42<<8 || (Status{Signal: 11, Core: true}).waitStatus() != 11 {
		t.Error("wait status encoding (no core flag without a core file)")
	}
}

func TestFDTable(t *testing.T) {
	k := &Kernel{fdChange: make(chan struct{})}
	ft := newConsoleFDs(k)
	if ft.dup(1, 0, false) != 3 || ft.dup3(3, 3, 0) != -EINVAL || ft.dup3(3, 10, oCloexec) != 10 {
		t.Fatal("dup/dup3")
	}
	if ft.fcntl(10, fGetfd, 0) != fdCloexec || ft.fcntl(3, fGetfd, 0) != 0 || ft.fcntl(99, fGetfd, 0) != -EBADF {
		t.Error("fcntl FD_CLOEXEC")
	}
	if ft.close(10) != 0 || ft.close(10) != -EBADF || ft.fcntl(1, 99, 0) != -EINVAL {
		t.Error("close / bad cmd")
	}
	if ft.dup(0, maxFDs, false) != -EINVAL {
		t.Error("dup beyond the limit")
	}
}

func TestEpollReadiness(t *testing.T) {
	k := &Kernel{fdChange: make(chan struct{})}
	ev := &openFile{k: k, kind: fileEventfd, refs: 1, ev: &eventfd{}}
	set := &epollSet{items: map[epKey]*epItem{
		{3, ev}: {fd: 3, f: ev, events: epollIn | epollET, data: 33, lastGen: ^uint64(0)},
	}}
	if got := set.collect(8); len(got) != 0 {
		t.Fatalf("empty eventfd reported: %v", got)
	}
	ev.ev.count = 1
	k.fileChangedLocked(ev)
	if got := set.collect(8); len(got) != 1 || got[0] != [2]uint64{epollIn, 33} {
		t.Fatalf("edge not reported: %v", got)
	}
	if got := set.collect(8); len(got) != 0 {
		t.Fatalf("edge-triggered reported twice without a new edge: %v", got)
	}
	set.items[epKey{3, ev}].events = epollIn // level-triggered: reported while readable
	if len(set.collect(8)) != 1 || len(set.collect(8)) != 1 {
		t.Error("level-triggered")
	}
	set.items[epKey{3, ev}].events = epollIn | epollOneshot
	if len(set.collect(8)) != 1 || len(set.collect(8)) != 0 {
		t.Error("EPOLLONESHOT")
	}
	ev.refs = 0
	if len(set.collect(8)) != 0 || len(set.items) != 0 {
		t.Error("closed file stays in the set")
	}
}

// Edge-triggered: a readiness bit rising without any I/O call on the file
// (a peer's FIN or data arriving from the network) is an edge, as on Linux;
// a bit that stays up is not reported again.
func TestEpollEdgeOnRisingBit(t *testing.T) {
	k := &Kernel{fdChange: make(chan struct{})}
	ev := &openFile{k: k, kind: fileEventfd, refs: 1, ev: &eventfd{}}
	set := &epollSet{items: map[epKey]*epItem{
		{3, ev}: {fd: 3, f: ev, events: epollIn | epollOut | epollET, data: 33, lastGen: ^uint64(0)},
	}}
	if got := set.collect(8); len(got) != 1 || got[0][0] != epollOut {
		t.Fatalf("first report: %v", got)
	}
	ev.ev.count = 1 // becomes readable; f.gen does not move
	if got := set.collect(8); len(got) != 1 || got[0][0] != epollIn|epollOut {
		t.Fatalf("rising EPOLLIN not reported: %v", got)
	}
	if got := set.collect(8); len(got) != 0 {
		t.Fatalf("no new edge, reported again: %v", got)
	}
	ev.ev.count = 0 // drops (seen while waiting), then rises again
	set.collect(8)
	ev.ev.count = 1
	if got := set.collect(8); len(got) != 1 {
		t.Fatalf("second rise not reported: %v", got)
	}
}

// A closed fd whose number is reused for another file is a new epoll item
// (nginx: accept after close); the closed file's item is not in the way.
func TestEpollFdReuse(t *testing.T) {
	k := &Kernel{fdChange: make(chan struct{})}
	a := &openFile{k: k, kind: fileEventfd, refs: 1, ev: &eventfd{}}
	b := &openFile{k: k, kind: fileEventfd, refs: 1, ev: &eventfd{}}
	set := &epollSet{items: map[epKey]*epItem{}}
	if r := set.ctl(epollCtlAdd, 10, a, epollIn|epollET, 1); r != 0 {
		t.Fatal(r)
	}
	if r := set.ctl(epollCtlAdd, 10, a, epollIn, 1); r != -EEXIST {
		t.Fatalf("same (fd, file) twice: %d", r)
	}
	a.refs = 0 // closed
	if r := set.ctl(epollCtlMod, 10, b, epollIn, 2); r != -ENOENT {
		t.Fatalf("MOD of an unregistered file at a reused fd: %d", r)
	}
	if r := set.ctl(epollCtlAdd, 10, b, epollIn|epollET, 2); r != 0 {
		t.Fatalf("ADD at a reused fd: %d", r)
	}
	b.ev.count = 1
	if got := set.collect(8); len(got) != 1 || got[0][1] != 2 || len(set.items) != 1 {
		t.Fatalf("reused fd: %v, %d items", got, len(set.items))
	}
}

func withBytes(b []byte, off int, s string) []byte {
	copy(b[off:], s)
	return b
}

// Shared anonymous objects stay referenced while any address space maps
// any part of them (shm.go): split VMAs count once, a fork copy adds a
// reference, and the last address space dropping it releases it.
func TestShmRefs(t *testing.T) {
	o := newShm(4 * pageSize)
	parent := &addrSpace{}
	parent.vmas = []vma{{start: 0x10000000, end: 0x10004000, shm: o}}
	parent.syncShm()
	if o.refs != 1 {
		t.Fatalf("after mmap: refs=%d", o.refs)
	}
	v := parent.vmas[0]
	parent.vmas = []vma{v.sub(v.start, v.start+pageSize), v.sub(v.start+2*pageSize, v.end)} // munmap of one page
	parent.syncShm()
	if o.refs != 1 || parent.vmas[1].off != 2*pageSize {
		t.Fatalf("after a split: refs=%d off=%#x", o.refs, parent.vmas[1].off)
	}
	child := &addrSpace{vmas: append([]vma(nil), parent.vmas...)}
	child.syncShm()
	if o.refs != 2 {
		t.Fatalf("after fork: refs=%d", o.refs)
	}
	parent.vmas = nil
	parent.syncShm()
	if o.refs != 1 {
		t.Fatalf("after the parent's exit: refs=%d", o.refs)
	}
	child.vmas = child.vmas[:1]
	child.syncShm()
	if o.refs != 1 {
		t.Fatalf("child still maps a part: refs=%d", o.refs)
	}
	child.vmas = nil
	child.syncShm()
	if o.refs != 0 {
		t.Fatalf("after the last unmap: refs=%d", o.refs)
	}
}
