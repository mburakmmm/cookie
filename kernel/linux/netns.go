package linux

import knet "cookie/kernel/net"

// netNS is a network namespace: a network stack of its own.
type netNS struct {
	nsBase
	st *knet.Stack
}

func (k *Kernel) newNetNS(b nsBase) *netNS {
	n := &netNS{nsBase: b, st: knet.New(nil, [6]byte{})}
	k.liveNS = append(k.liveNS, n)
	return n
}

func (n *netNS) close() {}
