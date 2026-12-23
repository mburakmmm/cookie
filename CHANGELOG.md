# Cookie Kernel changelog

Cookie Kernel is versioned on its own (SemVer), independently of Cookie OS
and copkg. Before 1.0.0 a minor version may change behaviour; every such
change is listed here. The Linux application ABI profile is linux-6.12-arm64.

## 0.1.0

First release (pre-alpha research software; see SECURITY.md).

- Boot: stock Go 1.27.5 linux/arm64 ELF (no runtime or toolchain patch) behind
  an Assembly boot stub and the Cookie Shim, on QEMU virt (TCG, 1-4 CPUs).
- Root: GPT partitions (vda1...), root=PARTUUID=<guid> or root=vdaN with
  rootfstype=, ro/rw and init=; the kernel mounts the root and devtmpfs
  itself, so a plain Linux root file system boots without an initramfs.
- Release: OpenSSH-signed manifest (testing/stable: a hardware security key
  with user presence: the Secure Enclave or FIDO2), SHA256SUMS, ABI syscall table, build config, debug
  symbols; `cookie-release verify` rejects any change.
- Processes: Linux/arm64 EL0 processes and threads, signals, futex, clone,
  execve with ASLR, static and dynamic (musl) ELF, vDSO clocks, settable
  CLOCK_REALTIME, PL031 RTC, membarrier.
- Memory: demand paging, file and shared mappings, page-cache reclaim,
  per-process resident quota (OOM kill).
- Files: VFS with tmpfs, procfs, sysfs, devtmpfs, devpts, bind mounts;
  ext2, ext3 and ext4 (extents, 64bit, metadata_csum, jbd2 ordered journal
  with crash recovery, orphan list and orphan file).
- Devices: virtio-mmio block, net, rng; PL011 console; Unix98 ptys.
- Network: IPv4 and IPv6 (SLAAC, NDP), TCP, UDP, AF_UNIX, AF_NETLINK
  (route), AF_PACKET.
- Locking: anonymous page faults and page-cache disk reads run outside the
  kernel lock.
- Validated: Alpine Linux 3.21 boots with its own init and runs ssh, nginx,
  gcc, git, sqlite, python, tmux and vim with output identical to Linux
  6.12.107 on the same disk (docs/m07h, docs/m07r).
- Not supported: Linux AIO (io_setup family), see LINUX_ABI.md and
  docs/m07h/ABI_STATUS.md for the full list of limits.
