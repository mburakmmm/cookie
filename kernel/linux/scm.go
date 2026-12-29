package linux

// Ancillary data on AF_UNIX sockets (net/core/scm.c, net/unix): SCM_RIGHTS
// passes open file descriptions (each one is referenced while in flight
// and installed as a new descriptor by recvmsg), and SO_PEERCRED reports
// the peer's pid/uid/gid as of connect(2)/socketpair(2)/listen(2).
// On a stream socket the descriptions travel with the bytes of the send
// that carried them; a read returns them with those bytes and does not
// read past them, as unix_stream_read_generic. read(2)/recv(2) and a
// recvmsg without room drop them (MSG_CTRUNC), closing the references.
// Not provided: SCM_CREDENTIALS/SO_PASSCRED (EINVAL), the garbage
// collector for descriptions that only reference each other in flight
// (a unix socket sent over itself stays allocated: report).

const (
	scmRights, scmCredentials = 1, 2
	scmMaxFD                  = 253 // SCM_MAX_FD
	msgCtrunc                 = 0x8
	msgCmsgCloexec            = 0x40000000
	soPeercred                = 17
)

type ucred struct {
	pid      int
	uid, gid uint32
	set      bool
}

func credOf(t *Thread) ucred { return ucred{t.p.pid, t.cred.EUID, t.cred.EGID, true} }

// rightsMark: descriptions attached to stream bytes [at, end) (absolute
// stream offsets of the receiving side).
type rightsMark struct {
	at, end int64
	files   []*openFile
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
		default:
			return fail(-EINVAL) // SCM_CREDENTIALS and others: not provided
		}
		b = b[min(uint64(len(b)), (l+7)&^7):]
	}
	return files, 0
}

// deliverRights installs received descriptions and builds the control
// message; room is the caller's controllen. Returns the cmsg bytes and
// whether it was truncated.
func (k *Kernel) deliverRights(t *Thread, files []*openFile, room int, cloexec bool) ([]byte, bool) {
	if len(files) == 0 {
		return nil, false
	}
	fit := 0
	if room >= 16 {
		fit = min(len(files), (room-16)/4)
	}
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
	if len(fds) == 0 {
		return nil, true
	}
	c := make([]byte, 16, 16+len(fds))
	put64(c, uint64(16+len(fds)))
	put32(c[8:], 1)
	put32(c[12:], scmRights)
	return append(c, fds...), fit < len(files)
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
