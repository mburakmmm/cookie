package main

import (
	"encoding/binary"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"
)

// A file system in memory, spoken directly to /dev/fuse.

var le = binary.LittleEndian

type node struct {
	id, refs       uint64
	mode, uid, gid uint32
	nlink, rdev    uint32
	data           []byte
	target         string
	kids           map[string]*node
	at, mt, ct     int64
	atn, mtn, ctn  uint32
	parent         *node
	gone           bool
}

type server struct {
	sync.Mutex
	fd      int
	nodes   map[uint64]*node
	root    *node
	last    uint64
	fh      uint64
	valid   uint64 // seconds that names and attributes hold
	ops     map[uint32]int
	stops   map[uint64]chan bool // by unique: an interrupt came
	refuse  map[uint32]int32     // these answer so
	flushes int
	maxW    uint32
	flags   uint32
	ended   chan int
	quit    bool
	dir     map[uint64][]string
}

const clock = 1700000000

func newServer(fd int) *server {
	s := &server{fd: fd, nodes: map[uint64]*node{}, last: 1, ops: map[uint32]int{}, stops: map[uint64]chan bool{}, refuse: map[uint32]int32{},
		maxW: 128 << 10, flags: 1<<3 | 1<<5 | 1<<22, ended: make(chan int, 1), dir: map[uint64][]string{}}
	s.root = &node{id: 1, refs: 1, mode: syscall.S_IFDIR | 0755, nlink: 2, kids: map[string]*node{}, at: clock, mt: clock, ct: clock}
	s.nodes[1] = s.root
	return s
}

func (s *server) serve() {
	b := make([]byte, 1<<20+4096)
	for {
		n, e := syscall.Read(s.fd, b)
		if e == syscall.EINTR || e == syscall.EAGAIN || e == syscall.ENOENT {
			continue
		}
		if e != nil {
			s.ended <- no(e)
			return
		}
		q := append([]byte(nil), b[:n]...)
		op, unique := le.Uint32(q[4:]), le.Uint64(q[8:])
		s.Lock()
		s.ops[op]++
		if s.quit {
			s.Unlock()
			syscall.Close(s.fd)
			return
		}
		if op == 36 { // INTERRUPT
			if c := s.stops[le.Uint64(q[40:])]; c != nil {
				select {
				case c <- true:
				default:
				}
			}
			s.Unlock()
			continue
		}
		if op == 1 && strings.HasPrefix(string(q[40:]), "slow") {
			c := make(chan bool, 1)
			s.stops[unique] = c
			s.Unlock()
			go func() {
				select {
				case <-c:
					s.reply(unique, -4, nil)
				case <-time.After(3 * time.Second):
					s.reply(unique, -2, nil)
				}
			}()
			continue
		}
		s.Unlock()
		if op == 2 || op == 42 { // FORGET
			s.Lock()
			if x := s.nodes[le.Uint64(q[16:])]; op == 2 && x != nil {
				x.refs -= le.Uint64(q[40:])
				if x.refs == 0 && x.gone {
					delete(s.nodes, x.id)
				}
			}
			s.Unlock()
			continue
		}
		go func() {
			s.Lock()
			a, e := s.do(op, le.Uint64(q[16:]), q)
			s.Unlock()
			s.reply(unique, e, a)
		}()
	}
}

func (s *server) reply(unique uint64, e int32, a []byte) error {
	if e != 0 {
		a = nil
	}
	b := make([]byte, 16, 16+len(a))
	le.PutUint32(b, uint32(16+len(a)))
	le.PutUint32(b[4:], uint32(e))
	le.PutUint64(b[8:], unique)
	_, err := syscall.Write(s.fd, append(b, a...))
	return err
}

func (s *server) notify(code uint32, a []byte) int {
	b := make([]byte, 16, 16+len(a))
	le.PutUint32(b, uint32(16+len(a)))
	le.PutUint32(b[4:], code)
	_, err := syscall.Write(s.fd, append(b, a...))
	return no(err)
}

func (x *node) attr() []byte {
	b := make([]byte, 88)
	size := uint64(len(x.data))
	if x.target != "" {
		size = uint64(len(x.target))
	}
	le.PutUint64(b, x.id)
	le.PutUint64(b[8:], size)
	le.PutUint64(b[16:], (size+511)/512)
	le.PutUint64(b[24:], uint64(x.at))
	le.PutUint64(b[32:], uint64(x.mt))
	le.PutUint64(b[40:], uint64(x.ct))
	le.PutUint32(b[48:], x.atn)
	le.PutUint32(b[52:], x.mtn)
	le.PutUint32(b[56:], x.ctn)
	le.PutUint32(b[60:], x.mode)
	le.PutUint32(b[64:], x.nlink)
	le.PutUint32(b[68:], x.uid)
	le.PutUint32(b[72:], x.gid)
	le.PutUint32(b[76:], x.rdev)
	le.PutUint32(b[80:], 4096)
	return b
}

func (s *server) entry(x *node) []byte {
	x.refs++
	b := make([]byte, 40)
	le.PutUint64(b, x.id)
	le.PutUint64(b[16:], s.valid)
	le.PutUint64(b[24:], s.valid)
	return append(b, x.attr()...)
}

func (s *server) attrOut(x *node) []byte {
	b := make([]byte, 16)
	le.PutUint64(b, s.valid)
	return append(b, x.attr()...)
}

func (s *server) make(d *node, name string, mode uint32, q []byte) *node {
	s.last++
	x := &node{id: s.last, mode: mode, nlink: 1, uid: le.Uint32(q[24:]), gid: le.Uint32(q[28:]), at: clock, mt: clock, ct: clock}
	if mode&syscall.S_IFMT == syscall.S_IFDIR {
		x.kids, x.nlink, x.parent = map[string]*node{}, 2, d
		d.nlink++
	}
	d.kids[name] = x
	s.nodes[x.id] = x
	return x
}

func (s *server) drop(d *node, name string) {
	x := d.kids[name]
	delete(d.kids, name)
	if x.kids != nil {
		d.nlink--
		x.nlink = 0
	} else {
		x.nlink--
	}
	x.gone = x.nlink == 0
	if x.gone && x.refs == 0 {
		delete(s.nodes, x.id)
	}
}

func str(b []byte) (string, []byte) {
	a, r, _ := strings.Cut(string(b), "\x00")
	return a, []byte(r)
}

func (s *server) open() []byte {
	s.fh++
	b := make([]byte, 16)
	le.PutUint64(b, s.fh)
	le.PutUint32(b[8:], 1) // FOPEN_DIRECT_IO: what the server has is what a read gives
	return b
}

func (s *server) do(op uint32, id uint64, q []byte) ([]byte, int32) {
	a := q[40:]
	if op == 26 {
		b := make([]byte, 64)
		le.PutUint32(b, 7)
		le.PutUint32(b[4:], 31)
		le.PutUint32(b[8:], 128<<10)
		le.PutUint32(b[12:], s.flags&le.Uint32(a[12:]))
		le.PutUint16(b[16:], 12)
		le.PutUint16(b[18:], 9)
		le.PutUint32(b[20:], s.maxW)
		le.PutUint32(b[24:], 1)
		le.PutUint16(b[28:], 32)
		return b, 0
	}
	if e := s.refuse[op]; e != 0 {
		return nil, -e
	}
	x := s.nodes[id]
	if x == nil {
		return nil, -116
	}
	switch op {
	case 1:
		name, _ := str(a)
		if name == "broken" {
			return nil, -5
		}
		c := x.kids[name]
		if c == nil {
			return nil, -2
		}
		return s.entry(c), 0
	case 3:
		return s.attrOut(x), 0
	case 4:
		v := le.Uint32(a)
		if v&1 != 0 {
			x.mode = x.mode&syscall.S_IFMT | le.Uint32(a[68:])&07777
		}
		if v&2 != 0 {
			x.uid = le.Uint32(a[76:])
		}
		if v&4 != 0 {
			x.gid = le.Uint32(a[80:])
		}
		if v&8 != 0 {
			n := int(le.Uint64(a[16:]))
			x.data = append(x.data, make([]byte, max(0, n-len(x.data)))...)[:n]
		}
		if v&16 != 0 && v&128 == 0 {
			x.at, x.atn = int64(le.Uint64(a[32:])), le.Uint32(a[56:])
		}
		if v&32 != 0 && v&256 == 0 {
			x.mt, x.mtn = int64(le.Uint64(a[40:])), le.Uint32(a[60:])
		}
		return s.attrOut(x), 0
	case 5:
		return []byte(x.target), 0
	case 6:
		name, r := str(a)
		t, _ := str(r)
		c := s.make(x, name, syscall.S_IFLNK|0777, q)
		c.target = t
		return s.entry(c), 0
	case 8:
		name, _ := str(a[16:])
		c := s.make(x, name, le.Uint32(a), q)
		c.rdev = le.Uint32(a[4:])
		return s.entry(c), 0
	case 9:
		name, _ := str(a[8:])
		return s.entry(s.make(x, name, le.Uint32(a)&07777|syscall.S_IFDIR, q)), 0
	case 10, 11:
		name, _ := str(a)
		c := x.kids[name]
		if c == nil {
			return nil, -2
		}
		if len(c.kids) > 0 {
			return nil, -39
		}
		s.drop(x, name)
		return nil, 0
	case 12, 45:
		to, fl, r := s.nodes[le.Uint64(a)], uint32(0), a[8:]
		if op == 45 {
			fl, r = le.Uint32(a[8:]), a[16:]
		}
		o, r := str(r)
		n, _ := str(r)
		c, d := x.kids[o], to.kids[n]
		if c == nil {
			return nil, -2
		}
		if fl&1 != 0 && d != nil {
			return nil, -17
		}
		if fl&2 != 0 {
			x.kids[o], to.kids[n] = d, c
			return nil, 0
		}
		if d != nil {
			if len(d.kids) > 0 {
				return nil, -39
			}
			s.drop(to, n)
		}
		delete(x.kids, o)
		to.kids[n] = c
		if c.kids != nil {
			x.nlink--
			to.nlink++
		}
		return nil, 0
	case 13:
		c := s.nodes[le.Uint64(a)]
		name, _ := str(a[8:])
		c.nlink++
		x.kids[name] = c
		return s.entry(c), 0
	case 14:
		if le.Uint32(a)&syscall.O_TRUNC != 0 {
			x.data = nil
		}
		return s.open(), 0
	case 15:
		o, n := int(le.Uint64(a[8:])), int(le.Uint32(a[16:]))
		if o >= len(x.data) {
			return nil, 0
		}
		return append([]byte(nil), x.data[o:min(len(x.data), o+n)]...), 0
	case 16:
		o, n := int(le.Uint64(a[8:])), int(le.Uint32(a[16:]))
		if o+n > len(x.data) {
			x.data = append(x.data, make([]byte, o+n-len(x.data))...)
		}
		copy(x.data[o:], a[40:40+n])
		b := make([]byte, 8)
		le.PutUint32(b, uint32(n))
		return b, 0
	case 17:
		b := make([]byte, 80)
		for i, v := range []uint64{1000, 600, 500, 90, 40} {
			le.PutUint64(b[8*i:], v)
		}
		le.PutUint32(b[40:], 4096)
		le.PutUint32(b[44:], 200)
		le.PutUint32(b[48:], 512)
		return b, 0
	case 25:
		s.flushes++
		return nil, 0
	case 18, 20, 29, 30:
		return nil, 0
	case 34:
		if m := le.Uint32(a); m&2 != 0 && strings.HasPrefix(string(x.data), "locked") {
			return nil, -13
		}
		return nil, 0
	case 27:
		b := s.open()
		var l []string
		for n := range x.kids {
			l = append(l, n)
		}
		sort.Strings(l)
		s.dir[s.fh] = l
		return b, 0
	case 28:
		l, o, n := s.dir[le.Uint64(a)], int(le.Uint64(a[8:])), int(le.Uint32(a[16:]))
		var b []byte
		for ; o < len(l); o++ {
			c := x.kids[l[o]]
			if c == nil {
				continue
			}
			e := make([]byte, (24+len(l[o])+7)&^7)
			le.PutUint64(e, c.id)
			le.PutUint64(e[8:], uint64(o+1))
			le.PutUint32(e[16:], uint32(len(l[o])))
			le.PutUint32(e[20:], c.mode>>12&15)
			copy(e[24:], l[o])
			if len(b)+len(e) > n {
				break
			}
			b = append(b, e...)
		}
		return b, 0
	case 35:
		name, _ := str(a[16:])
		c := s.make(x, name, le.Uint32(a[4:]), q)
		return append(s.entry(c), s.open()...), 0
	case 43:
		n := int(le.Uint64(a[8:]) + le.Uint64(a[16:]))
		if le.Uint32(a[24:])&1 == 0 && n > len(x.data) {
			x.data = append(x.data, make([]byte, n-len(x.data))...)
		}
		return nil, 0
	}
	return nil, -38
}
