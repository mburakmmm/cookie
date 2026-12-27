// Package disks gives the kernel the disks inside a PC: NVMe and SATA.
// They hold what was on the machine before Cookie came, so they are
// read-only unless the boot argument cookie.disks=rw says otherwise; an
// installed system has it in its boot entry.
package disks

import (
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"cookie/kernel/ahci"
	"cookie/kernel/linux"
	"cookie/kernel/nvme"
)

var errReadOnly = errors.New("the machine's own disks are read-only without the boot argument cookie.disks=rw")

// guarded refuses every write before a driver sees it.
type guarded struct{ linux.BlockDevice }

func (guarded) IsReadOnly() bool            { return true }
func (guarded) WriteAt([]byte, int64) error { return errReadOnly }
func (guarded) Flush() error                { return nil }

// Attach starts the drivers and registers what they find, before the first
// process. limit is for one command (0: the drivers' own). What it returns
// is called when the machine is about to lose its power.
func Attach(k *linux.Kernel, log io.Writer, writable bool, limit time.Duration) (shutdown func()) {
	var stop []func()
	add := func(d linux.BlockDevice, gone <-chan struct{}, register func(linux.BlockDevice) string) {
		if !writable {
			d = guarded{d}
		}
		name := register(d)
		if !writable {
			fmt.Fprintf(log, "[disks] %s: read-only (cookie.disks=rw allows writing)\n", name)
		}
		go func() {
			<-gone
			k.RemoveDisk(d)
		}()
	}
	for _, p := range ahci.Start(log) {
		p.SetLimit(limit)
		add(p, p.Gone, k.AddSCSIDisk)
		stop = append(stop, p.Shutdown)
	}
	for i, c := range nvme.Start(log) {
		c.SetLimit(limit)
		for _, d := range c.Disks {
			add(d, c.Gone, func(b linux.BlockDevice) string { return k.AddNVMeDisk(b, i, int(d.NS)) })
		}
		stop = append(stop, c.Shutdown)
	}
	return func() {
		var w sync.WaitGroup
		for _, f := range stop {
			w.Go(f)
		}
		w.Wait()
	}
}
