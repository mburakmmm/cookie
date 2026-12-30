package linux

// efivarfs (M08): UEFI variables as files, the Linux 6.12 interface
// (Documentation/filesystems/efivarfs.rst; fs/efivarfs behaviour, written
// from the documented ABI, no code taken):
//
//   - mount -t efivarfs efivarfs /sys/firmware/efi/efivars; ENODEV when the
//     kernel was not started by UEFI firmware with working runtime
//     services;
//   - one regular file per variable, named <Name>-<vendor GUID> (lowercase
//     GUID text), mode 0644, root-owned; the directory is the firmware's
//     variable list at mount time plus later creates and minus removals;
//   - read: 4-byte attributes (little endian) then the data, fetched from
//     the firmware when the file is opened; st_size = 4 + data size;
//   - write: one write() is one SetVariable: 4 bytes of attributes then the
//     data (EFI_VARIABLE_APPEND_WRITE appends); fewer than 4 bytes or
//     unknown attribute bits: EINVAL; malformed contents of well-known
//     global variables (BootNext, BootOrder, Boot####, ...): EINVAL; a
//     write that leaves the variable empty removes the file;
//   - create (open O_CREAT) of a well-formed <Name>-<GUID>: an empty file,
//     the variable exists once written; unlink deletes the variable;
//     mkdir, mknod, symlink, link and rename: EPERM;
//   - every variable except the well-known removable ones (and the Linux
//     crash GUID) is immutable (FS_IMMUTABLE_FL): writes and unlink fail
//     with EPERM until root clears the flag with FS_IOC_SETFLAGS (the
//     protection against bricking firmware by deleting its variables).
//
// Firmware status -> errno as Linux: INVALID_PARAMETER EINVAL,
// OUT_OF_RESOURCES ENOSPC, DEVICE_ERROR EIO, WRITE_PROTECTED EROFS,
// SECURITY_VIOLATION EACCES, NOT_FOUND ENOENT, others EINVAL.
//
// Not provided: the legacy /sys/firmware/efi/vars interface, the uid=/gid=
// mount options, and reads that fail after open (a variable deleted behind
// the file's back reads as empty instead of ENOENT).

import (
	"fmt"
	"strings"
	"unicode/utf16"
)

// EFIVars is the firmware variable store: UEFI runtime services in a guest
// (kernel/m00 over the shim), a map in host tests. Statuses are EFI_STATUS
// values.
type EFIVars interface {
	Get(name []uint16, guid *[16]byte, buf []byte) (attr uint32, size int, st uint64)
	Set(name []uint16, guid *[16]byte, attr uint32, data []byte) uint64
	Next(prev []uint16, guid *[16]byte) (name []uint16, next [16]byte, st uint64)
	Info(attr uint32) (max, remaining uint64, st uint64) // QueryVariableInfo
}

const (
	efiErr                = 1 << 63
	efiStInvalidParameter = efiErr | 2
	efiStBufferTooSmall   = efiErr | 5
	efiStDeviceError      = efiErr | 7
	efiStWriteProtected   = efiErr | 8
	efiStOutOfResources   = efiErr | 9
	efiStNotFound         = efiErr | 14
	efiStAborted          = efiErr | 21
	efiStSecurityViolate  = efiErr | 26

	efiVarNonVolatile = 0x1
	efiVarAppendWrite = 0x40
	efiVarMask        = 0x7f // NV, BS, RT, HW error record, auth write, time-based auth, append

	efiVarMaxData = 60 << 10 // the shim's argument buffer
	efivarfsMagic = 0xde5e81e4

	fsIocGetflags  = 0x80086601
	fsIocSetflags  = 0x40086602
	fsImmutableFL  = 0x10
	efiVarListMax  = 4096
	efiGUIDTextLen = 36
)

var (
	efiGlobalGUID = efiGUID("8be4df61-93ca-11d2-aa0d-00e098032b8c")
	efiCrashGUID  = efiGUID("cfc8fc79-be2e-4ddc-97f0-9f98bfe298a0")
)

// efiVar is the per-inode state of an efivarfs file (or, with dir set,
// the efivarfs root directory).
type efiVar struct {
	dir       bool
	name      []uint16
	guid      [16]byte
	immutable bool
}

// SetEFI records that the kernel was started by UEFI firmware, and its
// variable store (nil: runtime services unavailable; /sys/firmware/efi
// exists, efivarfs cannot be mounted).
func (k *Kernel) SetEFI(v EFIVars) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.efiBoot, k.efi = true, v
}

func efiErrno(st uint64) int64 {
	switch st {
	case efiStInvalidParameter:
		return -EINVAL
	case efiStOutOfResources:
		return -ENOSPC
	case efiStDeviceError:
		return -EIO
	case efiStWriteProtected:
		return -EROFS
	case efiStSecurityViolate:
		return -EACCES
	case efiStNotFound:
		return -ENOENT
	case efiStAborted: // the firmware faulted
		return -EINTR
	}
	return -EINVAL
}

// efiGUID parses the canonical text form (either case); it panics on a
// malformed constant and is not used on user input (efiParseName is).
func efiGUID(s string) [16]byte {
	g, ok := efiParseGUID(s)
	if !ok {
		panic("bad GUID " + s)
	}
	return g
}

func efiParseGUID(s string) (g [16]byte, ok bool) {
	if len(s) != efiGUIDTextLen {
		return g, false
	}
	var b [16]byte
	j := 0
	for i := 0; i < len(s); {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if s[i] != '-' {
				return g, false
			}
			i++
			continue
		}
		hi, ok1 := unhex(s[i])
		lo, ok2 := unhex(s[i+1])
		if !ok1 || !ok2 {
			return g, false
		}
		b[j] = hi<<4 | lo
		j++
		i += 2
	}
	// Text order -> EFI_GUID layout (Data1..3 little endian).
	g = [16]byte{b[3], b[2], b[1], b[0], b[5], b[4], b[7], b[6], b[8], b[9], b[10], b[11], b[12], b[13], b[14], b[15]}
	return g, true
}

func unhex(c byte) (byte, bool) {
	switch {
	case c >= '0' && c <= '9':
		return c - '0', true
	case c >= 'a' && c <= 'f':
		return c - 'a' + 10, true
	case c >= 'A' && c <= 'F':
		return c - 'A' + 10, true
	}
	return 0, false
}

func efiGUIDText(g *[16]byte) string {
	return fmt.Sprintf("%02x%02x%02x%02x-%02x%02x-%02x%02x-%02x%02x-%02x%02x%02x%02x%02x%02x",
		g[3], g[2], g[1], g[0], g[5], g[4], g[7], g[6], g[8], g[9], g[10], g[11], g[12], g[13], g[14], g[15])
}

// efiFileName is the efivarfs name of a variable: the UCS-2 name as UTF-8,
// "-", the GUID.
func efiFileName(name []uint16, g *[16]byte) string {
	return string(utf16.Decode(name)) + "-" + efiGUIDText(g)
}

// efiParseName splits a file name given to create: at least one name
// character, "-", a GUID. The name is taken byte by byte as UCS-2 (as
// Linux does).
func efiParseName(fn string) (name []uint16, g [16]byte, ok bool) {
	if len(fn) < efiGUIDTextLen+2 || fn[len(fn)-efiGUIDTextLen-1] != '-' {
		return nil, g, false
	}
	if g, ok = efiParseGUID(fn[len(fn)-efiGUIDTextLen:]); !ok {
		return nil, g, false
	}
	base := fn[:len(fn)-efiGUIDTextLen-1]
	if len(base) >= 1024 {
		return nil, g, false
	}
	name = make([]uint16, len(base))
	for i := 0; i < len(base); i++ {
		name[i] = uint16(base[i])
	}
	return name, g, true
}

// efiRemovable: the variables Linux leaves mutable. Patterns ending in
// "*" match any name with that prefix.
var efiRemovablePatterns = []string{"BootNext", "BootOrder", "Boot*", "DriverOrder", "Driver*",
	"ConIn", "ConInDev", "ConOut", "ConOutDev", "ErrOut", "ErrOutDev",
	"Lang", "OsIndications", "PlatformLang", "Timeout"}

func efiMatch(pat, name string) bool {
	if p, ok := strings.CutSuffix(pat, "*"); ok {
		return strings.HasPrefix(name, p)
	}
	return pat == name
}

func efiRemovable(name []uint16, g *[16]byte) bool {
	if *g == efiCrashGUID {
		return true
	}
	if *g != efiGlobalGUID {
		return false
	}
	n := string(utf16.Decode(name))
	for _, p := range efiRemovablePatterns {
		if efiMatch(p, n) {
			return true
		}
	}
	return false
}

// efiValid checks the contents of a well-known global variable as Linux
// does before it calls SetVariable (others are not interpreted).
func efiValid(name []uint16, g *[16]byte, b []byte) bool {
	if *g != efiGlobalGUID {
		return true
	}
	n := string(utf16.Decode(name))
	switch {
	case n == "BootNext" || n == "Timeout":
		return len(b) == 2
	case n == "BootOrder" || n == "DriverOrder":
		return len(b)%2 == 0
	case strings.HasPrefix(n, "Boot") || strings.HasPrefix(n, "Driver"):
		digits := strings.TrimPrefix(strings.TrimPrefix(n, "Boot"), "Driver")
		if len(digits) < 4 {
			return true
		}
		for _, c := range digits[:4] {
			if c > 127 {
				return true
			}
			if _, ok := unhex(byte(c)); !ok {
				return true // not a load option name (e.g. BootCurrent)
			}
		}
		return efiValidLoadOption(b)
	case n == "ConIn" || n == "ConInDev" || n == "ConOut" || n == "ConOutDev" || n == "ErrOut" || n == "ErrOutDev":
		return efiValidDevicePath(b)
	case n == "Lang" || n == "PlatformLang":
		for _, c := range b {
			if c > 127 {
				return false
			}
			if c == 0 {
				return true
			}
		}
		return false
	}
	return true
}

// EFI_LOAD_OPTION: Attributes u32, FilePathListLength u16, Description
// (NUL-terminated UCS-2), FilePathList, OptionalData.
func efiValidLoadOption(b []byte) bool {
	if len(b) < 6 {
		return false
	}
	pathLen := int(b[4]) | int(b[5])<<8
	desc := 0
	for i := 6; i+1 < len(b); i += 2 {
		if b[i] == 0 && b[i+1] == 0 {
			desc = i - 6 + 2
			break
		}
	}
	if desc == 0 || 6+desc+pathLen > len(b) {
		return false
	}
	return efiValidDevicePath(b[6+desc : 6+desc+pathLen])
}

// A device path: nodes (type u8, subtype u8, length u16 >= 4) ending with
// an end-entire node (type 0x7f or 0xff, subtype 0xff).
func efiValidDevicePath(b []byte) bool {
	for off := 0; off+4 <= len(b); {
		typ, sub := b[off], b[off+1]
		l := int(b[off+2]) | int(b[off+3])<<8
		if l < 4 || l > len(b)-off {
			return false
		}
		if (typ == 0x7f || typ == 0xff) && sub == 0xff {
			return true
		}
		off += l
	}
	return false
}

// mountEfivarfs builds the efivarfs root from the firmware's variable list.
func (k *Kernel) mountEfivarfs() (*inode, int64) {
	if k.efi == nil {
		return nil, -ENODEV
	}
	root := k.fs.newInode(sIFDIR|0755, 0, 0)
	root.parent = root
	root.efv = &efiVar{dir: true}
	var name []uint16
	var g [16]byte
	for n := 0; n < efiVarListMax; n++ {
		next, ng, st := k.efi.Next(name, &g)
		if st == efiStNotFound {
			break
		}
		if st != 0 {
			fmt.Fprintf(k.log, "[linux] efivarfs: GetNextVariableName: status %#x\n", st)
			break
		}
		name, g = next, ng
		fn := efiFileName(name, &g)
		if root.ents[fn] != nil {
			continue
		}
		i := k.efiFile(name, g, efiRemovable(name, &g))
		k.fs.link(root, fn, i)
		k.efiRefresh(i)
	}
	return root, 0
}

// efiFile makes the inode of one variable.
func (k *Kernel) efiFile(name []uint16, g [16]byte, removable bool) *inode {
	i := k.fs.newInode(sIFREG|0644, 0, 0)
	k.efiAttach(i, name, g, removable)
	return i
}

func (k *Kernel) efiAttach(i *inode, name []uint16, g [16]byte, removable bool) {
	i.efv = &efiVar{name: append([]uint16(nil), name...), guid: g, immutable: !removable}
	i.gen = func(k *Kernel, _ *Process) string {
		k.efiRefresh(i)
		return string(i.data)
	}
	i.set = func(k *Kernel, _ *Thread, b []byte) int64 { return k.efiWrite(i, b) }
}

// efiRefresh reads the variable into i.data (attributes + data), or
// empties it when the firmware has no such variable.
func (k *Kernel) efiRefresh(i *inode) {
	v := i.efv
	buf := make([]byte, 1024)
	attr, n, st := k.efi.Get(v.name, &v.guid, buf)
	if st == efiStBufferTooSmall && n > len(buf) && n <= efiVarMaxData {
		buf = make([]byte, n)
		attr, n, st = k.efi.Get(v.name, &v.guid, buf)
	}
	if st != 0 || n > len(buf) {
		i.data = nil
		return
	}
	d := make([]byte, 4+n)
	put32(d, attr)
	copy(d[4:], buf[:n])
	i.data = d
	i.mtime = wallNow()
}

// efiWrite is one write() to a variable file: attributes then data.
func (k *Kernel) efiWrite(i *inode, b []byte) int64 {
	v := i.efv // (an immutable file was refused at open; the open that created it may write)
	if len(b) < 4 {
		return -EINVAL
	}
	attr := le32(b)
	if attr&^efiVarMask != 0 {
		return -EINVAL
	}
	data := b[4:]
	if len(data) > efiVarMaxData {
		return -ENOSPC
	}
	if attr&efiVarAppendWrite == 0 && !efiValid(v.name, &v.guid, data) {
		return -EINVAL
	}
	if st := k.efi.Set(v.name, &v.guid, attr, data); st != 0 {
		return efiErrno(st)
	}
	k.efiRefresh(i)
	if i.data == nil { // deleted (empty write): the file goes too
		k.efiDropFile(i)
	}
	return int64(len(b))
}

// efiDropFile removes a variable's file whose variable no longer exists.
func (k *Kernel) efiDropFile(i *inode) {
	for _, m := range k.mounts {
		if m.fstype != "efivarfs" {
			continue
		}
		for n, c := range m.root.ents {
			if c == i {
				k.fs.unlink(m.root, n)
				return
			}
		}
	}
}

// efiUnlink deletes the variable of file v (called before the directory
// entry goes).
func (k *Kernel) efiUnlink(v *inode) int64 {
	if v.efv.immutable {
		return -EPERM
	}
	if st := k.efi.Set(v.efv.name, &v.efv.guid, 0, nil); st != 0 && st != efiStNotFound {
		return -EINVAL // as Linux, whatever the firmware said
	}
	return 0
}

// efiCreate prepares the creation of file fn in the efivarfs root: the
// name must be <Name>-<GUID>.
func efiCreate(fn string) ([]uint16, [16]byte, int64) {
	name, g, ok := efiParseName(fn)
	if !ok {
		return nil, g, -EINVAL
	}
	return name, g, 0
}

// efiIoctl: FS_IOC_GETFLAGS / FS_IOC_SETFLAGS on a variable file; only
// FS_IMMUTABLE_FL exists, and changing it needs CAP_LINUX_IMMUTABLE
// (root).
func (k *Kernel) efiIoctl(c Cred, i *inode, cmd uint32, flags uint32) (uint32, int64) {
	switch cmd {
	case fsIocGetflags:
		if i.efv.immutable {
			return fsImmutableFL, 0
		}
		return 0, 0
	case fsIocSetflags:
		if flags&^fsImmutableFL != 0 {
			return 0, -EOPNOTSUPP
		}
		if !c.owns(i) {
			return 0, -EPERM
		}
		if (flags&fsImmutableFL != 0) != i.efv.immutable && !c.can(capLinuxImmutable) {
			return 0, -EPERM
		}
		i.efv.immutable = flags&fsImmutableFL != 0
		return 0, 0
	}
	return 0, -ENOTTY
}

// sysFirmware is /sys/firmware: efi/ (efivars mount point, platform size)
// when started by UEFI firmware.
func (k *Kernel) sysFirmware() *inode {
	ents := map[string]*inode{}
	if k.efiBoot {
		ents["efi"] = k.staticDir(map[string]*inode{
			"efivars":          k.staticDir(nil),
			"fw_platform_size": k.dynFile(func(*Kernel, *Process) string { return "64\n" }, 0444),
		})
	}
	return k.staticDir(ents)
}
