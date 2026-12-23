package linux

import (
	"crypto/rand"
	"errors"
	"fmt"

	"cookie/shim"
)

// ELF loader (Linux binfmt_elf semantics): ET_EXEC and PIE ET_DYN images;
// with PT_INTERP the interpreter (an ET_DYN without PT_INTERP, from the VFS)
// is loaded too and runs first (M05, ADR-0006). Relocation, symbols, TLS and
// shared libraries are the user-space loader's work.

const (
	ptLoad     = 1
	ptInterp   = 3
	ptPhdr     = 6
	ptGNUStack = 0x6474e551
	pfX        = 1
	pfW        = 2
	pfR        = 4
	emAArch64  = 183
)

type elfSeg struct {
	vaddr, memsz, filesz, off uint64
	flags                     uint32
}

type elfImage struct {
	dyn    bool
	entry  uint64
	phoff  uint64
	phnum  int
	phdrVA uint64 // from PT_PHDR, 0 if absent
	segs   []elfSeg
	interp string // PT_INTERP path ("" for a static image)
}

// ErrNoExec is returned for images the loader rejects (Linux ENOEXEC).
var ErrNoExec = errors.New("exec format error")

// ErrNoInterp: the PT_INTERP file is missing or unusable (execve: ENOENT /
// EACCES / ENOEXEC as on Linux).
var ErrNoInterp = errors.New("no usable program interpreter")

// parseELF validates image and returns its loadable layout. Pure function
// (host-tested): every bound is checked before it is used.
func parseELF(b []byte) (*elfImage, error) {
	bad := func(why string) (*elfImage, error) { return nil, fmt.Errorf("%w: %s", ErrNoExec, why) }
	if len(b) < 64 || string(b[:4]) != "\x7fELF" {
		return bad("no ELF magic")
	}
	if b[4] != 2 || b[5] != 1 || b[6] != 1 {
		return bad("not ELFCLASS64 / little-endian / version 1")
	}
	typ := uint16(b[16]) | uint16(b[17])<<8
	mach := uint16(b[18]) | uint16(b[19])<<8
	if mach != emAArch64 {
		return bad("e_machine is not EM_AARCH64")
	}
	if typ != 2 && typ != 3 {
		return bad("not ET_EXEC or ET_DYN")
	}
	im := &elfImage{dyn: typ == 3, entry: le64(b[24:]), phoff: le64(b[32:])}
	phentsize := int(uint16(b[54]) | uint16(b[55])<<8)
	im.phnum = int(uint16(b[56]) | uint16(b[57])<<8)
	if phentsize != 56 || im.phnum == 0 || im.phnum > 64 {
		return bad("bad program header table size")
	}
	if im.phoff > uint64(len(b)) || uint64(im.phnum)*56 > uint64(len(b))-im.phoff {
		return bad("program headers outside the file")
	}
	for i := 0; i < im.phnum; i++ {
		ph := b[im.phoff+uint64(i)*56:]
		ptype := le32(ph)
		flags := le32(ph[4:])
		s := elfSeg{off: le64(ph[8:]), vaddr: le64(ph[16:]), filesz: le64(ph[32:]), memsz: le64(ph[40:]), flags: flags}
		switch ptype {
		case ptInterp:
			if s.filesz < 2 || s.filesz > pathMax || s.off > uint64(len(b)) || s.filesz > uint64(len(b))-s.off {
				return bad("PT_INTERP outside the file or of a bad size")
			}
			path := b[s.off : s.off+s.filesz]
			if path[len(path)-1] != 0 {
				return bad("PT_INTERP not NUL-terminated")
			}
			if im.interp != "" {
				return bad("more than one PT_INTERP")
			}
			im.interp = string(path[:len(path)-1])
		case ptPhdr:
			im.phdrVA = s.vaddr
		case ptLoad:
			if s.filesz > s.memsz || s.off > uint64(len(b)) || s.filesz > uint64(len(b))-s.off {
				return bad("PT_LOAD outside the file or filesz > memsz")
			}
			if s.memsz == 0 {
				continue
			}
			if (s.vaddr-s.off)&(pageSize-1) != 0 {
				return bad("PT_LOAD offset and vaddr not congruent modulo the page size")
			}
			if s.vaddr+s.memsz < s.vaddr || s.vaddr+s.memsz > userLimit {
				return bad("PT_LOAD beyond the process address space")
			}
			if flags&pfW != 0 && flags&pfX != 0 {
				return bad("writable and executable PT_LOAD (refused: WXN)")
			}
			im.segs = append(im.segs, s)
		}
	}
	if len(im.segs) == 0 {
		return bad("no PT_LOAD")
	}
	for i := 1; i < len(im.segs); i++ {
		a, c := im.segs[i-1], im.segs[i]
		if pageDown(uintptr(c.vaddr)) < uintptr(a.vaddr+a.memsz) && c.vaddr < a.vaddr+a.memsz {
			return bad("overlapping or unsorted PT_LOAD")
		}
	}
	return im, nil
}

func segProt(f uint32) int {
	p := 0
	if f&pfR != 0 {
		p |= shim.ProtRead
	}
	if f&pfW != 0 {
		p |= shim.ProtWrite
	}
	if f&pfX != 0 {
		p |= shim.ProtExec
	}
	return p
}

// loadELF maps image into p and builds the initial stack. Returns entry, sp.
// mapSegments maps the PT_LOAD segments of im at bias; returns the end.
func (k *Kernel) mapSegments(m *addrSpace, im *elfImage, image []byte, bias uint64, name string) (uintptr, error) {
	var end uintptr
	for _, s := range im.segs {
		start := pageDown(uintptr(s.vaddr + bias))
		stop, _ := pageUp(uintptr(s.vaddr + bias + s.memsz))
		if !m.rangeFree(start, stop) {
			return 0, fmt.Errorf("%w: PT_LOAD overlaps an existing mapping", ErrNoExec)
		}
		prot := segProt(s.flags)
		m.insert(vma{start: start, end: stop, prot: prot, kind: vmaImage, off: s.off &^ (pageSize - 1), name: name})
		// Every page that holds file bytes is mapped now with its contents;
		// pure-bss pages are backed on first touch.
		segVA := uintptr(s.vaddr + bias)
		fileEnd := segVA + uintptr(s.filesz)
		for pg := start; pg < stop && pg < fileEnd; pg += pageSize {
			// The page holds the file bytes of [segVA, fileEnd) that fall
			// in it; the rest (before the segment, bss) stays zero.
			var page [pageSize]byte
			lo, hi := max(pg, segVA), min(pg+pageSize, fileEnd)
			fo := s.off + uint64(lo-segVA)
			copy(page[lo-pg:hi-pg], image[fo:fo+uint64(hi-lo)])
			if r := shim.Map(m.id, pg, prot, ptr(&page[0]), pageSize); r != 0 {
				return 0, fmt.Errorf("map segment page %#x: shim error %d", pg, r)
			}
			m.pagesMapped.Add(1)
		}
		end = max(end, stop)
	}
	return end, nil
}

func (k *Kernel) loadELF(p *Process, image []byte, argv, envp []string) (uint64, uint64, error) {
	im, err := parseELF(image)
	if err != nil {
		return 0, 0, err
	}
	m := p.mm
	m.lay = k.chooseLayout(p)
	var bias uint64
	if im.dyn {
		bias = uint64(m.lay.dynBase) - (im.segs[0].vaddr &^ (pageSize - 1))
	}
	if im.segs[0].vaddr+bias < minAddr {
		return 0, 0, fmt.Errorf("%w: PT_LOAD below mmap_min_addr", ErrNoExec)
	}
	end, err := k.mapSegments(m, im, image, bias, p.exePath)
	if err != nil {
		return 0, 0, err
	}
	entry, base := im.entry+bias, uint64(0)
	if im.interp != "" {
		res, e := k.lookupLocked(&Thread{p: p}, lookupReq{dirfd: atFDCWD, path: im.interp, follow: true})
		if e != 0 {
			return 0, 0, fmt.Errorf("%w: interpreter %q: errno %d", ErrNoInterp, im.interp, -e)
		}
		if !res.ino.isReg() || !permitted(p.cred, res.ino, mayExec, false) {
			return 0, 0, fmt.Errorf("%w: interpreter %q is not an executable file", ErrNoInterp, im.interp)
		}
		iimg, e := k.fileBytes(res.ino)
		if e != 0 {
			return 0, 0, fmt.Errorf("%w: interpreter %q: read errno %d", ErrNoInterp, im.interp, -e)
		}
		ii, err := parseELF(iimg)
		if err != nil || !ii.dyn || ii.interp != "" {
			return 0, 0, fmt.Errorf("%w: interpreter %q is not a static ET_DYN image", ErrNoExec, im.interp)
		}
		// The interpreter goes in the mmap area, top down (Linux maps it with
		// a plain mmap), so it moves with the randomized mmap base.
		lo := ii.segs[0].vaddr &^ (pageSize - 1)
		last := ii.segs[len(ii.segs)-1]
		span, _ := pageUp(uintptr(last.vaddr + last.memsz - lo))
		at, ok := m.findGap(span, m.lay.mmapTop)
		if !ok {
			return 0, 0, fmt.Errorf("%w: no room for the interpreter", ErrNoExec)
		}
		ibias := uint64(at) - lo
		if _, err := k.mapSegments(m, ii, iimg, ibias, im.interp); err != nil {
			return 0, 0, err
		}
		entry, base = ii.entry+ibias, ibias
	}
	m.brkStart, m.brkCur = end+m.lay.brkOff, end+m.lay.brkOff
	// Program headers in memory (for AT_PHDR).
	phdr := im.phdrVA
	if phdr == 0 {
		for _, s := range im.segs {
			if im.phoff >= s.off && im.phoff+uint64(im.phnum)*56 <= s.off+s.filesz {
				phdr = s.vaddr + (im.phoff - s.off)
			}
		}
	}
	if phdr != 0 {
		phdr += bias
	}
	m.insert(vma{start: m.lay.stackTop - stackSize, end: m.lay.stackTop, prot: shim.ProtRead | shim.ProtWrite, kind: vmaStack})
	// Signal-return trampoline (the role of the vDSO's __kernel_rt_sigreturn
	// for handlers installed without SA_RESTORER): mov x8, #139; svc #0.
	var tramp [pageSize]byte
	put32(tramp[0:], 0xd2801168)
	put32(tramp[4:], 0xd4000001)
	m.insert(vma{start: m.lay.sigTramp, end: m.lay.sigTramp + pageSize, prot: shim.ProtRead | shim.ProtExec, kind: vmaImage})
	if r := shim.Map(m.id, m.lay.sigTramp, shim.ProtRead|shim.ProtExec, ptr(&tramp[0]), 8); r != 0 {
		return 0, 0, fmt.Errorf("map sigreturn trampoline: shim error %d", r)
	}
	sp, err := k.buildStack(p, argv, envp, im, bias, phdr, base)
	if err != nil {
		return 0, 0, err
	}
	return entry, sp, nil
}

// buildStack lays out argc/argv/envp/auxv and the strings below the stack top.
func (k *Kernel) buildStack(p *Process, argv, envp []string, im *elfImage, bias, phdr, base uint64) (uint64, error) {
	sp := uint64(p.mm.lay.stackTop) - p.mm.lay.spOff
	push := func(b []byte) (uint64, error) {
		sp -= uint64(len(b))
		return sp, k.copyOutLocked(p, sp, b)
	}
	str := func(s string) (uint64, error) { return push(append([]byte(s), 0)) }
	execfn := "/proc/self/exe"
	if len(argv) > 0 {
		execfn = argv[0]
	}
	efn, err := str(execfn)
	if err != nil {
		return 0, err
	}
	plat, _ := str("aarch64")
	var rnd [16]byte
	rand.Read(rnd[:])
	rndVA, _ := push(rnd[:])
	av := make([]uint64, len(argv))
	for i := len(argv) - 1; i >= 0; i-- {
		if av[i], err = str(argv[i]); err != nil {
			return 0, err
		}
	}
	ev := make([]uint64, len(envp))
	for i := len(envp) - 1; i >= 0; i-- {
		if ev[i], err = str(envp[i]); err != nil {
			return 0, err
		}
	}
	hw := shim.Snapshot().HWCAP &^ (1 << 11) // no HWCAP_CPUID: MRS emulation for EL0 is not provided
	c := p.cred
	secure := uint64(0)
	if p.secure {
		secure = 1
	}
	aux := []uint64{
		3, phdr, 4, 56, 5, uint64(im.phnum), 6, pageSize, 7, base, 8, 0, 9, im.entry + bias,
		11, uint64(c.UID), 12, uint64(c.EUID), 13, uint64(c.GID), 14, uint64(c.EGID),
		16, hw, 17, 100, 15, plat, 23, secure, 25, rndVA, 26, 0, 31, efn, 51, minSigStkSz,
		0, 0,
	}
	words := 1 + len(av) + 1 + len(ev) + 1 + len(aux)
	sp &^= 15
	if words%2 == 1 {
		sp -= 8 // keep the final sp 16-byte aligned
	}
	sp -= uint64(words) * 8
	buf := make([]byte, words*8)
	w := 0
	put := func(v uint64) { put64(buf[w*8:], v); w++ }
	put(uint64(len(av)))
	for _, a := range av {
		put(a)
	}
	put(0)
	for _, e := range ev {
		put(e)
	}
	put(0)
	for _, a := range aux {
		put(a)
	}
	if err := k.copyOutLocked(p, sp, buf); err != nil {
		return 0, err
	}
	return sp, nil
}
