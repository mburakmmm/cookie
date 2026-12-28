package linux

import (
	"encoding/binary"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"
)

// vfat names, times, modes and mount options (vfat.go).

// cp437 is the upper half of code page 437, the character set of 8.3 names
// (codepage=437, the default of the reference kernel).
var cp437 = []rune("ÇüéâäàåçêëèïîìÄÅÉæÆôöòûùÿÖÜ¢£¥₧ƒáíóúñÑªº¿⌐¬½¼¡«»░▒▓│┤╡╢╖╕╣║╗╝╜╛┐└┴┬├─┼╞╟╚╔╩╦╠═╬╧╨╤╥╙╘╒╓╫╪┘┌█▄▌▐▀αßΓπΣσµτΦΘΩδ∞φε∩≡±≥≤⌠⌡÷≈°∙·√ⁿ²■\u00a0")

func foldASCII(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

func stripDots(s string) string { return strings.TrimRight(s, ".") }

func usableName(s string) bool { return !strings.ContainsAny(s, "/\x00") }

func dotName(n int) (r [11]byte) {
	copy(r[:], "           ")
	copy(r[:], ".."[:n])
	return r
}

func fatChecksum(short []byte) byte {
	s := byte(0)
	for _, c := range short[:11] {
		s = s<<7 | s>>1
		s += c
	}
	return s
}

// lfnChars are the places of the 13 UTF-16 units of a long-name entry.
var lfnChars = [13]int{1, 3, 5, 7, 9, 14, 16, 18, 20, 22, 24, 28, 30}

// longName decodes the long-name entries before a short entry with
// checksum sum; false if they are not a complete, matching set.
func longName(ents []byte, sum byte) (string, bool) {
	n := len(ents) / 32
	if n == 0 || n > 20 || ents[0] != byte(n)|0x40 {
		return "", false
	}
	u := make([]uint16, 0, n*13)
	for i := n - 1; i >= 0; i-- { // the last entry on disk holds the start of the name
		e := ents[i*32 : i*32+32]
		if e[0]&0x3F != byte(n-i) || e[13] != sum {
			return "", false
		}
		for _, o := range lfnChars {
			u = append(u, le16(e[o:]))
		}
	}
	for i, c := range u {
		if c == 0 {
			u = u[:i]
			break
		}
	}
	return string(utf16.Decode(u)), len(u) > 0 && len(u) <= 255
}

// shortDisplay is the 8.3 name as shown: base.ext, each part in lower case
// if its flag in lcase says so (as Windows NT writes them).
func shortDisplay(s [11]byte, lcase byte) string {
	if s[0] == 0x05 {
		s[0] = 0xE5
	}
	part := func(b []byte, lower bool) string {
		var o strings.Builder
		for _, c := range []byte(strings.TrimRight(string(b), " ")) {
			switch {
			case c >= 0x80:
				o.WriteRune(cp437[c-0x80])
			case lower && c >= 'A' && c <= 'Z':
				o.WriteByte(c + 32)
			default:
				o.WriteByte(c)
			}
		}
		return o.String()
	}
	name, ext := part(s[:8], lcase&0x08 != 0), part(s[8:], lcase&0x10 != 0)
	if ext != "" {
		name += "." + ext
	}
	return name
}

// newSlot checks a new name and builds its directory entries: the short
// name alone when the name is a valid upper-case 8.3 name, else long-name
// entries and a unique 8.3 alias (shortname=mixed).
func (fs *fatFS) newSlot(d *inode, name string) (*fatSlot, error) {
	if fs.ex != nil {
		return fs.exNewSlot(name)
	}
	if stripDots(name) == "" {
		return nil, errnoError(-ENOENT)
	}
	if !utf8.ValidString(name) {
		return nil, errnoError(-EINVAL)
	}
	u := utf16.Encode([]rune(name))
	if len(u) > 255 {
		return nil, errnoError(-ENAMETOOLONG)
	}
	for _, c := range u {
		if c < 0x20 || c < 0x80 && strings.IndexByte(`*?<>|":/\`, byte(c)) >= 0 {
			return nil, errnoError(-EINVAL)
		}
	}
	if u[len(u)-1] == ' ' {
		return nil, errnoError(-EINVAL)
	}
	base, ext, exact := shortParts(name)
	s := &fatSlot{}
	set := func(b string) bool { // false: the alias is taken
		copy(s.short[:], "           ")
		copy(s.short[:8], b)
		copy(s.short[8:], ext)
		a, ok := d.x.fat.aliases[foldASCII(shortDisplay(s.short, 0))]
		return !ok || d.x.fat.slots[a] == nil
	}
	if exact && set(base) {
		if name == strings.ToUpper(name) {
			return s, nil // no long name needed
		}
	} else {
		ok := false
		for i := 1; i < 10 && !ok; i++ {
			ok = set(base[:min(len(base), 6)] + "~" + strconv.Itoa(i))
		}
		for i := 0; i < 1<<16 && !ok; i++ {
			ok = set(fmt.Sprintf("%s%04X~1", base[:min(len(base), 2)], i))
		}
		if !ok {
			return nil, errnoError(-EEXIST)
		}
	}
	sum := fatChecksum(s.short[:])
	n := (len(u) + 12) / 13
	for i := n; i > 0; i-- {
		var e [32]byte
		e[0], e[11], e[13] = byte(i), fatAttrLong, sum
		if i == n {
			e[0] |= 0x40
		}
		for j, o := range lfnChars {
			c := uint16(0xFFFF) // padding after the terminator
			if p := (i-1)*13 + j; p < len(u) {
				c = u[p]
			} else if p == len(u) {
				c = 0
			}
			binary.LittleEndian.PutUint16(e[o:], c)
		}
		s.lfn = append(s.lfn, e[:]...)
	}
	return s, nil
}

// shortParts derives the 8.3 base and extension of a name; exact if
// nothing but letter case was lost.
func shortParts(name string) (base, ext string, exact bool) {
	exact = true
	body := strings.TrimLeft(name, ".")
	if body != name {
		exact = false
	}
	tail := ""
	if i := strings.LastIndexByte(body, '.'); i >= 0 {
		body, tail = body[:i], body[i+1:]
	}
	conv := func(s string, max int) string {
		var o []byte
		for _, r := range s {
			c := byte('_')
			switch {
			case r == ' ' || r == '.':
				exact = false
				continue
			case r >= 0x80 || strings.ContainsRune("[];,+=", r):
				exact = false
			case r >= 'a' && r <= 'z':
				c = byte(r) - 32
			default:
				c = byte(r)
			}
			if len(o) == max {
				exact = false
				break
			}
			o = append(o, c)
		}
		return string(o)
	}
	base, ext = conv(body, 8), conv(tail, 3)
	if base == "" {
		base, exact = "_", false
	}
	return base, ext, exact
}

// ---------------------------------------------------------------------------
// Times: local time without a zone on disk; Cookie's clock is UTC
// ---------------------------------------------------------------------------

func fatTime(d, t uint16) time.Time {
	return time.Date(1980+int(d>>9), time.Month(max(1, d>>5&15)), int(max(1, d&31)), int(t>>11), int(t>>5&63), int(t&31)*2, 0, time.UTC)
}

// fatStamp encodes tm: date, time (2 s units) and the 10 ms remainder.
func fatStamp(tm time.Time) (d, t uint16, cs byte) {
	tm = tm.UTC()
	switch y := tm.Year(); {
	case y < 1980:
		tm = time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC)
	case y > 2107:
		tm = time.Date(2107, 12, 31, 23, 59, 59, 0, time.UTC)
	}
	d = uint16(tm.Year()-1980)<<9 | uint16(tm.Month())<<5 | uint16(tm.Day())
	t = uint16(tm.Hour())<<11 | uint16(tm.Minute())<<5 | uint16(tm.Second()/2)
	return d, t, byte(tm.Second()&1*100 + tm.Nanosecond()/1e7)
}

// What stat shows: the granularity and range of the format, at once.
func fatMtime(t time.Time) time.Time { return time.Unix(fatClamp(t)&^1, 0) }
func fatAtime(t time.Time) time.Time { return time.Unix(fatClamp(t)/86400*86400, 0) }

func fatClamp(t time.Time) int64 { return min(max(t.Unix(), 315532800), 4354819199) }

// ---------------------------------------------------------------------------
// Modes and options
// ---------------------------------------------------------------------------

// chmod: only the write permission of a file exists on disk (the read-only
// attribute). As on Linux a change that cannot be stored is ignored
// without an error; the set-id and sticky bits are EPERM.
func (fs *fatFS) chmod(i *inode, mode uint32) (uint32, int64) {
	cur := i.mode & 0777
	if mode&^0777 != 0 {
		return cur, -EPERM
	}
	mask := fs.opts.fmask
	if i.isDir() {
		mask = fs.opts.dmask
	}
	perm := mode &^ mask
	all := 0222 &^ mask
	if perm&0555 != cur&0555 || perm&0222 != all && (perm&0222 != 0 || i.isDir() || all == 0) {
		return cur, 0
	}
	return perm, 0
}

type fatOptions struct {
	uid, gid     uint32
	fmask, dmask uint32
	errContinue  bool
	exfat        bool
}

// parseExfatOptions reads the mount data of exFAT: vfat's, less what has to
// do with 8.3 names.
func parseExfatOptions(s string, p *Process) (fatOptions, error) {
	for _, f := range strings.Split(s, ",") {
		switch key, _, _ := strings.Cut(f, "="); key {
		case "codepage", "shortname", "utf8":
			return fatOptions{}, fmt.Errorf("%w %q", errFatOption, f)
		}
	}
	o, err := parseFatOptions(s, p)
	o.exfat = true
	return o, err
}

// parseFatOptions reads the mount data. Names are always UTF-8 (utf8, the
// default of the reference kernel) and 8.3 names code page 437.
func parseFatOptions(s string, p *Process) (fatOptions, error) {
	o := fatOptions{uid: p.cred.UID, gid: p.cred.GID, fmask: uint32(p.umask), dmask: uint32(p.umask)}
	for _, f := range strings.Split(s, ",") {
		key, val, _ := strings.Cut(f, "=")
		bad := fmt.Errorf("%w %q", errFatOption, f)
		num := func(base int, dst ...*uint32) error {
			n, err := strconv.ParseUint(val, base, 32)
			if err != nil || base == 8 && n > 0777 {
				return bad
			}
			for _, d := range dst {
				*d = uint32(n)
			}
			return nil
		}
		var err error
		switch key {
		case "", "rw", "ro":
		case "uid":
			err = num(10, &o.uid)
		case "gid":
			err = num(10, &o.gid)
		case "umask":
			err = num(8, &o.fmask, &o.dmask)
		case "fmask":
			err = num(8, &o.fmask)
		case "dmask":
			err = num(8, &o.dmask)
		case "utf8":
			if val != "" && val != "1" && val != "yes" && val != "true" {
				err = bad
			}
		case "codepage":
			if val != "437" {
				err = bad
			}
		case "iocharset":
			if val != "utf8" && val != "ascii" {
				err = bad
			}
		case "shortname":
			if val != "mixed" {
				err = bad
			}
		case "errors":
			if val != "continue" && val != "remount-ro" {
				err = bad
			}
			o.errContinue = val == "continue"
		default:
			err = bad
		}
		if err != nil {
			return o, err
		}
	}
	return o, nil
}

// text is the options as /proc/mounts shows them on Linux.
func (o fatOptions) text() string {
	s := ""
	if o.uid != 0 {
		s += fmt.Sprintf(",uid=%d", o.uid)
	}
	if o.gid != 0 {
		s += fmt.Sprintf(",gid=%d", o.gid)
	}
	if o.exfat {
		s += fmt.Sprintf(",fmask=%04o,dmask=%04o", o.fmask, o.dmask)
		s += ",iocharset=utf8"
	} else {
		s += fmt.Sprintf(",fmask=%04o,dmask=%04o,codepage=437,iocharset=ascii,shortname=mixed,utf8", o.fmask, o.dmask)
	}
	if o.errContinue {
		return s + ",errors=continue"
	}
	return s + ",errors=remount-ro"
}
