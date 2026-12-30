package linux

import (
	"io"
	"time"
)

// The console TTY (drivers/tty/n_tty.c subset): Linux default termios,
// canonical line editing (ERASE, WERASE, KILL, EOF, EOL), ECHO/ECHOE/ECHOK/
// ECHOCTL/ECHONL, ISIG (INTR/QUIT/SUSP to the foreground process group),
// ICRNL/INLCR/IGNCR, OPOST/ONLCR, VMIN/VTIME in non-canonical mode, window
// size, controlling terminal, sessions and job-control checks (SIGTTIN on a
// background read, SIGTTOU on a background write with TOSTOP). One reader
// goroutine moves serial input into the line discipline, so input is never
// lost to an interrupted read.

const (
	// termios bits (asm-generic/termbits.h)
	tIGNCR, tICRNL, tINLCR, tISTRIP, tIXON = 0200, 0400, 0100, 040, 02000
	tOPOST, tONLCR                         = 1, 4
	tISIG, tICANON, tECHO, tECHOE, tECHOK  = 1, 2, 010, 020, 040
	tECHONL, tNOFLSH, tTOSTOP, tECHOCTL    = 0100, 0200, 0400, 01000
	tECHOKE, tIEXTEN                       = 04000, 0100000
	vINTR, vQUIT, vERASE, vKILL, vEOF      = 0, 1, 2, 3, 4
	vTIME, vMIN, vSUSP, vEOL, vWERASE      = 5, 6, 10, 11, 14
	nccs                                   = 19

	tcgets, tcsets, tcsetsw, tcsetsf     = 0x5401, 0x5402, 0x5403, 0x5404
	tcgets2, tcsets2, tcsetsw2, tcsetsf2 = 0x802c542a, 0x402c542b, 0x402c542c, 0x402c542d // with speeds as numbers
	tcsbrk, tcxonc, tcflsh               = 0x5409, 0x540a, 0x540b
	tiocsctty, tiocgpgrp, tiocspgrp      = 0x540e, 0x540f, 0x5410
	tiocgwinsz, tiocswinsz               = 0x5413, 0x5414
	kdsetmode, kdgetmode                 = 0x4b3a, 0x4b3b // of the console on a screen
	kdText, kdGraphics                   = 0, 1
	fionread, tiocnotty, tiocgsid        = 0x541b, 0x5422, 0x5429
	tiocoutq                             = 0x5411 // (SIOCOUTQ)
)

type termios struct {
	iflag, oflag, cflag, lflag uint32
	line                       byte
	cc                         [nccs]byte
	ispeed, ospeed             uint32
}

const tCBAUD, tCBAUDEX, tCIBAUD = 0010017, 0010000, 002003600000

var baudRates = [...]uint32{0, 50, 75, 110, 134, 150, 200, 300, 600, 1200, 1800, 2400, 4800, 9600, 19200, 38400,
	0, 57600, 115200, 230400, 460800, 500000, 576000, 921600, 1000000, 1152000, 1500000, 2000000, 2500000, 3000000, 3500000, 4000000}

// setSpeeds makes the numbers what the bits of cflag say; BOTHER leaves them
// (tty_termios_baud_rate, tty_termios_input_baud_rate).
func (t *termios) setSpeeds() {
	rate := func(c, as uint32) uint32 {
		if c &= tCBAUD; c == tCBAUDEX {
			return as
		} else if c&tCBAUDEX != 0 {
			return baudRates[c&017+16]
		} else {
			return baudRates[c]
		}
	}
	t.ospeed = rate(t.cflag, t.ospeed)
	if in := t.cflag & tCIBAUD >> 16; in == 0 {
		t.ispeed = t.ospeed
	} else {
		t.ispeed = rate(in, t.ispeed)
	}
}

type tty struct {
	k        *Kernel
	out      io.Writer
	tio      termios
	rows     uint16
	cols     uint16
	edit     []byte   // canonical line being edited
	lines    [][]byte // completed canonical lines (an empty one is EOF)
	raw      []byte   // non-canonical input
	pty      *pty     // the pair this is the slave of (nil: the console)
	pgrp     int      // foreground process group
	sid      int      // session this is the controlling terminal of (0: none)
	inBytes  uint64
	outBytes uint64
}

func newTTY(k *Kernel, out io.Writer) *tty {
	t := &tty{k: k, out: out}
	// tty_std_termios (drivers/tty/tty_io.c) with the serial console cflag.
	t.tio = termios{iflag: tICRNL | tIXON, oflag: tOPOST | tONLCR, cflag: 0x1cb2, /* B115200|CS8|CREAD|HUPCL|CLOCAL */
		lflag: tISIG | tICANON | tECHO | tECHOE | tECHOK | tECHOCTL | tECHOKE | tIEXTEN}
	copy(t.tio.cc[:], "\003\034\177\025\004\000\001\000\021\023\032\000\022\017\027\026\000")
	return t
}

// feed runs the input side of the line discipline (k.mu held).
func (t *tty) feed(in []byte) {
	for _, c := range in {
		t.inBytes++
		if t.tio.iflag&tISTRIP != 0 {
			c &= 0x7f
		}
		switch {
		case c == '\r' && t.tio.iflag&tIGNCR != 0:
			continue
		case c == '\r' && t.tio.iflag&tICRNL != 0:
			c = '\n'
		case c == '\n' && t.tio.iflag&tINLCR != 0:
			c = '\r'
		}
		cc := t.tio.cc
		if t.tio.lflag&tISIG != 0 && c != 0 {
			sig := 0
			switch c {
			case cc[vINTR]:
				sig = sigINT
			case cc[vQUIT]:
				sig = sigQUIT
			case cc[vSUSP]:
				sig = sigTSTP
			}
			if sig != 0 {
				if t.tio.lflag&tNOFLSH == 0 {
					t.edit, t.lines, t.raw = nil, nil, nil
				}
				t.echoCtl(c)
				t.signalPgrp(sig)
				continue
			}
		}
		if t.tio.lflag&tICANON == 0 {
			t.raw = append(t.raw, c)
			t.echo(c)
			continue
		}
		switch {
		case c == cc[vERASE] && c != 0 || c == 0x08 && cc[vERASE] == 0x7f:
			if n := len(t.edit); n > 0 {
				t.edit = t.edit[:n-1]
				if t.tio.lflag&tECHO != 0 && t.tio.lflag&tECHOE != 0 {
					t.emit([]byte("\b \b"))
				}
			}
		case c == cc[vWERASE] && t.tio.lflag&tIEXTEN != 0:
			for len(t.edit) > 0 && t.edit[len(t.edit)-1] == ' ' {
				t.edit = t.edit[:len(t.edit)-1]
				t.emitErase()
			}
			for len(t.edit) > 0 && t.edit[len(t.edit)-1] != ' ' {
				t.edit = t.edit[:len(t.edit)-1]
				t.emitErase()
			}
		case c == cc[vKILL]:
			for len(t.edit) > 0 {
				t.edit = t.edit[:len(t.edit)-1]
				t.emitErase()
			}
		case c == cc[vEOF]:
			t.lines = append(t.lines, t.edit) // empty line = EOF at line start
			t.edit = nil
		case c == '\n' || c == cc[vEOL] && c != 0:
			t.lines = append(t.lines, append(t.edit, c))
			t.edit = nil
			if t.tio.lflag&tECHO != 0 || t.tio.lflag&tECHONL != 0 {
				t.emit([]byte{'\n'})
			}
		default:
			if len(t.edit) < 4095 {
				t.edit = append(t.edit, c)
				t.echo(c)
			}
		}
	}
	t.k.anyChangedLocked()
}

func (t *tty) emitErase() {
	if t.tio.lflag&tECHO != 0 && t.tio.lflag&tECHOE != 0 {
		t.emit([]byte("\b \b"))
	}
}

func (t *tty) echo(c byte) {
	if t.tio.lflag&tECHO == 0 {
		return
	}
	if c < 0x20 && c != '\n' && c != '\t' && t.tio.lflag&tECHOCTL != 0 {
		t.echoCtl(c)
		return
	}
	t.emit([]byte{c})
}

func (t *tty) echoCtl(c byte) {
	if t.tio.lflag&tECHO != 0 && t.tio.lflag&tECHOCTL != 0 {
		t.emit([]byte{'^', c ^ 0x40})
	}
}

// emit writes with output processing (OPOST/ONLCR).
func (t *tty) emit(b []byte) {
	if t.tio.oflag&tOPOST != 0 && t.tio.oflag&tONLCR != 0 {
		var o []byte
		for _, c := range b {
			if c == '\n' {
				o = append(o, '\r')
			}
			o = append(o, c)
		}
		b = o
	}
	t.outBytes += uint64(len(b))
	t.out.Write(b)
}

func (t *tty) signalPgrp(sig int) {
	if t.pgrp == 0 {
		return
	}
	for _, p := range t.k.procs {
		if p.pgid == t.pgrp && !p.zombie {
			t.k.sendProcessSignalLocked(p, sig, sigInfo{code: siKernel})
		}
	}
}

// jobCheck applies the background-process rules for the calling process;
// it returns 0 to proceed or the error after signalling the group.
func (t *tty) jobCheck(th *Thread, sig int) int64 {
	p := th.p
	if p.ctty != t || t.pgrp == 0 || p.pgid == t.pgrp {
		return 0
	}
	a := p.sig.act[sig]
	if th.mask&bit(sig) != 0 || a.handler == sigIGN {
		if sig == sigTTIN {
			return -EIO
		}
		return 0 // SIGTTOU blocked/ignored: the write proceeds
	}
	for _, o := range t.k.procs {
		if o.pgid == p.pgid && !o.zombie {
			t.k.sendProcessSignalLocked(o, sig, sigInfo{code: siKernel})
		}
	}
	return -ERESTARTSYS
}

func (t *tty) read(k *Kernel, th *Thread, f *openFile, buf, n uint64) int64 {
	if e := t.jobCheck(th, sigTTIN); e != 0 {
		if e == -ERESTARTSYS {
			return k.restartOrEINTR(th, true)
		}
		return e
	}
	if n == 0 {
		return 0
	}
	var deadline time.Time
	for {
		if t.tio.lflag&tICANON != 0 {
			if len(t.lines) > 0 {
				l := t.lines[0]
				m := min(int(n), len(l))
				if k.copyOutLocked(th.p, buf, l[:m]) != nil {
					return -EFAULT
				}
				if m == len(l) {
					t.lines = t.lines[1:]
				} else {
					t.lines[0] = l[m:]
				}
				return int64(m)
			}
		} else {
			vmin, vtime := int(t.tio.cc[vMIN]), int(t.tio.cc[vTIME])
			want := min(max(vmin, 1), int(n))
			if len(t.raw) >= want || len(t.raw) > 0 && vtime > 0 || vmin == 0 && vtime == 0 ||
				vmin == 0 && !deadline.IsZero() && time.Now().After(deadline) {
				m := min(int(n), len(t.raw))
				if m > 0 && k.copyOutLocked(th.p, buf, t.raw[:m]) != nil {
					return -EFAULT
				}
				t.raw = t.raw[m:]
				return int64(m)
			}
			if vmin == 0 && vtime > 0 && deadline.IsZero() {
				deadline = time.Now().Add(time.Duration(vtime) * 100 * time.Millisecond)
			}
		}
		if t.pty != nil && t.pty.masters == 0 {
			return 0 // hung up: end of file
		}
		if f.flags&oNonblock != 0 {
			return -EAGAIN
		}
		d := time.Duration(-1)
		if !deadline.IsZero() {
			if d = time.Until(deadline); d < 0 {
				d = 0
			}
		}
		woken, timedOut := k.blockLocked(th, k.fdChange, d)
		if !woken && !timedOut {
			return k.restartOrEINTR(th, true)
		}
	}
}

func (t *tty) write(k *Kernel, th *Thread, f *openFile, buf, n uint64) int64 {
	if t.tio.lflag&tTOSTOP != 0 {
		if e := t.jobCheck(th, sigTTOU); e != 0 {
			return k.restartOrEINTR(th, true)
		}
	}
	if n > 1<<20 {
		n = 1 << 20
	}
	if p := t.pty; p != nil {
		if p.masters == 0 {
			return -EIO // hung up
		}
		ok, e := k.waitDev(th, f, func() bool { return p.masters == 0 || len(p.out) < ptyBufMax })
		if !ok {
			return e
		}
		if p.masters == 0 {
			return -EIO
		}
		n = min(n, uint64(ptyBufMax-len(p.out)))
	}
	b := make([]byte, n)
	if k.copyInLocked(th.p, buf, b) != nil {
		return -EFAULT
	}
	t.emit(b)
	return int64(n)
}

func (t *tty) ready() uint32 {
	if t.pty != nil && t.pty.masters == 0 {
		return epollIn | epollOut | epollHup | epollErr
	}
	r := uint32(epollOut)
	if t.pty != nil && len(t.pty.out) >= ptyBufMax {
		r = 0
	}
	if len(t.lines) > 0 || t.tio.lflag&tICANON == 0 && len(t.raw) > 0 {
		r |= epollIn
	}
	return r
}

func (t *tty) seekable() bool { return false }

func (t *tty) ioctl(k *Kernel, th *Thread, f *openFile, cmd uint32, arg uint64) int64 {
	p := th.p
	switch cmd {
	case tcgets, tcgets2:
		var b [44]byte
		put32(b[0:], t.tio.iflag)
		put32(b[4:], t.tio.oflag)
		put32(b[8:], t.tio.cflag)
		put32(b[12:], t.tio.lflag)
		b[16] = t.tio.line
		copy(b[17:], t.tio.cc[:])
		n := 36
		if cmd == tcgets2 {
			sp := t.tio
			sp.setSpeeds()
			put32(b[36:], sp.ispeed)
			put32(b[40:], sp.ospeed)
			n = 44
		}
		if k.copyOutLocked(p, arg, b[:n]) != nil {
			return -EFAULT
		}
		return 0
	case tcsets, tcsetsw, tcsetsf, tcsets2, tcsetsw2, tcsetsf2:
		if e := t.jobCheck(th, sigTTOU); e != 0 {
			return k.restartOrEINTR(th, true)
		}
		var b [44]byte
		n := 36
		if cmd >= tcsets2 {
			n = 44
		}
		if k.copyInLocked(p, arg, b[:n]) != nil {
			return -EFAULT
		}
		wasCanon := t.tio.lflag&tICANON != 0
		is, os := t.tio.ispeed, t.tio.ospeed
		if n == 44 {
			is, os = le32(b[36:]), le32(b[40:])
		}
		t.tio = termios{ispeed: is, ospeed: os, iflag: le32(b[0:]), oflag: le32(b[4:]), cflag: le32(b[8:]), lflag: le32(b[12:]), line: b[16]}
		copy(t.tio.cc[:], b[17:17+nccs])
		t.tio.setSpeeds()
		if cmd == tcsetsf || cmd == tcsetsf2 {
			t.edit, t.lines, t.raw = nil, nil, nil
		}
		t.modeChanged(wasCanon)
		k.anyChangedLocked()
		return 0
	case kdgetmode:
		if t != k.console || k.consoleScreen == nil {
			return -ENOTTY
		}
		var b [4]byte
		if k.consoleHidden {
			b[0] = kdGraphics
		}
		if k.copyOutLocked(p, arg, b[:]) != nil {
			return -EFAULT
		}
		return 0
	case kdsetmode:
		switch {
		case t != k.console || k.consoleScreen == nil:
			return -ENOTTY
		case p.ctty != t && !p.cred.can(capSysTTYConfig):
			return -EPERM
		case arg != kdText && arg != kdGraphics:
			return -EINVAL
		}
		k.consoleHidden = arg == kdGraphics
		k.consoleScreen(!k.consoleHidden)
		return 0
	case tiocgwinsz:
		var b [8]byte
		b[0], b[1], b[2], b[3] = byte(t.rows), byte(t.rows>>8), byte(t.cols), byte(t.cols>>8)
		if k.copyOutLocked(p, arg, b[:]) != nil {
			return -EFAULT
		}
		return 0
	case tiocswinsz:
		var b [8]byte
		if k.copyInLocked(p, arg, b[:]) != nil {
			return -EFAULT
		}
		r, c := uint16(b[0])|uint16(b[1])<<8, uint16(b[2])|uint16(b[3])<<8
		if r != t.rows || c != t.cols {
			t.rows, t.cols = r, c
			t.signalPgrp(sigWINCH)
		}
		return 0
	case tiocsctty:
		if p.ctty == t {
			return 0
		}
		if p.sid != p.pid || p.ctty != nil {
			return -EPERM
		}
		if t.sid != 0 && !(arg == 1 && p.cred.can(capSysAdmin)) {
			return -EPERM
		}
		k.detachTTYLocked(t)
		t.sid, t.pgrp, p.ctty = p.sid, p.pgid, t
		return 0
	case tiocnotty:
		if p.ctty != t {
			return -ENOTTY
		}
		if p.sid == p.pid { // the session leader gives up the terminal
			t.signalPgrp(sigHUP)
			t.signalPgrp(sigCONT)
			k.detachTTYLocked(t)
		} else {
			p.ctty = nil
		}
		return 0
	case tiocgpgrp:
		if p.ctty != t {
			return -ENOTTY
		}
		var b [4]byte
		put32(b[:], uint32(th.showPid(t.pgrp)))
		if k.copyOutLocked(p, arg, b[:]) != nil {
			return -EFAULT
		}
		return 0
	case tiocspgrp:
		if p.ctty != t || t.sid != p.sid {
			return -ENOTTY
		}
		if e := t.jobCheck(th, sigTTOU); e != 0 {
			return k.restartOrEINTR(th, true)
		}
		var b [4]byte
		if k.copyInLocked(p, arg, b[:]) != nil {
			return -EFAULT
		}
		g := int(int32(le32(b[:])))
		if g < 0 {
			return -EINVAL
		}
		g = th.pidArg(g)
		found := false
		for _, o := range k.procs {
			if o.pgid == g && o.sid == p.sid && !o.zombie {
				found = true
			}
		}
		if !found {
			return -EPERM
		}
		t.pgrp = g
		return 0
	case tiocgsid:
		if p.ctty != t {
			return -ENOTTY
		}
		var b [4]byte
		put32(b[:], uint32(th.showPid(t.sid)))
		if k.copyOutLocked(p, arg, b[:]) != nil {
			return -EFAULT
		}
		return 0
	case fionread:
		n := len(t.raw)
		if t.tio.lflag&tICANON != 0 {
			n = 0
			for _, l := range t.lines {
				n += len(l)
			}
		}
		var b [4]byte
		put32(b[:], uint32(n))
		if k.copyOutLocked(p, arg, b[:]) != nil {
			return -EFAULT
		}
		return 0
	case tcflsh:
		switch arg {
		case 0, 2:
			t.edit, t.lines, t.raw = nil, nil, nil
		case 1:
		default:
			return -EINVAL
		}
		if t.pty != nil && arg != 0 {
			t.pty.out = nil // TCOFLUSH: output the master has not read yet
		}
		return 0
	case tcsbrk, tcxonc:
		return 0 // output is written synchronously: nothing to drain
	}
	return -ENOTTY
}

func (k *Kernel) detachTTYLocked(t *tty) {
	for _, p := range k.procs {
		if p.ctty == t {
			p.ctty = nil
		}
	}
	t.sid, t.pgrp = 0, 0
}

// readInput moves console input into the line discipline (one goroutine).
func (k *Kernel) readInput(r io.Reader) {
	buf := make([]byte, 256)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			k.mu.Lock()
			k.console.feed(buf[:n])
			k.mu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

// modeChanged moves pending input across an ICANON change (n_tty_set_termios):
// to raw, queued lines and the line being edited become raw input; to
// canonical, unread raw input is readable at once (pushed, as Linux sets
// canon_head to read_tail), not only after the next newline.
func (t *tty) modeChanged(wasCanon bool) {
	canon := t.tio.lflag&tICANON != 0
	switch {
	case wasCanon && !canon:
		for _, l := range t.lines {
			t.raw = append(t.raw, l...)
		}
		t.raw = append(t.raw, t.edit...)
		t.lines, t.edit = nil, nil
	case !wasCanon && canon && len(t.raw) > 0:
		t.lines = append(t.lines, t.raw)
		t.raw = nil
	}
}
