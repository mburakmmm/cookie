package linux

import (
	"cmp"
	"fmt"
	"strings"
	"time"

	"cookie/shim"
)

// execve (fs/exec.c semantics): the image comes from the VFS; "#!" scripts
// get one interpreter level (with an optional argument); then the point of
// no return: other threads end, a new address space replaces the old one,
// O_CLOEXEC descriptors close, caught signals return to SIG_DFL (ignored
// ones stay ignored), the alternate stack is cleared, set-user/group-ID bits
// apply.

const (
	argMax      = 128 << 10 // bytes of argv+envp strings (E2BIG beyond)
	argCountMax = 4096
	interpDepth = 4
)

func (k *Kernel) readStrings(t *Thread, va uint64) ([]string, int64) {
	var out []string
	total := 0
	for i := 0; va != 0; i++ {
		if i >= argCountMax {
			return nil, -E2BIG
		}
		p, err := k.readU64(t.p, va+uint64(i)*8)
		if err != nil {
			return nil, -EFAULT
		}
		if p == 0 {
			break
		}
		s, err := k.readString(t.p, p, argMax)
		if err != nil {
			if err == errNameTooLong {
				return nil, -E2BIG
			}
			return nil, -EFAULT
		}
		total += len(s) + 1
		if total > argMax {
			return nil, -E2BIG
		}
		out = append(out, s)
	}
	return out, 0
}

func (k *Kernel) sysExecve(t *Thread, pathVA, argvVA, envpVA uint64) (int64, bool) {
	path, e := k.pathArg(t, pathVA)
	if e != 0 {
		return e, false
	}
	argv, e := k.readStrings(t, argvVA)
	if e != 0 {
		return e, false
	}
	envp, e := k.readStrings(t, envpVA)
	if e != 0 {
		return e, false
	}
	return k.execAt(t, lookupReq{dirfd: atFDCWD, path: path, follow: true}, argv, envp, 0)
}

func (k *Kernel) execLocked(t *Thread, path string, argv, envp []string, depth int) (int64, bool) {
	return k.execAt(t, lookupReq{dirfd: atFDCWD, path: path, follow: true}, argv, envp, depth)
}

func (k *Kernel) execAt(t *Thread, rq lookupReq, argv, envp []string, depth int) (int64, bool) {
	path := rq.path
	byFD := rq.dirfd != atFDCWD && !strings.HasPrefix(path, "/")
	if byFD { // the name it has for itself and for a script's interpreter
		path = strings.TrimSuffix(fmt.Sprintf("/dev/fd/%d/%s", rq.dirfd, path), "/")
	}
	if depth == 0 {
		t.execName = baseName(path)
	}
	p := t.p
	res, e := k.lookupLocked(t, rq)
	if e != 0 {
		return e, false
	}
	ino := res.ino
	if depth == 0 {
		t.execFD = byFD && rq.path == ""
	}
	if t.execFD {
		if res.name == "" && ino.parent != nil { // (mounted by itself)
			for n, x := range ino.parent.ents {
				if x == ino {
					res.name = n
				}
			}
		}
		t.execName = cmp.Or(res.name, t.execName) // not a number; of a script, its interpreter's (Linux: comm_from_dentry)
	}
	if ino.isLink() {
		return -ELOOP, false
	}
	if ino.isDir() || !ino.isReg() || res.mnt != nil && res.mnt.flags&msNoexec != 0 {
		return -EACCES, false // also on a noexec mount (path_noexec)
	}
	setid := ino.mode & (sISUID | sISGID)
	if t.noNewPrivs || !t.cred.ns.knows(ino.uid, false) || !t.cred.ns.knows(ino.gid, true) {
		setid = 0
	}
	if res.mnt != nil && (res.mnt.flags&msNosuid != 0 || !res.mnt.in(t.nss().mnt)) {
		setid = 0 // nosuid: the set-id bits are ignored (and so is AT_SECURE)
	}
	if tr := t.pt.tr; tr != nil && !tr.cred.capIn(t.cred.ns, capSysPtrace) {
		setid = 0 // nobody gets more rights while one who lacks them pulls the strings
	}
	if !permitted(t.cred, ino, mayExec, false) || t.llOpen(nil, res.mnt, ino, res.at, oRDONLY, true) != 0 {
		return -EACCES, false
	}
	if k.openForWrite(ino) {
		return -ETXTBSY, false
	}
	k.prefetchPinnedLocked(ino, 1<<20) // read from the disk without k.mu (pageio.go)
	if ino.fz != nil {
		if e := k.fuseFill(t, ino, nil); e != 0 {
			return e, false
		}
	}
	image := elfSrc{k: k, ino: ino}
	data, de := image.head(256)
	if de != 0 {
		return de, false
	}
	if len(data) >= 2 && data[0] == '#' && data[1] == '!' {
		if depth >= interpDepth {
			return -ELOOP, false
		}
		line := string(data[2:min(len(data), 256)])
		if i := strings.IndexByte(line, '\n'); i >= 0 {
			line = line[:i]
		} else if len(data) >= 256 {
			return -ENOEXEC, false
		}
		line = strings.Trim(line, " \t")
		interp, arg, _ := strings.Cut(line, " ")
		interp, arg = strings.TrimSpace(interp), strings.Trim(arg, " \t")
		if interp == "" {
			return -ENOEXEC, false
		}
		nargv := []string{interp}
		if arg != "" {
			nargv = append(nargv, arg)
		}
		if e := t.p.fds.fd[rq.dirfd]; byFD && e != nil && e.cloexec {
			return -ENOENT, false // it would be closed when the interpreter looks
		}
		nargv = append(nargv, path)
		if len(argv) > 1 {
			nargv = append(nargv, argv[1:]...)
		}
		return k.execLocked(t, interp, nargv, envp, depth+1)
	}
	im, err := image.parse()
	if err != nil {
		return -ENOEXEC, false
	}
	if im.interp != "" { // checked before the point of no return, as Linux
		ir, e := k.lookupLocked(t, lookupReq{dirfd: atFDCWD, path: im.interp, follow: true})
		if e != 0 {
			return e, false
		}
		if !ir.ino.isReg() || !permitted(t.cred, ir.ino, mayExec, false) || ir.mnt != nil && ir.mnt.flags&msNoexec != 0 || t.llOpen(nil, ir.mnt, ir.ino, ir.at, oRDONLY, true) != 0 {
			return -EACCES, false
		}
		k.prefetchPinnedLocked(ir.ino, 1<<20)
		if ir.ino.fz != nil {
			if e := k.fuseFill(t, ir.ino, nil); e != 0 {
				return e, false
			}
		}
		if ii, err := (elfSrc{k: k, ino: ir.ino}).parse(); err != nil || !ii.dyn || ii.interp != "" {
			return -ELIBBAD, false
		}
	}
	name := t.execName        // comm: the file named to execve, even for a #! script (Linux: bprm->filename)
	mm, err := newAddrSpace() // before the point of no return: a failure leaves the caller intact
	if err != nil {
		return -ENOMEM, false
	}

	// Point of no return.
	t.fz.sent = true     // (nor is the call begun anew for a program's file system, fuse.go)
	k.futexExitLocked(t) // before its TID may change
	was := t.tid
	k.deThreadLocked(t)
	if t.clearTID != 0 {
		var z [4]byte
		if k.copyOutLocked(p, t.clearTID, z[:]) == nil {
			k.futexWakeLocked(p, t.clearTID, 1)
		}
		t.clearTID = 0
	}
	if p.fsState = t.fsys(); t.ns != nil {
		p.ns = t.ns
	}
	t.fs, t.ns = nil, nil
	old := p.mm
	mm.maxPages = old.maxPages
	p.setMM(mm)
	prev := t.cred
	cred := prev
	if setid&sISUID != 0 {
		cred.EUID = ino.uid
	}
	if setid&sISGID != 0 && ino.mode&0010 != 0 {
		cred.EGID = ino.gid
	}
	p.secure = cred.exec(prev, t.noNewPrivs)
	if cred.EUID != prev.EUID || cred.EGID != prev.EGID {
		p.persona &^= addrNoRandomize // PER_CLEAR_ON_SETID: a set-id image is always randomized
	}
	p.undumpable = prev.UID != prev.EUID || prev.GID != prev.EGID || !permitted(prev, ino, mayRead, false)
	t.setCred(cred)
	if byFD && res.at != nil {
		if dir, ok := k.pathOf(t.fsys(), res.mnt, res.at); ok {
			p.exePath = strings.TrimSuffix(dir, "/") + "/" + res.name
		} else {
			p.exePath = path
		}
	} else if l, e := k.lookupLocked(t, lookupReq{dirfd: atFDCWD, path: path}); e == 0 && l.ino != nil && l.ino.guard != nil {
		p.exePath = l.ino.guard.exePath // through /proc/<pid>/exe: the same file, which may have no name now
	} else if abs, ok := k.realpathLocked(t, path); ok {
		p.exePath = abs
	}
	entry, sp, err := k.loadELF(p, image, argv, envp)
	// The task still runs in the old mm until SetRegs+Resume: switch it.
	if err != nil {
		mm.free()
		p.setMM(old)
		k.terminateLocked(p, sigSEGV, fmt.Sprintf("execve: %v", err))
		return 0, true
	}
	if !shim.SetTaskMM(t.task, mm.id) {
		k.terminateLocked(p, sigKILL, "execve: task address space switch failed")
		return 0, true
	}
	old.free() // a vfork parent keeps the old space alive
	k.reapMapOrphansLocked()
	for _, v := range p.vforkers { // exec releases the vfork parent
		close(v)
	}
	p.vforkers = nil
	if old.freed { // a vfork parent still uses it: its waiters stay
		k.futexDropMMLocked(old.id)
	}
	p.fds = p.fds.unshare()
	p.fds.closeOnExec()
	for s := 1; s <= nsig; s++ {
		a := &p.sig.act[s]
		if a.handler != sigIGN {
			*a = sigaction{}
		} else {
			a.flags, a.mask = 0, 0
		}
	}
	t.alt = altStack{flags: ssDisable}
	t.savedMask = nil
	p.name, p.execed, p.exe, p.exeMnt, p.exeDent = name, true, ino, res.mnt, dentOf(ino, res.at, res.name)
	t.name = [16]byte{} // comm is the new program's
	p.exitSig = sigCHLD
	k.stopPtimersLocked(p)
	if abs, ok := k.realpathLocked(t, path); ok {
		p.exePath = abs
	}
	t.regs = shim.NewUserRegs(entry, sp)
	p.execTime = time.Now()
	k.traceExec(t, was)
	return 0, true
}

// deThreadLocked ends every other thread of t's process and waits for them
// (fs/exec.c de_thread); t takes over the thread-group leader's TID.
func (k *Kernel) deThreadLocked(t *Thread) {
	p := t.p
	for _, o := range p.threads {
		if o != t {
			o.exit, o.endWS = true, sigKILL
			k.notifyLocked(o)
		}
	}
	for len(p.threads) > 1 {
		k.waitq.Wait()
	}
	if t.tid != p.pid {
		delete(p.threads, t.tid)
		k.forgetPid(p.pidNS, t.tid)
		t.tid = p.pid
		p.threads[t.tid] = t
		p.tracer = nil // (the first thread's end is not told)
	}
}

// ETXTBSY: a program file is not written while it runs, nor run while it
// is open for writing.
const ETXTBSY = 26

func (k *Kernel) openForWrite(i *inode) bool {
	if i.openCount == 0 {
		return false
	}
	for _, p := range k.procs {
		if p.zombie || p.fds == nil {
			continue
		}
		for _, e := range p.fds.fd {
			if e.f.kind == fileInode && e.f.ino == i && e.f.writable() {
				return true
			}
		}
	}
	return false
}

func (k *Kernel) running(i *inode) bool {
	for _, p := range k.procs {
		if p.exe == i && !p.zombie {
			return true
		}
	}
	return false
}
