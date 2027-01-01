package linux

import (
	"crypto/rand"
	"fmt"
	"strings"
	"time"

	"cookie/shim"
)

// Linux errno values.
const (
	EPERM, ENOENT, ESRCH, EINTR, EIO, E2BIG, ENOEXEC, EBADF, ECHILD, EAGAIN   = 1, 2, 3, 4, 5, 7, 8, 9, 10, 11
	ENOMEM, EACCES, EFAULT, EEXIST, ENOTDIR, EINVAL, EMFILE, ENOTTY           = 12, 13, 14, 17, 20, 22, 24, 25
	ERANGE, ENOSYS, ENAMETOOLONG, EOPNOTSUPP, ENODEV, ETIMEDOUT               = 34, 38, 36, 95, 19, 110
	ESTALE                                                                    = 116
	EBADFD, ENODATA, ENOMSG                                                   = 77, 61, 42
	ENXIO, EBUSY, EXDEV, EISDIR, EFBIG, ENOSPC, ESPIPE, EPIPE, ENOTEMPTY      = 6, 16, 18, 21, 27, 28, 29, 32, 39
	ELOOP                                                                     = 40
	ELIBBAD                                                                   = 80
	EROFS, EUCLEAN, EBADMSG                                                   = 30, 117, 74
	ENOTBLK                                                                   = 15
	ENOTSOCK, EDESTADDRREQ, EMSGSIZE, EPROTOTYPE, ENOPROTOOPT                 = 88, 89, 90, 91, 92
	EPROTONOSUPPORT, ESOCKTNOSUPPORT, EAFNOSUPPORT, EADDRINUSE, EADDRNOTAVAIL = 93, 94, 97, 98, 99
	ENETUNREACH, ECONNRESET, EISCONN, ENOTCONN, ECONNREFUSED                  = 101, 104, 106, 107, 111
	ENETDOWN, ENOBUFS                                                         = 100, 105
	EHOSTUNREACH, EALREADY, EINPROGRESS, EDOM                                 = 113, 114, 115, 33
	ERESTARTSYS                                                               = 512 // internal: restart or EINTR
)

// syscall services one system call. k.mu is held; blocking handlers
// release it while they wait.
func (k *Kernel) syscall(t *Thread) {
	nr, a := t.regs.Syscall()
	t.redo = redo{again: t.redo.again, until: t.redo.until}
	if t.pt.tr != nil && !k.callEnter(t, &nr, &a) {
		return
	}
	t.redo.arg = a[0]
	if (t.sc != nil || t.scStrict) && !k.seccompLocked(t, &nr, &a) {
		return
	}
	if v, done := k.replayed(t, func() { k.syscallNr(t, nr, a) }); !done {
		if (v == -ERESTARTSYS || v == -EINTR) && t.pt.tr != nil {
			k.interrupted(t, v)
		} else if v == -ERESTARTSYS {
			t.regs.Restart()
		} else {
			t.regs.SetResult(uint64(v))
		}
	}
}

func (k *Kernel) syscallNr(t *Thread, nr uint64, a [6]uint64) {
	v, done := k.syscallArch(t, &nr, &a)
	if k.nrCount != nil {
		k.nrCount[nr]++
	}
	set := func(v int64) {
		if (v == -ERESTARTSYS || v == -EINTR) && t.pt.tr != nil {
			k.interrupted(t, v)
			return
		}
		if v == -ERESTARTSYS {
			t.regs.Restart()
			return
		}
		t.regs.SetResult(uint64(v))
		if k.Trace != "" && (k.Trace == "*" || strings.Contains(t.p.name, k.Trace)) {
			k.traceCall(t, nr, a, v)
		}
		if v < 0 && v >= -4095 {
			k.abiGap(t, nr, int(-v), a)
		}
		switch nr {
		case nrRead, nrWrite, nrReadv, nrWritev, nrPread64, nrPwrite64, nrSendfile,
			nrSendto, nrRecvfrom, nrSendmsg, nrRecvmsg, nrSendmmsg, nrRecvmmsg, nrAccept, nrAccept4, nrConnect, nrSplice, nrTee:
			// Edge-triggered epoll: I/O on the file re-arms its edge, so
			// readiness that returns after a drain or a short write (EAGAIN,
			// a full socket buffer) is reported again, as Linux's wakeup
			// callbacks do (epoll.go).
			if e := t.p.fds.fd[int(int32(a[0]))]; e != nil {
				e.f.gen++
			}
			if nr != nrSplice && nr != nrTee {
				break
			}
			if e := t.p.fds.fd[int(int32(a[map[uint64]int{nrSplice: 2, nrTee: 1}[nr]]))]; e != nil {
				e.f.gen++
			}
		}
	}
	t.inSys = int64(nr)
	defer func() { t.inSys = -1 }()
	if done { // served there (sysno_<arch>.go)
		set(v)
		return
	}
	switch nr {
	case nrWrite:
		set(k.sysWrite(t, int(int32(a[0])), a[1], a[2]))
	case nrWritev:
		set(k.sysReadv(t, int(int32(a[0])), a[1], int(int32(a[2])), true))
	case nrReadv:
		set(k.sysReadv(t, int(int32(a[0])), a[1], int(int32(a[2])), false))
	case nrPread64:
		set(k.sysPrw(t, int(int32(a[0])), a[1], a[2], int64(a[3]), false))
	case nrPwrite64:
		set(k.sysPrw(t, int(int32(a[0])), a[1], a[2], int64(a[3]), true))
	case nrLseek:
		set(k.sysLseek(t, int(int32(a[0])), int64(a[1]), int(int32(a[2]))))
	case nrGetdents64:
		set(k.sysGetdents64(t, int(int32(a[0])), a[1], a[2]))
	case nrNewfstatat:
		set(k.sysNewfstatat(t, int(int32(a[0])), a[1], a[2], int(int32(a[3]))))
	case nrFstat:
		set(k.sysFstat(t, int(int32(a[0])), a[1]))
	case nrStatx:
		set(k.sysStatx(t, int(int32(a[0])), a[1], int(int32(a[2])), uint32(a[3]), a[4]))
	case nrFaccessat:
		set(k.sysFaccessat(t, int(int32(a[0])), a[1], int(int32(a[2])), 0))
	case nrFaccessat2:
		set(k.sysFaccessat(t, int(int32(a[0])), a[1], int(int32(a[2])), int(int32(a[3]))))
	case nrMkdirat:
		set(k.sysMknodat(t, int(int32(a[0])), a[1], uint32(a[2]), 0, true))
	case nrMknodat:
		set(k.sysMknodat(t, int(int32(a[0])), a[1], uint32(a[2]), a[3], false))
	case nrUnlinkat:
		set(k.sysUnlinkat(t, int(int32(a[0])), a[1], int(int32(a[2]))))
	case nrSymlinkat:
		set(k.sysSymlinkat(t, a[0], int(int32(a[1])), a[2]))
	case nrLinkat:
		set(k.sysLinkat(t, int(int32(a[0])), a[1], int(int32(a[2])), a[3], int(int32(a[4]))))
	case nrRenameat:
		set(k.sysRenameat2(t, int(int32(a[0])), a[1], int(int32(a[2])), a[3], 0))
	case nrRenameat2:
		set(k.sysRenameat2(t, int(int32(a[0])), a[1], int(int32(a[2])), a[3], int(int32(a[4]))))
	case nrReadlinkat:
		set(k.sysReadlinkat(t, int(int32(a[0])), a[1], a[2], a[3]))
	case nrFchmod:
		if m, i, e := k.fdLoc(t, int(int32(a[0]))); e != 0 {
			set(e)
		} else {
			set(k.attrib(k.fdRes(t, int(int32(a[0]))), k.chmodLocked(t, m, i, uint32(a[1]))))
		}
	case nrFchmodat:
		set(k.sysFchmodat(t, int(int32(a[0])), a[1], uint32(a[2]), 0))
	case nrFchmodat2:
		set(k.sysFchmodat(t, int(int32(a[0])), a[1], uint32(a[2]), int(int32(a[3]))))
	case nrFchownat:
		set(k.sysFchownat(t, int(int32(a[0])), a[1], uint32(a[2]), uint32(a[3]), int(int32(a[4]))))
	case nrFchown:
		if m, i, e := k.fdLoc(t, int(int32(a[0]))); e != 0 {
			set(e)
		} else {
			set(k.attrib(k.fdRes(t, int(int32(a[0]))), k.chownLocked(t, m, i, uint32(a[1]), uint32(a[2]))))
		}
	case nrUtimensat:
		set(k.sysUtimensat(t, int(int32(a[0])), a[1], a[2], int(int32(a[3]))))
	case nrTruncate:
		set(k.sysTruncate(t, a[0], int64(a[1])))
	case nrFtruncate:
		set(k.sysFtruncate(t, int(int32(a[0])), int64(a[1])))
	case nrFsync, nrFdatasync:
		set(k.sysFsync(t, int(int32(a[0]))))
	case nrSync:
		k.syncAll()
		set(0)
	case nrSyncfs:
		if e := t.p.fds.fd[int(int32(a[0]))]; e == nil {
			set(-EBADF)
		} else if i := k.fileInode(e.f); i.x != nil {
			set(ext2Errno(i.x.fs.sync()))
		} else {
			set(0)
		}
	case nrMsync:
		set(k.sysMsync(t, a[0], a[1], int(int32(a[2]))))
	case nrChdir:
		set(k.sysChdir(t, a[0]))
	case nrFchdir:
		set(k.sysFchdir(t, int(int32(a[0]))))
	case nrChroot:
		set(k.sysChroot(t, a[0]))
	case nrUmask:
		old := t.fsys().umask
		t.fsys().umask = int(a[0] & 0777)
		set(int64(old))
	case nrStatfs:
		set(k.sysStatfs(t, a[0], a[1]))
	case nrFstatfs:
		set(k.sysFstatfs(t, int(int32(a[0])), a[1]))
	case nrSendfile:
		set(k.sysSendfile(t, int(int32(a[0])), int(int32(a[1])), a[2], a[3]))
	case nrSplice:
		set(k.sysSplice(t, int(int32(a[0])), a[1], int(int32(a[2])), a[3], a[4], uint32(a[5])))
	case nrTee:
		set(k.sysTee(t, int(int32(a[0])), int(int32(a[1])), a[2], uint32(a[3])))
	case nrPipe2:
		set(k.sysPipe2(t, a[0], int(int32(a[1]))))
	case nrPpoll:
		set(k.sysPpoll(t, a[0], a[1], a[2], a[3], a[4]))
	case nrPselect6:
		set(k.sysPselect6(t, int(int32(a[0])), a[1], a[2], a[3], a[4], a[5]))
	case nrSetsid:
		set(t.pidResult(k.sysSetsid(t)))
	case nrGetsid:
		set(t.pidResult(k.sysGetsid(t, t.pidArg(int(int32(a[0]))))))
	case nrSetpgid:
		set(k.sysSetpgid(t, t.pidArg(int(int32(a[0]))), t.pidArg(int(int32(a[1])))))
	case nrSetresuid:
		set(k.setres(t, uint32(a[0]), uint32(a[1]), uint32(a[2]), false))
	case nrSetresgid:
		set(k.setres(t, uint32(a[0]), uint32(a[1]), uint32(a[2]), true))
	case nrGetresuid:
		set(k.sysGetres(t, a[0], a[1], a[2], false))
	case nrGetresgid:
		set(k.sysGetres(t, a[0], a[1], a[2], true))
	case nrSetreuid:
		set(k.setre(t, uint32(a[0]), uint32(a[1]), false))
	case nrSetregid:
		set(k.setre(t, uint32(a[0]), uint32(a[1]), true))
	case nrGetgroups:
		set(k.sysGetgroups(t, int(int32(a[0])), a[1]))
	case nrSetgroups:
		set(k.sysSetgroups(t, int(int32(a[0])), a[1]))
	case nrSysinfo:
		set(k.sysSysinfo(t, a[0]))
	case nrTimes:
		set(k.sysTimes(t, a[0]))
	case nrGetrusage:
		set(k.sysGetrusage(t, int(int32(a[0])), a[1]))
	case nrReboot:
		set(k.sysReboot(t, uint32(a[0]), uint32(a[1]), uint32(a[2])))
	case nrMremap:
		set(mmLocked(t, func() int64 { return k.sysMremap(t, a[0], a[1], a[2], int(int32(a[3])), a[4]) }))
		k.reapMapOrphansLocked()
	case nrClockNanosleep:
		set(k.sysClockNanosleep(t, int(int32(a[0])), int(int32(a[1])), a[2], a[3]))
	case nrRtSigsuspend:
		set(k.sysRtSigsuspend(t, a[0], a[1]))
	case nrRtSigpending:
		set(k.sysRtSigpending(t, a[0], a[1]))
	case nrRead:
		set(k.sysRead(t, int(int32(a[0])), a[1], a[2]))
	case nrOpenat:
		set(k.sysOpenat(t, int(int32(a[0])), a[1], int(int32(a[2])), uint32(a[3])))
	case nrClose:
		if e := t.p.fds.fd[int(int32(a[0]))]; e != nil && e.f.fz != nil {
			set(k.fuseClose(t, int(int32(a[0]))))
			break
		}
		set(t.p.fds.close(int(int32(a[0]))))
	case nrSyslog:
		set(k.sysSyslog(t, int(int32(a[0])), a[1], int(int32(a[2]))))
	case nrCloseRange:
		set(t.p.fds.closeRange(uint32(a[0]), uint32(a[1]), uint32(a[2]), len(t.p.threads)))
	case nrDup:
		set(t.p.fds.dup(int(int32(a[0])), 0, false))
	case nrDup3:
		set(t.p.fds.dup3(int(int32(a[0])), int(int32(a[1])), int(a[2])))
	case nrFcntl:
		if isLockCmd(int(a[1])) {
			set(k.sysFcntlLock(t, int(int32(a[0])), int(a[1]), a[2]))
		} else if e := t.p.fds.fd[int(int32(a[0]))]; int(a[1]) == fSetown && e != nil {
			set(k.setOwnerLocked(t, e.f, int(int32(a[2]))))
		} else if int(a[1]) == fGetown && e != nil {
			set(int64(ownerOf(t, e.f)))
		} else if (int(a[1]) == fAddSeals || int(a[1]) == fGetSeals) && e != nil {
			set(k.sysSeals(t, e.f, int(a[1]), a[2]))
		} else {
			set(t.p.fds.fcntl(int(int32(a[0])), int(a[1]), a[2]))
		}
	case nrSetxattr, nrLsetxattr, nrFsetxattr, nrGetxattr, nrLgetxattr, nrFgetxattr,
		nrListxattr, nrLlistxattr, nrFlistxattr, nrRemovexattr, nrLremovexattr, nrFremovexattr:
		set(k.sysXattr(t, nr, a[0]))
	case nrSetfsuid:
		set(k.setfs(t, uint32(a[0]), false))
	case nrSetfsgid:
		set(k.setfs(t, uint32(a[0]), true))
	case nrGetitimer:
		set(k.sysGetitimer(t, int(int32(a[0])), a[1]))
	case nrSetitimer:
		set(k.sysSetitimer(t, int(int32(a[0])), a[1], a[2]))
	case nrFlock:
		set(k.sysFlock(t, int(int32(a[0])), int(a[1])))
	case nrIoctl:
		set(k.sysIoctl(t, int(int32(a[0])), uint32(a[1]), a[2]))
	case nrGetcwd:
		set(k.sysGetcwd(t, a[0], a[1]))
	case nrPtrace:
		set(k.sysPtrace(t, int64(a[0]), int(int32(a[1])), a[2], a[3]))
	case nrProcessVMReadv, nrProcessVMWritev:
		set(k.sysProcessVM(t, int(int32(a[0])), a[1], a[2], a[3], a[4], a[5], nr == nrProcessVMWritev))
	case nrExit:
		t.exit, t.endWS = true, int32(a[0]&0xff)<<8
		if len(t.p.threads) == 1 {
			t.p.exiting = true
			t.p.status = Status{Exited: true, Code: int(a[0] & 0xff)}
		}
	case nrExitGroup:
		k.exitGroupLocked(t.p, Status{Exited: true, Code: int(a[0] & 0xff)})
	case nrSetTIDAddr:
		t.clearTID = a[0]
		set(int64(t.vtid()))
	case nrFutex:
		set(k.sysFutex(t, a[0], int(a[1]), uint32(a[2]), a[3], a[4], uint32(a[5])))
	case nrNanosleep:
		set(k.sysNanosleep(t, a[0], a[1]))
	case nrClockGettime:
		set(k.sysClockGettime(t, int(int32(a[0])), a[1]))
	case nrClockGetres:
		set(k.sysClockGetres(t, int(int32(a[0])), a[1]))
	case nrSchedYield:
		set(0)
	case nrSchedGetaffinity:
		set(k.sysSchedGetaffinity(t, int(int32(a[0])), a[1], a[2]))
	case nrKill:
		set(k.sysKill(t, killArg(t, int(int32(a[0]))), int(int32(a[1]))))
	case nrTgkill:
		set(k.sysTgkill(t, tgidArg(t, int(int32(a[0]))), t.pidArg(int(int32(a[1]))), int(int32(a[2]))))
	case nrTkill:
		set(k.sysTgkill(t, -1, t.pidArg(int(int32(a[0]))), int(int32(a[1]))))
	case nrSigaltstack:
		set(k.sysSigaltstack(t, a[0], a[1]))
	case nrRtSigaction:
		set(k.sysRtSigaction(t, int(int32(a[0])), a[1], a[2], a[3]))
	case nrRtSigprocmask:
		set(k.sysRtSigprocmask(t, int(int32(a[0])), a[1], a[2], a[3]))
	case nrRtSigreturn:
		k.sysRtSigreturn(t) // restores every register, the result included
	case nrSetuid:
		set(k.setid(t, uint32(a[0]), false))
	case nrSetgid:
		set(k.setid(t, uint32(a[0]), true))
	case nrUname:
		set(k.sysUname(t, a[0]))
	case nrGetpid:
		set(int64(t.showPid(t.p.pid)))
	case nrGetppid:
		set(int64(t.showPid(t.p.ppid)))
	case nrGetpgid:
		set(t.pidResult(k.sysGetpgid(t, t.pidArg(int(int32(a[0]))))))
	case nrGetuid:
		set(int64(t.cred.ns.show(t.cred.UID, false)))
	case nrGeteuid:
		set(int64(t.cred.ns.show(t.cred.EUID, false)))
	case nrGetgid:
		set(int64(t.cred.ns.show(t.cred.GID, true)))
	case nrGetegid:
		set(int64(t.cred.ns.show(t.cred.EGID, true)))
	case nrGettid:
		set(int64(t.vtid()))
	case nrBrk:
		set(mmLocked(t, func() int64 { return k.sysBrk(t, a[0]) }))
	case nrMmap:
		if a[3]&mapAnonymous == 0 && k.fuses > 0 { // the content is there before the lock is taken, which the program may need too
			if e := t.p.fds.fd[int(int32(a[4]))]; e != nil && e.f.fz != nil && e.f.ino.isReg() && e.f.readable() {
				if r := k.fuseFill(t, e.f.ino, e.f); r != 0 {
					set(r)
					break
				}
			}
		}
		set(mmLocked(t, func() int64 {
			return k.sysMmap(t, a[0], a[1], int(int32(a[2])), int(int32(a[3])), int64(int32(a[4])), a[5])
		}))
		k.reapMapOrphansLocked() // MAP_FIXED may replace a mapping
	case nrMunmap:
		set(mmLocked(t, func() int64 { return k.sysMunmap(t, a[0], a[1]) }))
		k.reapMapOrphansLocked()
	case nrMprotect:
		set(mmLocked(t, func() int64 { return k.sysMprotect(t, a[0], a[1], int(int32(a[2]))) }))
	case nrSwapon:
		set(k.sysSwapon(t, a[0], int(int32(a[1]))))
	case nrSwapoff:
		set(k.sysSwapoff(t, a[0]))
	case nrMadvise:
		set(mmLocked(t, func() int64 { return k.sysMadvise(t, a[0], a[1], int(int32(a[2]))) }))
	case nrClone:
		set(k.sysClone(t, a[0], a[1], a[2], a[3], a[4]))
	case nrExecve:
		if v, replaced := k.sysExecve(t, a[0], a[1], a[2]); !replaced {
			set(v)
		}
	case nrExecveat:
		if v, replaced := k.sysExecveat(t, int(int32(a[0])), a[1], a[2], a[3], int(int32(a[4]))); !replaced {
			set(v)
		}
	case nrWait4:
		set(k.sysWait4(t, int(int32(a[0])), a[1], int(int32(a[2])), a[3]))
	case nrEventfd2:
		set(k.sysEventfd2(t, uint32(a[0]), int(int32(a[1]))))
	case nrEpollCreate1:
		set(k.sysEpollCreate1(t, int(int32(a[0]))))
	case nrEpollCtl:
		set(k.sysEpollCtl(t, int(int32(a[0])), int(int32(a[1])), int(int32(a[2])), a[3]))
	case nrEpollPwait2:
		set(k.sysEpollPwait2(t, int(int32(a[0])), a[1], int(int32(a[2])), a[3], a[4], a[5]))
	case nrEpollPwait:
		set(k.sysEpollPwait(t, int(int32(a[0])), a[1], int(int32(a[2])), int(int32(a[3])), a[4], a[5]))
	case nrSocket:
		set(k.sysSocket(t, int(int32(a[0])), int(int32(a[1])), int(int32(a[2]))))
	case nrSocketpair:
		set(k.sysSocketpair(t, int(int32(a[0])), int(int32(a[1])), int(int32(a[2])), a[3]))
	case nrBind:
		set(k.sysBind(t, int(int32(a[0])), a[1], a[2]))
	case nrListen:
		set(k.sysListen(t, int(int32(a[0])), int(int32(a[1]))))
	case nrAccept:
		set(k.sysAccept4(t, int(int32(a[0])), a[1], a[2], 0))
	case nrAccept4:
		set(k.sysAccept4(t, int(int32(a[0])), a[1], a[2], int(int32(a[3]))))
	case nrConnect:
		set(k.sysConnect(t, int(int32(a[0])), a[1], a[2]))
	case nrGetsockname:
		set(k.sysGetsockname(t, int(int32(a[0])), a[1], a[2], false))
	case nrGetpeername:
		set(k.sysGetsockname(t, int(int32(a[0])), a[1], a[2], true))
	case nrSendto:
		set(k.sysSendto(t, int(int32(a[0])), a[1], a[2], int(int32(a[3])), a[4], a[5]))
	case nrRecvfrom:
		set(k.sysRecvfrom(t, int(int32(a[0])), a[1], a[2], int(int32(a[3])), a[4], a[5]))
	case nrSetsockopt:
		set(k.sysSetsockopt(t, int(int32(a[0])), int(int32(a[1])), int(int32(a[2])), a[3], a[4]))
	case nrGetsockopt:
		set(k.sysGetsockopt(t, int(int32(a[0])), int(int32(a[1])), int(int32(a[2])), a[3], a[4]))
	case nrShutdown:
		set(k.sysShutdown(t, int(int32(a[0])), int(int32(a[1]))))
	case nrSendmsg:
		set(k.sysSendmsg(t, int(int32(a[0])), a[1], int(int32(a[2]))))
	case nrRecvmsg:
		set(k.sysRecvmsg(t, int(int32(a[0])), a[1], int(int32(a[2]))))
	case nrRtSigtimedwait:
		set(k.sysRtSigtimedwait(t, a[0], a[1], a[2], a[3]))
	case nrMount:
		set(k.sysMount(t, a[0], a[1], a[2], a[3], a[4]))
	case nrUmount2:
		set(k.sysUmount2(t, a[0], int(int32(a[1]))))
	case nrSethostname:
		set(k.sysSethostname(t, a[0], int64(int32(a[1])), false))
	case nrSetdomainname:
		set(k.sysSethostname(t, a[0], int64(int32(a[1])), true))
	case nrUnshare:
		set(k.sysUnshare(t, a[0]))
	case nrSetns:
		set(k.sysSetns(t, int(int32(a[0])), a[1]))
	case nrPivotRoot:
		set(k.sysPivotRoot(t, a[0], a[1]))
	case nrPrctl:
		set(k.sysPrctl(t, int(int32(a[0])), a[1], a[2], a[3], a[4]))
	case nrGettimeofday:
		set(k.sysGettimeofday(t, a[0], a[1]))
	case nrSettimeofday:
		set(k.sysSettimeofday(t, a[0], a[1]))
	case nrAdjtimex:
		set(k.sysAdjtimex(t, a[0]))
	case nrClockAdjtime:
		set(k.clockAdjtime(t, int(int32(a[0])), a[1]))
	case nrClockSettime:
		set(k.sysClockSettime(t, int(int32(a[0])), a[1]))
	case nrMembarrier:
		set(k.sysMembarrier(t, int(int32(a[0])), uint32(a[1])))
	case nrPersonality:
		set(k.sysPersonality(t, a[0]))
	case nrGetrandom:
		set(k.sysGetrandom(t, a[0], a[1], uint32(a[2])))
	case nrGetrlimit:
		set(k.sysPrlimit(t, 0, int(a[0]), 0, a[1]))
	case nrSetrlimit:
		set(k.sysSetrlimit(t, int(a[0]), a[1]))
	case nrPrlimit64:
		set(k.sysPrlimit(t, int(int32(a[0])), int(a[1]), a[2], a[3]))
	case nrSetRobustList:
		if a[1] != robustHeadSize {
			set(-EINVAL)
		} else {
			t.robust = a[0]
			set(0)
		}
	case nrGetRobustList:
		set(k.sysGetRobustList(t, int(int32(a[0])), a[1], a[2]))
	case nrMqOpen:
		set(k.sysMqOpen(t, a[0], int(int32(a[1])), uint32(a[2]), a[3]))
	case nrMqUnlink:
		set(k.sysMqUnlink(t, a[0]))
	case nrMqSend:
		set(k.sysMqSend(t, int(int32(a[0])), a[1], a[2], uint32(a[3]), a[4]))
	case nrMqReceive:
		set(k.sysMqReceive(t, int(int32(a[0])), a[1], a[2], a[3], a[4]))
	case nrMqNotify:
		set(k.sysMqNotify(t, int(int32(a[0])), a[1]))
	case nrMqGetsetattr:
		set(k.sysMqGetsetattr(t, int(int32(a[0])), a[1], a[2]))
	case nrInotifyInit1:
		set(k.sysInotifyInit(t, int(int32(a[0]))))
	case nrInotifyAddWatch:
		set(k.sysInotifyAddWatch(t, int(int32(a[0])), a[1], uint32(a[2])))
	case nrInotifyRmWatch:
		set(k.sysInotifyRmWatch(t, int(int32(a[0])), int(int32(a[1]))))
	case nrTimerfdCreate:
		set(k.sysTimerfdCreate(t, int(int32(a[0])), int(int32(a[1]))))
	case nrTimerfdSettime:
		set(k.sysTimerfdSettime(t, int(int32(a[0])), int(int32(a[1])), a[2], a[3]))
	case nrTimerfdGettime:
		set(k.sysTimerfdGettime(t, int(int32(a[0])), a[1]))
	case nrTimerCreate:
		set(k.sysTimerCreate(t, int(int32(a[0])), a[1], a[2]))
	case nrTimerSettime:
		set(k.sysTimerSettime(t, int(int32(a[0])), int(int32(a[1])), a[2], a[3]))
	case nrTimerGettime:
		set(k.sysTimerGettime(t, int(int32(a[0])), a[1]))
	case nrTimerGetoverrun:
		set(k.sysTimerGetoverrun(t, int(int32(a[0]))))
	case nrTimerDelete:
		set(k.sysTimerDelete(t, int(int32(a[0]))))
	case nrSignalfd4:
		set(k.sysSignalfd4(t, int(int32(a[0])), a[1], a[2], int(int32(a[3]))))
	case nrWaitid:
		set(k.sysWaitid(t, int(int32(a[0])), int(int32(a[1])), a[2], int(int32(a[3])), a[4]))
	case nrRtSigqueueinfo:
		set(k.sysSigqueue(t, tgidArg(t, int(int32(a[0]))), 0, int(int32(a[1])), a[2], false))
	case nrRtTgsigqueueinfo:
		set(k.sysSigqueue(t, tgidArg(t, int(int32(a[0]))), tgidArg(t, int(int32(a[1]))), int(int32(a[2])), a[3], true))
	case nrSeccomp:
		set(k.sysSeccomp(t, uint32(a[0]), uint32(a[1]), a[2]))
	case nrOpenat2:
		set(k.sysOpenat2(t, int(int32(a[0])), a[1], a[2], a[3]))
	case nrOpenTree:
		set(k.sysOpenTree(t, int(int32(a[0])), a[1], uint32(a[2])))
	case nrMoveMount:
		set(k.sysMoveMount(t, int(int32(a[0])), a[1], int(int32(a[2])), a[3], uint32(a[4])))
	case nrFsopen:
		set(k.sysFsopen(t, a[0], uint32(a[1])))
	case nrFsconfig:
		set(k.sysFsconfig(t, int(int32(a[0])), uint32(a[1]), a[2], a[3], int(int32(a[4]))))
	case nrFsmount:
		set(k.sysFsmount(t, int(int32(a[0])), uint32(a[1]), uint32(a[2])))
	case nrFspick:
		set(k.sysFspick(t, int(int32(a[0])), a[1], uint32(a[2])))
	case nrMountSetattr:
		set(k.sysMountSetattr(t, int(int32(a[0])), a[1], uint32(a[2]), a[3], a[4]))
	case nrNameToHandleAt:
		set(k.sysNameToHandleAt(t, int(int32(a[0])), a[1], a[2], a[3], uint32(a[4])))
	case nrOpenByHandleAt:
		set(k.sysOpenByHandleAt(t, int(int32(a[0])), a[1], int(a[2])))
	case nrLandlockCreateRuleset:
		set(k.sysLandlockCreateRuleset(t, a[0], a[1], uint32(a[2])))
	case nrLandlockAddRule:
		set(k.sysLandlockAddRule(t, int(int32(a[0])), int(int32(a[1])), a[2], uint32(a[3])))
	case nrLandlockRestrictSelf:
		set(k.sysLandlockRestrictSelf(t, int(int32(a[0])), uint32(a[1])))
	case nrPidfdOpen:
		set(k.sysPidfdOpen(t, int(int32(a[0])), int(int32(a[1]))))
	case nrPidfdSendSignal:
		set(k.sysPidfdSendSignal(t, int(int32(a[0])), int(int32(a[1])), a[2], uint32(a[3])))
	case nrClone3:
		set(k.sysClone3(t, a[0], a[1]))
	case nrSchedSetaffinity:
		set(k.sysSchedSetaffinity(t, int(int32(a[0])), a[1], a[2]))
	case nrSchedGetscheduler, nrSchedGetparam, nrSchedSetparam, nrSchedRRInterval:
		set(k.sysSchedPolicy(t, nr, int(int32(a[0])), 0, a[1]))
	case nrSchedSetscheduler:
		set(k.sysSchedPolicy(t, nr, int(int32(a[0])), int(int32(a[1])), a[2]))
	case nrSchedPrioMax, nrSchedPrioMin:
		set(schedPrioLimit(int(int32(a[0])), nr == nrSchedPrioMax))
	case nrKcmp:
		set(k.sysKcmp(t, int(int32(a[0])), int(int32(a[1])), int(int32(a[2])), a[3], a[4]))
	case nrIoprioSet:
		set(k.sysIoprio(t, int(int32(a[0])), int(int32(a[1])), int(int32(a[2])), true))
	case nrIoprioGet:
		set(k.sysIoprio(t, int(int32(a[0])), int(int32(a[1])), 0, false))
	case nrGetpriority, nrSetpriority:
		set(k.sysPriority(t, int(int32(a[0])), int(int32(a[1])), int(int32(a[2])), nr == nrSetpriority))
	case nrGetcpu:
		set(k.sysGetcpu(t, a[0], a[1]))
	case nrCapget, nrCapset:
		set(k.sysCap(t, a[0], a[1], nr == nrCapset))
	case nrMlock, nrMunlock:
		set(k.sysMlock(t, a[0], a[1], nr == nrMlock))
	case nrMlockall:
		set(k.sysMlockall(t, int(int32(a[0]))))
	case nrMunlockall:
		t.p.mm.lockFuture = false
		t.p.mm.lock(0, userLimit, false)
		set(0)
	case nrFadvise64:
		set(k.sysFadvise(t, int(int32(a[0])), int64(a[1]), int64(a[2]), int(int32(a[3])), false))
	case nrReadahead:
		set(k.sysFadvise(t, int(int32(a[0])), int64(a[1]), int64(min(a[2], 1<<40)), 0, true))
	case nrMemfdCreate:
		set(k.sysMemfdCreate(t, a[0], int(int32(a[1]))))
	case nrCopyFileRange:
		set(k.sysCopyFileRange(t, int(int32(a[0])), a[1], int(int32(a[2])), a[3], a[4], uint32(a[5])))
	case nrFallocate:
		set(k.sysFallocate(t, int(int32(a[0])), int(int32(a[1])), int64(a[2]), int64(a[3])))
	case nrPreadv, nrPwritev:
		set(k.sysPrwv(t, int(int32(a[0])), a[1], int(int32(a[2])), int64(a[3]), 0, false, nr == nrPwritev))
	case nrPreadv2, nrPwritev2:
		set(k.sysPrwv(t, int(int32(a[0])), a[1], int(int32(a[2])), int64(a[3]), int(int32(a[5])), true, nr == nrPwritev2))
	case nrSendmmsg:
		set(k.sysMmsg(t, int(int32(a[0])), a[1], uint32(a[2]), int(int32(a[3])), 0, false))
	case nrRecvmmsg:
		set(k.sysMmsg(t, int(int32(a[0])), a[1], uint32(a[2]), int(int32(a[3])), a[4], true))
	default:
		set(-ENOSYS)
		if !k.enosys[nr] {
			k.enosys[nr] = true
			fmt.Fprintf(k.log, "[linux] pid %d: unsupported syscall %d -> ENOSYS\n", t.p.pid, nr)
		}
	}
}

func errno(err error) int64 {
	switch err {
	case errFault:
		return -EFAULT
	case errNameTooLong:
		return -ENAMETOOLONG
	}
	return -EINVAL
}

func (k *Kernel) sysUname(t *Thread, buf uint64) int64 {
	var u [6 * 65]byte
	for i, s := range []string{"Linux", k.hostOf(t.nss().uts).host, unameRelease, "#1 SMP PREEMPT Cookie", machine, k.hostOf(t.nss().uts).domain} {
		copy(u[i*65:], s)
	}
	if k.copyOutLocked(t.p, buf, u[:]) != nil {
		return -EFAULT
	}
	return 0
}

func (k *Kernel) sysGetpgid(t *Thread, pid int) int64 {
	if pid == 0 {
		return int64(t.p.pgid)
	}
	p := k.procs[pid]
	if p == nil || p.zombie && p.reaped {
		return -ESRCH
	}
	return int64(p.pgid)
}

// awake: t has k.mu again after a wait; if its group is frozen by now, it
// goes on only when that ends, before it takes what it waited for.
func (k *Kernel) awake(t *Thread) {
	if t.p.cg != nil {
		k.iceLocked(t)
	}
	k.charge = t.p.cgID()
}

// blockLocked releases k.mu until wake fires, the timeout passes or a
// deliverable signal arrives for t. It returns false when interrupted.
func (k *Kernel) blockLocked(t *Thread, wake <-chan struct{}, timeout time.Duration) (woken, timedOut bool) {
	timeout = t.redo.deadline(timeout)
	if t.pt.tr != nil && timeout >= 0 {
		t.redo.until = time.Now().Add(timeout)
	}
	if k.signalPendingLocked(t) {
		return false, false
	}
	var tc <-chan time.Time
	if timeout >= 0 {
		tm := time.NewTimer(timeout)
		defer tm.Stop()
		tc = tm.C
	}
	t.asleep = true
	defer func() { t.asleep = false }()
	for {
		k.mu.Unlock()
		select {
		case <-wake:
			k.mu.Lock()
			k.awake(t)
			return true, false
		case <-tc:
			k.mu.Lock()
			k.awake(t)
			return false, true
		case <-t.intr:
			k.mu.Lock()
			k.awake(t)
			if k.signalPendingLocked(t) || t.p.exiting || t.exit {
				return false, false
			}
		}
	}
}

// signalPendingLocked: a signal that would interrupt a wait (deliverable,
// not discarded), or the process is going away.
func (k *Kernel) signalPendingLocked(t *Thread) bool {
	if t.p.exiting {
		return true
	}
	avail := (t.pending | t.p.pending) &^ t.mask
	if pt := &t.pt; pt.tr != nil {
		return avail != 0 || pt.trap || t.p.stopped && pt.group != t.p.stopGen || (t.pending|t.p.pending)&bit(sigKILL) != 0
	}
	for sig := 1; avail != 0; sig++ {
		if avail&1 != 0 {
			h := t.p.sig.act[sig].handler
			if !(h == sigIGN || h == sigDFL && sigDefaultIgnore(sig)) {
				return true
			}
		}
		avail >>= 1
	}
	return false
}

// deadlyPendingLocked reports whether a signal waits for t that ends its
// process (fatal_signal_pending): one that nobody handles.
func (k *Kernel) deadlyPendingLocked(t *Thread) bool {
	if t.p.exiting {
		return true
	}
	avail := (t.pending | t.p.pending) &^ t.mask
	for sig := 1; avail != 0; sig++ {
		if avail&1 != 0 && t.p.sig.act[sig].handler == sigDFL && !sigDefaultIgnore(sig) && !sigStop(sig) {
			return true
		}
		avail >>= 1
	}
	return false
}

// restartOrEINTR is the result of a syscall a signal interrupted: with an
// SA_RESTART handler -ERESTARTSYS, for which syscall has the instruction
// executed again, else -EINTR.
func (k *Kernel) restartOrEINTR(t *Thread, restartable bool) int64 {
	if restartable && t.pt.tr != nil {
		return -ERESTARTSYS // (redo)
	}
	if restartable {
		avail := (t.pending | t.p.pending) &^ t.mask
		sig := 1
		for avail != 0 && avail&1 == 0 {
			avail >>= 1
			sig++
		}
		if sig <= nsig && t.p.sig.act[sig].handler > sigIGN && t.p.sig.act[sig].flags&saRestart != 0 {
			return -ERESTARTSYS
		}
	}
	return -EINTR
}

func readTimespec(k *Kernel, p *Process, va uint64) (time.Duration, int64) {
	var b [16]byte
	if k.copyInLocked(p, va, b[:]) != nil {
		return 0, -EFAULT
	}
	sec, nsec := int64(le64(b[:])), int64(le64(b[8:]))
	if sec < 0 || nsec < 0 || nsec >= 1e9 {
		return 0, -EINVAL
	}
	if sec > 1<<32 {
		sec = 1 << 32
	}
	return time.Duration(sec)*time.Second + time.Duration(nsec), 0
}

func (k *Kernel) sysNanosleep(t *Thread, req, rem uint64) int64 {
	d, e := readTimespec(k, t.p, req)
	if e != 0 {
		return e
	}
	d = t.redo.deadline(d)
	start := time.Now()
	if _, timedOut := k.blockLocked(t, nil, d); timedOut {
		return 0
	}
	if rem != 0 {
		left := d - time.Since(start)
		if left < 0 {
			left = 0
		}
		var b [16]byte
		put64(b[:], uint64(left/time.Second))
		put64(b[8:], uint64(left%time.Second))
		if k.copyOutLocked(t.p, rem, b[:]) != nil {
			return -EFAULT
		}
	}
	return -EINTR // nanosleep is never restarted with SA_RESTART (restart_block)
}

var bootTime = time.Now()

func (k *Kernel) sysClockGettime(t *Thread, clk int, ts uint64) int64 {
	var ns int64
	switch clk {
	case 0, 5: // REALTIME, REALTIME_COARSE
		ns = wallNow().UnixNano()
	case 1, 4, 6, 7: // MONOTONIC, MONOTONIC_RAW, MONOTONIC_COARSE, BOOTTIME
		ns = int64(monoNow())
	case 2: // PROCESS_CPUTIME_ID
		for _, o := range t.p.threads {
			ns += int64(shim.TaskCPUNs(o.task))
		}
	case 3: // THREAD_CPUTIME_ID
		ns = int64(shim.TaskCPUNs(t.task))
	default:
		return -EINVAL
	}
	var b [16]byte
	put64(b[:], uint64(ns/1e9))
	put64(b[8:], uint64(ns%1e9))
	if k.copyOutLocked(t.p, ts, b[:]) != nil {
		return -EFAULT
	}
	return 0
}

func (k *Kernel) sysClockGetres(t *Thread, clk int, ts uint64) int64 {
	if clk < 0 || clk > 7 {
		return -EINVAL
	}
	if ts == 0 {
		return 0
	}
	var b [16]byte
	put64(b[8:], 1)
	if clk == 5 || clk == 6 {
		put64(b[8:], 4000000) // coarse clocks: one 4 ms tick
	}
	if k.copyOutLocked(t.p, ts, b[:]) != nil {
		return -EFAULT
	}
	return 0
}

func (k *Kernel) sysSchedGetaffinity(t *Thread, pid int, size, mask uint64) int64 {
	o, e := k.schedTarget(t, pid)
	if e != 0 {
		return e
	}
	if size < 8 || size&7 != 0 {
		return -EINVAL
	}
	var b [8]byte
	put64(b[:], o.cpus())
	if k.copyOutLocked(t.p, mask, b[:]) != nil {
		return -EFAULT
	}
	return 8
}

func (k *Kernel) sysGetrandom(t *Thread, buf, n uint64, flags uint32) int64 {
	if flags&^7 != 0 || flags&6 == 6 {
		return -EINVAL
	}
	if n > 33554431 {
		n = 33554431
	}
	b := make([]byte, n)
	rand.Read(b)
	if k.copyOutLocked(t.p, buf, b) != nil {
		return -EFAULT
	}
	return int64(n)
}

// prctl: names, dumpable, what the credentials hold (cred.go); PR_SET_VMA fails
// as with CONFIG_ANON_VMA_NAME=n; every other option is EINVAL.
func (k *Kernel) sysPrctl(t *Thread, op int, arg, a3, a4, a5 uint64) int64 {
	if r, ok := k.credPrctl(t, op, arg, a3, a4, a5); ok {
		return r
	}
	switch op {
	case prGetDumpable:
		if t.p.undumpable {
			return 0
		}
		return 1
	case prSetDumpable:
		// The flag decides who owns /proc/<pid> (procfs.go) and who may look
		// into the process (mayTrace); there are no core dumps.
		if arg > 1 {
			return -EINVAL // SUID_DUMP_ROOT (2) cannot be set, as Linux
		}
		t.p.undumpable = arg == 0
		return 0
	case prSetName:
		var b [16]byte
		for i := range b {
			if k.copyInLocked(t.p, arg+uint64(i), b[i:i+1]) != nil {
				return -EFAULT
			}
			if b[i] == 0 {
				break
			}
		}
		t.setName(cString(b[:15]))
		return 0
	case prGetName:
		if n := t.comm(); k.copyOutLocked(t.p, arg, append([]byte(n), make([]byte, 16-len(n))...)) != nil {
			return -EFAULT
		}
		return 0
	}
	return -EINVAL
}

func (k *Kernel) sysSethostname(t *Thread, name uint64, n int64, domain bool) int64 {
	if !t.cred.capIn(k.nsBaseOf(kindUTS, t.nss().uts).owner, capSysAdmin) {
		return -EPERM
	}
	if n < 0 || n > 64 {
		return -EINVAL
	}
	b := make([]byte, n)
	if k.copyInLocked(t.p, name, b) != nil {
		return -EFAULT
	}
	if domain {
		k.hostOf(t.nss().uts).domain = string(b)
	} else {
		k.hostOf(t.nss().uts).host = string(b)
	}
	return 0
}

// killArg: -1 is everybody, not a group.
func killArg(t *Thread, pid int) int {
	if pid == -1 {
		return pid
	}
	return t.pidArg(pid)
}

func tgidArg(t *Thread, pid int) int {
	if pid <= 0 {
		return pid
	}
	return t.pidArg(pid)
}
