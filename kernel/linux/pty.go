package linux

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Unix98 pseudo-terminals (drivers/tty/pty.c, fs/devpts): /dev/ptmx opens
// a new master; its slave is /dev/pts/N on every mounted devpts, a full
// terminal with the console's line discipline (tty.go). Master writes are
// the slave's input, slave output is what the master reads. Closing the
// master hangs the slave up (SIGHUP/SIGCONT to the session leader, reads
// return EOF, writes EIO) and removes /dev/pts/N; closing the last slave
// descriptor makes master reads return EIO once the output is drained.
// Both directions are bounded (ptyBufMax): a full side blocks the writer.
// Not provided: packet mode (TIOCPKT), TIOCGPTPEER, a separate master
// termios (the master's termios ioctls act on the slave), multiple devpts
// instances (newinstance).

const (
	ptyMajor  = 136
	ptyMax    = 256 // minors are 8 bits here (rdev = major<<8 | minor)
	ptyBufMax = 64 << 10

	tiocgptn, tiocsptlck, tiocgptlck = 0x80045430, 0x40045431, 0x80045439
)

type pty struct {
	k         *Kernel
	idx       int
	slave     *tty
	out       []byte // slave output not yet read by the master
	masters   int    // open master descriptions
	slaves    int    // open slave descriptions
	slaveSeen bool   // a slave was opened (master reads EIO after its last close)
	locked    bool
	uid       uint32 // owner of /dev/pts/N (the opener, as devpts)
}

// ptyOut is the slave tty's output side.
type ptyOut struct{ p *pty }

func (o ptyOut) Write(b []byte) (int, error) {
	if o.p.masters > 0 {
		o.p.out = append(o.p.out, b...)
		o.p.k.anyChangedLocked()
	}
	return len(b), nil
}

type ptyMaster struct{ p *pty }

// devpts is a mounted devpts instance (one shared set of ptys).
type devpts struct {
	root      *inode
	gid       uint32
	mode      uint32
	setGID    bool
	ptmxMode  uint32
	ptmxInode *inode
}

func parseDevptsOptions(s string) (*devpts, int64) {
	d := &devpts{mode: 0600, ptmxMode: 0}
	for _, o := range strings.Split(s, ",") {
		key, val, _ := strings.Cut(o, "=")
		n, err := strconv.ParseUint(val, 0, 32)
		switch key {
		case "":
		case "gid":
			if err != nil {
				return nil, -EINVAL
			}
			d.gid, d.setGID = uint32(n), true
		case "mode", "ptmxmode":
			if n, err = strconv.ParseUint(val, 8, 32); err != nil || n > 0777 {
				return nil, -EINVAL
			}
			if key == "mode" {
				d.mode = uint32(n)
			} else {
				d.ptmxMode = uint32(n)
			}
		case "newinstance": // each is
		case "max":
			if err != nil {
				return nil, -EINVAL
			}
		case "uid":
			if err != nil {
				return nil, -EINVAL
			}
		default:
			return nil, -EINVAL
		}
	}
	return d, 0
}

func (k *Kernel) mountDevpts(s string) (*inode, int64) {
	d, e := parseDevptsOptions(s)
	if e != 0 {
		return nil, e
	}
	d.root = k.fs.newInode(sIFDIR|0755, 0, 0)
	d.ptmxInode = k.fs.newInode(sIFCHR|d.ptmxMode, 0, 0)
	d.ptmxInode.rdev = 5<<8 | 2
	k.fs.link(d.root, "ptmx", d.ptmxInode)
	for _, p := range k.ptys {
		if p != nil && p.masters > 0 {
			k.devptsNode(d, p)
		}
	}
	k.devpts = append(k.devpts, d)
	return d.root, 0
}

func (k *Kernel) devptsNode(d *devpts, p *pty) {
	gid := uint32(0)
	if d.setGID {
		gid = d.gid
	}
	i := k.fs.newInode(sIFCHR|d.mode, p.uid, gid)
	i.rdev = ptyMajor<<8 | uint32(p.idx)
	k.fs.link(d.root, strconv.Itoa(p.idx), i)
}

// devptsUnmounted forgets an instance (umount).
func (k *Kernel) devptsUnmounted(root *inode) {
	for i, d := range k.devpts {
		if d.root == root {
			k.devpts = append(k.devpts[:i], k.devpts[i+1:]...)
			return
		}
	}
}

// openPtmx allocates a pty and returns its master.
func (k *Kernel) openPtmx(t *Thread) (chardev, int64) {
	idx := -1
	for i := 0; i < ptyMax; i++ {
		if i >= len(k.ptys) || k.ptys[i] == nil {
			idx = i
			break
		}
	}
	if idx < 0 {
		return nil, -ENOSPC // as Linux at kernel.pty.max
	}
	for len(k.ptys) <= idx {
		k.ptys = append(k.ptys, nil)
	}
	p := &pty{k: k, idx: idx, masters: 1, locked: true, uid: t.cred.EUID}
	p.slave = newTTY(k, ptyOut{p})
	p.slave.pty = p
	p.slave.tio.cflag = 0xbf // B38400|CS8|CREAD, as pty_unix98 init_termios
	k.ptys[idx] = p
	for _, d := range k.devpts {
		k.devptsNode(d, p)
	}
	return &ptyMaster{p}, 0
}

// openPtySlave opens /dev/pts/N.
func (k *Kernel) openPtySlave(minor int) (chardev, int64) {
	if minor >= len(k.ptys) || k.ptys[minor] == nil {
		return nil, -EIO
	}
	p := k.ptys[minor]
	if p.locked || p.masters == 0 {
		return nil, -EIO
	}
	return p.slave, 0 // counted by slaveOpened
}

func (p *pty) free() {
	if p.masters == 0 && p.slaves == 0 && p.idx < len(p.k.ptys) && p.k.ptys[p.idx] == p {
		p.k.ptys[p.idx] = nil
	}
}

func (p *pty) inputPending() int {
	n := len(p.slave.raw) + len(p.slave.edit)
	for _, l := range p.slave.lines {
		n += len(l)
	}
	return n
}

// closeDev runs when a master description is released.
func (m *ptyMaster) closeDev(k *Kernel) {
	p := m.p
	if p.masters--; p.masters > 0 {
		return
	}
	p.out = nil
	name := strconv.Itoa(p.idx)
	for _, d := range k.devpts {
		if c := d.root.ents[name]; c != nil && c.rdev == ptyMajor<<8|uint32(p.idx) {
			k.fs.unlink(d.root, name)
		}
	}
	// Hang up the slave: its session leader gets SIGHUP and SIGCONT.
	s := p.slave
	if s.sid != 0 {
		if l := k.procs[s.sid]; l != nil && !l.zombie {
			k.sendProcessSignalLocked(l, sigHUP, sigInfo{code: siKernel})
			k.sendProcessSignalLocked(l, sigCONT, sigInfo{code: siKernel})
		}
		s.signalPgrp(sigHUP)
		k.detachTTYLocked(s)
	}
	p.free()
	k.anyChangedLocked()
}

// slaveOpened counts a new slave description, however it was opened
// (/dev/pts/N or /dev/tty).
func (p *pty) slaveOpened() {
	p.slaves++
	p.slaveSeen = true
}

// slaveClosed runs when a slave description is released.
func (p *pty) slaveClosed(k *Kernel) {
	p.slaves--
	p.free()
	k.anyChangedLocked()
}

func (m *ptyMaster) read(k *Kernel, t *Thread, f *openFile, buf, n uint64) int64 {
	p := m.p
	if n == 0 {
		return 0
	}
	ok, e := k.waitDev(t, f, func() bool { return len(p.out) > 0 || p.slaveSeen && p.slaves == 0 })
	if !ok {
		return e
	}
	if len(p.out) == 0 {
		return -EIO // the slave side was closed
	}
	c := min(int(n), len(p.out))
	if k.copyOutLocked(t.p, buf, p.out[:c]) != nil {
		return -EFAULT
	}
	p.out = p.out[c:]
	if len(p.out) == 0 {
		p.out = nil
	}
	k.anyChangedLocked()
	return int64(c)
}

func (m *ptyMaster) write(k *Kernel, t *Thread, f *openFile, buf, n uint64) int64 {
	p := m.p
	if p.slaves == 0 {
		return -EIO // no slave open (as n_tty_write: link->count == 0)
	}
	if n == 0 {
		return 0
	}
	ok, e := k.waitDev(t, f, func() bool { return p.slaves == 0 || p.inputPending() < ptyBufMax })
	if !ok {
		return e
	}
	if p.slaves == 0 {
		return -EIO
	}
	c := min(int(n), ptyBufMax-p.inputPending())
	b := make([]byte, c)
	if k.copyInLocked(t.p, buf, b) != nil {
		return -EFAULT
	}
	p.slave.feed(b)
	k.anyChangedLocked()
	return int64(c)
}

// waitDev blocks until ready (O_NONBLOCK: EAGAIN), restarting or failing
// with EINTR on a signal.
func (k *Kernel) waitDev(t *Thread, f *openFile, ready func() bool) (bool, int64) {
	for !ready() {
		if f.flags&oNonblock != 0 {
			return false, -EAGAIN
		}
		if woken, _ := k.blockLocked(t, k.fdChange, time.Duration(-1)); !woken {
			return false, k.restartOrEINTR(t, true)
		}
	}
	return true, 0
}

func (m *ptyMaster) ready() uint32 {
	p := m.p
	var r uint32
	if len(p.out) > 0 {
		r |= epollIn
	}
	if p.slaveSeen && p.slaves == 0 {
		r |= epollIn | epollHup
	} else if p.slaves > 0 && p.inputPending() < ptyBufMax {
		r |= epollOut
	}
	return r
}

func (m *ptyMaster) seekable() bool { return false }

func (m *ptyMaster) ioctl(k *Kernel, t *Thread, f *openFile, cmd uint32, arg uint64) int64 {
	p := m.p
	put := func(v uint32) int64 {
		var b [4]byte
		put32(b[:], v)
		if k.copyOutLocked(t.p, arg, b[:]) != nil {
			return -EFAULT
		}
		return 0
	}
	switch cmd {
	case tiocgptn:
		return put(uint32(p.idx))
	case tiocsptlck:
		var b [4]byte
		if k.copyInLocked(t.p, arg, b[:]) != nil {
			return -EFAULT
		}
		p.locked = le32(b[:]) != 0
		return 0
	case tiocgptlck:
		if p.locked {
			return put(1)
		}
		return put(0)
	case fionread:
		return put(uint32(len(p.out)))
	case tiocgpgrp:
		return put(uint32(t.showPid(p.slave.pgrp)))
	case tiocgsid:
		if p.slave.sid == 0 {
			return -ENOTTY
		}
		return put(uint32(t.showPid(p.slave.sid)))
	case tcgets, tcsets, tcsetsw, tcsetsf, tcgets2, tcsets2, tcsetsw2, tcsetsf2, tiocgwinsz, tiocswinsz, tcflsh, tcsbrk, tcxonc:
		return p.slave.ioctl(k, t, f, cmd, arg)
	}
	return -ENOTTY
}

func (m *ptyMaster) String() string { return fmt.Sprintf("pty master %d", m.p.idx) }
