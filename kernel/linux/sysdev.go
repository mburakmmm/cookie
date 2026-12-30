package linux

import (
	"fmt"
	"path"
	"slices"
	"strings"
)

// The devices of the machine as programs see them: directories below
// /sys/devices, links to them in /sys/bus, /sys/class, /sys/block and
// /sys/dev, and a message (uevent) on the netlink group of the kernel when
// one comes or goes, as on Linux. A subset: files only for what the drivers
// know, nearly all of them read-only (nothing can be bound or triggered).

// sysNoDev instead of a file's text: there is no value now.
const sysNoDev = "\x00ENODEV"
const sysIO = "\x00EIO"

// genErr is what reading a generated file with this text fails with, 0: nothing.
func genErr(s string) int64 {
	switch s {
	case netAttrErr:
		return EINVAL
	case sysIO:
		return EIO
	case sysNoDev:
		return ENODEV
	}
	return 0
}

// sysEmpty from a Live: there is a file, with nothing in it.
const sysEmpty = "\x00EMPTY"

// SysDevice is one that a driver tells of.
type SysDevice struct {
	Path   []string          // below /sys/devices
	Bus    string            // "pci", "usb", "scsi"... or Class
	Class  string            // "block", "nvme"
	Driver string            // of a bus
	Attrs  map[string]string // small files
	Env    []string          // of its uevents, besides the usual ones

	Live    map[string]func() string // files whose text changes; "": reading fails with ENODEV
	EnvLive func() []string          // variables that change

	Store map[string]func(s string) int64 // those of Live that can be written: 0, or a negative errno

	links map[string]string // to places below /sys
}

func (d *SysDevice) name() string    { return d.Path[len(d.Path)-1] }
func (d *SysDevice) devpath() string { return "devices/" + strings.Join(d.Path, "/") }

func (d *SysDevice) subsystem() string {
	if d.Bus != "" {
		return "bus/" + d.Bus
	}
	return "class/" + d.Class
}

func (d *SysDevice) env() []string {
	l := slices.Clip(d.Env)
	if d.Driver != "" {
		l = append(l, "DRIVER="+d.Driver)
	}
	if d.EnvLive != nil {
		l = append(l, d.EnvLive()...)
	}
	return l
}

// DeviceChanged tells the programs that a device is not as it was.
func (k *Kernel) DeviceChanged(p []string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if i := k.sysFind(p); i >= 0 {
		k.uevent("change", k.sysDevs[i])
		k.anyChangedLocked()
	}
}

// AddDevice makes a device known. The name of a device is its last path
// component; attributes may be the device's own words, so they are cleaned.
func (k *Kernel) AddDevice(d SysDevice) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.sysAdd(&d)
	k.anyChangedLocked()
}

// RemoveDevice takes a device away, after all that is below it.
func (k *Kernel) RemoveDevice(p []string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.sysRemove(p)
	k.anyChangedLocked()
}

func (k *Kernel) sysFind(p []string) int {
	return slices.IndexFunc(k.sysDevs, func(d *SysDevice) bool { return slices.Equal(d.Path, p) })
}

func (k *Kernel) sysAdd(d *SysDevice) {
	if len(d.Path) == 0 || k.sysFind(d.Path) >= 0 {
		return
	}
	for n, v := range d.Attrs {
		d.Attrs[n] = oneLine(v)
	}
	for i := range d.Env {
		d.Env[i] = oneLine(d.Env[i])
	}
	k.sysDevs = append(k.sysDevs, d)
	k.eachSys(func(root *inode) { k.sysShow(root, d) })
	k.uevent("add", d)
}

func (k *Kernel) sysRemove(p []string) {
	for i := len(k.sysDevs) - 1; i >= 0; i-- { // (what is below came later)
		d := k.sysDevs[i]
		if len(d.Path) < len(p) || !slices.Equal(d.Path[:len(p)], p) {
			continue
		}
		k.sysDevs = slices.Delete(k.sysDevs, i, i+1)
		k.eachSys(func(root *inode) { k.sysHide(root, d) })
		k.uevent("remove", d)
	}
}

// oneLine: a device cannot add lines or variables of its own.
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if r < ' ' || r == 0x7f {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
}

// eachSys runs f for every mounted sysfs (each has its own tree).
func (k *Kernel) eachSys(f func(root *inode)) {
	var done []*inode
	for _, m := range k.mounts {
		if m.fstype == "sysfs" && m.root.ents["devices"] != nil && !slices.Contains(done, m.root) {
			done = append(done, m.root)
			f(m.root)
		}
	}
}

// sysDir is the directory p below root, made if there is none.
func (k *Kernel) sysDir(root *inode, p ...string) *inode {
	for _, n := range p {
		c := root.ents[n]
		if c == nil {
			c = k.staticDir(nil)
			k.fs.link(root, n, c)
		}
		root = c
	}
	return root
}

func (k *Kernel) sysPut(dir *inode, name string, i *inode) {
	if dir.ents[name] == nil {
		k.fs.link(dir, name, i)
	}
}

// sysPlaces are the directories with a link to d, and the name of it there.
func (d *SysDevice) places() [][2]string {
	l := [][2]string{{d.subsystem(), d.name()}}
	if d.Bus != "" {
		l[0][0] += "/devices"
		if d.Driver != "" {
			l = append(l, [2]string{d.subsystem() + "/drivers/" + d.Driver, d.name()})
		}
	}
	if d.Class == "block" {
		if d.Live["partition"] == nil {
			l = append(l, [2]string{"block", d.name()})
		}
		l = append(l, [2]string{"dev/block", d.Attrs["dev"]})
	} else if d.Attrs["dev"] != "" {
		l = append(l, [2]string{"dev/char", d.Attrs["dev"]})
	}
	return l
}

func (k *Kernel) sysShow(root *inode, d *SysDevice) {
	dir := k.sysDir(root, append([]string{"devices"}, d.Path...)...)
	link := func(from *inode, at, name, to string) { // at: the directory's place below /sys
		up, down := strings.Split(at, "/"), strings.Split(to, "/")
		for len(up) > 0 && len(down) > 1 && up[0] == down[0] {
			up, down = up[1:], down[1:]
		}
		s := strings.Repeat("../", len(up)) + strings.Join(down, "/")
		k.sysPut(from, name, k.dynLink(func(*Kernel, *Process) string { return s }))
	}
	for n, v := range d.Attrs {
		k.sysPut(dir, n, k.dynFile(func(*Kernel, *Process) string { return v + "\n" }, 0444))
	}
	for n, f := range d.Live {
		gen := func(*Kernel, *Process) string {
			switch s := f(); s {
			case "":
				return sysNoDev
			case sysEmpty:
				return ""
			default:
				return s + "\n"
			}
		}
		if d.Store[n] != nil {
			k.sysPut(dir, n, k.storeFile(d, n, gen))
		} else {
			k.sysPut(dir, n, k.dynFile(gen, 0444))
		}
	}
	k.sysPut(dir, "uevent", k.writable(func(*Kernel, *Process) string {
		s := ""
		for _, e := range d.env() {
			s += e + "\n"
		}
		return s
	}, func(k *Kernel, t *Thread, b []byte) int64 { return k.synthUevent(d, b) }))
	link(dir, d.devpath(), "subsystem", d.subsystem())
	if d.Driver != "" {
		link(dir, d.devpath(), "driver", d.subsystem()+"/drivers/"+d.Driver)
	}
	for n, to := range d.links {
		link(dir, d.devpath(), n, to)
	}
	for _, p := range d.places() {
		link(k.sysDir(root, strings.Split(p[0], "/")...), p[0], p[1], d.devpath())
	}
}

func (k *Kernel) sysHide(root *inode, d *SysDevice) {
	for _, p := range d.places() {
		k.sysDrop(root, p[0]+"/"+p[1])
	}
	k.sysDrop(root, d.devpath())
	k.sysPrune(root, path.Dir(d.devpath())) // host0, block...
}

// sysAt is the file p below root, nil if there is none.
func sysAt(root *inode, p string) *inode {
	for _, n := range strings.Split(p, "/") {
		if root = root.ents[n]; root == nil {
			return nil
		}
	}
	return root
}

// sysDrop takes p away, if it is there.
func (k *Kernel) sysDrop(root *inode, p string) {
	if dir := sysAt(root, path.Dir(p)); dir != nil && dir.ents[path.Base(p)] != nil {
		k.fs.unlink(dir, path.Base(p))
	}
}

// sysPrune takes the directory p below devices away if it is empty, and then
// those above it.
func (k *Kernel) sysPrune(root *inode, p string) {
	for ; strings.Contains(p, "/"); p = path.Dir(p) {
		if dir := sysAt(root, p); dir != nil && len(dir.ents) > 0 {
			return
		}
		k.sysDrop(root, p)
	}
}

// uevent tells those who listen, in the form of Linux's
// lib/kobject_uevent.c: "add@/devices/...", then variables, each ended by 0.
func (k *Kernel) uevent(action string, d *SysDevice, more ...string) {
	k.ueventSeq++
	s := action + "@/" + d.devpath() + "\x00ACTION=" + action + "\x00DEVPATH=/" + d.devpath() + "\x00SUBSYSTEM=" + path.Base(d.subsystem()) + "\x00"
	for _, e := range append(more, d.env()...) {
		s += e + "\x00"
	}
	s += fmt.Sprintf("SEQNUM=%d\x00", k.ueventSeq)
	for _, n := range k.nl.socks {
		if n.proto == netlinkUevent && n.groups&1 != 0 {
			n.accept(nlDgram{b: []byte(s), group: 1, cred: ucred{set: true}})
		}
	}
}

// synthUevent: a program (udevadm trigger) wants an event as if something
// had happened: an action, then a UUID and variables of its own.
func (k *Kernel) synthUevent(d *SysDevice, b []byte) int64 {
	f := strings.Split(strings.TrimSuffix(string(b), "\n"), " ")
	if !slices.Contains([]string{"add", "remove", "change", "move", "online", "offline", "bind", "unbind"}, f[0]) {
		return -EINVAL
	}
	more := []string{"SYNTH_UUID=0"}
	if len(f) > 1 {
		if len(f[1]) != 36 {
			return -EINVAL
		}
		for i, c := range f[1] {
			if dash := i == 8 || i == 13 || i == 18 || i == 23; dash != (c == '-') || !dash && !strings.ContainsRune("0123456789abcdefABCDEF", c) {
				return -EINVAL
			}
		}
		more[0] = "SYNTH_UUID=" + f[1]
		for _, v := range f[2:] {
			key, _, ok := strings.Cut(v, "=")
			if !ok || key == "" {
				return -EINVAL
			}
			more = append(more, "SYNTH_ARG_"+v)
		}
	}
	k.uevent(f[0], d, more...)
	k.anyChangedLocked()
	return int64(len(b))
}

// DiskInfo is what a driver knows about a disk: where it is plugged in, and
// its words about itself.
type DiskInfo struct {
	Path               []string // of its controller, below /sys/devices
	Vendor, Model, Rev string
	Serial             string // only NVMe: Linux has no such file for others
	Removable          bool   // the medium, says the device
}

// diskParent makes the devices between a controller and the disk w, and
// returns the path that the disk hangs on and the one its link "device" shows.
func (k *Kernel) diskParent(w *blockDev, info DiskInfo) (at, dev []string) {
	p := slices.Clip(info.Path)
	switch {
	case len(p) == 0:
		return []string{"virtual", "block"}, nil
	case strings.HasPrefix(w.name, "sd"):
		n := 0
		for ; slices.ContainsFunc(k.sysDevs, func(d *SysDevice) bool { return slices.Contains(d.Path, fmt.Sprintf("host%d", n)) }); n++ {
		}
		dev = append(p, fmt.Sprintf("host%d", n), fmt.Sprintf("target%d:0:0", n), fmt.Sprintf("%d:0:0:0", n))
		k.sysAdd(&SysDevice{Path: dev, Bus: "scsi", Driver: "sd", Env: []string{"DEVTYPE=scsi_device", "MODALIAS=scsi:t-0x00"},
			Attrs: map[string]string{"type": "0", "vendor": fmt.Sprintf("%-8s", info.Vendor), "model": fmt.Sprintf("%-16s", info.Model), "rev": fmt.Sprintf("%-4s", info.Rev)}})
		return append(slices.Clip(dev), "block"), dev
	case strings.HasPrefix(w.name, "nvme"):
		c := w.name[:4+strings.IndexByte(w.name[4:], 'n')]
		dev = append(p, "nvme", c)
		k.sysAdd(&SysDevice{Path: dev, Class: "nvme", Attrs: map[string]string{"model": fmt.Sprintf("%-40s", info.Model), "serial": fmt.Sprintf("%-20s", info.Serial), "firmware_rev": fmt.Sprintf("%-8s", info.Rev)}})
		return dev, dev
	}
	return append(p, "block"), p
}

// sysDisk shows the disk w and its partitions, those that are not there yet.
func (k *Kernel) sysDisk(w *blockDev) {
	for _, b := range k.blocks {
		if b.disk != w.dev || b.sys != nil {
			continue
		}
		major, minor := b.rdev>>8, b.rdev&0xff
		num := func(n int64) func() string { return func() string { return fmt.Sprint(n) } }
		d := &SysDevice{Class: "block", Attrs: map[string]string{"dev": fmt.Sprintf("%d:%d", major, minor)},
			Env: []string{fmt.Sprintf("MAJOR=%d", major), fmt.Sprintf("MINOR=%d", minor), "DEVNAME=" + b.name}}
		from, to := b.span()
		d.Live = map[string]func() string{"size": num((to - from) / 512), "ro": func() string {
			if readOnlyDev(b.dev) {
				return "1"
			}
			return "0"
		}}
		if b.part == nil {
			at, dev := k.diskParent(w, w.info)
			d.Path = append(slices.Clip(at), b.name)
			if dev != nil {
				d.links = map[string]string{"device": "devices/" + strings.Join(dev, "/")}
			}
			d.Env = append(d.Env, "DEVTYPE=disk", fmt.Sprintf("DISKSEQ=%d", w.seq))
			d.Attrs["diskseq"] = fmt.Sprint(w.seq)
			d.Live["removable"] = num(int64(map[bool]int{true: 1}[w.info.Removable]))
		} else {
			d.Path = append(slices.Clip(w.sys), b.name)
			d.Env = append(d.Env, "DEVTYPE=partition", fmt.Sprintf("DISKSEQ=%d", w.seq), fmt.Sprintf("PARTN=%d", b.part.index))
			d.Live["partition"], d.Live["start"] = num(int64(b.part.index)), num(from/512)
		}
		b.sys = d.Path
		k.sysAdd(d)
	}
	k.anyChangedLocked()
}

// sysDiskGone hides these, and what diskParent made for them.
func (k *Kernel) sysDiskGone(gone []*blockDev) {
	for _, b := range slices.Backward(gone) {
		if b.sys == nil {
			continue
		}
		k.sysRemove(b.sys)
		if b.part != nil || len(b.info.Path) == 0 || strings.HasPrefix(b.name, "vd") {
			continue
		}
		up := b.sys[:len(b.sys)-1] // the controller of an NVMe disk
		if up[len(up)-1] == "block" {
			up = up[:len(up)-1] // the SCSI device
		}
		if !slices.ContainsFunc(k.sysDevs, func(d *SysDevice) bool { return len(d.Path) > len(up) && slices.Equal(d.Path[:len(up)], up) }) {
			k.sysRemove(up)
		}
	}
	k.anyChangedLocked()
}

// sysDevices fills a new sysfs.
func (k *Kernel) sysDevices(root *inode) {
	for _, d := range k.sysDevs {
		k.sysShow(root, d)
	}
	if n := k.activeNIC(); n != nil {
		k.sysEth(root, n)
	}
}
