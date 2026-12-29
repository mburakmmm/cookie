package linux

import (
	"fmt"
	"strconv"
	"strings"

	"cookie/shim"
)

// tmpfs instances: mount options and what each instance holds. The initial
// root file system has no instance; all of them together, and it, share
// the kernel's own limit (tmpfsLimit).
//
// A regular file is charged until it is neither linked nor open.

type tmpfs struct {
	dev                 uint32 // st_dev
	maxPages, maxInodes int64  // 0: no limit of its own
	pages, inodes       int64
	mode, uid, gid      uint32
	inode32             bool
	root                *inode
	mq                  *mqFS // of message queues
}

const tmpfsInodes = 1 << 20 // default nr_inodes

// tmpfsOpts is what the mount data asked for; nil: not mentioned.
type tmpfsOpts struct {
	pages, inodes  *int64
	mode, uid, gid *uint32
	inode32        bool
	readOnly       bool
}

// parseTmpfsOptions reads the mount data as shmem_parse_one; ok is false
// (EINVAL) for an unknown option or a bad value.
func parseTmpfsOptions(s string, ramPages uint64) (o tmpfsOpts, ok bool) {
	for _, f := range strings.Split(s, ",") {
		if f == "" {
			continue
		}
		key, val, has := strings.Cut(f, "=")
		u32 := func(base int) *uint32 {
			n, err := strconv.ParseUint(val, base, 32)
			if err != nil {
				return nil
			}
			v := uint32(n)
			return &v
		}
		good := true
		switch key {
		case "rw", "async":
			good = !has
		case "ro":
			o.readOnly, good = true, !has
		case "size":
			var n uint64
			if pc, is := strings.CutSuffix(val, "%"); is {
				n, good = memparse(pc)
				n = n * ramPages / 100
			} else {
				n, good = memparse(val)
				n = n/pageSize + min(n%pageSize, 1)
			}
			o.pages = new(int64)
			*o.pages = int64(n)
		case "nr_blocks", "nr_inodes":
			var n uint64
			n, good = memparse(val)
			good = good && n <= 1<<51
			v := int64(n)
			if key == "nr_blocks" {
				o.pages = &v
			} else {
				o.inodes = &v
			}
		case "mode":
			if o.mode = u32(8); o.mode != nil {
				*o.mode &= 07777
			}
			good = o.mode != nil
		case "uid":
			o.uid = u32(0)
			good = o.uid != nil && *o.uid != ^uint32(0)
		case "gid":
			o.gid = u32(0)
			good = o.gid != nil && *o.gid != ^uint32(0)
		case "inode32", "inode64":
			o.inode32, good = key == "inode32", !has
		case "huge":
			good = val == "never" // there are no huge pages
		default:
			good = false
		}
		if !good || val == "" && strings.Contains(" size nr_blocks nr_inodes ", " "+key+" ") {
			return o, false
		}
	}
	return o, true
}

// memparse: a number (decimal, 0x or 0 octal) and one suffix K M G T P E.
func memparse(s string) (uint64, bool) {
	shift := 0
	if s != "" {
		if i := strings.IndexByte("KMGTPE", s[len(s)-1]&^0x20); i >= 0 && !strings.HasPrefix(strings.ToLower(s), "0x") {
			shift, s = 10*(i+1), s[:len(s)-1]
		}
	}
	if s == "" {
		return 0, true // simple_strtoull reads no digits as 0
	}
	if strings.ContainsAny(s, "_oObB+-") && !strings.HasPrefix(strings.ToLower(s), "0x") {
		return 0, false // forms only Go knows
	}
	n, err := strconv.ParseUint(s, 0, 64)
	return n << shift, err == nil && n<<shift>>shift == n
}

// by: its root directory is c's who mounts it, but for the ids that o names,
// which are those of c's name space.
func (o tmpfsOpts) by(c *Cred) (tmpfsOpts, int64) {
	uid, gid := c.FSUID, c.FSGID
	if o.uid != nil {
		uid = c.ns.out(*o.uid, false)
	}
	if o.gid != nil {
		gid = c.ns.out(*o.gid, true)
	}
	if uid == noID || gid == noID {
		return o, -EINVAL
	}
	o.uid, o.gid = &uid, &gid
	return o, 0
}

// mountTmpfs makes an instance with its root directory.
func (k *Kernel) mountTmpfs(o tmpfsOpts) *tmpfs {
	k.reapTmpfs()
	tm := &tmpfs{maxPages: tmpfsLimit / pageSize, maxInodes: tmpfsInodes, inodes: 1, mode: 01777, inode32: o.inode32}
	k.lastTmpfs++
	tm.dev = anonDev(k.lastTmpfs)
	if o.pages != nil {
		tm.maxPages = *o.pages
	}
	if o.inodes != nil {
		tm.maxInodes = *o.inodes
	}
	for _, x := range []struct{ to, v *uint32 }{{&tm.mode, o.mode}, {&tm.uid, o.uid}, {&tm.gid, o.gid}} {
		if x.v != nil {
			*x.to = *x.v
		}
	}
	tm.root = k.fs.newInode(sIFDIR|tm.mode, tm.uid, tm.gid)
	tm.root.parent, tm.root.tm = tm.root, tm
	return tm
}

// remount changes the limits (shmem_reconfigure): none can be put on an
// unlimited instance, nor one below what is in use. mode, uid and gid are
// those of the first mount.
func (tm *tmpfs) remount(o tmpfsOpts) int64 {
	bad := func(n *int64, limit, used int64) bool { return n != nil && *n != 0 && (limit == 0 || used > *n) }
	if bad(o.pages, tm.maxPages, tm.pages) || bad(o.inodes, tm.maxInodes, tm.inodes) {
		return -EINVAL
	}
	if o.pages != nil {
		tm.maxPages = *o.pages
	}
	if o.inodes != nil {
		tm.maxInodes = *o.inodes
	}
	return 0
}

// text is the instance's part of /proc/mounts (shmem_show_options).
func (tm *tmpfs) text() string {
	s := ""
	if tm.maxPages != tmpfsLimit/pageSize {
		s += fmt.Sprintf(",size=%dk", tm.maxPages*(pageSize/1024))
	}
	if tm.maxInodes != tmpfsInodes {
		s += fmt.Sprintf(",nr_inodes=%d", tm.maxInodes)
	}
	if tm.mode != 01777 {
		s += fmt.Sprintf(",mode=%03o", tm.mode)
	}
	if tm.uid != 0 {
		s += fmt.Sprintf(",uid=%d", tm.uid)
	}
	if tm.gid != 0 {
		s += fmt.Sprintf(",gid=%d", tm.gid)
	}
	if tm.inode32 {
		return s + ",inode32"
	}
	return s + ",inode64"
}

// addInode charges one inode, or one more hard link, as shmem does.
func (tm *tmpfs) addInode() bool {
	if tm == nil {
		return true
	}
	if tm.maxInodes != 0 && tm.inodes >= tm.maxInodes {
		return false
	}
	tm.inodes++
	return true
}

func (tm *tmpfs) dropInode() {
	if tm != nil {
		tm.inodes--
	}
}

func pagesOf(size int64) int64 { return (size + pageSize - 1) / pageSize }

// tmpfsCharge accounts for a regular file growing or shrinking to size.
func (k *Kernel) tmpfsCharge(i *inode, size int64) int64 {
	old := k.isize(i)
	delta, pages := size-old, pagesOf(size)-pagesOf(old)
	if tm := i.tm; tm != nil {
		if pages > 0 && tm.maxPages != 0 && tm.pages+pages > tm.maxPages {
			return -ENOSPC
		}
	}
	if delta > 0 && k.fs.used+delta > tmpfsLimit {
		if k.reapTmpfs(); k.fs.used+delta > tmpfsLimit {
			return -ENOSPC
		}
	}
	k.fs.used += delta
	if i.tm != nil {
		i.tm.pages += pages
	}
	if i.grp == 0 {
		i.grp = k.charge
	}
	k.chargePages(i.grp, pages)
	return 0
}

// tmpfsRoom is the size regular file i can grow to.
func (k *Kernel) tmpfsRoom(i *inode) int64 {
	size := k.isize(i)
	room := size + tmpfsLimit - k.fs.used
	if tm := i.tm; tm != nil && tm.maxPages != 0 {
		room = min(room, (pagesOf(size)+max(tm.maxPages-tm.pages, 0))*pageSize)
	}
	return max(room, size)
}

// tmpfsFree gives back what i holds once it is neither linked nor open.
func (k *Kernel) tmpfsFree(i *inode) {
	if i.x != nil || !i.unlinked || i.openCount > 0 || i.released {
		return
	}
	if k.inodeMapped(i) { // its pages are still read through a mapping
		k.deferRelease(i)
		return
	}
	i.released = true
	if i.mq != nil {
		k.queueGone(i.mq)
	} else if i.isReg() && !i.synth {
		n := k.isize(i)
		k.fs.used -= n
		k.chargePages(i.grp, -pagesOf(n))
		if i.tm != nil {
			i.tm.pages -= pagesOf(n)
		}
	}
	i.tm.dropInode()
	dropInodeMem(i)
}

// entryGone: a directory entry of v was removed.
func (k *Kernel) entryGone(v *inode) {
	if v.unlinked {
		if v.openCount == 0 {
			k.inodeGone(v)
		}
		k.linkGone(v)
	} else {
		v.tm.dropInode() // one hard link less
	}
}

// reapTmpfs frees the instances no mount shows and no process uses any
// more (umount -l leaves the users what they hold until they let go).
func (k *Kernel) reapTmpfs() {
	keep := k.goneTmpfs[:0]
	for _, tm := range k.goneTmpfs {
		if k.tmpfsBusy(tm) {
			keep = append(keep, tm)
			continue
		}
		k.tmpfsEmpty(tm.root)
	}
	clear(k.goneTmpfs[len(keep):])
	k.goneTmpfs = keep
}

func (k *Kernel) tmpfsBusy(tm *tmpfs) bool {
	in := func(m *mount) bool { return m != nil && m.tm == tm }
	for _, p := range k.procs {
		if p.zombie {
			continue
		}
		if in(p.cwdM) || in(p.rootM) {
			return true
		}
		for _, e := range p.fds.fd {
			if in(e.f.mnt) {
				return true
			}
		}
	}
	return false
}

// tmpfsEmpty takes the tree apart, so that nothing freed can be reached by
// name even through a descriptor that is still on its way in a socket.
func (k *Kernel) tmpfsEmpty(d *inode) {
	for _, c := range d.ents {
		if c.isDir() {
			k.tmpfsEmpty(c)
		} else {
			c.nlink, c.unlinked = 0, true
			k.tmpfsFree(c)
		}
	}
	d.ents, d.order, d.seq = map[string]*inode{}, nil, nil
	d.nlink, d.unlinked = 0, true
	k.tmpfsFree(d)
}

func (tm *tmpfs) statfs(b []byte) {
	put64(b[16:], uint64(tm.maxPages))
	free := uint64(max(tm.maxPages-tm.pages, 0))
	put64(b[24:], free)
	put64(b[32:], free)
	put64(b[40:], uint64(tm.maxInodes))
	put64(b[48:], uint64(max(tm.maxInodes-tm.inodes, 0)))
}

func ramPages() uint64 { return shim.Snapshot().FramesTotal }

// anonDev is the device number of the nth file system without a device.
func anonDev(n uint32) uint32 { n += tmpfsDevice; return n&0xff | n&^0xff<<12 }
