package linux

import (
	"runtime"

	"cookie/shim"
)

// membarrier(2), Linux 6.12 semantics without rseq (Cookie has no rseq,
// so the RSEQ commands are refused as on a kernel without CONFIG_RSEQ).
// Expedited commands interrupt every other CPU running a user thread of
// the target address space and wait until each has entered the kernel
// (shim.MembarrierStart / MembarrierPending), which orders that thread's
// memory accesses around the call as a full barrier would. The
// non-expedited GLOBAL command is served the same way across all user
// threads: every CPU that runs user code passes through the kernel, the
// same guarantee as Linux's RCU grace period (synchronize_rcu).

const (
	mbQuery                    = 0
	mbGlobal                   = 1 << 0
	mbGlobalExpedited          = 1 << 1
	mbRegisterGlobalExpedited  = 1 << 2
	mbPrivateExpedited         = 1 << 3
	mbRegisterPrivateExpedited = 1 << 4
	mbPrivateExpeditedSyncCore = 1 << 5
	mbRegisterPrivateSyncCore  = 1 << 6
	mbGetRegistrations         = 1 << 9
	mbSupported                = mbGlobal | mbGlobalExpedited | mbRegisterGlobalExpedited | mbPrivateExpedited |
		mbRegisterPrivateExpedited | mbPrivateExpeditedSyncCore | mbRegisterPrivateSyncCore | mbGetRegistrations
)

func (k *Kernel) sysMembarrier(t *Thread, cmd int, flags uint32) int64 {
	if flags != 0 {
		return -EINVAL // MEMBARRIER_CMD_FLAG_CPU is for the RSEQ command only
	}
	m := t.p.mm
	switch cmd {
	case mbQuery:
		return mbSupported
	case mbGetRegistrations:
		return int64(m.membarrier)
	case mbRegisterGlobalExpedited, mbRegisterPrivateExpedited, mbRegisterPrivateSyncCore:
		m.membarrier |= uint32(cmd)
		return 0
	case mbGlobal, mbGlobalExpedited:
		k.membarrierLocked(-1) // GLOBAL_EXPEDITED: a superset of the registered processes' CPUs
		return 0
	case mbPrivateExpedited, mbPrivateExpeditedSyncCore:
		if m.membarrier&uint32(cmd<<1) == 0 {
			return -EPERM // not registered
		}
		// Exception entry and return are context synchronising on arm64, so
		// the same interruption also serialises the instruction stream
		// (SYNC_CORE).
		k.membarrierLocked(m.id)
		return 0
	}
	return -EINVAL
}

// membarrierLocked interrupts the CPUs running user threads of mm (any
// mm if mm < 0) and waits until each has entered the kernel. k.mu is
// released while waiting: the interrupted CPUs need only the shim lock.
func (k *Kernel) membarrierLocked(mm int) {
	var snap [shim.MaxCPUs]uint64
	mask := shim.MembarrierStart(mm, &snap)
	if mask == 0 {
		return
	}
	k.mu.Unlock()
	for mask != 0 {
		runtime.Gosched()
		mask = shim.MembarrierPending(mask, &snap)
	}
	k.mu.Lock()
}
