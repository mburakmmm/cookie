package linux

import "time"

// Ancillary data on AF_UNIX sockets (net/core/scm.c, net/unix): SCM_RIGHTS
// passes open file descriptions (each one is referenced while in flight
// and installed as a new descriptor by recvmsg), and SO_PEERCRED reports
// the peer's pid/uid/gid as of connect(2)/socketpair(2)/listen(2).
// On a stream socket the descriptions travel with the bytes of the send
// that carried them (take in unix.go). read(2)/recv(2) and a recvmsg without
// room drop them (MSG_CTRUNC), closing the references. With SO_PASSCRED a
// message says who sent it, with SO_PASSPIDFD there is a pidfd of that
// process, with SO_TIMESTAMP(NS) the time. Not provided: the garbage
// collector for descriptions that only reference each other in flight (a
// unix socket sent over itself stays allocated: report).

const (
	scmRights, scmCredentials = 1, 2
	scmMaxFD                  = 253 // SCM_MAX_FD
	msgCtrunc                 = 0x8
	msgCmsgCloexec            = 0x40000000
	soPeercred                = 17

	scmPidfd                           = 4
	soPasscred, soTimestamp, soPeersec = 16, 29, 31
	soTimestampns, soPeergroups        = 35, 59
	soPasspidfd, soPeerpidfd           = 76, 77
)

type ucred struct {
	pid      int
	uid, gid uint32
	set      bool
}

func credOf(t *Thread) ucred { return ucred{t.p.pid, t.cred.EUID, t.cred.EGID, true} }

// scm is what travels beside the bytes of a message.
type scm struct {
	files []*openFile // SCM_RIGHTS
	cred  ucred       // SCM_CREDENTIALS
	at    time.Time
}

// scmMark: what came with the stream bytes [at, end) (absolute offsets of the
// receiving side).
type scmMark struct {
	at, end int64
	scm
	had bool // there were descriptions, and they have been handed out
}

func releaseFiles(fs []*openFile) {
	for _, f := range fs {
		f.release()
	}
}

// parseControl reads a sendmsg control buffer: the descriptions to pass.
func (k *Kernel) parseControl(t *Thread, va, n uint64) ([]*openFile, int64) {
	if va == 0 || n == 0 {
		return nil, 0
	}
	if n > 64<<10 {
		return nil, -ENOBUFS
	}
	b := make([]byte, n)
	if k.copyInLocked(t.p, va, b) != nil {
		return nil, -EFAULT
	}
	var files []*openFile
	fail := func(e int64) ([]*openFile, int64) { releaseFiles(files); return nil, e }
	for len(b) >= 16 {
		l := le64(b)
		if l < 16 || l > uint64(len(b)) {
			return fail(-EINVAL)
		}
		level, typ := int32(le32(b[8:])), int32(le32(b[12:]))
		data := b[16:l]
		if level != 1 /* SOL_SOCKET */ {
			return fail(-EINVAL)
		}
		switch typ {
		case scmRights:
			if len(data)%4 != 0 || len(files)+len(data)/4 > scmMaxFD {
				return fail(-EINVAL)
			}
			for i := 0; i+4 <= len(data); i += 4 {
				e := t.p.fds.fd[int(int32(le32(data[i:])))]
				if e == nil || e.f.pathOnly {
					return fail(-EBADF)
				}
				e.f.refs++
				files = append(files, e.f)
			}
		case scmCredentials:
			if len(data) != 12 {
				return fail(-EINVAL)
			}
			c := ucred{t.pidArg(int(int32(le32(data)))), t.cred.ns.out(le32(data[4:]), false), t.cred.ns.out(le32(data[8:]), true), true}
			if c.uid == noID || c.gid == noID {
				return fail(-EINVAL)
			}
			o := t.cred
			if c.pid != t.p.pid && !t.cred.capIn(t.p.pidNS.ownerNS(), capSysAdmin) ||
				c.uid != o.UID && c.uid != o.EUID && c.uid != o.SUID && !t.cred.can(capSetuid) ||
				c.gid != o.GID && c.gid != o.EGID && c.gid != o.SGID && !t.cred.can(capSetgid) {
				return fail(-EPERM)
			}
			if p := k.procs[c.pid]; p == nil || p.reaped {
				return fail(-ESRCH)
			}
			t.scmCred = c
		default:
			return fail(-EINVAL)
		}
		b = b[min(uint64(len(b)), (l+7)&^7):]
	}
	return files, 0
}

// control builds what recvmsg writes to msg_control.
type control struct {
	b     []byte
	room  int
	trunc bool // MSG_CTRUNC
}

// put adds a message, as much of it as there is room for (put_cmsg).
func (c *control) put(typ int, data []byte) {
	left := c.room - len(c.b)
	if left < 16 {
		c.trunc = true
		return
	}
	m := make([]byte, 16, 24+len(data))
	put64(m, uint64(16+len(data)))
	put32(m[8:], solSocket)
	put32(m[12:], uint32(typ))
	m = append(m, data...)
	if len(m) > left {
		c.trunc = true
		m = m[:left]
		put64(m, uint64(left))
	}
	for len(m)&7 != 0 && len(m) < left {
		m = append(m, 0)
	}
	c.b = append(c.b, m...)
}

// deliverScm writes who sent a message, when, and what files came with it.
func (k *Kernel) deliverScm(t *Thread, s *socket, m scm, files []*openFile, room int, cloexec bool) ([]byte, bool) {
	c := control{room: room}
	if s.stamp != 0 && !m.at.IsZero() {
		at := m.at.UnixNano()
		b := make([]byte, 16)
		put64(b, uint64(at/1e9))
		if put64(b[8:], uint64(at%1e9)); s.stamp == soTimestamp {
			put64(b[8:], uint64(at%1e9/1000))
		}
		c.put(s.stamp, b)
	}
	if s.passcred {
		b := make([]byte, 12)
		put32(b, uint32(t.showPid(m.cred.pid)))
		if !m.cred.set {
			m.cred.uid, m.cred.gid = uint32(overflowUID), uint32(overflowGID)
		}
		put32(b[4:], t.cred.ns.show(m.cred.uid, false))
		put32(b[8:], t.cred.ns.show(m.cred.gid, true))
		c.put(scmCredentials, b)
	}
	if s.passpidfd {
		if c.room-len(c.b) < 20 {
			c.trunc = true
		} else {
			fd := int64(-ESRCH)
			if p := k.procs[m.cred.pid]; m.cred.set && p != nil && !p.reaped {
				fd = k.installPidfd(t, p, 0)
			}
			var b [4]byte
			put32(b[:], uint32(int32(fd)))
			c.put(scmPidfd, b[:])
		}
	}
	if len(files) == 0 {
		return c.b, c.trunc
	}
	fit := max(min(len(files), (c.room-len(c.b)-16)/4), 0)
	var fds []byte
	for i, f := range files {
		if i < fit {
			if fd := t.p.fds.install(f, cloexec); fd >= 0 {
				fds = binaryAppend32(fds, uint32(fd))
				f.release() // install took its own reference
				continue
			}
			fit = i // EMFILE: the rest are dropped (MSG_CTRUNC)
		}
		f.release()
	}
	if len(fds) > 0 {
		c.put(scmRights, fds)
	}
	return c.b, c.trunc || fit < len(files)
}

func binaryAppend32(b []byte, v uint32) []byte {
	var x [4]byte
	put32(x[:], v)
	return append(b, x[:]...)
}

func (k *Kernel) peerCredOpt(t *Thread, s *socket) []byte {
	out := make([]byte, 12)
	c := ucred{uid: ^uint32(0), gid: ^uint32(0)} // no peer: overflow ids, as Linux
	if s.ux != nil && s.ux.peerCred.set {
		c = s.ux.peerCred
		c.pid, c.uid, c.gid = t.showPid(c.pid), t.cred.ns.show(c.uid, false), t.cred.ns.show(c.gid, true)
	}
	put32(out, uint32(c.pid))
	put32(out[4:], c.uid)
	put32(out[8:], c.gid)
	return out
}

func (k *Kernel) peerGroups(t *Thread, s *socket, va, lenVA uint64) int64 {
	if s.ux == nil || !s.ux.peerCred.set {
		return -ENODATA
	}
	n, e := k.readU32(t.p, lenVA)
	if e != 0 {
		return e
	}
	var b []byte
	for _, g := range s.ux.peerGroups {
		b = binaryAppend32(b, t.cred.ns.show(g, true))
	}
	var l [4]byte
	put32(l[:], uint32(len(b)))
	if int(n) < len(b) {
		if k.copyOutLocked(t.p, lenVA, l[:]) != nil {
			return -EFAULT
		}
		return -ERANGE
	}
	if k.copyOutLocked(t.p, va, b) != nil || k.copyOutLocked(t.p, lenVA, l[:]) != nil {
		return -EFAULT
	}
	return 0
}
