package linux

import (
	"bytes"
	"sort"
	"testing"
	"unicode/utf16"
)

// memVars is a UEFI variable store in memory, with the firmware
// semantics efivarfs relies on: GetNextVariableName order is insertion
// order, a zero-size SetVariable deletes, APPEND_WRITE appends, and an
// optional read-only set (WRITE_PROTECTED).
type memVars struct {
	order []string
	vars  map[string]memVar
	ro    map[string]bool
}

type memVar struct {
	name []uint16
	guid [16]byte
	attr uint32
	data []byte
}

func memKey(name []uint16, g *[16]byte) string { return string(utf16.Decode(name)) + string(g[:]) }

func (m *memVars) Info(uint32) (uint64, uint64, uint64) { return 65536, 60000, 0 }

func newMemVars() *memVars { return &memVars{vars: map[string]memVar{}, ro: map[string]bool{}} }

func (m *memVars) put(name string, g [16]byte, attr uint32, data []byte) {
	n := utf16.Encode([]rune(name))
	k := memKey(n, &g)
	if _, ok := m.vars[k]; !ok {
		m.order = append(m.order, k)
	}
	m.vars[k] = memVar{n, g, attr, append([]byte(nil), data...)}
}

func (m *memVars) Get(name []uint16, g *[16]byte, buf []byte) (uint32, int, uint64) {
	v, ok := m.vars[memKey(name, g)]
	if !ok {
		return 0, 0, efiStNotFound
	}
	if len(v.data) > len(buf) {
		return 0, len(v.data), efiStBufferTooSmall
	}
	copy(buf, v.data)
	return v.attr, len(v.data), 0
}

func (m *memVars) Set(name []uint16, g *[16]byte, attr uint32, data []byte) uint64 {
	k := memKey(name, g)
	if m.ro[k] {
		return efiStWriteProtected
	}
	v, ok := m.vars[k]
	switch {
	case attr&efiVarAppendWrite != 0:
		if !ok {
			return efiStNotFound
		}
		v.data = append(v.data, data...)
		m.vars[k] = v
	case len(data) == 0:
		if !ok {
			return efiStNotFound
		}
		delete(m.vars, k)
		for i, o := range m.order {
			if o == k {
				m.order = append(m.order[:i], m.order[i+1:]...)
				break
			}
		}
	default:
		if !ok {
			m.order = append(m.order, k)
		}
		m.vars[k] = memVar{append([]uint16(nil), name...), *g, attr, append([]byte(nil), data...)}
	}
	return 0
}

func (m *memVars) Next(prev []uint16, g *[16]byte) ([]uint16, [16]byte, uint64) {
	i := 0
	if len(prev) > 0 {
		k := memKey(prev, g)
		for i = 0; i < len(m.order) && m.order[i] != k; i++ {
		}
		if i == len(m.order) {
			return nil, [16]byte{}, efiStInvalidParameter
		}
		i++
	}
	if i >= len(m.order) {
		return nil, [16]byte{}, efiStNotFound
	}
	v := m.vars[m.order[i]]
	return v.name, v.guid, 0
}

const nvBsRt = 0x7 // NON_VOLATILE | BOOTSERVICE_ACCESS | RUNTIME_ACCESS

var vendorGUID = efiGUID("04b37fe8-f6ae-480b-bdd5-37d98c5e89aa")

// loadOption builds an EFI_LOAD_OPTION with a file-path device path.
func loadOption(desc, path string) []byte {
	var b []byte
	b = append(b, 1, 0, 0, 0) // LOAD_OPTION_ACTIVE
	dp := []byte{4, 4}        // media, file path
	fp := utf16.Encode([]rune(path + "\x00"))
	l := 4 + 2*len(fp)
	dp = append(dp, byte(l), byte(l>>8))
	for _, c := range fp {
		dp = append(dp, byte(c), byte(c>>8))
	}
	dp = append(dp, 0x7f, 0xff, 4, 0)
	b = append(b, byte(len(dp)), byte(len(dp)>>8))
	for _, c := range utf16.Encode([]rune(desc + "\x00")) {
		b = append(b, byte(c), byte(c>>8))
	}
	return append(b, dp...)
}

func le16s(v ...uint16) []byte {
	var b []byte
	for _, x := range v {
		b = append(b, byte(x), byte(x>>8))
	}
	return b
}

func withAttr(attr uint32, d []byte) []byte {
	b := make([]byte, 4, 4+len(d))
	put32(b, attr)
	return append(b, d...)
}

func efiTestKernel(t *testing.T) (*Kernel, *memVars, *inode) {
	k := rootTestKernel(t)
	m := newMemVars()
	m.put("BootOrder", efiGlobalGUID, nvBsRt, le16s(0, 1))
	m.put("Boot0000", efiGlobalGUID, nvBsRt, loadOption("Cookie A", `\EFI\cookie\a.efi`))
	m.put("Lang", efiGlobalGUID, nvBsRt, []byte("eng\x00"))
	m.put("VendorSetting", vendorGUID, nvBsRt, bytes.Repeat([]byte{0xab}, 3000)) // > the first read buffer
	k.SetEFI(m)
	root, e := k.mountEfivarfs()
	if e != 0 {
		t.Fatalf("mount: %d", e)
	}
	k.mounts = append(k.mounts, &mount{fstype: "efivarfs", source: "efivarfs", root: root})
	return k, m, root
}

func TestEFIGUIDText(t *testing.T) {
	want := []byte{0x61, 0xdf, 0xe4, 0x8b, 0xca, 0x93, 0xd2, 0x11, 0xaa, 0x0d, 0x00, 0xe0, 0x98, 0x03, 0x2b, 0x8c}
	if !bytes.Equal(efiGlobalGUID[:], want) {
		t.Fatalf("global GUID bytes % x", efiGlobalGUID)
	}
	if s := efiGUIDText(&efiGlobalGUID); s != "8be4df61-93ca-11d2-aa0d-00e098032b8c" {
		t.Fatalf("text %s", s)
	}
	if g, ok := efiParseGUID("8BE4DF61-93CA-11D2-AA0D-00E098032B8C"); !ok || g != efiGlobalGUID {
		t.Fatal("upper case GUID not parsed")
	}
	for _, bad := range []string{"", "8be4df61-93ca-11d2-aa0d-00e098032b8", "8be4df61x93ca-11d2-aa0d-00e098032b8c", "8be4df61-93ca-11d2-aa0d-00e098032b8g"} {
		if _, ok := efiParseGUID(bad); ok {
			t.Fatalf("%q parsed", bad)
		}
	}
}

func TestEfivarfsMount(t *testing.T) {
	k := rootTestKernel(t)
	if _, e := k.mountEfivarfs(); e != -ENODEV {
		t.Fatalf("mount without firmware: %d, want ENODEV", e)
	}
	if k.sysFirmware().ents["efi"] != nil {
		t.Fatal("/sys/firmware/efi without UEFI")
	}
	k, _, root := efiTestKernel(t)
	if k.sysFirmware().ents["efi"].ents["efivars"] == nil {
		t.Fatal("no /sys/firmware/efi/efivars")
	}
	var names []string
	for n := range root.ents {
		names = append(names, n)
	}
	sort.Strings(names)
	want := []string{
		"Boot0000-8be4df61-93ca-11d2-aa0d-00e098032b8c",
		"BootOrder-8be4df61-93ca-11d2-aa0d-00e098032b8c",
		"Lang-8be4df61-93ca-11d2-aa0d-00e098032b8c",
		"VendorSetting-04b37fe8-f6ae-480b-bdd5-37d98c5e89aa",
	}
	if len(names) != len(want) {
		t.Fatalf("entries %q", names)
	}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("entries %q, want %q", names, want)
		}
	}
	bo := root.ents[want[1]]
	if !bytes.Equal(bo.data, withAttr(nvBsRt, le16s(0, 1))) || bo.mode != sIFREG|0644 || bo.efv.immutable {
		t.Fatalf("BootOrder: % x mode %o immutable %v", bo.data, bo.mode, bo.efv.immutable)
	}
	vs := root.ents[want[3]]
	if len(vs.data) != 4+3000 || !vs.efv.immutable {
		t.Fatalf("vendor variable: size %d immutable %v", len(vs.data), vs.efv.immutable)
	}
}

func TestEfivarfsWrite(t *testing.T) {
	k, m, root := efiTestKernel(t)
	bo := root.ents["BootOrder-8be4df61-93ca-11d2-aa0d-00e098032b8c"]
	cases := []struct {
		name string
		b    []byte
		want int64
	}{
		{"short", []byte{7, 0, 0}, -EINVAL},
		{"unknown attribute", withAttr(0x80|nvBsRt, le16s(1)), -EINVAL},
		{"odd BootOrder", withAttr(nvBsRt, []byte{1, 0, 0}), -EINVAL},
		{"BootOrder", withAttr(nvBsRt, le16s(1, 0)), 8},
	}
	for _, c := range cases {
		if r := k.efiWrite(bo, c.b); r != c.want {
			t.Fatalf("%s: %d, want %d", c.name, r, c.want)
		}
	}
	if v := m.vars[memKey(utf16.Encode([]rune("BootOrder")), &efiGlobalGUID)]; !bytes.Equal(v.data, le16s(1, 0)) {
		t.Fatalf("store BootOrder % x", v.data)
	}
	if !bytes.Equal(bo.data, withAttr(nvBsRt, le16s(1, 0))) {
		t.Fatalf("file contents % x", bo.data)
	}
	// Append, then the variable read back.
	if r := k.efiWrite(bo, withAttr(nvBsRt|efiVarAppendWrite, le16s(2))); r != 6 || !bytes.Equal(bo.data, withAttr(nvBsRt, le16s(1, 0, 2))) {
		t.Fatalf("append: %d % x", r, bo.data)
	}
	// A vendor variable is immutable until the flag is cleared (the EPERM is
	// given at open: tests/m08/fsdiff).
	vs := root.ents["VendorSetting-04b37fe8-f6ae-480b-bdd5-37d98c5e89aa"]
	if fl, r := k.efiIoctl(Cred{}, vs, fsIocGetflags, 0); r != 0 || fl != fsImmutableFL {
		t.Fatalf("GETFLAGS %#x %d", fl, r)
	}
	if _, r := k.efiIoctl(Cred{UID: 1000, EUID: 1000, FSUID: 1000}, vs, fsIocSetflags, 0); r != -EPERM {
		t.Fatalf("SETFLAGS as a user: %d", r)
	}
	if _, r := k.efiIoctl(Cred{}, vs, fsIocSetflags, 0x80000); r != -EOPNOTSUPP {
		t.Fatalf("SETFLAGS other flag: %d", r)
	}
	if _, r := k.efiIoctl(Cred{}, vs, fsIocSetflags, 0); r != 0 || vs.efv.immutable {
		t.Fatalf("SETFLAGS clear: %d", r)
	}
	if r := k.efiWrite(vs, withAttr(nvBsRt, []byte{1})); r != 5 {
		t.Fatalf("mutable vendor write: %d", r)
	}
	// Firmware refusal -> errno.
	m.ro[memKey(utf16.Encode([]rune("VendorSetting")), &vendorGUID)] = true
	if r := k.efiWrite(vs, withAttr(nvBsRt, []byte{2})); r != -EROFS {
		t.Fatalf("write-protected: %d", r)
	}
	// A write of attributes only deletes the variable and its file, if
	// the empty contents are valid (Lang must hold a NUL-terminated
	// ASCII string, so it is EINVAL as on Linux).
	l := root.ents["Lang-8be4df61-93ca-11d2-aa0d-00e098032b8c"]
	if r := k.efiWrite(l, withAttr(nvBsRt, nil)); r != -EINVAL {
		t.Fatalf("empty Lang write: %d", r)
	}
	if r := k.efiWrite(bo, withAttr(nvBsRt, nil)); r != 4 {
		t.Fatalf("empty BootOrder write: %d", r)
	}
	if root.ents["BootOrder-8be4df61-93ca-11d2-aa0d-00e098032b8c"] != nil {
		t.Fatal("file of a deleted variable kept")
	}
	if _, ok := m.vars[memKey(utf16.Encode([]rune("BootOrder")), &efiGlobalGUID)]; ok {
		t.Fatal("variable not deleted")
	}
}

func TestEfivarfsValidate(t *testing.T) {
	g := &efiGlobalGUID
	n := func(s string) []uint16 { return utf16.Encode([]rune(s)) }
	ok := loadOption("Cookie B", `\EFI\cookie\b.efi`)
	cases := []struct {
		name string
		b    []byte
		want bool
	}{
		{"BootNext", le16s(1), true},
		{"BootNext", []byte{1, 0, 0}, false},
		{"Timeout", []byte{5}, false},
		{"Boot0001", ok, true},
		{"Boot0001", ok[:len(ok)-1], false},                   // truncated end node
		{"Boot0001", append(ok[:6:6], 'C', 0, 'x', 0), false}, // no NUL in the description
		{"Boot000A", append(append([]byte{}, ok[:len(ok)-4]...), 0x7f, 0xff, 2, 0), false},
		{"BootCurrent", []byte{1}, true}, // not a load option name: not interpreted
		{"ConOut", []byte{0x7f, 0xff, 4, 0}, true},
		{"ConOut", []byte{1, 1, 4, 0}, false},
		{"PlatformLang", []byte("en-US\x00"), true},
		{"PlatformLang", []byte("en-US"), false},
		{"PlatformLang", []byte{0xc3, 0xa9, 0}, false},
	}
	for _, c := range cases {
		if got := efiValid(n(c.name), g, c.b); got != c.want {
			t.Fatalf("%s % x: %v, want %v", c.name, c.b, got, c.want)
		}
	}
	if !efiValid(n("BootNext"), &vendorGUID, []byte{1, 2, 3}) {
		t.Fatal("vendor variables are not interpreted")
	}
	for name, want := range map[string]bool{"BootOrder": true, "Boot0003": true, "BootCurrent": true, "Lang": true, "OsIndications": true, "SecureBoot": false, "PK": false} {
		if efiRemovable(n(name), g) != want {
			t.Fatalf("%s removable %v", name, !want)
		}
	}
	if !efiRemovable(n("anything"), &efiCrashGUID) || efiRemovable(n("BootOrder"), &vendorGUID) {
		t.Fatal("removable by GUID")
	}
}

func TestEfivarfsCreateUnlink(t *testing.T) {
	k, m, root := efiTestKernel(t)
	for _, bad := range []string{"Boot0001", "-8be4df61-93ca-11d2-aa0d-00e098032b8c", "Boot0001_8be4df61-93ca-11d2-aa0d-00e098032b8c", "Boot0001-8be4df61-93ca-11d2-aa0d-00e098032b8"} {
		if _, _, e := efiCreate(bad); e != -EINVAL {
			t.Fatalf("create %q: %d", bad, e)
		}
	}
	fn := "Boot0001-8be4df61-93ca-11d2-aa0d-00e098032b8c"
	name, g, e := efiCreate(fn)
	if e != 0 || g != efiGlobalGUID || string(utf16.Decode(name)) != "Boot0001" {
		t.Fatalf("create: %v %d", name, e)
	}
	i := k.fs.newInode(sIFREG|0644, 0, 0)
	k.fs.link(root, fn, i)
	k.efiAttach(i, name, g, efiRemovable(name, &g))
	if r := k.efiWrite(i, withAttr(nvBsRt, loadOption("Cookie B", `\EFI\cookie\b.efi`))); r <= 0 {
		t.Fatalf("Boot0001 write: %d", r)
	}
	if _, ok := m.vars[memKey(name, &g)]; !ok {
		t.Fatal("Boot0001 not in the store")
	}
	if e := k.efiUnlink(i); e != 0 {
		t.Fatalf("unlink: %d", e)
	}
	if _, ok := m.vars[memKey(name, &g)]; ok {
		t.Fatal("Boot0001 still in the store")
	}
	vs := root.ents["VendorSetting-04b37fe8-f6ae-480b-bdd5-37d98c5e89aa"]
	if e := k.efiUnlink(vs); e != -EPERM {
		t.Fatalf("unlink of an immutable variable: %d", e)
	}
}
