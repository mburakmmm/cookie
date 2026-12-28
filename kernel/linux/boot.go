package linux

import "fmt"

// Root file system boot without an initramfs (M08, the release boot):
// the kernel mounts root= itself, as Linux's prepare_namespace does, and
// init starts with that mount as its root and working directory (Linux:
// mount --move onto / and chroot; the initial rootfs stays hidden).
// devtmpfs is mounted on its /dev when the directory exists
// (CONFIG_DEVTMPFS_MOUNT, as the reference Linux 6.12 build).

// MountRoot mounts the block device src (vda3, /dev/vda3 or
// PARTUUID=<guid>) of type fstype (ext2, ext3, ext4) as init's root,
// read-only unless rw (Linux's default "ro", remounted by init).
func (k *Kernel) MountRoot(src, fstype string, rw bool) error {
	switch fstype {
	case "ext2", "ext3", "ext4":
	default:
		return fmt.Errorf("rootfstype=%s: unsupported (ext2, ext3, ext4)", fstype)
	}
	dev, name, ok := k.BlockByName(src)
	if !ok {
		return fmt.Errorf("root=%s: no such block device", src)
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.initRoot != nil {
		return fmt.Errorf("root already mounted")
	}
	// The disk that Cookie was installed on, and runs from, is its own.
	if p, ok := dev.(*partition); ok && p.name == "cookie" && p.typ == rootType {
		unlock(p.disk, "Cookie runs from it")
	}
	fs, root, err := k.mountExt2(dev, k.diskID(dev), !rw, fstype)
	if err != nil {
		return fmt.Errorf("root=%s: %v", src, err)
	}
	root.parent = root
	flags := uint64(0)
	if !rw {
		flags = msRdonly
	}
	// The mount point: /root in the initial rootfs, as Linux's.
	point := k.fs.root.ents["root"]
	if point == nil {
		point = k.fs.newInode(sIFDIR|0700, 0, 0)
		point.parent = k.fs.root
		k.fs.link(k.fs.root, "root", point)
	}
	m := &mount{fstype: fstype, source: "/dev/" + name, flags: flags, root: root, ext: &fs.volume}
	k.attach(m, k.rootMnt, point)
	k.initRoot = m
	fmt.Fprintf(k.log, "[linux] VFS: mounted root (%s filesystem) %s on device %s\n", fstype, map[bool]string{true: "read-write", false: "readonly"}[rw], name)
	if d := k.dirChild(root, "dev"); d != nil && d.isDir() {
		dt := k.devTmpfs()
		k.attach(&mount{fstype: "devtmpfs", source: "devtmpfs", root: dt.root, tm: dt}, m, d)
		fmt.Fprintf(k.log, "[linux] devtmpfs: mounted\n")
	}
	return nil
}

// dirChild looks up name in directory d (loading an ext directory).
func (k *Kernel) dirChild(d *inode, name string) *inode {
	k.dirLoad(d)
	return d.ents[name]
}
