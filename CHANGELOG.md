# Cookie Kernel changelog

Cookie Kernel is versioned on its own (SemVer), independently of Cookie OS
and copkg. Before 1.0.0 a minor version may change behaviour; every such
change is listed here. The Linux application ABI profile is linux-6.12, for arm64 and
(from 0.1.7) x86-64.

## 0.1.15

- **Changed:** a program may have memory that is writable and executable at once, as on Linux
  (`mmap`, `mprotect`, ELF segments): the JavaScript of Firefox and Chromium needs it. The kernel's
  own pages may not, which is checked when they are mapped and at boot (ADR-0012).
- **Fixed:** the link count of `/proc/PID/task` tells the number of threads; `/proc/PID/fd/N` of
  sockets, epoll and the like can be looked at (`stat`) instead of being absent.
- **Fixed:** `/proc/PID/cmdline` and `environ` show what is in the program's memory, so also what it
  wrote there about itself (`setproctitle`).
- **New:** TCP keepalive (`SO_KEEPALIVE`, `TCP_KEEPIDLE`, `TCP_KEEPINTVL`, `TCP_KEEPCNT`) asks the
  peer; it was accepted before and did nothing.
- **New:** `ptrace`, `process_vm_readv`, `process_vm_writev` and `/proc/PID/mem`: `strace`, `gdb` and
  Delve work, on both architectures. Filters of seccomp can ask a tracer. There are no hardware
  breakpoints.
- **Fixed:** a stop signal stops all threads of a process at once; those that were computing went on
  until their next system call.
- **Fixed:** the sound mixer moves ahead before there is a gap, when programs write late.
- **Fixed:** memory that the firmware gave back below the place where the boot program had put the
  kernel was never used. How much depends on the firmware: with that of QEMU 9.2 it was 128 of 768 MiB.

## 0.1.14

- **Fixed:** a machine whose memory is in several pieces (every PC with more than about 3 GiB)
  had only the largest of them. Under UEFI all pieces of 2 MiB and more are used now, as long as
  they are within the same 512 GiB.
- **Fixed:** a read or write of a file with a very large buffer made the kernel hold a second
  copy of all of it. It goes in parts of 4 MiB.
- **Fixed (ext4):** after a power cut a file that had just been removed or cut short could be
  back with the contents of another, if the volume was full; a sync that changed more metadata than a quarter of
  the journal holds was not one step; on volumes without metadata checksums a torn journal could
  be replayed. A superblock of which only one sector was written no longer keeps a volume from being
  mounted: it is checked against its copy.
- **Fixed (FUSE):** a signal made the kernel take back a request that the program behind the file
  system had not read yet: `close` could fail with `EINTR`, and the program did not hear of it. As on
  Linux only a signal that ends the process does that now; of others the program is told.
- **New:** the watchdog in AMD's chipsets (Zen), as `/dev/watchdog`: driver amdfch 0.1.0.
- **New:** the temperature of AMD's processors (Zen), as `/sys/class/hwmon/hwmon0` (`k10temp`,
  `Tctl`): driver amdtemp 0.1.0.
- **New:** USB cameras (UVC, isochronous, YUYV, NV12 and Motion JPEG) as `/dev/videoN` with the
  capture interface of V4L2 (mapped buffers, formats, sizes, frame times, controls): usb 0.3.0.
  Not there: bulk cameras, `VIDIOC_EXPBUF`, user pointers, events.
- **New:** the built-in digital microphones of AMD notebooks (Renoir, Lucienne, Cezanne) as the
  sound card's microphone, where the firmware says that there are some: driver amdmic 0.1.0,
  acpi 0.1.1.
- **New:** swap space (`swapon`, `swapoff`, `/proc/swaps`, `vm.swappiness`, `memory.swap.*`
  of control groups) on a disk, a partition or a file on ext4. What is written there is encrypted
  with a key that is made at every `swapon`, and checked when it is read. Shared memory, tmpfs and
  pages that are shared after a fork stay in memory.
- **New (IPv6):** fragments, path MTU, neighbour unreachability detection, MLDv2, route
  preferences, name servers announced by routers (netlink), stable private addresses, and
  `/proc/sys/net/ipv6/conf`. `disable_ipv6` works.
- **Changed:** ICMP echo requests are sent without "do not fragment", as by Linux.

## 0.1.13

- **New:** what a kernel says when it stops is kept in the firmware's variables (up to 8 pieces
  of 1000 bytes, in the names of Linux's efi-pstore, `dump-type0-*`) and can be read and
  deleted through efivarfs at the next start. Nothing is written when 16 pieces are there
  already or the firmware has less than 16 KiB left. There is no pstore file system.
- **New:** `KDSETMODE` and `KDGETMODE` on the console, where it is drawn on the screen:
  with `KD_GRAPHICS` its text stays away also between two programs that show pictures.
- **Changed:** the names of the kernel's own tests are not printed any more when it starts a
  system.
- Driver: screen 0.1.1.

## 0.1.12

- **Fixed:** x86-64 PCs stopped at a random moment ("exception while this CPU holds the shim
  lock") while they read the battery or whatever else needs the lock shared with the firmware
  (since 0.1.10): the scheduler could come in while the shim's lock was held. The build now
  refuses a kernel in which that is possible, and its check of the trap code on x86-64 sees all
  instructions.

## 0.1.11

- **New:** `/dev/fuse`: file systems served by programs, as on Linux 6.12 and compared
  with it line by line (`scripts/m11.py`, `fuse`). What is not there: LINUX_ABI.md. The unmodified document
  portal of Flatpak works on it.
- **Fixed:** a file opened with `O_PATH` can be passed over a unix socket.
- **Fixed:** futexes with priority inheritance and robust lists know a thread by its number in
  its PID namespace.
- **Fixed:** a thread that a seccomp filter kills in a system call served by the dispatcher left
  a goroutine of the kernel behind (since 0.1.10), and with `/dev/fuse` an event for a task that
  was gone.
- **Fixed:** UEFI variables, and with them updates of the kernel, on x86-64 firmware that has no
  memory attributes table or gives no permissions in it. Such firmware's code is mapped writable
  and executable, in the page tables that are used only during its calls. Before, the kernel
  went on without variables and did not say so.
- **Changed:** on x86-64 a fault in a runtime service of the firmware ends that call
  (`EFI_ABORTED`) and the use of the firmware, not the machine; `dmesg` says why there are no
  variables. On arm64 it is fatal as before.

## 0.1.10

- **Fixed:** a running system stopped by itself 55 minutes after it was
  started, with "init-poweroff FAIL timeout" on the screen: a time limit that
  was meant for the tests also counted in the release. **All releases before
  this one have it.**
- **New:** isolation as on Linux 6.12: capabilities, namespaces (mount, uts,
  ipc, user, pid, net, cgroup), control groups v2 (cpu, memory, pids), seccomp,
  Landlock (ABI 6), the mount API (`openat2`, `fsopen`, `move_mount`...),
  inotify, POSIX message queues, nested epoll, `kcmp`, `ioprio_set`. Compared
  line by line on both architectures (`scripts/test-m11.sh`).
- **New:** unmodified Arch Linux (x86-64 and Arch Linux ARM) with its own systemd
  as PID 1; pacman, bubblewrap and crun work. What is not there: LINUX_ABI.md.
- **New:** `/dev/net/tun` (IP packets; offloads for TCP), addresses and routes that a
  program may change over rtnetlink and the old ioctls, routing tables and rules
  (`ip rule`) with marks, `SO_BINDTODEVICE` for such interfaces, `SO_MARK`,
  `SO_REUSEPORT` with sharing between sockets, ICMP port unreachable both ways.
  Unmodified Tailscale works between Cookie and Linux (`scripts/m115ts.py`).
- **New:** `/proc/sys/user/max_*_namespaces`: how many namespaces a user may make,
  in every user namespace. **Fixed:** the root of a tmpfs belongs to who mounts it, and
  `uid=`/`gid=` go through the user namespace. Unmodified Flatpak 1.18 installs and
  runs an application of Flathub (a trial: `scripts/m115flatpak.py`).
- **Fixed:** `writev` and `readv` on sockets take a whole datagram; each part was
  a datagram of its own.
- **New:** `linux.trace=NAME` writes down the system calls of the programs whose
  name contains NAME.
- **New:** the serial console is a device (`/dev/ttyAMA0`, `/dev/ttyS0`), and
  `/sys` tells of terminals and of the processors' topology.
- **Changed:** RLIMIT_MSGQUEUE is 819200 at the start, as on Linux.
- **Tests:** a suite that passes removes the disk images, archives and programs it
  made (`scripts/sweep.sh`); one that fails keeps them until it runs again. `KEEP=1` keeps all.
- **Fixed:** a gap of a few ms in the sound when the mixer came less than 5 ms
  late: the card had fetched that part already. It counts as late now, and the
  mixer goes further ahead.
- **New (`usb` 0.2.0):** Bluetooth controllers on USB, with the program that
  Intel's want (`/lib/firmware/intel/ibt-*`). A program gets the whole
  controller through Linux's HCI user channel (`AF_BLUETOOTH`); `/dev/uhid`
  makes input devices out of reports, `/dev/vhci` plays a controller for tests.
  All three compared with Linux 6.12 (`scripts/m14bluetooth.py`, 42 lines). The
  driver for the controller itself is **written and tested on an imitated one
  only, not yet on a real one**. Not there: the other sockets of the family
  (L2CAP, RFCOMM, SCO), the management channel, voice.
- **New:** a second recording device of the sound card has what the programs
  play; while somebody listens there the card is silent. For headphones over
  Bluetooth.
- **New:** sleep. `mem` or `freeze` written to `/sys/power/state` writes back
  the disks, stops every program, puts out the light and wakes by a key, the
  power button, a lid that opens or the clock's alarm
  (`/sys/class/rtc/rtc0/wakealarm`). It is Linux's "s2idle", on both
  architectures. **Not yet tried on a real machine.** Not there: the
  firmware's S3 and S4 (a graphics chip would have to be set up anew), and the
  deepest rest states of the processor. CLOCK_MONOTONIC goes on during it,
  where Linux's stands still.
- **New (`acpi`, `backlight` 0.1.0):** the light of the screen, in
  `/sys/class/backlight` as on Linux: through ACPI (`_BCL`, `_BCM`), compared
  with Linux 6.12 (`scripts/m14backlight.py`, 151 lines), and at the chip itself
  on AMD's Renoir, Lucienne, Cezanne and Barcelo, whose firmware leaves it to
  the graphics driver. The latter is **written and tested on imitated registers
  only, not yet on a real machine**. The keys for more and less light arrive as
  key events. Not there: Intel's graphics where ACPI cannot set the light.
- **New:** exFAT, reading and writing: what memory sticks and cards above
  32 GB carry. It shares the vfat driver's order of writes, so that a stick
  that is pulled out loses at most what was being written. The same
  operations give what Linux 6.12 gives (`scripts/fsdiff.sh`, 460 lines), each
  kernel reads what the other wrote, and macOS's `fsck_exfat` finds nothing
  wrong. Not there: volumes of more than 2^32 sectors (2 TB) and TexFAT.
- **Fixed:** `/proc/stat`, `/proc/loadavg` and `/proc/uptime` say what is true:
  the time of each CPU in programs, in the kernel and idle, how many threads
  run, and load averages (they were fixed numbers, or missing). A thread that
  once looked up a path is no longer "running" in `/proc` for ever, and the time
  of a thread that runs right now counts at once.
- **New (`iwx` 0.2.0):** Wi-Fi 6 (802.11ax), if card, firmware and network
  know it; small bundles go out as one message (A-MSDU) when much waits,
  which is what Linux does and we did not; and a program can ask how it goes
  with the network (nl80211's `GET_STATION`: signal, rates, counters, time).
  **Written and tested on the host only, not yet on a real card.** Not there:
  receiving several messages in one within a bundle, sleeping at agreed times
  (TWT), 6 GHz.
- **Fixed:** opening a disk with `O_EXCL` is now what it is on Linux: refused
  (EBUSY) while the disk or a part of it is mounted or held by another, and
  nobody can mount it meanwhile. Before, the flag had no effect. Disks have
  their `diskseq`, in /sys and in the uevent.
- **Fixed:** names with spaces, tabs, backslashes or `#` are written in
  `/proc/mounts` and `mountinfo` as on Linux (`\040`); before, a stick called
  "My files" broke the table for every program that reads it.
- **New:** sound. A driver for HD Audio controllers (`hda`), the kind of
  nearly every PC, and ALSA's interface: `/dev/snd/controlC0`, `pcmC0D0p`
  and `pcmC0D0c`, `/proc/asound`. The kernel mixes what up to 16 programs
  play, so no sound server is needed. Alpine's `aplay`, `arecord` and
  `amixer` work unchanged, and what `/dev/snd` answers was compared with
  Linux 6.12 (`scripts/m14sound.py`). One form only, two channels of 16 bits
  at 48000 Hz (the C library converts others). **Tried on QEMU's cards only,
  not on a real one.** Not there: HDMI and digital outputs, more than two
  channels, microphones that hang on another chip than the codec, MIDI, the
  sequencer and timers.
- **New (x86-64):** battery, charger and lid of a laptop. Firmware describes
  these only in bytecode, so the kernel now has an interpreter for it
  (`kernel/aml`, written from the ACPI specification; 934 small programs, with
  integers of 32 and of 64 bits, give what ACPICA's `acpiexec` gives) and a
  driver on top (`acpi`: the embedded controller, `/sys/class/power_supply`,
  the lid as an input device). Compared with Linux 6.12 on QEMU with a made-up
  battery (`scripts/m14battery.py`); the tables of an Acer Swift 3 load and
  run in a test on the host. **Not tried on a real machine.** Not there:
  general purpose events (state is asked for every 5 s, the lid every second,
  besides what the embedded controller reports by itself), setting a charge
  limit or alarm. The boot argument `cookie.acpi=off` leaves all of it out.
- **New (x86-64):** touchpads of the kind that an Acer Swift 3 SF314-42 has
  (ELAN0504: HID over I2C, on AMD's I2C and GPIO controllers), as an evdev
  device like Linux's: up to five fingers, palms, the click of the pad. Where
  it is, is read from the plain data in the machine's ACPI description, so only touchpads whose name the driver knows
  are found (ELAN0504; SYNA7DB5 is in the same machines' description and was
  not tried). The driver was run on the real hardware as a program on Linux
  (it answers, tells what it is and takes its settings), and then in Cookie OS
  on the machine: pointer, taps, clicks, dragging and scrolling with two
  fingers work. **Not confirmed there yet: that the interrupt comes** (without
  it the driver asks the touchpad 100 times a second).
- `/sys` shows the devices of the machine as Linux does: PCI functions, USB
  devices and their interfaces, disks and partitions (`/sys/bus`, `/sys/block`,
  `/sys/class/block`, `/sys/dev/block`), and programs hear of those that come
  and go (`NETLINK_KOBJECT_UEVENT`). Compared with Linux 6.12 for USB devices
  and disks, with plugging and unplugging. A subset: fewer files, all
  read-only; no messages from programs; the USB controllers' own hubs and
  `/dev/bus/usb` are not there.
- evdev knows slots (`ABS_MT_*`, `EVIOCGMTSLOTS`), as Linux: before, a device
  that tells several fingers lost some of their movements.
- **New (x86-64):** Wi-Fi with Intel's AX200, for networks with WPA2 or WPA3
  and open ones. Programs use Linux's nl80211 (generic netlink, new too): search, join
  with the key of the password (the kernel does the handshake), leave, and
  hear of what happens; iw(8) works for that. It speaks 802.11n and 802.11ac:
  two antennas, channels of up to 160 MHz, data in bundles both ways, and it
  prefers a fast access point to a slow one that is a little stronger. Tried
  on the real card with Cookie OS, to a computer in the same Wi-Fi network:
  1733 Mbit/s on the air; 550 to 640 Mbit/s of data came in and 225 to 360
  went out (Ubuntu on the same computer: about 640 and 580 to 630). At
  2.4 GHz about 100 both ways with one connection. Not there: receiving several
  messages in one (A-MSDU: refused, as nothing proves that they are that),
  searching for a name or on some channels only. The card needs Intel's firmware file,
  `/lib/firmware/iwlwifi-cc-a0-77.ucode`; Cookie OS has it as the package
  firmware-intel-wifi.
- **WPA3:** SAE with P-256, in both ways of making the point of the password
  (its time does not depend on the password), and protected management
  messages (802.11w), with the question whether one is still in the network.
  The program gives the password itself (`NL80211_ATTR_SAE_PASSWORD`), and a
  network that offers less is then not joined. Tried against wpa_supplicant's
  access point on a radio that Linux makes up (`tests/m14/air`); **not yet
  tried on the real card**, as no network with WPA3 was in reach. Other
  groups than 19 and WPA2 networks that demand protected messages are not
  supported.
- **New:** every driver has a version of its own. The log tells it when the
  driver takes a device, and `/sys/module/<name>/version` has it, as on
  Linux, for the drivers in use. They begin with ahci, i6300esb, intelnet,
  iwx, nvme, ps2, screen, usb and virtio 0.1.0. A release needs a new number
  for each driver that has changed (`scripts/driver-versions.sh`).
- **Faster:** TCP from far or fast computers. The window for received data
  grows from 256 KiB to 2 MiB while the program reads, and the buffer for
  data to send to 1 MiB where the way is long; the other side hears
  what has arrived behind a lost packet (SACK), so it repeats only that; and
  what a card brings at once gets one acknowledgement. With a Wi-Fi card that
  has much to send TCP waits instead of filling its queue. Still missing: using
  the other side's SACK, and congestion control.
- **Changed:** with several network cards, eth0 is one that has a connection
  (one with a cable first), and another only when that one's is gone. It was
  the first card, until it was taken out. New: `carrier_changes` in
  `/sys/class/net`.
- **Fixed:** a netlink socket that nobody reads could take all memory; it now
  loses messages with ENOBUFS, as on Linux, from 4 MiB.
- **Fixed:** a TCP connection could stop for good after the other side had no
  room for a while: the question whether it has room again carried a byte,
  which came once more with what followed, and not every system bears that
  (seen with QEMU's network). The question now carries no data, as on Linux.
- **Fixed:** such questions from others, and those whether a connection is
  still alive (keepalive), got no answer.
- **Fixed:** connecting a UDP socket to where there is no way failed only
  when sending. Programs use this to choose among a name's addresses, and
  took IPv6 in networks that have it only inside. The socket now also tells
  the address that it would send from.

## 0.1.9 (never published; its changes come with 0.1.10)

- **Fix:** a sleeping program could wake up to 20 ms late, most often with
  two CPUs.
- **Faster:** showing a picture does not wait for the display device any
  more. Together with the fix, the desktop answers keys and draws as fast as
  on Linux (docs/m13/REPORT.md, section 9).
- **New (x86-64):** the kernel's console is also drawn on the screen the UEFI
  firmware set up. On a machine without a serial port, a kernel panic without
  `panic=` stays on the screen; the machine does not power off then.
- **New (x86-64):** without virtio-gpu that screen is `/dev/dri/card0`, in its
  one size, and the desktop runs on it. The driver calls itself `simpledrm`,
  as Linux's does; it was compared with Linux's virtio-gpu, not with Linux's
  simpledrm.
- **Fix (x86-64):** a machine with two or more CPUs and no serial port stopped
  while starting.
- **New:** devices behind PCI bridges are found, on every bus the firmware
  numbered, up to 128 functions (32 on the first bus before). On x86-64 a
  device can interrupt with MSI, not only MSI-X. The kernel log lists the
  functions.
- **New (x86-64):** the PC's own keyboard (PS/2), as laptops have it inside,
  as `/dev/input/eventN`: keys, lights and rate of repetition as on Linux
  6.12. Setting its key table (`EVIOCSKEYCODE`) is not supported.
- **New (x86-64):** USB on xHCI controllers: hubs, keyboards, mice, tablets
  and memory sticks, plugged in and pulled out at any time. A stick is
  `/dev/sda` and so on, and can hold the root file system. Not supported:
  other USB devices, UAS, blocks other than 512 bytes, more than one unit.
- **New (x86-64):** the disks inside a PC: NVMe (`/dev/nvme0n1`) and SATA on
  AHCI controllers (`/dev/sda`). **They are read-only** until writing is
  allowed: for all by the boot argument `cookie.disks=rw`, for one by root
  with the ioctl `BLKROSET`, as the installation wizard does when the user has
  allowed it. The disk that Cookie was installed on, and runs from, is
  writable. A command that is not answered within
  30 s resets the controller and is repeated. Not supported: blocks other than
  512 bytes, optical drives, port multipliers, RAID modes, disks plugged in
  later.
- **New (x86-64):** network adapters on USB that speak CDC ECM or NCM, plugged
  in and pulled out at any time, and two Intel cards, 82574L and 82576, which
  were tried in QEMU only. NCM was tried with a made-up adapter only. There is
  one network interface, `eth0`: the first card is it, others wait. Not
  supported: RNDIS, adapters with a protocol of their own, other cards.
- **New:** a cable that is pulled out, and a card that comes or goes, are seen
  in `/sys/class/net`, by `SIOCGIFFLAGS` and on rtnetlink.
- **New (x86-64):** the power button is an input device, `Power Button`, as on
  Linux. Where the firmware describes the button in ACPI bytecode, which is
  not read, it may not work; the kernel says so.
- **New:** the ioctl `BLKROSET`.
- **New (x86-64):** the kernel log says which devices have no driver.
- **New:** a read that meets a bad sector returns what lies before its page.
- **New:** partitions of disks with an MBR (the four primary ones).
- **Fix:** `/dev/input`: no empty reports stay in the queue after
  `EVIOCGLED` and its like; a long packet is cut where Linux cuts it.
- **Known issue (x86-64, QEMU without KVM only):** now and then the live
  system stops with "exception while this CPU holds the shim lock" at
  0xffffc000cccccccc. This is a bug of QEMU's CPU emulation, not of the
  kernel: an 80-bit x87 store over the end of a page writes into memory of
  somebody else (docs/m12/qemu-x87; Linux 6.12 is hit as well). It does not
  happen on a real CPU.

## 0.1.8

- **Faster:** the Debian scenarios (Go, GCC, Git, SQLite, Python and others)
  on a real CPU take 1.5 times what they take on Linux on arm64, 4.6 before,
  and 1.6 times on x86-64. See docs/m13/REPORT.md.
- **Fix (x86-64):** the kernel could stop for good when taking its lock was
  the first use of a page of stack, about once in 350 boots of a test. 0.1.7
  is affected: update.
- **Fix:** a successful `reboot` returned to the program. An init that then
  exited could end in a kernel panic instead of the restart. All earlier
  releases are affected.
- **Faster:** large files are written to the disk in large requests, TCP has
  window scaling, and copies between the kernel and programs on arm64 move 64
  bytes at a time.
- **New:** copy-on-write. `fork` shares memory until one side writes to it,
  and programs run from the page cache's memory instead of copies.
- **Fix:** `mprotect(PROT_NONE)` did not keep a program from reading pages it
  had already used. All earlier releases are affected.
- **Fix:** `mremap` that moved the end of a private file mapping mapped the
  wrong part of the file for pages not yet read. All earlier releases are
  affected.

## 0.1.7

- **New:** x86-64. The same kernel for 64-bit x86 machines with UEFI firmware
  and VirtIO devices on PCI (QEMU q35): the unmodified Go runtime in ring 0,
  Linux/amd64 programs in ring 3, MSI-X, x2APIC, 1 to 4 CPUs. Not there: page
  tables apart for user mode (KPTI) and other measures against speculative
  execution, 32-bit programs, real computers. See docs/m12/REPORT.md.
- **Fix:** `splice` and `tee` that waited and were interrupted by a signal
  with SA_RESTART started again with a wrong first argument (EINVAL). 0.1.6
  is affected.
- **Fix:** while the kernel copied to or from a process, another CPU could
  miss that this one was using the process's memory. On x86-64 a page could
  so be given away while it was still written to.
- **Fix:** a file on the disk that was once mapped with `MAP_SHARED` was
  written to the disk again in full every 5 s for as long as it was in memory,
  even when nobody could write to the mapping or it was gone. Large builds
  (the Go toolchain) wrote many times what they had to. All earlier releases
  are affected.

## 0.1.6

Update from every earlier release: the first two entries are faults of all
of them.

- **Fix:** a program waiting in a TCP receive, or in a send with a full
  buffer, kept the kernel busy: the attempt that found nothing announced a
  change, which woke the same program again, without end. It cost one CPU for
  as long as the program waited. With a single CPU everything else all but
  stopped: a TLS handshake over loopback took 15 s, now 0.2 s. All releases
  up to 0.1.5 are affected.
- **Fix:** where the CPU has no random number instruction (Apple Silicon with
  Hypervisor.framework) the kernel takes entropy from virtio-rng, and it
  stopped with "crypto/rand: failed to read random data" when the device was
  slow to answer, as on a loaded host. It now waits, for up to 30 s. After
  such a delay a buffer that was already used, and zeroed, could also have
  been taken for new random bytes; one request is now answered once.
- **New:** VirtIO devices on PCI (ECAM, INTx; disk, network, display, input,
  random numbers) and the i6300esb watchdog on the same bus: virtual machines
  without virtio-mmio can start Cookie. No MSI, no bridges.
- **New:** live systems. The EFI stub loads \COOKIE\LIVE.CGZ, a compressed
  initramfs, from the volume the kernel came from; the root is in memory.
- **New:** block devices can be written, and BLKRRPART reads a changed
  partition table. A device with a mounted file system refuses writers.
- **New:** splice and tee.
- **Fix:** the first root file system (an initramfs) can be remounted.

## 0.1.5

Update from every earlier release: updating the kernel through UEFI is only
safe with this one. The running kernel does the update, so the two faults
below still apply once, while 0.1.1 to 0.1.4 install 0.1.5: do not cut the
power during it, and with Hypervisor.framework put the image in place from
outside the guest.

- **New:** unmodified glibc programs run. Checked against Linux 6.12 with
  Debian 13 arm64 packages: Bash, Python, Git, curl, SQLite, GCC, Debian's
  Go toolchain and cgo (docs/m09/REPORT.md has the list and the limits).
- **New:** robust and priority-inheritance futexes, /proc/PID/task and
  mountinfo, signalfd, timerfd, POSIX timers, memfd_create with seals,
  pidfds, clone3, waitid, sigqueue, copy_file_range, fallocate, preadv and
  pwritev, sendmmsg and recvmmsg, mlock, capget.
- **New:** nice and CPU affinity have an effect; RLIMIT_AS and RLIMIT_DATA
  are enforced; writing to a running program is ETXTBSY.
- **New:** a vDSO for processes: reading the clock is no system call.
- **New:** display and input: virtio-gpu and virtio-input drivers,
  /dev/dri/card0 (legacy KMS with dumb buffers, page flips, DIRTYFB) and
  /dev/input/eventN (evdev with grab and revoke). Compared with Linux 6.12;
  docs/m10/REPORT.md lists what is missing (atomic KMS, GPU acceleration,
  sysfs classes).
- **Changed:** execve reads a program's pages as they are touched.
- **New:** /proc/sys/vm/dirty_writeback_centisecs sets how often dirty data
  is written back.
- **Changed:** every mount of devtmpfs shows the same file system.
- **Fix:** /proc/PID/exe was missing after fork, and is now a link to the
  file itself, also when that was deleted.
- **Fix:** a power cut in the middle of a rename on the EFI system partition
  could leave the new kernel image under two names. Repeating the update
  then stopped the volume with an I/O error, every time. The slot that was
  not being written stayed intact. 0.1.1 to 0.1.4 are affected.
- **Fix:** wait4 and waitid with __WCLONE refused valid flags or left
  zombies.
- **Fix:** a process was killed for lack of memory once it had touched
  256 MiB in total, even if it had given most of it back.
- **Fix:** large ext4 directories (hash index) were read as empty on file
  systems with metadata checksums.
- **Fix:** a deleted tmpfs file that was still mapped lost its contents.
- **Fix:** on a real CPU (seen with Hypervisor.framework on Apple Silicon)
  the first access to a UEFI variable stopped the kernel: "exception in a
  UEFI runtime service". The CPU still held a page table of the boot stub in
  its walk cache. QEMU's emulated CPU has no such cache, so no test showed
  it. 0.1.1 to 0.1.4 are affected wherever efivarfs is used: kernel updates.
- **Fix:** the kernel lock executed WFE and YIELD even when it was free. In
  QEMU with one thread for all CPUs both leave the translated code, at every
  system call and interrupt: four CPUs on one thread were almost three times
  slower than now. Hardware and QEMU with a thread per CPU are not affected.
- **Fix:** a disk that refuses writes (VIRTIO_BLK_F_RO) says so in BLKROGET,
  and mounting it or remounting it read-write is EACCES. It said writable,
  and the first write failed later.
- `make kernel` builds the release image alone: no test inputs, no network.

## 0.1.4

Update from 0.1.3: its image writes debug reports to the console, and it
contains test programs under other licences (below).

- **New:** the kernel boots without arguments. Firmware that starts
  \EFI\BOOT\BOOTAA64.EFI gives none; the kernel then runs in boot mode and
  its root is the only partition of the arm64 root type (Discoverable
  Partitions Specification). With several it stops and names them.
  /proc/cmdline shows the arguments that were used.
- **New:** block devices (/dev/vda, /dev/vda1) can be opened for reading:
  read, pread, lseek and the BLK size ioctls. Every open was ENXIO before,
  and opening for writing still is.
- **Changed:** the release image no longer contains the test programs, which
  were in every earlier one, against what NOTICE said: BusyBox (GPL-2.0),
  musl and LLVM runtime binaries of Alpine 3.21. It is 5.6 MB, not 26 MB.
  The boot modes m03 to m07 need the test image. The release has the licence
  text of the Go runtime and library (LICENSE.go).
- **Fix:** a release kernel wrote a report of all its goroutines to the
  console 60, 180, 420 and 900 s after it started. That belongs to the test
  images; a release does it only with the boot argument cookie.hangdump=1.
- **New:** raw IP sockets send and receive (IPv4 and IPv6), so `ping` works.
  They only served interface ioctls before. Not provided: fragmentation,
  the error queue, packet information and timestamps.
- **New:** /sys/class/net with lo and eth0 (read-only).
- **Fix:** /proc/net/dev showed 0 bytes for eth0 and no traffic at all for lo.
- **Fix:** a spin lock waited with WFE only. Where one host thread runs all
  CPUs in turn (QEMU `-accel tcg,thread=single`) every contended lock cost
  a whole time slice, and a busy system all but stood still.
- **Fix:** recvmsg on netlink and packet sockets did not report a truncated
  message (MSG_TRUNC). A ping to 255.255.255.255 is no longer answered.

## 0.1.3

Update from every earlier release: threaded programs could hang, and a
long-running system could run out of tmpfs space.

- **Fix, hang:** futex had only WAIT and WAKE. musl moves waiters with
  FUTEX_REQUEUE and does not check the answer, so a condition variable with
  several waiters could lose wakes and the program slept for ever. REQUEUE,
  CMP_REQUEUE, WAKE_OP and the BITSET forms (with CLOCK_REALTIME deadlines)
  now work as in Linux 6.12. Not provided: priority inheritance, futex_waitv.
- **Fix:** a futex wake that met a timeout or a signal was counted by the
  sender but reported as ETIMEDOUT or EINTR by the waiter.
- **Fix, leak:** replacing a tmpfs file by rename never gave its space back,
  nor did unmounting a tmpfs (nor its memory): after 256 MiB in total every
  write failed with ENOSPC. Space now follows the file: it is freed when
  the last link and the last open descriptor are gone.
- **Fix:** tmpfs ignored its mount options. size, nr_blocks, nr_inodes, mode,
  uid, gid and inode32/64 work, also on remount and in /proc/mounts and
  statfs; an unknown option is EINVAL. A write that only partly fits
  writes that part.
- **New:** fchmodat2. chmod of a symbolic link itself is EOPNOTSUPP.
- umount is refused (EBUSY) while a file of the mount is mapped.

## 0.1.2


Hardening release. Update from 0.1.0 and 0.1.1: any user could crash the
kernel or lose directories (the first three items).

- **Fix, crash:** sendfile to a tmpfs file at an offset near 2^63 was a
  kernel panic. All file writes (write, pwrite, writev, sendfile) now pass
  one check: offset overflow, RLIMIT_FSIZE, the largest file of the file
  system. A failed write beyond that limit no longer leaves a huge size on
  ext2/3/4; lseek and truncate refuse such offsets too.
- **Fix, data loss:** renameat2(RENAME_EXCHANGE) of a directory with one of
  the directories above it cut both off the tree.
- **Fix, data loss:** after a failed ext4 journal commit the metadata was
  dropped and the file system went on. A failed metadata write, commit or
  device flush now makes the volume read-only, and fsync, sync and msync
  report EIO from then on (they used to succeed on a stopped volume).
- **Fix (0.1.1):** unlink on a read-only efivarfs deleted the firmware
  variable although it returned EROFS; FS_IOC_SETFLAGS ignored read-only.
- **Fix (0.1.1):** vfat forgot a write barrier after a failed flush.
- A block that cannot be written fails the fsync of its own file, and no
  longer keeps the other files from the disk.
- **New:** hardware watchdog (Intel 6300ESB, QEMU `-device i6300esb`):
  `/dev/watchdog` with Linux's interface, and the boot argument
  `cookie.watchdog=N`: the hardware resets the machine unless user space
  takes the watchdog over within N seconds, even if the kernel hangs with
  interrupts masked. In a one-shot boot entry (UEFI BootNext) a trial
  kernel that hangs now falls back to the previous one. An init that is
  booted with it must open /dev/watchdog (busybox `watchdog`), or stop it
  by writing `V` before closing.
- open(2) at the descriptor limit fails with EMFILE before it does anything;
  it used to leave a created file or an open pty behind.
- Remounting read-only is refused (EBUSY) while files on the mount are open
  or mapped for writing; moving a directory to another parent needs write
  permission on the directory, both as on Linux.
- The boot image no longer depends on the directory it is built in.

## 0.1.1

Update from 0.1.0: it can lose files on ext2, ext3 and ext4.

- **Fix, data loss (0.1.0 affected):** a directory not yet read in this boot
  was taken for empty on ext2/3/4: rmdir removed it with its contents, and
  a rename wrote it back empty.
- UEFI: the arm64 Image is also a PE32+ EFI application (own EFI stub,
  Assembly): UEFI firmware starts it directly, boot arguments come from the
  load options; the `-kernel` (Linux boot protocol) path is unchanged.
- UEFI runtime services in physical mode (variables), with an identity
  root that maps firmware code W^X from the memory attributes table.
- efivarfs (`/sys/firmware/efi/efivars`), the Linux interface: validation
  of the well-known boot variables, immutable non-boot variables.
- A/B boot entries with BootNext trials, BootOrder commits and rollback;
  `panic=N`, `reboot(2)` RESTART (PSCI reset), `/proc/cmdline`.
- vfat (FAT12/16/32, long names), read and write, with a crash-safe write
  order; `mount -t vfat`. Cookie installs kernel images on the ESP itself.
- efivarfs and vfat match Linux 6.12 in a differential run under the same
  firmware (scripts/fsdiff.sh); efivarfs statfs reports the store sizes.
- `panic=N` also covers Go runtime panics and shim fatal errors.
- Fixes: sendfile into sysctl files bypassed the write handler; ext4
  directory load errors are logged instead of silently reading as empty.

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
