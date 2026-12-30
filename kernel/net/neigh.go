package net

import (
	"encoding/binary"
	"time"
)

// Neighbors: who has which address on the card's network, for IPv4 (ARP) and
// IPv6 (Neighbor Discovery). Both forget and check as RFC 4861 7.3 says: a
// neighbor is reachable for some time after it answered or TCP got on; then,
// when it is used, it gets a while to be confirmed, and is asked by itself
// three times. One that does not answer is forgotten.

const (
	reachTime   = 30 * time.Second // base_reachable_time (Linux varies it by half)
	delayProbe  = 5 * time.Second  // delay_first_probe_time
	unicastAsks = 3
	mostNeigh   = 1024 // gc_thresh3
	waitFrames  = 64   // packets that wait for one neighbor
)

type neigh struct {
	mac    [6]byte
	good   time.Time // reachable until then
	used   time.Time // the last packet to it
	ask    time.Time // when it is asked next; zero: not being checked
	asks   int
	router bool
}

type neighbors map[IP]*neigh

// out gives where a packet to ip goes, and begins to check a neighbor that
// was not heard for long.
func (t neighbors) out(ip IP) *neigh {
	n := t[ip]
	if n == nil {
		return nil
	}
	now := time.Now()
	n.used = now
	if n.ask.IsZero() && now.After(n.good) {
		n.ask, n.asks = now.Add(delayProbe), 0
	}
	return n
}

// set notes the address of a neighbor. sure: it answered us; else it only
// said so, and is checked when it is used.
func (t neighbors) set(ip IP, mac [6]byte, sure bool, reach time.Duration) *neigh {
	n := t[ip]
	if n == nil {
		if len(t) >= mostNeigh {
			t.forget()
		}
		n = &neigh{used: time.Now()}
		t[ip] = n
	}
	if n.mac != mac {
		n.mac, n.good = mac, time.Time{}
	}
	if sure {
		n.confirm(reach)
	}
	return n
}

// forget takes the one out that was not used for the longest time.
func (t neighbors) forget() {
	var old IP
	var o *neigh
	for ip, n := range t {
		if o == nil || n.used.Before(o.used) {
			old, o = ip, n
		}
	}
	delete(t, old)
}

func (n *neigh) confirm(reach time.Duration) {
	n.good, n.ask, n.asks = time.Now().Add(reach), time.Time{}, 0
}

// tick asks those that are to be asked, and gives those up that say nothing.
func (t neighbors) tick(now time.Time, again time.Duration, ask func(IP, *neigh), lost func(IP)) {
	for ip, n := range t {
		switch {
		case n.ask.IsZero() || now.Before(n.ask):
		case n.asks >= unicastAsks:
			delete(t, ip)
			lost(ip)
		default:
			n.asks++
			n.ask = now.Add(again)
			ask(ip, n)
		}
	}
}

// arpAsk asks a neighbor by itself.
func (s *Stack) arpAsk(ip IP, n *neigh) { s.arpTo(ip, n.mac) }

func (s *Stack) arpTo(ip IP, to [6]byte) {
	r := make([]byte, 28)
	binary.BigEndian.PutUint16(r[0:], 1)
	binary.BigEndian.PutUint16(r[2:], ethIPv4)
	r[4], r[5] = 6, 4
	binary.BigEndian.PutUint16(r[6:], 1)
	ours, target := s.ip.As4(), ip.As4()
	copy(r[8:], s.MAC[:])
	copy(r[14:], ours[:])
	copy(r[24:], target[:])
	s.Stats.ARPRequests++
	s.sendEth(to, ethARP, r)
}

// wait keeps p until ip's neighbor is known; first: it has to be asked.
func (w *arpPending) wait(p []byte, conn *TCPConn) {
	if len(w.frames) < waitFrames {
		w.frames = append(w.frames, p)
	}
	if conn != nil {
		w.conns = append(w.conns, conn)
	}
}

// --- what is known of the way to an address ------------------------------------------

const (
	excTime = 10 * time.Minute // mtu_expires
	mostExc = 1024
	minMTU4 = 552 // min_pmtu
)

// exception is what routers told us of one destination.
type exception struct {
	mtu   int // 0: as the route's
	hop   IP  // another next hop (ICMPv6 redirect); Any6: the route's
	until time.Time
}

func (s *Stack) exception(dst IP) *exception {
	x := s.exc[dst]
	if x != nil && time.Now().After(x.until) {
		delete(s.exc, dst)
		return nil
	}
	return x
}

func (s *Stack) except(dst IP) *exception {
	x := s.exception(dst)
	if x == nil {
		if len(s.exc) >= mostExc {
			for ip := range s.exc { // any
				delete(s.exc, ip)
				break
			}
		}
		x = &exception{}
		s.exc[dst] = x
	}
	x.until = time.Now().Add(excTime)
	return x
}

// tooBig: a router could not send on a packet of ours, src to dst, which began
// with the header h of proto. A stranger could say so too, so there must be
// a connection that the packet fits to.
func (s *Stack) tooBig(src, dst IP, proto byte, h []byte, n int) {
	if len(h) < 8 {
		return
	}
	sp, dp := binary.BigEndian.Uint16(h), binary.BigEndian.Uint16(h[2:])
	var c *TCPConn
	known := false
	switch proto {
	case protoTCP:
		c = s.tcp[tcpKey{src, sp, dst, dp}]
		seq := binary.BigEndian.Uint32(h[4:])
		known = c != nil && seqLEQ(c.sndUna, seq) && seqLT(seq, c.sndNxt)
	case protoUDP:
		for _, u := range s.udp[sp] {
			known = known || (u.local.IP == src || u.local.IP.IsZero()) && (!u.conn || u.peer == Addr{IP: dst, Port: dp})
		}
	}
	if !known {
		return
	}
	if dst.Is4() {
		n = max(n, minMTU4)
	} else if n < mtu6 {
		return // no router may say so (RFC 8201)
	}
	if n >= s.mtuTo(dst, Way{}) && (c == nil || n >= s.mtuTo(dst, c.Way)) {
		return
	}
	s.except(dst).mtu = n
	for _, c := range s.tcp {
		if c.remote.IP == dst && c.sndUna != c.sndNxt || c.remote.IP == dst && c.state == stEstablished {
			c.shrink()
		}
	}
}

// shrink sends what is under way again, in segments that fit now.
func (c *TCPConn) shrink() {
	if c.state == stSynSent || c.state == stSynRcvd || c.state == stListen || c.mss <= c.maxMSS() {
		return
	}
	c.mss = c.maxMSS()
	n := int(c.sndNxt - c.sndUna)
	if c.finSent {
		n--
	}
	n = min(n, c.sbuf.len())
	if n <= 0 {
		return
	}
	c.s.Stats.TCPRetransmits++
	c.rtoAt = time.Now().Add(c.rto)
	for at := 0; at < n; at += c.mss {
		c.send(c.sndUna+uint32(at), tcpACK|tcpPSH, c.sbuf.b[at:min(n, at+c.mss)], false)
	}
	if c.finSent {
		c.send(c.sndNxt-1, tcpFIN|tcpACK, nil, false)
	}
}

// icmpMay: errors are sent at most icmpBurst at once and icmpRate in a second.
func (s *Stack) icmpMay(src, dst IP) bool {
	if src.IsZero() || src.isMulticast6() || src.Is4() && src.As4()[0] >= 224 || dst == bcast4 || dst.Is4() && dst.As4()[0]>>4 == 14 {
		return false
	}
	now := time.Now()
	if s.icmpLeft = min(icmpBurst, s.icmpLeft+now.Sub(s.icmpAt).Seconds()*icmpRate); s.icmpLeft < 1 {
		return false
	}
	s.icmpLeft--
	s.icmpAt = now
	return true
}

// complain sends an ICMP error for the packet p, from src to dst.
func (s *Stack) complain(src, dst IP, p []byte, kind, code byte, info uint32) {
	if !s.icmpMay(src, dst) {
		return
	}
	if src.Is4() {
		m := append([]byte{kind, code, 0, 0, 0, 0, 0, 0}, p[:min(len(p), 576-28)]...)
		binary.BigEndian.PutUint32(m[4:], info)
		binary.BigEndian.PutUint16(m[2:], checksum(m, 0))
		s.ip4Reply(dst, src, 0, m)
		return
	}
	m := append([]byte{kind, code, 0, 0, 0, 0, 0, 0}, p[:min(len(p), mtu6-48)]...)
	binary.BigEndian.PutUint32(m[4:], info)
	if dst.isMulticast6() {
		var e error
		if dst, e = s.srcFor(src, Way{}); e != nil {
			return
		}
	}
	s.icmp6Send(dst, src, m, 0)
}
