package linux

// Signal-driven I/O (O_ASYNC, fs/fcntl.c): a file with O_ASYNC (F_SETFL or
// FIOASYNC) and an owner (F_SETOWN, FIOSETOWN/SIOCSPGRP: a pid, or a
// process group as a negative number) sends SIGIO to the owner when it
// becomes readable, writable or hung up. The kernel re-checks async files
// whenever any descriptor's state changes (anyChangedLocked), so SIGIO
// follows readiness transitions; it is not repeated for more data on a
// file that was already readable (Linux signals every arrival). F_SETSIG
// (another signal, with siginfo) is not provided. The SIGIO is sent with
// the credentials of whoever set the owner, as sigio_perm.

const (
	oAsync = 020000

	fSetown, fGetown = 8, 9

	fioasync             = 0x5452
	fiosetown, siocspgrp = 0x8901, 0x8902
	fiogetown, siocgpgrp = 0x8903, 0x8904
	sigIO                = 29
	asyncEvents          = epollIn | epollOut | epollHup | epollErr
)

type asyncState struct {
	ll    *llDomain // of who set the owner
	owner int       // > 0 pid, < 0 process group, 0 none
	cred  Cred      // of the F_SETOWN caller
	last  uint32
}

func (k *Kernel) setAsyncLocked(f *openFile, on bool) {
	if !on {
		f.flags &^= oAsync
		delete(k.async, f)
		return
	}
	f.flags |= oAsync
	if k.async == nil {
		k.async = map[*openFile]*asyncState{}
	}
	if k.async[f] == nil {
		st := f.asyncOwner
		if st == nil {
			st = &asyncState{}
			f.asyncOwner = st
		}
		st.last = f.readyLocked()
		k.async[f] = st
	}
}

func (k *Kernel) setOwnerLocked(t *Thread, f *openFile, owner int) int64 {
	owner = t.pidArg(owner)
	if owner > 0 && k.procs[owner] == nil || owner < 0 && !k.pgrpExists(-owner) {
		return -ESRCH
	}
	if f.asyncOwner == nil {
		f.asyncOwner = &asyncState{}
	}
	f.asyncOwner.owner, f.asyncOwner.cred, f.asyncOwner.ll = owner, t.cred, t.ll
	return 0
}

func (k *Kernel) pgrpExists(g int) bool {
	for _, p := range k.procs {
		if p.pgid == g && !p.zombie {
			return true
		}
	}
	return false
}

func ownerOf(t *Thread, f *openFile) int {
	if f.asyncOwner == nil {
		return 0
	}
	if o := f.asyncOwner.owner; o < 0 {
		return -t.showPid(-o)
	}
	return t.showPid(f.asyncOwner.owner)
}

// asyncNotifyLocked sends SIGIO for async files whose readiness grew.
func (k *Kernel) asyncNotifyLocked() {
	if len(k.async) == 0 || k.inAsync {
		return
	}
	k.inAsync = true
	defer func() { k.inAsync = false }()
	for f, st := range k.async {
		if f.refs == 0 {
			delete(k.async, f)
			continue
		}
		r := f.readyLocked()
		if r&^st.last&asyncEvents != 0 && st.owner != 0 {
			for _, p := range k.procs {
				if (st.owner > 0 && p.pid == st.owner || st.owner < 0 && p.pgid == -st.owner) && sigioPerm(st.cred, p.cred) && !st.ll.scopedFrom(p.domain(), llSignal) {
					k.sendProcessSignalLocked(p, sigIO, sigInfo{code: siKernel})
				}
			}
		}
		st.last = r
	}
}

func sigioPerm(c, tc Cred) bool {
	return c.EUID == 0 || c.EUID == tc.SUID || c.EUID == tc.UID || c.UID == tc.SUID || c.UID == tc.UID
}
