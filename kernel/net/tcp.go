package net

import (
	"crypto/rand"
	"encoding/binary"
	"slices"
	"time"
)

// TCP (RFC 9293 core): three-way handshake, MSS option, in-order receive
// (what comes after a gap is kept, and the peer told of it: SACK), go-back-N retransmission
// with exponential RTO backoff, zero-window persist probes, FIN/RST, a short
// TIME_WAIT, listen backlogs. Window scaling. No timestamps, no
// use of the peer's SACK, and no congestion control beyond the peer's window (documented in ADR-0007).

const (
	tcpFIN, tcpSYN, tcpRST, tcpPSH, tcpACK = 1, 2, 4, 8, 16

	stClosed = iota
	stListen
	stSynSent
	stSynRcvd
	stEstablished
	stFinWait1
	stFinWait2
	stCloseWait
	stClosing
	stLastAck
	stTimeWait

	tcpMSS         = 1460
	tcpBuf         = 256 << 10
	tcpBufMost     = 2 << 20 // for what comes from other computers, if the program reads fast
	ackEvery       = 32      // segments, when they come at once
	tcpWScale      = 6       // what our window field is multiplied by, 1<<6, if the peer scales too (RFC 7323)
	tcpMSSLocal    = 65535 - 40
	rtoInit        = time.Second
	rtoMin         = 200 * time.Millisecond
	rtoMax         = 30 * time.Second
	maxRetries     = 8
	synRetries     = 5
	timeWaitDur    = 2 * time.Second
	defaultBacklog = 16
)

type tcpKey struct {
	lip   IP
	lport uint16
	rip   IP
	rport uint16
}

// TCPConn is one TCP socket (listening or connected).
type TCPConn struct {
	s      *Stack
	state  int
	local  Addr
	remote Addr
	bound  bool
	reuse  bool  // SO_REUSEADDR when it was bound
	Share  int64 // SO_REUSEPORT: its user's id and 1 (0: not set)
	err    error // pending socket error (SO_ERROR), reported once

	// listening
	backlog int
	pending []*TCPConn // handshake in progress
	ready   []*TCPConn // established, waiting for accept
	parent  *TCPConn

	// send
	iss, sndUna, sndNxt uint32
	sndWnd              uint32
	sbuf                byteq // from sndUna on: sent-unacked, then unsent
	finQueued           bool  // shutdown(WR)/close: FIN after sbuf
	finSent             bool
	mss                 int
	scaled              bool   // both sides sent the window scale option
	sndScale            uint8  // the peer's
	dupAcks             int    // consecutive duplicate ACKs (fast retransmit at 3)
	recovering          bool   // loss recovery until sndUna reaches recover
	recover             uint32 // sndNxt when recovery began (RFC 6582)
	// receive
	irs, rcvNxt uint32
	rbuf        byteq
	ooo         []oooSeg // out-of-order data within the window, by seq
	finRcvd     bool
	rdShut      bool
	rmax        int    // the buffer for received data; 0: tcpBuf
	taken       int    // read since that last grew
	smax        int    // the buffer for data to send; 0: tcpBuf
	edge        uint32 // the end of the window that the peer knows
	near        *neigh // where the last segment went
	owes        int    // segments without an acknowledgement (Begin)
	blocked     bool   // the link's queue was nearly full
	sack        bool   // the peer wants to know what of ooo is there (RFC 2018)
	newest      uint32 // the last segment that came to ooo
	dups        int    // segments since the gap

	rto       time.Duration
	rtoAt     time.Time
	retries   int
	persistAt time.Time
	twUntil   time.Time
	closed    bool // the socket was closed by the user (no fd any more)
	NoDelay   bool
	corked    bool      // TCP_CORK: hold a partial segment...
	corkUntil time.Time // ...for at most 200 ms, as Linux

	Keep   Keep
	heard  time.Time // when the peer last sent something, or the probes were turned on
	probed int       // probes since
	probe  time.Time // the last of them

	V6     bool // an AF_INET6 socket (IPv4 peers appear IPv4-mapped)
	V6Only bool // IPV6_V6ONLY: no IPv4 traffic (set before bind)
	Way
}

// anyAddr is the wildcard of the socket's family.
func (c *TCPConn) anyAddr() Addr {
	if c.V6 {
		return Addr{IP: Any6}
	}
	return Addr{IP: Any4}
}

// room is how much more may be received.
func (c *TCPConn) room() int { return max(c.rmax, tcpBuf) - c.rbuf.len() }

// sendRoom is how much more may be written. If all that there is is under way
// to another computer, which would take more, the way is long and needs a
// larger buffer.
func (c *TCPConn) sendRoom() int {
	size, n := max(c.smax, tcpBuf), c.sbuf.len()
	if n >= size && size < tcpBufMost/2 && int(c.sndNxt-c.sndUna) == n && int(c.sndWnd) > n && !c.recovering && !c.s.local(c.remote.IP) {
		size *= 2
		c.smax = size
	}
	return size - n
}

// tell is what the peer can be told of n bytes of room: 64 KiB if it does not
// know scaled windows.
func (c *TCPConn) tell(n int) int {
	if c.scaled {
		return min(n>>tcpWScale, 65535) << tcpWScale
	}
	return min(n, 65535)
}

// maxMSS is the MSS the link allows: 1500 less the IP and TCP headers.
func (c *TCPConn) maxMSS() int {
	m := tcpMSS
	if c.s.local(c.remote.IP) {
		m = tcpMSSLocal // the loopback interface's MTU is 65536, a packet's limit 65535
	} else {
		m = min(m, c.s.mtuTo(c.remote.IP, c.Way)-40)
	}
	if c.local.IP.Is4() {
		return m
	}
	return m - 20 // the IPv6 header is 20 bytes longer
}

// byteq is a queue of bytes. Its memory is used again and again: what is left
// moves to the front when the end is reached.
type byteq struct {
	b   []byte // the content, within mem
	mem []byte
}

func (q *byteq) len() int { return len(q.b) }

func (q *byteq) drop(n int) { q.b = q.b[n:] }

// idle gives back the memory of an empty queue (every 50 ms).
func (q *byteq) idle() {
	if len(q.b) == 0 {
		*q = byteq{}
	}
}

func (q *byteq) add(p []byte) {
	if len(q.b)+len(p) > cap(q.b) {
		if need := len(q.b) + len(p); 2*need > len(q.mem) { // (moved at most half full: each byte once or so)
			q.mem = make([]byte, max(2*need, 4096))
		}
		q.b = q.mem[:copy(q.mem, q.b)]
	}
	q.b = append(q.b, p...)
}

// oooSeg is received data that starts after rcvNxt (held until the gap fills).
type oooSeg struct {
	seq  uint32
	data []byte
}

// NewTCP creates an unbound TCP socket.
func (s *Stack) NewTCP() *TCPConn {
	return &TCPConn{s: s, state: stClosed, mss: 536, rto: rtoInit, Keep: KeepDefault}
}

// NewTCP6 creates an unbound AF_INET6 TCP socket.
func (s *Stack) NewTCP6() *TCPConn { c := s.NewTCP(); c.V6 = true; return c }

func (s *Stack) tcpPortUsed(p uint16) bool {
	if len(s.binds[p]) > 0 {
		return true
	}
	for k := range s.tcp {
		if k.lport == p {
			return true
		}
	}
	return false
}

func (c *TCPConn) bindLocked(a Addr, reuse bool) error {
	s := c.s
	if c.bound {
		return ErrInval
	}
	if !c.V6 && a.IP == Any6 {
		a.IP = Any4 // the zero Addr: the wildcard of the socket's family
	}
	if !c.V6 && !a.IP.Is4() || c.V6Only && a.IP.Is4() {
		return ErrInval // the address does not fit the socket's family
	}
	if !a.IP.IsZero() && !s.local(a.IP) {
		return ErrAddrNotAvail
	}
	if a.Port == 0 {
		p, err := s.ephemeral(s.tcpPortUsed)
		if err != nil {
			return err
		}
		a.Port = p
	} else {
		// (inet_csk_bind_conflict: only sockets that all say SO_REUSEADDR
		// share, and with none that listens)
		for _, o := range s.binds[a.Port] {
			if (!reuse || !o.reuse || o.state == stListen) && !shared(c.Share, o.Share) && overlap(o.local.IP, o.V6Only, a.IP, c.V6Only) {
				return ErrAddrInUse
			}
		}
		for k, o := range s.tcp {
			if k.lport == a.Port && o.state != stTimeWait && !(reuse && o.reuse) && !shared(c.Share, o.Share) && overlap(o.local.IP, o.V6Only, a.IP, c.V6Only) {
				return ErrAddrInUse
			}
		}
	}
	c.local, c.bound, c.reuse = a, true, reuse
	s.binds[a.Port] = append(s.binds[a.Port], c)
	return nil
}

// Bind binds to a (port 0: ephemeral); reuse is SO_REUSEADDR.
func (c *TCPConn) Bind(a Addr, reuse bool) error {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	return c.bindLocked(a, reuse)
}

// Listen starts accepting connections.
func (c *TCPConn) Listen(backlog int) error {
	s := c.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if c.state != stClosed && c.state != stListen {
		return ErrInval
	}
	if !c.bound {
		if err := c.bindLocked(c.anyAddr(), false); err != nil {
			return err
		}
	}
	if backlog <= 0 || backlog > 4096 {
		backlog = defaultBacklog
	}
	c.backlog = backlog
	if c.state != stListen {
		for _, l := range s.listen[c.local.Port] {
			if !shared(l.Share, c.Share) && overlap(l.local.IP, l.V6Only, c.local.IP, c.V6Only) {
				return ErrAddrInUse
			}
		}
		c.state = stListen
		s.listen[c.local.Port] = append(s.listen[c.local.Port], c)
	}
	return nil
}

// Accept takes an established connection (ErrWouldBlock if none).
func (c *TCPConn) Accept() (*TCPConn, error) {
	s := c.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if c.state != stListen {
		return nil, ErrInval
	}
	if len(c.ready) == 0 {
		return nil, ErrWouldBlock
	}
	n := c.ready[0]
	c.ready = c.ready[1:]
	n.parent = nil
	return n, nil
}

func randU32() uint32 {
	var b [4]byte
	rand.Read(b[:])
	return binary.BigEndian.Uint32(b[:])
}

// Connect starts the handshake (ErrInProgress); the result shows in State
// and Err (SO_ERROR).
func (c *TCPConn) Connect(a Addr) error {
	s := c.s
	s.mu.Lock()
	defer s.unlock()
	switch c.state {
	case stSynSent:
		return ErrAlready
	case stEstablished, stCloseWait, stFinWait1, stFinWait2:
		return ErrIsConn
	case stListen:
		return ErrInval
	}
	if c.err != nil { // a previous attempt failed
		err := c.err
		c.err = nil
		return err
	}
	if !c.V6 && !a.IP.Is4() {
		return ErrInval
	}
	if c.V6Only && a.IP.Is4() {
		return ErrNetUnreach // an IPv4-mapped peer on an IPv6-only socket
	}
	src, e := s.srcFor(a.IP, c.way(c.local.IP))
	if e != nil {
		return e
	}
	if !c.bound {
		if err := c.bindLocked(c.anyAddr(), false); err != nil {
			return err
		}
	}
	if c.local.IP.IsZero() {
		c.local.IP = src
	}
	k := tcpKey{c.local.IP, c.local.Port, a.IP, a.Port}
	if s.tcp[k] != nil {
		return ErrAddrInUse
	}
	c.remote = a
	c.iss = randU32()
	c.sndUna, c.sndNxt = c.iss, c.iss+1
	c.state = stSynSent
	s.tcp[k] = c
	c.rtoAt = time.Now().Add(c.rto)
	c.send(c.iss, tcpSYN, nil, true)
	return ErrInProgress
}

// State helpers for the socket layer.
func (c *TCPConn) Connected() bool {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	return c.state >= stEstablished
}

// Pending returns and clears the socket error (SO_ERROR).
func (c *TCPConn) Pending() error {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	e := c.err
	c.err = nil
	return e
}

// Connecting reports a handshake in progress.
func (c *TCPConn) Connecting() bool {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	return c.state == stSynSent || c.state == stSynRcvd
}

// Ready returns readiness: readable (data, EOF, error, or a connection to
// accept), writable, hang-up.
func (c *TCPConn) Ready() (rd, wr, hup, errp bool) {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	if c.state == stListen {
		return len(c.ready) > 0, false, false, false
	}
	rd = c.rbuf.len() > 0 || c.finRcvd || c.err != nil || c.state == stClosed && c.remote.Port != 0
	wr = c.state == stEstablished || c.state == stCloseWait
	wr = wr && c.sendRoom() > max(c.smax-tcpBuf, 0)/4 && !c.finQueued || c.err != nil
	hup = c.state == stClosed && c.remote.Port != 0 || c.finRcvd && c.finQueued
	return rd, wr, hup, c.err != nil
}

// Ended: the peer sends no more.
func (c *TCPConn) Ended() bool {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	return c.finRcvd || c.state == stClosed && c.remote.Port != 0
}

// Write queues data (partial on a full buffer; ErrWouldBlock if none fits).
func (c *TCPConn) Write(b []byte) (int, error) {
	s := c.s
	s.mu.Lock()
	defer s.unlock()
	if c.err != nil {
		err := c.err
		c.err = nil
		return 0, err
	}
	switch c.state {
	case stEstablished, stCloseWait:
	case stSynSent, stSynRcvd:
		s.quiet = true
		return 0, ErrWouldBlock
	default: // never connected or closed: EPIPE (sk_stream_wait_connect)
		return 0, ErrPipe
	}
	if c.finQueued {
		return 0, ErrPipe
	}
	room := c.sendRoom()
	if room <= 0 {
		s.quiet = true
		return 0, ErrWouldBlock
	}
	n := min(room, len(b))
	c.sbuf.add(b[:n])
	c.output()
	return n, nil
}

// Read takes received data (0, nil at EOF; ErrWouldBlock if none yet).
func (c *TCPConn) Read(b []byte) (int, error) {
	s := c.s
	s.mu.Lock()
	defer s.unlock()
	if c.rbuf.len() == 0 {
		if c.err != nil {
			err := c.err
			c.err = nil
			return 0, err
		}
		if c.finRcvd || c.rdShut {
			return 0, nil
		}
		switch c.state {
		case stEstablished, stFinWait1, stFinWait2, stSynSent, stSynRcvd:
			s.quiet = true
			return 0, ErrWouldBlock
		}
		if c.remote.Port == 0 {
			return 0, ErrNotConn
		}
		return 0, nil
	}
	left := int(int32(c.edge - c.rcvNxt)) // what the peer may still send
	wasFull := c.room() < c.mss
	n := copy(b, c.rbuf.b)
	c.rbuf.drop(n)
	if c.taken += n; c.taken >= 2*max(c.rmax, tcpBuf) && c.rmax < tcpBufMost && !s.local(c.remote.IP) {
		c.rmax, c.taken = 2*max(c.rmax, tcpBuf), 0 // (a long way needs a large window)
	}
	if room, most := c.tell(c.room()), c.tell(max(c.rmax, tcpBuf)); room >= c.mss && (wasFull || left < most/2 && room-left >= most/4) { // window update
		c.send(c.sndNxt, tcpACK, nil, false)
	}
	return n, nil
}

// Shutdown: rd, wr as SHUT_RD/SHUT_WR.
func (c *TCPConn) Shutdown(rd, wr bool) error {
	s := c.s
	s.mu.Lock()
	defer s.unlock()
	if c.state < stEstablished && c.state != stListen {
		return ErrNotConn
	}
	if rd {
		c.rdShut = true
		c.rbuf = byteq{}
	}
	if wr && !c.finQueued && (c.state == stEstablished || c.state == stCloseWait) {
		c.finQueued = true
		c.output()
	}
	return nil
}

// Close releases the socket: a graceful FIN, or RST when unread data
// remains (RFC 2525 / Linux behaviour).
func (c *TCPConn) Close() {
	s := c.s
	s.mu.Lock()
	defer s.unlock()
	c.closed = true
	if l := slices.DeleteFunc(s.binds[c.local.Port], func(o *TCPConn) bool { return o == c }); len(l) > 0 {
		s.binds[c.local.Port] = l
	} else {
		delete(s.binds, c.local.Port)
	}
	switch c.state {
	case stListen:
		l := s.listen[c.local.Port]
		for i, o := range l {
			if o == c {
				s.listen[c.local.Port] = append(l[:i:i], l[i+1:]...)
			}
		}
		if len(s.listen[c.local.Port]) == 0 {
			delete(s.listen, c.local.Port)
		}
		for _, p := range append(c.pending, c.ready...) {
			p.reset()
		}
		c.state = stClosed
	case stSynSent:
		c.remove()
	case stSynRcvd, stEstablished, stCloseWait:
		if c.rbuf.len() > 0 {
			c.reset()
			return
		}
		c.finQueued = true
		c.output()
	}
}

func (c *TCPConn) key() tcpKey { return tcpKey{c.local.IP, c.local.Port, c.remote.IP, c.remote.Port} }

func (c *TCPConn) remove() {
	delete(c.s.tcp, c.key())
	c.state = stClosed
}

// reset sends RST and drops the connection.
func (c *TCPConn) reset() {
	if c.state >= stSynRcvd && c.state != stTimeWait {
		c.send(c.sndNxt, tcpRST|tcpACK, nil, false)
		c.s.Stats.TCPResets++
	}
	c.remove()
}

func (c *TCPConn) fail(err error) {
	if c.state == stClosed {
		return
	}
	c.err = err
	c.remove()
}

// send emits one segment.
func (c *TCPConn) send(seq uint32, flags byte, data []byte, mssOpt bool) {
	s := c.s
	hl := 20
	var there []byte
	if c.sack && len(data) == 0 && flags == tcpACK {
		there = c.held()
	}
	wsOpt := mssOpt && (flags&tcpACK == 0 || c.scaled) // in a SYN|ACK only as an answer
	if mssOpt {
		hl = 24
	}
	if wsOpt {
		hl = 28
	}
	sackOpt := mssOpt && (flags&tcpACK == 0 || c.sack)
	at := hl
	if sackOpt {
		hl += 4
	}
	hl += len(there)
	h := make([]byte, hl+len(data))
	binary.BigEndian.PutUint16(h[0:], c.local.Port)
	binary.BigEndian.PutUint16(h[2:], c.remote.Port)
	binary.BigEndian.PutUint32(h[4:], seq)
	if flags&tcpACK != 0 {
		binary.BigEndian.PutUint32(h[8:], c.rcvNxt)
	}
	h[12] = byte(hl/4) << 4
	h[13] = flags
	if flags&tcpACK != 0 {
		c.owes = 0
	}
	win := c.room()
	if win < 0 {
		win = 0
	}
	if c.scaled && flags&tcpSYN == 0 {
		win >>= tcpWScale
	}
	win = min(win, 65535)
	binary.BigEndian.PutUint16(h[14:], uint16(win))
	if c.scaled && flags&tcpSYN == 0 {
		win <<= tcpWScale
	}
	c.edge = c.rcvNxt + uint32(win)
	if wsOpt {
		h[24], h[25], h[26], h[27] = 1, 3, 3, tcpWScale
	}
	if sackOpt {
		h[at], h[at+1], h[at+2], h[at+3] = 1, 1, 4, 2
	}
	copy(h[at:], there)
	if mssOpt {
		h[20], h[21] = 2, 4
		binary.BigEndian.PutUint16(h[22:], uint16(c.maxMSS()))
	}
	copy(h[hl:], data)
	binary.BigEndian.PutUint16(h[16:], checksum(h, pseudo(c.local.IP, c.remote.IP, protoTCP, len(h))))
	s.tcpOut++
	if s.DropEvery > 0 && s.tcpOut%s.DropEvery == 0 && !s.local(c.remote.IP) {
		s.Stats.Dropped++ // test hook: this segment is "lost"
		return
	}
	s.ipOutput(c.local.IP, c.remote.IP, protoTCP, h, c, c.Way)
}

func seqLT(a, b uint32) bool  { return int32(a-b) < 0 }
func seqLEQ(a, b uint32) bool { return int32(a-b) <= 0 }

// output sends what the peer's window allows, then a FIN if queued.
func (c *TCPConn) output() {
	if c.blocked { // until Room, or the clock
		return
	}
	if c.state != stEstablished && c.state != stCloseWait && c.state != stFinWait1 && c.state != stClosing && c.state != stLastAck {
		return
	}
	for {
		inFlight := int(c.sndNxt - c.sndUna)
		if c.finSent {
			inFlight--
		}
		unsent := c.sbuf.len() - inFlight
		wnd := int(c.sndWnd) - inFlight
		if unsent <= 0 || wnd <= 0 {
			break
		}
		if c.corked && unsent < c.mss && !c.finQueued && time.Now().Before(c.corkUntil) {
			break // corked: only full segments go out
		}
		n := min(unsent, wnd, c.mss)
		c.s.busy = false
		c.send(c.sndNxt, tcpACK|tcpPSH, c.sbuf.b[inFlight:inFlight+n], false)
		if c.sndUna == c.sndNxt {
			c.rtoAt = time.Now().Add(c.rto)
		}
		c.sndNxt += uint32(n)
		if c.s.busy {
			c.blocked = true
			c.s.blocked = append(c.s.blocked, c)
			return
		}
	}
	inFlight := int(c.sndNxt - c.sndUna)
	if c.finQueued && !c.finSent && inFlight == c.sbuf.len() {
		c.send(c.sndNxt, tcpFIN|tcpACK, nil, false)
		if c.sndUna == c.sndNxt {
			c.rtoAt = time.Now().Add(c.rto)
		}
		c.sndNxt++
		c.finSent = true
		switch c.state {
		case stEstablished:
			c.state = stFinWait1
		case stCloseWait:
			c.state = stLastAck
		}
	}
	if c.sndWnd == 0 && c.sbuf.len() > inFlight && c.persistAt.IsZero() {
		c.persistAt = time.Now().Add(c.rto)
	}
}

// SetCork sets TCP_CORK; clearing it sends what was held.
func (c *TCPConn) SetCork(on bool) {
	s := c.s
	s.mu.Lock()
	defer s.unlock()
	c.corked = on
	if on {
		c.corkUntil = time.Now().Add(200 * time.Millisecond)
	} else {
		c.output()
	}
}

// Corked reports TCP_CORK.
func (c *TCPConn) Corked() bool { c.s.mu.Lock(); defer c.s.mu.Unlock(); return c.corked }

// Keep is how a connection that says nothing is asked whether the peer is
// still there: after Idle, then Every, and at most Count times (RFC 9293
// §3.8.4; the times are Linux's).
type Keep struct {
	On          bool
	Idle, Every time.Duration
	Count       int
}

// KeepDefault is what a new socket has.
var KeepDefault = Keep{Idle: 2 * time.Hour, Every: 75 * time.Second, Count: 9}

// SetKeep changes that.
func (c *TCPConn) SetKeep(f func(*Keep)) {
	c.s.mu.Lock()
	defer c.s.unlock()
	was := c.Keep.On
	if f(&c.Keep); c.Keep.On && !was {
		c.heard, c.probed = time.Now(), 0
	}
}

// KeepNow is how it is set.
func (c *TCPConn) KeepNow() Keep { c.s.mu.Lock(); defer c.s.mu.Unlock(); return c.Keep }

// keep sends a probe if it is time to; one without an answer to any is over.
// What is sent and not acknowledged is a question already.
func (c *TCPConn) keep(now time.Time) (over bool) {
	if !c.Keep.On || c.state < stEstablished || c.state == stTimeWait || c.sndUna != c.sndNxt || c.sbuf.len() > 0 || now.Sub(c.heard) < c.Keep.Idle {
		return false
	}
	if c.probed > 0 && now.Sub(c.probe) < c.Keep.Every {
		return false
	}
	if c.probed >= c.Keep.Count {
		c.send(c.sndNxt, tcpRST|tcpACK, nil, false)
		c.fail(ErrTimedOut)
		return true
	}
	c.probed++
	c.probe = now
	c.send(c.sndUna-1, tcpACK, nil, false) // a number that it has had: it has to answer
	return false
}

// tick runs the timers of c (s.mu held).
func (c *TCPConn) tick(now time.Time) {
	c.sbuf.idle()
	c.rbuf.idle()
	if c.corked && !now.Before(c.corkUntil) || c.blocked {
		c.blocked = false
		c.output() // the cork's 200 ms ceiling
	}
	switch {
	case c.state == stTimeWait:
		if now.After(c.twUntil) {
			c.remove()
		}
		return
	case c.state == stClosed || c.state == stListen:
		return
	}
	if !c.persistAt.IsZero() && now.After(c.persistAt) {
		inFlight := int(c.sndNxt - c.sndUna)
		if c.sndWnd == 0 && c.sbuf.len() > inFlight {
			// The window probe, as Linux sends it: a number that the peer has
			// had already, and no data. (A byte of data that it takes would
			// come again in the next segment, and not all bear that.)
			c.send(c.sndUna-1, tcpACK, nil, false)
			c.persistAt = now.Add(c.rto)
		} else {
			c.persistAt = time.Time{}
		}
	}
	if c.keep(now) || c.sndUna == c.sndNxt || now.Before(c.rtoAt) {
		return
	}
	c.retries++
	limit := maxRetries
	if c.state == stSynSent || c.state == stSynRcvd {
		limit = synRetries
	}
	if c.retries > limit {
		c.fail(ErrTimedOut)
		if c.state != stSynSent {
			c.s.Stats.TCPResets++
		}
		return
	}
	c.rto = min(c.rto*2, rtoMax)
	c.rtoAt = now.Add(c.rto)
	c.s.Stats.TCPRetransmits++
	switch c.state {
	case stSynSent:
		c.send(c.iss, tcpSYN, nil, true)
	case stSynRcvd:
		c.send(c.iss, tcpSYN|tcpACK, nil, true)
	default:
		// Resend the oldest unacknowledged segment only and recover the
		// rest by partial ACKs (RFC 6582), as Linux does after an RTO
		// (cwnd = 1): resending the whole window repeats the losses.
		c.recovering, c.recover, c.dupAcks = true, c.sndNxt, 0
		c.retransmitFirst()
	}
}

// retransmitFirst resends the segment at sndUna: data, or the FIN once all
// data is acknowledged.
func (c *TCPConn) retransmitFirst() {
	data := int(c.sndNxt - c.sndUna)
	if c.finSent {
		data--
	}
	if n := min(data, c.sbuf.len(), c.mss); n > 0 {
		c.send(c.sndUna, tcpACK|tcpPSH, c.sbuf.b[:n], false)
	} else if c.finSent {
		c.send(c.sndNxt-1, tcpFIN|tcpACK, nil, false)
	}
}

// PathMTU is the longest packet to the peer (IP_MTU).
func (c *TCPConn) PathMTU() (int, bool) {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	return c.s.mtuTo(c.remote.IP, c.Way), !c.remote.IP.IsZero() && c.state != stListen
}

// tcpGone: a packet of ours, which began with h, did not get through. Only a
// connection that is being made ends of that, as on Linux.
func (s *Stack) tcpGone(src, dst IP, h []byte, e error) {
	c := s.tcp[tcpKey{src, binary.BigEndian.Uint16(h), dst, binary.BigEndian.Uint16(h[2:])}]
	if c != nil && c.state == stSynSent && binary.BigEndian.Uint32(h[4:]) == c.iss {
		c.fail(e)
	}
}

func (s *Stack) tcpInput(src, dst IP, b []byte) {
	if len(b) < 20 {
		return
	}
	if checksum(b, pseudo(src, dst, protoTCP, len(b))) != 0 {
		s.Stats.BadChecksum++
		return
	}
	hl := int(b[12]>>4) * 4
	if hl < 20 || hl > len(b) {
		return
	}
	sp, dp := binary.BigEndian.Uint16(b[0:]), binary.BigEndian.Uint16(b[2:])
	seq, ack := binary.BigEndian.Uint32(b[4:]), binary.BigEndian.Uint32(b[8:])
	flags := b[13]
	wnd := uint32(binary.BigEndian.Uint16(b[14:]))
	mss, scale, sack := 536, -1, false
	for o := 20; o < hl; {
		switch b[o] {
		case 0:
			o = hl
		case 1:
			o++
		default:
			if o+1 >= hl || b[o+1] < 2 {
				o = hl
				break
			}
			if b[o] == 2 && b[o+1] == 4 && o+4 <= hl {
				mss = int(binary.BigEndian.Uint16(b[o+2:]))
			}
			if b[o] == 3 && b[o+1] == 3 && o+3 <= hl {
				scale = min(int(b[o+2]), 14)
			}
			sack = sack || b[o] == 4
			o += int(b[o+1])
		}
	}
	data := b[hl:]
	c := s.tcp[tcpKey{dst, dp, src, sp}]
	if c == nil {
		// A listener?
		// The best listener (Linux compute_score): a specific address over
		// a wildcard, and for IPv4 an AF_INET socket over a dual-stack one.
		var l *TCPConn
		best, n := -1, uint32(0)
		for _, x := range s.listen[dp] {
			if !accepts(x.local.IP, x.V6Only, dst) || !s.from(x.Dev) {
				continue
			}
			score := 0
			if !x.local.IP.IsZero() {
				score += 2
			}
			if dst.Is4() && !x.V6 {
				score++
			}
			switch {
			case score > best:
				l, best, n = x, score, 1
			case score == best && shared(l.Share, x.Share): // one of them, by the connection
				if n++; flow(src, sp, dst, dp)%n == 0 {
					l = x
				}
			case score == best:
				l = x
			}
		}
		if l != nil && flags&tcpSYN != 0 && flags&(tcpACK|tcpRST) == 0 {
			if len(l.pending)+len(l.ready) >= l.backlog {
				return // backlog full: the peer retries
			}
			n := &TCPConn{s: s, state: stSynRcvd, local: Addr{IP: dst, Port: dp}, remote: Addr{IP: src, Port: sp}, bound: true, reuse: l.reuse,
				parent: l, Keep: l.Keep, rto: rtoInit, irs: seq, rcvNxt: seq + 1, sndWnd: wnd, V6: l.V6, V6Only: l.V6Only, Way: l.Way, Share: l.Share}
			n.mss = min(max(mss, 64), n.maxMSS())
			n.setScale(scale)
			n.sack = sack
			n.iss = randU32()
			n.sndUna, n.sndNxt = n.iss, n.iss+1
			s.tcp[n.key()] = n
			l.pending = append(l.pending, n)
			n.rtoAt = time.Now().Add(n.rto)
			n.send(n.iss, tcpSYN|tcpACK, nil, true)
			return
		}
		if flags&tcpRST == 0 { // no socket: reset (RFC 9293 §3.10.7.1)
			r := &TCPConn{s: s, local: Addr{IP: dst, Port: dp}, remote: Addr{IP: src, Port: sp}}
			if flags&tcpACK != 0 {
				r.send(ack, tcpRST, nil, false)
			} else {
				r.rcvNxt = seq + uint32(len(data))
				if flags&tcpSYN != 0 {
					r.rcvNxt++
				}
				if flags&tcpFIN != 0 {
					r.rcvNxt++
				}
				r.send(0, tcpRST|tcpACK, nil, false)
			}
		}
		return
	}
	if c.scaled && flags&tcpSYN == 0 {
		wnd <<= c.sndScale
	}
	if c.state == stSynSent && flags&(tcpSYN|tcpACK) == tcpSYN|tcpACK && ack == c.iss+1 {
		c.setScale(scale)
		c.sack = sack
	}
	c.segment(seq, ack, flags, wnd, mss, data)
}

// setScale takes the window scale option of the peer's SYN (-1: none).
func (c *TCPConn) setScale(scale int) {
	if scale >= 0 {
		c.scaled, c.sndScale = true, uint8(scale)
	}
}

func (c *TCPConn) segment(seq, ack uint32, flags byte, wnd uint32, mss int, data []byte) {
	if c.probed = 0; c.Keep.On {
		c.heard = time.Now()
	}
	if c.state == stSynSent {
		if flags&tcpACK != 0 && ack != c.iss+1 {
			if flags&tcpRST == 0 {
				c.send(ack, tcpRST, nil, false)
			}
			return
		}
		if flags&tcpRST != 0 {
			if flags&tcpACK != 0 {
				c.fail(ErrConnRefused)
			}
			return
		}
		if flags&tcpSYN != 0 && flags&tcpACK != 0 {
			c.irs, c.rcvNxt = seq, seq+1
			c.sndUna, c.sndWnd = ack, wnd
			c.mss = min(max(mss, 64), c.maxMSS())
			c.state = stEstablished
			c.retries, c.rto = 0, rtoInit
			c.send(c.sndNxt, tcpACK, nil, false)
			c.output()
		}
		return
	}
	// Acceptability: in-window or a duplicate (re-ACK).
	if flags&tcpRST != 0 {
		if seq == c.rcvNxt || (seqLEQ(c.rcvNxt, seq) && seqLT(seq, c.rcvNxt+uint32(max(c.rmax, tcpBuf)))) {
			if c.state == stSynRcvd && c.parent != nil {
				c.dropPending()
				c.remove()
				return
			}
			c.fail(ErrConnReset)
		}
		return
	}
	if flags&tcpSYN != 0 && c.state != stSynRcvd {
		c.send(c.sndNxt, tcpACK, nil, false) // challenge ACK
		return
	}
	if flags&tcpACK == 0 {
		return
	}
	if c.state == stSynRcvd {
		if ack != c.iss+1 {
			c.send(ack, tcpRST, nil, false)
			return
		}
		c.sndUna, c.sndWnd = ack, wnd
		c.state = stEstablished
		c.retries, c.rto = 0, rtoInit
		if p := c.parent; p != nil {
			p.dropPendingConn(c)
			p.ready = append(p.ready, c)
		}
	}
	// ACK processing.
	if seqLT(c.sndUna, ack) && seqLEQ(ack, c.sndNxt) {
		acked := int(ack - c.sndUna)
		if c.finSent && ack == c.sndNxt {
			acked-- // the FIN's sequence number
		}
		if acked > c.sbuf.len() {
			acked = c.sbuf.len()
		}
		if c.near != nil {
			c.near.confirm(reachTime) // what we sent arrived: the neighbor is there
		}
		c.sbuf.drop(acked)
		c.sndUna = ack
		c.retries, c.rto = 0, max(rtoMin, c.rto/2)
		c.dupAcks = 0
		if c.sndUna != c.sndNxt {
			c.rtoAt = time.Now().Add(c.rto)
		}
		if c.recovering {
			if seqLT(ack, c.recover) {
				c.retransmitFirst() // partial ACK: the next hole
			} else {
				c.recovering = false
			}
		}
		if c.finSent && ack == c.sndNxt {
			switch c.state {
			case stFinWait1:
				c.state = stFinWait2
			case stClosing:
				c.enterTimeWait()
			case stLastAck:
				c.remove()
				return
			}
		}
	}
	if ack == c.sndUna && c.sndUna != c.sndNxt && len(data) == 0 && flags&(tcpSYN|tcpFIN) == 0 && wnd == c.sndWnd {
		// Duplicate ACK (RFC 5681 §2): the third one triggers fast
		// retransmit of the oldest segment.
		c.dupAcks++
		if c.dupAcks == 3 && !c.recovering {
			c.recovering, c.recover = true, c.sndNxt
			c.s.Stats.TCPRetransmits++
			c.retransmitFirst()
		}
	}
	c.sndWnd = wnd
	if wnd > 0 {
		c.persistAt = time.Time{}
	}
	if len(data) == 0 && flags&tcpFIN == 0 && seq == c.rcvNxt-1 {
		c.send(c.sndNxt, tcpACK, nil, false) // a window or keepalive probe
	}
	if len(data) > 0 && seqLT(seq, c.rcvNxt) && seqLT(c.rcvNxt, seq+uint32(len(data))) {
		data = data[c.rcvNxt-seq:] // partly old: keep the new tail
		seq = c.rcvNxt
	}
	if len(data) > 0 || flags&tcpFIN != 0 {
		if seq != c.rcvNxt {
			if len(data) > 0 && seqLT(c.rcvNxt, seq) && !c.finRcvd {
				c.holdOutOfOrder(seq, data)
			}
			c.dups++
			c.acknowledge(!c.sack || c.dups <= 3) // duplicate ACK for the gap: the first ones at once, they make the peer send again
			return
		}
		if len(data) > 0 && !c.finRcvd {
			room := c.room()
			n := min(room, len(data))
			if !c.rdShut {
				c.rbuf.add(data[:n])
			}
			c.rcvNxt += uint32(n)
			if n < len(data) { // did not fit: the rest is retransmitted
				c.send(c.sndNxt, tcpACK, nil, false)
				c.output()
				return
			}
			c.drainOutOfOrder()
		}
		if flags&tcpFIN != 0 && !c.finRcvd {
			c.finRcvd = true
			c.rcvNxt++
			switch c.state {
			case stEstablished:
				c.state = stCloseWait
			case stFinWait1:
				c.state = stClosing
			case stFinWait2:
				c.enterTimeWait()
			}
		}
		if len(c.ooo) == 0 {
			c.dups = 0
		}
		c.acknowledge(flags&tcpFIN != 0 || len(c.ooo) != 0 && !c.sack)
	}
	c.output()
}

// acknowledge says what has come: now, or once for all that come together.
func (c *TCPConn) acknowledge(now bool) {
	s := c.s
	if c.owes++; now || !s.batch || c.owes >= ackEvery || s.local(c.remote.IP) {
		c.send(c.sndNxt, tcpACK, nil, false)
	} else if c.owes == 1 {
		s.ackDue = append(s.ackDue, c)
	}
}

// holdOutOfOrder keeps data that starts after rcvNxt, if it lies within
// the advertised window (the bytes are counted against the receive
// buffer, so the window still bounds memory).
func (c *TCPConn) holdOutOfOrder(seq uint32, data []byte) {
	held := 0
	for _, o := range c.ooo {
		if o.seq == seq {
			return // already held
		}
		held += len(o.data)
	}
	end := int(seq-c.rcvNxt) + len(data)
	if end > c.room() || held+len(data) > c.room() {
		return // beyond the window: dropped, the peer retransmits
	}
	i := 0
	for i < len(c.ooo) && seqLT(c.ooo[i].seq, seq) {
		i++
	}
	c.ooo = append(c.ooo, oooSeg{})
	copy(c.ooo[i+1:], c.ooo[i:])
	c.ooo[i] = oooSeg{seq, append([]byte(nil), data...)}
	c.newest = seq
}

// held is the option that says what has come after the gap: up to four
// pieces, first the one that has just grown (RFC 2018).
func (c *TCPConn) held() []byte {
	if len(c.ooo) == 0 {
		return nil
	}
	b := []byte{1, 1, 5, 2}
	add := func(from, to uint32) {
		if b[3] < 2+4*8 {
			b = binary.BigEndian.AppendUint32(binary.BigEndian.AppendUint32(b, from), to)
			b[3] += 8
		}
	}
	for _, first := range []bool{true, false} {
		for i := 0; i < len(c.ooo); {
			from, to, new := c.ooo[i].seq, c.ooo[i].seq, false
			for ; i < len(c.ooo) && seqLEQ(c.ooo[i].seq, to); i++ {
				new = new || c.ooo[i].seq == c.newest
				if end := c.ooo[i].seq + uint32(len(c.ooo[i].data)); seqLT(to, end) {
					to = end
				}
			}
			if new == first {
				add(from, to)
			}
		}
	}
	return b
}

// drainOutOfOrder appends held data that has become in order.
func (c *TCPConn) drainOutOfOrder() {
	for len(c.ooo) > 0 {
		o := c.ooo[0]
		end := o.seq + uint32(len(o.data))
		if seqLT(c.rcvNxt, o.seq) {
			return // still a gap
		}
		c.ooo = c.ooo[1:]
		if !seqLT(c.rcvNxt, end) {
			continue // entirely old
		}
		d := o.data[c.rcvNxt-o.seq:]
		n := min(c.room(), len(d))
		if !c.rdShut {
			c.rbuf.add(d[:n])
		}
		c.rcvNxt += uint32(n)
		if n < len(d) {
			c.ooo = nil // no room: the peer retransmits from rcvNxt
			return
		}
	}
}

func (c *TCPConn) enterTimeWait() {
	c.state = stTimeWait
	c.twUntil = time.Now().Add(timeWaitDur)
}

func (c *TCPConn) dropPending() {
	if c.parent != nil {
		c.parent.dropPendingConn(c)
	}
}

func (p *TCPConn) dropPendingConn(c *TCPConn) {
	for i, x := range p.pending {
		if x == c {
			p.pending = append(p.pending[:i:i], p.pending[i+1:]...)
			return
		}
	}
}

// Addresses for getsockname / getpeername.
func (c *TCPConn) LocalAddr() Addr { c.s.mu.Lock(); defer c.s.mu.Unlock(); return c.local }
func (c *TCPConn) PeerAddr() (Addr, bool) {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	return c.remote, c.state >= stSynRcvd && c.state != stClosed
}

// Listening reports whether c is a listening socket.
func (c *TCPConn) Listening() bool { c.s.mu.Lock(); defer c.s.mu.Unlock(); return c.state == stListen }

// Queued is the number of received bytes not yet read (FIONREAD/SIOCINQ).
func (c *TCPConn) Queued() int {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	return c.rbuf.len()
}

// Unacked is the number of bytes sent, or to be sent, that the other side has
// not acknowledged (SIOCOUTQ).
func (c *TCPConn) Unacked() int {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	return c.sbuf.len()
}

// SetV6Only sets IPV6_V6ONLY; EINVAL once the socket is bound (Linux).
func (c *TCPConn) SetV6Only(on bool) error {
	c.s.mu.Lock()
	defer c.s.mu.Unlock()
	if c.bound {
		return ErrInval
	}
	c.V6Only = on
	return nil
}
