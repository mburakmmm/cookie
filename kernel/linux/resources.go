package linux

import (
	"fmt"
	"io"

	"cookie/shim"
)

// Resource accounting for leak tests (M07H): the standard Linux counters
// /proc/sys/fs/file-nr and /proc/sys/kernel/pty/{nr,max} with real values,
// and the kernel's own resource report printed at power-off ([res] lines).

// liveFilesLocked: the open file descriptions reachable from descriptor
// tables (shared tables and dup'ed descriptions counted once).
func (k *Kernel) liveFilesLocked() map[*openFile]bool {
	seen := map[*fdTable]bool{}
	files := map[*openFile]bool{}
	for _, p := range k.procs {
		if p.fds == nil || seen[p.fds] {
			continue
		}
		seen[p.fds] = true
		for _, e := range p.fds.fd {
			files[e.f] = true
		}
	}
	return files
}

func (k *Kernel) ptysInUse() int {
	n := 0
	for _, p := range k.ptys {
		if p != nil {
			n++
		}
	}
	return n
}

// file-nr: allocated descriptions, 0 (unused: always 0 since 2.6), file-max
// (no system-wide limit is imposed here: LONG_MAX).
func procFileNr(k *Kernel, p *Process) string {
	return fmt.Sprintf("%d\t0\t9223372036854775807\n", len(k.liveFilesLocked()))
}

// ResourceReport prints what the kernel still holds.
func (k *Kernel) ResourceReport(w io.Writer) {
	k.mu.Lock()
	defer k.mu.Unlock()
	procs, zombies, threads := 0, 0, 0
	for _, p := range k.procs {
		procs++
		if p.zombie {
			zombies++
		}
		threads += len(p.threads)
	}
	shm := 0
	for _, p := range k.procs {
		if p.mm != nil {
			shm += len(p.mm.shm)
		}
	}
	us := shim.ReadUserStats()
	tcp, udp, pkt := 0, 0, 0
	if k.net != nil {
		tcp, udp, pkt = k.net.Counts()
	}
	fmt.Fprintf(w, "[res] procs=%d zombies=%d threads=%d user_tasks=%d user_pages=%d shared_pages=%d files=%d ptys=%d\n",
		procs, zombies, threads, us.Tasks, us.Pages, us.SharedPages, len(k.liveFilesLocked()), k.ptysInUse())
	fmt.Fprintf(w, "[res] futex_keys=%d async=%d netlink=%d tcp=%d udp=%d packet=%d shm_maps=%d devpts=%d\n",
		len(k.futex), len(k.async), len(k.nl.socks), tcp, udp, pkt, shm, len(k.devpts))
	fmt.Fprintf(w, "[res] page_cache=%d evicted=%d free_frames=%d mounts=%d\n",
		k.pc.pages, k.pc.evicted, shim.FreeFrames(), len(k.mounts))
}
