// Command mkimage assembles the Cookie boot image:
//
//	[ boot stub (arm64: Linux Image header; both: PE32+) | pad 4 KiB | stock Go ELF, byte-exact ]
//
// It validates the Go ELF (ELF64 LE, the stub's machine, ET_EXEC, static,
// stock linux CGO_ENABLED=0 build info), resolves the shim entry symbols from
// the ELF symbol table, patches only the stub's parameter block, and writes a
// provenance manifest (JSON) with SHA-256 of every input and the output.
// The Go ELF bytes are never modified.
package main

import (
	"bytes"
	"crypto/sha256"
	"debug/buildinfo"
	"debug/elf"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
)

const (
	symVectors   = "cookie/shim.vectors.abi0"
	symBootEntry = "cookie/shim.bootEntry.abi0"
	paramsMagic  = "CKPARAMS"
	pageSize     = 4096
)

type segment struct {
	Type   string `json:"type"`
	Flags  string `json:"flags"`
	Offset uint64 `json:"offset"`
	Vaddr  uint64 `json:"vaddr"`
	Filesz uint64 `json:"filesz"`
	Memsz  uint64 `json:"memsz"`
}

type manifest struct {
	Image          string            `json:"image"`
	ImageSHA256    string            `json:"image_sha256"`
	ImageSize      int               `json:"image_size"`
	Stub           string            `json:"stub"`
	StubSHA256     string            `json:"stub_elf_sha256"`
	StubFlatSize   int               `json:"stub_flat_size"`
	Kernel         string            `json:"kernel"`
	KernelSHA256   string            `json:"kernel_elf_sha256"`
	KernelSize     int               `json:"kernel_elf_size"`
	ELFOffset      uint64            `json:"elf_offset"`
	Entry          string            `json:"entry"`
	VectorsVA      string            `json:"vectors_va"`
	BootEntryVA    string            `json:"boot_entry_va"`
	GoVersion      string            `json:"go_version"`
	BuildSettings  map[string]string `json:"build_settings"`
	Segments       []segment         `json:"segments"`
	GoELFUnchanged bool              `json:"go_elf_bytes_unmodified"`
}

func sha(b []byte) string { s := sha256.Sum256(b); return hex.EncodeToString(s[:]) }

func die(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "mkimage: "+format+"\n", a...)
	os.Exit(1)
}

func flatten(f *elf.File) ([]byte, error) {
	var end uint64
	for _, p := range f.Progs {
		if p.Type == elf.PT_LOAD && p.Vaddr+p.Filesz > end {
			end = p.Vaddr + p.Filesz
		}
	}
	if end == 0 || end > 16<<20 {
		return nil, fmt.Errorf("unexpected stub size %d", end)
	}
	out := make([]byte, end)
	for _, p := range f.Progs {
		if p.Type != elf.PT_LOAD {
			continue
		}
		if p.Memsz != p.Filesz {
			return nil, errors.New("stub has NOBITS in a PT_LOAD; flat image would not be zero-filled")
		}
		if _, err := p.ReadAt(out[p.Vaddr:p.Vaddr+p.Filesz], 0); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func symbol(f *elf.File, name string) (uint64, error) {
	syms, err := f.Symbols()
	if err != nil {
		return 0, err
	}
	for _, s := range syms {
		if s.Name == name {
			return s.Value, nil
		}
	}
	return 0, fmt.Errorf("symbol %q not found", name)
}

// machines are the architectures of a kernel, by the stub's ELF machine.
var machines = map[elf.Machine]struct {
	goarch  string
	pe      uint16 // the PE header's machine
	vecMask uint64 // alignment of the vectors
}{
	elf.EM_AARCH64: {"arm64", 0xaa64, 0x7ff},
	elf.EM_X86_64:  {"amd64", 0x8664, 0xf},
}

func validateKernel(path string, raw []byte, wantGo string, mach elf.Machine) (*elf.File, *buildinfo.BuildInfo, error) {
	f, err := elf.NewFile(bytes.NewReader(raw))
	if err != nil {
		return nil, nil, err
	}
	if f.Class != elf.ELFCLASS64 || f.Data != elf.ELFDATA2LSB || f.Machine != mach || f.Type != elf.ET_EXEC {
		return nil, nil, errors.New("kernel must be ELF64 LE ET_EXEC of the stub's machine")
	}
	for _, p := range f.Progs {
		switch p.Type {
		case elf.PT_INTERP, elf.PT_DYNAMIC:
			return nil, nil, errors.New("kernel ELF must be static (PT_INTERP/PT_DYNAMIC present)")
		case elf.PT_TLS:
			return nil, nil, errors.New("PT_TLS unsupported in the runtime domain")
		case elf.PT_LOAD:
			if p.Flags&elf.PF_W != 0 && p.Flags&elf.PF_X != 0 {
				return nil, nil, errors.New("W+X PT_LOAD")
			}
		}
	}
	bi, err := buildinfo.ReadFile(path)
	if err != nil {
		return nil, nil, fmt.Errorf("buildinfo: %w", err)
	}
	if wantGo != "" && bi.GoVersion != wantGo {
		return nil, nil, fmt.Errorf("built with %s, pinned toolchain is %s", bi.GoVersion, wantGo)
	}
	want := map[string]string{"GOOS": "linux", "GOARCH": machines[mach].goarch, "CGO_ENABLED": "0"}
	got := map[string]string{}
	for _, s := range bi.Settings {
		got[s.Key] = s.Value
	}
	for k, v := range want {
		if got[k] != v {
			return nil, nil, fmt.Errorf("build setting %s=%q, need %q", k, got[k], v)
		}
	}
	return f, bi, nil
}

func main() {
	stubPath := flag.String("stub", "build/boot.elf", "linked boot stub ELF")
	kernelPath := flag.String("kernel", "build/kernel-m00.elf", "stock Go kernel ELF")
	outPath := flag.String("o", "build/cookie-m00.img", "output image")
	manPath := flag.String("manifest", "build/cookie-m00.manifest.json", "output manifest")
	goVersion := flag.String("go-version", "", "required Go version (e.g. go1.27.5)")
	flag.Parse()

	stubRaw, err := os.ReadFile(*stubPath)
	if err != nil {
		die("%v", err)
	}
	stub, err := elf.NewFile(bytes.NewReader(stubRaw))
	if err != nil {
		die("stub: %v", err)
	}
	for _, s := range stub.Sections {
		if s.Type == elf.SHT_RELA || s.Type == elf.SHT_REL {
			die("stub has unresolved relocations in %s", s.Name)
		}
	}
	flat, err := flatten(stub)
	if err != nil {
		die("stub: %v", err)
	}
	mach, ok := machines[stub.Machine]
	if !ok {
		die("stub: machine %v", stub.Machine)
	}
	if stub.Machine == elf.EM_AARCH64 && !bytes.Equal(flat[56:60], []byte("ARM\x64")) {
		die("stub lacks the arm64 Image magic")
	}
	poff, err := symbol(stub, "cookie_params")
	if err != nil {
		die("stub: %v", err)
	}
	if poff+40 > uint64(len(flat)) || string(flat[poff:poff+8]) != paramsMagic {
		die("stub parameter block invalid")
	}

	kraw, err := os.ReadFile(*kernelPath)
	if err != nil {
		die("%v", err)
	}
	kf, bi, err := validateKernel(*kernelPath, kraw, *goVersion, stub.Machine)
	if err != nil {
		die("kernel: %v", err)
	}
	vec, err := symbol(kf, symVectors)
	if err != nil {
		die("kernel: %v", err)
	}
	entry, err := symbol(kf, symBootEntry)
	if err != nil {
		die("kernel: %v", err)
	}
	if vec&mach.vecMask != 0 {
		die("vectors at %#x not aligned", vec)
	}

	elfOff := (uint64(len(flat)) + pageSize - 1) &^ (pageSize - 1)
	imgSize := (elfOff + uint64(len(kraw)) + pageSize - 1) &^ (pageSize - 1)
	img := make([]byte, imgSize) // padded to a page: the PE section's FileAlignment
	copy(img, flat)
	copy(img[elfOff:], kraw)
	le := binary.LittleEndian
	le.PutUint64(img[poff+8:], elfOff)
	le.PutUint64(img[poff+16:], uint64(len(kraw)))
	le.PutUint64(img[poff+24:], vec)
	le.PutUint64(img[poff+32:], entry)
	le.PutUint64(img[16:], imgSize) // Image header image_size
	if err := patchPE(img, imgSize, mach.pe); err != nil {
		die("stub: %v", err)
	}
	if !bytes.Equal(img[elfOff:elfOff+uint64(len(kraw))], kraw) {
		die("internal: Go ELF bytes changed")
	}
	if err := os.WriteFile(*outPath, img, 0o644); err != nil {
		die("%v", err)
	}

	m := manifest{
		Image: filepath.Base(*outPath), ImageSHA256: sha(img), ImageSize: len(img),
		Stub: filepath.Base(*stubPath), StubSHA256: sha(stubRaw), StubFlatSize: len(flat),
		Kernel: filepath.Base(*kernelPath), KernelSHA256: sha(kraw), KernelSize: len(kraw),
		ELFOffset: elfOff, Entry: fmt.Sprintf("%#x", kf.Entry),
		VectorsVA: fmt.Sprintf("%#x", vec), BootEntryVA: fmt.Sprintf("%#x", entry),
		GoVersion: bi.GoVersion, BuildSettings: map[string]string{}, GoELFUnchanged: true,
	}
	for _, s := range bi.Settings {
		m.BuildSettings[s.Key] = s.Value
	}
	for _, p := range kf.Progs {
		m.Segments = append(m.Segments, segment{p.Type.String(), p.Flags.String(), p.Off, p.Vaddr, p.Filesz, p.Memsz})
	}
	j, _ := json.MarshalIndent(m, "", "  ")
	if err := os.WriteFile(*manPath, append(j, '\n'), 0o644); err != nil {
		die("%v", err)
	}
	fmt.Printf("mkimage: %s (%d bytes) sha256=%s\n", *outPath, len(img), m.ImageSHA256)
	fmt.Printf("mkimage: kernel %s sha256=%s go=%s entry=%s vectors=%s\n", *kernelPath, m.KernelSHA256, bi.GoVersion, m.Entry, m.VectorsVA)
}

// patchPE fills in the sizes of the stub's PE32+ header (the image is
// an EFI application, arch/<arch>/boot/boot.S): one section from 0x1000 to
// the end of the page-padded image.
func patchPE(img []byte, size uint64, machine uint16) error {
	le := binary.LittleEndian
	if string(img[:2]) != "MZ" {
		return errors.New("no MZ signature in the Image header")
	}
	pe := uint64(le.Uint32(img[0x3c:]))
	if pe+24 > 0x1000 || string(img[pe:pe+4]) != "PE\x00\x00" || le.Uint16(img[pe+4:]) != machine || le.Uint16(img[pe+6:]) != 1 {
		return errors.New("bad PE header")
	}
	opt := pe + 24
	optSize := uint64(le.Uint16(img[pe+20:]))
	sec := opt + optSize
	if le.Uint16(img[opt:]) != 0x20b || sec+40 > 0x1000 || string(img[sec:sec+8]) != ".text\x00\x00\x00" ||
		le.Uint32(img[sec+12:]) != 0x1000 || le.Uint32(img[sec+20:]) != 0x1000 {
		return errors.New("bad PE optional header or section table")
	}
	if size > 1<<32-1 {
		return fmt.Errorf("image of %d bytes too large for PE32+", size)
	}
	entry := uint64(le.Uint32(img[opt+16:]))
	if entry < 0x1000 || entry >= size {
		return fmt.Errorf("EFI entry %#x outside the PE section", entry)
	}
	body := uint32(size - 0x1000)
	le.PutUint32(img[opt+4:], body)          // SizeOfCode
	le.PutUint32(img[opt+56:], uint32(size)) // SizeOfImage
	le.PutUint32(img[sec+8:], body)          // VirtualSize
	le.PutUint32(img[sec+16:], body)         // SizeOfRawData
	return nil
}
