// Package disks gives the kernel the disks inside a PC: NVMe and SATA.
// They hold what was on the machine before Cookie came, so they are
// read-only until somebody says otherwise: the boot argument cookie.disks=rw
// for all of them, root with the ioctl BLKROSET for one (the installation
// wizard does, when the user has allowed it), or a root file system that the
// wizard put there and that the kernel runs from (linux.MountRoot).
package disks

import (
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"

	"cookie/kernel/ahci"
	"cookie/kernel/linux"
	"cookie/kernel/nvme"
)

var errReadOnly = errors.New("this disk of the machine is read-only: nobody has allowed writing")

// guarded refuses every write before a driver sees it, until it is unlocked.
type guarded struct {
	linux.BlockDevice
	log      io.Writer
	name     string
	unlocked atomic.Bool
}

func (g *guarded) IsReadOnly() bool {
	if !g.unlocked.Load() {
		return true
	}
	r, ok := g.BlockDevice.(interface{ IsReadOnly() bool })
	return ok && r.IsReadOnly()
}

// Unlock allows writing, for as long as the kernel runs.
func (g *guarded) Unlock(why string) {
	if !g.unlocked.Swap(true) {
		fmt.Fprintf(g.log, "[disks] %s: writing is allowed now (%s)\n", g.name, why)
	}
}

func (g *guarded) WriteAt(b []byte, off int64) error {
	if !g.unlocked.Load() {
		return errReadOnly
	}
	return g.BlockDevice.WriteAt(b, off)
}

func (g *guarded) Flush() error {
	if !g.unlocked.Load() {
		return nil // (nothing was written)
	}
	return g.BlockDevice.Flush()
}

// Attach starts the drivers and registers what they find, before the first
// process. limit is for one command (0: the drivers' own). What it returns
// is called when the machine is about to lose its power.
func Attach(k *linux.Kernel, log io.Writer, writable bool, limit time.Duration) (shutdown func()) {
	var stop []func()
	add := func(d linux.BlockDevice, gone <-chan struct{}, register func(linux.BlockDevice, linux.DiskInfo) string, info linux.DiskInfo) {
		if !writable {
			g := &guarded{BlockDevice: d, log: log}
			d = g
			g.name = register(d, info)
			fmt.Fprintf(log, "[disks] %s: read-only (cookie.disks=rw allows writing)\n", g.name)
		} else {
			register(d, info)
		}
		go func() {
			<-gone
			k.RemoveDisk(d)
		}()
	}
	for _, p := range ahci.Start(log) {
		k.UseDriver("ahci", ahci.Version)
		p.SetLimit(limit)
		add(p, p.Gone, k.AddSCSIDisk, linux.DiskInfo{Path: p.Path, Vendor: "ATA", Model: p.Model, Rev: p.Revision})
		stop = append(stop, p.Shutdown)
	}
	for i, c := range nvme.Start(log) {
		k.UseDriver("nvme", nvme.Version)
		c.SetLimit(limit)
		for _, d := range c.Disks {
			add(d, c.Gone, func(b linux.BlockDevice, info linux.DiskInfo) string { return k.AddNVMeDisk(b, i, int(d.NS), info) },
				linux.DiskInfo{Path: c.Path, Model: c.Model, Serial: c.Serial, Rev: c.Revision})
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
