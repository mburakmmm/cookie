package linux

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"cookie/shim"
)

// Unpacking of an initramfs (cpio "newc"/"crc" format, init/initramfs.c)
// into the root tmpfs: directories, regular files (hard links by inode
// number), symlinks, character/block devices and FIFOs, with their owners,
// modes and mtimes. Parent directories missing from the archive are created
// with mode 0755.

var errCPIO = errors.New("bad initramfs")

func hex8(b []byte) (uint64, bool) {
	v, err := strconv.ParseUint(string(b), 16, 32)
	return v, err == nil
}

// Gunzip unpacks a compressed initramfs; what is none is returned as it is.
// The size at the file's end has to be right, so that the memory is asked
// for once.
func Gunzip(a []byte) ([]byte, error) {
	if len(a) < 18 || a[0] != 0x1f || a[1] != 0x8b {
		return a, nil
	}
	size := int64(le32(a[len(a)-4:]))
	if size > 2*tmpfsLimit {
		return nil, fmt.Errorf("%w: %d bytes unpacked", errCPIO, size)
	}
	z, err := gzip.NewReader(bytes.NewReader(a))
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errCPIO, err)
	}
	out := make([]byte, size)
	if _, err = io.ReadFull(z, out); err == nil {
		var more [1]byte
		if n, e := z.Read(more[:]); n != 0 || e != io.EOF { // (this checks the checksum)
			err = fmt.Errorf("wrong size or checksum (%v)", e)
		}
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errCPIO, err)
	}
	return out, nil
}

// LoadInitramfs fills the root file system from a cpio archive. With keep
// the archive belongs to the file system from now on: files stay where they
// are in it until they grow, instead of being copied.
func (k *Kernel) LoadInitramfs(a []byte, keep bool) error {
	k.mu.Lock()
	defer k.mu.Unlock()
	links := map[[2]uint64]*inode{}
	off := 0
	for {
		if off+110 > len(a) {
			return fmt.Errorf("%w: truncated header at %d", errCPIO, off)
		}
		h := a[off : off+110]
		if m := string(h[:6]); m != "070701" && m != "070702" {
			return fmt.Errorf("%w: magic %q at %d", errCPIO, m, off)
		}
		var f [13]uint64
		for i := range f {
			v, ok := hex8(h[6+i*8 : 14+i*8])
			if !ok {
				return fmt.Errorf("%w: header field %d", errCPIO, i)
			}
			f[i] = v
		}
		ino, mode, uid, gid, nlink, mtime, size := f[0], uint32(f[1]), uint32(f[2]), uint32(f[3]), f[4], f[5], int(f[6])
		devmaj, devmin, rmaj, rmin, namesize := f[7], f[8], f[9], f[10], int(f[11])
		off += 110
		if namesize < 1 || off+namesize > len(a) {
			return fmt.Errorf("%w: name", errCPIO)
		}
		name := string(a[off : off+namesize-1])
		off = (off + namesize + 3) &^ 3
		if size < 0 || off+size > len(a) {
			return fmt.Errorf("%w: data of %q", errCPIO, name)
		}
		data := a[off : off+size]
		off = (off + size + 3) &^ 3
		if name == "TRAILER!!!" {
			return nil
		}
		name = strings.TrimPrefix(strings.TrimPrefix(name, "./"), "/")
		if name == "" || name == "." {
			k.fs.root.mode = sIFDIR | mode&07777
			k.fs.root.uid, k.fs.root.gid = uid, gid
			continue
		}
		dir, last := k.fs.mkParents(name)
		if dir == nil {
			return fmt.Errorf("%w: parent of %q is not a directory", errCPIO, name)
		}
		if old := dir.ents[last]; old != nil {
			if old.isDir() && mode&sIFMT == sIFDIR {
				old.mode, old.uid, old.gid = mode, uid, gid
				continue
			}
			k.fs.unlink(dir, last)
		}
		key := [2]uint64{devmaj<<32 | devmin, ino}
		if mode&sIFMT == sIFREG && nlink > 1 {
			if prev := links[key]; prev != nil {
				prev.nlink++
				if size > 0 {
					k.resizeLocked(prev, int64(size))
					copy(prev.data, data)
				}
				k.fs.link(dir, last, prev)
				prev.nlink-- // link() does not count non-directories; fix below
				prev.nlink++
				continue
			}
		}
		i := k.fs.newInode(mode, uid, gid)
		i.mtime = time.Unix(int64(mtime), 0)
		i.ctime, i.atime = i.mtime, i.mtime
		switch mode & sIFMT {
		case sIFREG:
			charge := k.resizeLocked
			if keep {
				charge = k.tmpfsCharge
			}
			if e := charge(i, int64(size)); e != 0 {
				return fmt.Errorf("%w: %q exceeds the tmpfs limit", errCPIO, name)
			}
			if keep {
				i.data = data[:size:size]
			} else {
				copy(i.data, data)
			}
			if nlink > 1 {
				links[key] = i
			}
		case sIFLNK:
			i.target = string(data)
		case sIFCHR, sIFBLK:
			i.rdev = uint32(rmaj)<<8 | uint32(rmin)&0xff
		case sIFDIR, sIFIFO:
		default:
			continue // sockets are not created from an archive
		}
		k.fs.link(dir, last, i)
	}
}

// mkParents returns the directory that will hold path's last component,
// creating missing intermediate directories.
func (v *vfs) mkParents(path string) (*inode, string) {
	comps := strings.Split(strings.Trim(path, "/"), "/")
	d := v.root
	for _, c := range comps[:len(comps)-1] {
		if c == "" || c == "." {
			continue
		}
		n := d.ents[c]
		if n == nil {
			n = v.newInode(sIFDIR|0755, 0, 0)
			v.link(d, c, n)
		}
		if !n.isDir() {
			return nil, ""
		}
		d = n
	}
	return d, comps[len(comps)-1]
}

// SpawnInit starts path from the VFS as a child of init with fds 0-2 on
// /dev/console (as the Linux kernel starts /init).
func (k *Kernel) SpawnInit(path string, argv, envp []string) (*Process, error) {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.spawnInitLocked(path, argv, envp, 0)
}

// spawnInitLocked starts init from path; a "#!" script runs under its
// interpreter, as the kernel does for an init script (one level, like execve).
func (k *Kernel) spawnInitLocked(path string, argv, envp []string, depth int) (*Process, error) {
	if k.procs[1] != nil {
		return nil, fmt.Errorf("init already running")
	}
	saved := k.nextPID
	k.nextPID = 1 // the user init is PID 1 (the runtime domain has its own ids)
	p := k.newProcessLocked(baseName(path), Cred{}, nil)
	k.nextPID = max(saved, 2)
	p.ppid = 0
	p.argv, p.envp, p.exePath = argv, envp, path
	mm, err := newAddrSpace()
	if err != nil {
		k.dropProcessLocked(p)
		return nil, err
	}
	p.setMM(mm)
	mm.maxPages = k.MaxProcessPages
	tmp := &Thread{p: p}
	res, e := k.lookupLocked(tmp, lookupReq{dirfd: atFDCWD, path: path, follow: true})
	if e != 0 || !res.ino.isReg() {
		mm.free()
		k.dropProcessLocked(p)
		return nil, fmt.Errorf("init %q: not found (%d)", path, e)
	}
	if abs, ok := k.realpathLocked(tmp, path); ok {
		p.exePath = abs // /proc/<pid>/exe names the file, not the symlink used
	}
	src := elfSrc{k: k, ino: res.ino}
	img, _ := src.head(258)
	if len(img) > 2 && img[0] == '#' && img[1] == '!' && depth < interpDepth {
		mm.free()
		k.dropProcessLocked(p)
		line, _, _ := strings.Cut(string(img[2:min(len(img), 258)]), "\n")
		interp, arg, _ := strings.Cut(strings.TrimSpace(line), " ")
		if interp == "" {
			return nil, fmt.Errorf("init %q: empty #! line", path)
		}
		nargv := []string{interp}
		if arg = strings.Trim(arg, " \t"); arg != "" {
			nargv = append(nargv, arg)
		}
		nargv = append(append(nargv, path), argv[1:]...)
		p, err := k.spawnInitLocked(interp, nargv, envp, depth+1)
		if p != nil {
			p.name = baseName(path) // (a script goes by its own name)
		}
		return p, err
	}
	entry, sp, err := k.loadELF(p, src, argv, envp)
	if err != nil {
		mm.free()
		k.dropProcessLocked(p)
		return nil, err
	}
	p.execed, p.exe, p.exeMnt, p.exeDent = true, res.ino, res.mnt, dentOf(res.ino, res.at, res.name)
	r := shim.NewUserRegs(entry, sp)
	t, err := k.newThreadLocked(p, &r)
	if err != nil {
		mm.free()
		k.dropProcessLocked(p)
		return nil, err
	}
	k.startThreadLocked(t)
	return p, nil
}
