package linux

type cgroupNS struct{ nsBase }

func (k *Kernel) newCgroupNS(p *Process, b nsBase) *cgroupNS { return &cgroupNS{b} }
