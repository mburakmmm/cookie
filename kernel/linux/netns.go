package linux

import knet "cookie/kernel/net"

// netNS is a network namespace: a network stack, with names and rules of its
// own. New ones have lo only: a card stays in the first, and there are no
// pairs of virtual cards (veth) or bridges.
type netNS struct {
	nsBase
	*knet.Stack
	k        *Kernel
	nic      bool // there is an eth0
	loAddr   bool // 127.0.0.1/8 on lo (added, or lo brought up: as Linux)
	gwMetric uint32
	lastAuto uint32 // unixAutobind
	abstract map[string]*unixSock
	socks    int // open sockets: they keep it
	tuns     []*tunDev
	def6     knet.Conf6 // net.ipv6.conf.default
	all6     bool       // conf.all.disable_ipv6
	own6     bool       // eth0 has a stable_secret of its own
}

func (k *Kernel) newNetNS(b nsBase) *netNS {
	n := &netNS{nsBase: b, k: k, Stack: knet.New(nil, [6]byte{}), abstract: map[string]*unixSock{}}
	go k.netEvents(n)
	k.liveNS = append(k.liveNS, n)
	return n
}

// netw is the one that t is in.
func (t *Thread) netw(k *Kernel) *netNS {
	if n := t.nss().net; n != nil {
		return n
	}
	return k.net
}

func (p *Process) netw(k *Kernel) *netNS {
	if n := p.nss().net; n != nil {
		return n
	}
	return k.net
}
