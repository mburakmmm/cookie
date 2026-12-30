# Cookie

**Cookie** is an independent operating-system kernel written in Go (with Assembly where Go cannot be used safely) that targets the **Linux application ABI**. The goal is that ordinary Linux binaries (arm64 and x86-64) run on it, so there is no new syscall interface and no separate software ecosystem. **Cookie OS** will be the official distribution, but the kernel stands on its own.

> **Status:** early research. Milestones **M00** (stock Go runtime feasibility), **M01** (shim foundations: GICv3 interrupts, timer preemption, SMP on 1/2/4 CPUs), **M02** (Linux signal delivery, Go async preemption, 10-minute stress runs), **M03** (EL0 Linux processes), **M04** (static musl/BusyBox userland) and **M05** (dynamic ELF, musl loader, procfs, BusyBox init as PID 1) have **passed**; **M06** (persistent I/O and networking), **M07** (Alpine ARM64 base system), **M07.5** (performance: 4.6× → 2.85× of Linux 6.12 on the same TCG profile) and **M07H** (Alpine hardening: its own init, real workloads, no leaks) pass their gates and await their CI full runs. **M08** (Cookie OS/Base, copkg and the kernel release) works locally and awaits its CI full run. **M12** ports all of it to x86-64. **M09** (unmodified glibc programs from Debian 13) and **M10** (display, input and a Wayland desktop written in Go) have passed their local gates; CI does not run those two. An unmodified Alpine `busybox-static`, static musl C/C++ programs and a stock Go binary boot from an initramfs and run shell scripts, pipelines, job signals and interactive console input with output identical to Linux 6.12. Unmodified dynamic Alpine binaries (busybox, musl `ld.so`, shared libraries, cgo Go) also run, with BusyBox init as PID 1.

[![m00](https://github.com/mburakmmm/cookie/actions/workflows/m00.yml/badge.svg)](https://github.com/mburakmmm/cookie/actions/workflows/m00.yml)

## Key ideas

- **Unmodified upstream Go.** The kernel is an ordinary `GOOS=linux GOARCH=arm64` (or `amd64`) `CGO_ENABLED=0` Go binary, built by the pinned official toolchain. Cookie does not fork or patch the compiler, linker or runtime, and it has no custom `GOOS`. `scripts/verify-goroot.sh` checks that the toolchain is byte-identical to the official archive.
- **Cookie Shim.** A small layer between the hardware and the Go runtime. It provides the Linux services the stock runtime expects (memory, threads, futex, time, epoll, and more) on bare metal. Shim code that runs at trap time is machine-checked by `cmd/shimcheck` on every build: it may not enter the runtime, grow the stack, emit write barriers or use `g`.
- **Linux ABI by behaviour.** Compatibility is judged by semantic tests against a Linux 6.12 reference, not by how many syscall numbers exist. Unimplemented calls fail honestly; they never return fake success.
- **ARM64 first.** The primary platform is QEMU `virt` (TCG) on Apple Silicon macOS. x86-64 (QEMU `q35`, UEFI) is the second port: the same common code and the same tests.
- **Modular monolith.** EL1 kernel plus shim; Linux applications run at EL0 (x86-64: ring 0 and ring 3).

## What works today

- **M00:** the stock Go runtime boots at EL1 under the shim on QEMU virt and runs these smoke tests: GC, goroutines, channels, mutexes, timers, `select`, stack growth and multiple OS threads. It then shuts down cleanly through PSCI. See [`docs/m00/`](docs/m00/REPORT.md).
- **M01:** the Go runtime runs truly in parallel on 1, 2 or 4 CPUs (measured speedup of 3.3–3.7x on 4 vCPUs). It uses GICv3 interrupts, a one-shot virtual timer with time-slice preemption of OS threads, and WFI idle with IPI wake-ups. Other M01 features: TLB shootdown, page-table reclamation, CPU-time clocks, virtio-rng entropy for hosts without FEAT_RNG (including QEMU HVF on Apple Silicon), and EL2 entry. 38 guest tests check runtime syscall semantics against Linux errno behaviour. See [`docs/m01/`](docs/m01/REPORT.md).
- **M02:** Linux/arm64 signal delivery for the runtime: `tgkill`/`kill`, real `rt_sigframe` frames, `rt_sigreturn`, masks, alternate stacks, SA_RESTART/EINTR for interrupted syscalls. Faults become signals (SIGSEGV/SIGBUS/SIGILL/SIGTRAP). The stock runtime's async goroutine preemption works unmodified, nil dereferences are recoverable Go panics, and register, FP/SIMD and TLS state survive signal frames. Gate: 25 clean boots, 10-minute stress on 1/2/4 CPUs with default GC (zero violations), baseline GC-pause, latency, throughput and lock-contention measurements. See [`docs/m02/`](docs/m02/REPORT.md).
- **M03:** EL0 processes. Each process has its own address space: the kernel runs in the upper half of TTBR0, process pages are ASID-tagged and never executable from EL1, and PAN is on. Every EL0 exception becomes an upcall to normal Go kernel code (`kernel/linux`), which provides the L1 Linux ABI: static ELF loading with argv/envp/auxv, mmap/brk/mprotect with demand paging, fork/vfork/threads, futex, wait4, signals with Linux frames, credentials and permission checks, eventfd/epoll. Hostile processes (kernel reads/writes/jumps, privileged instructions, PSCI calls, forged signal frames, bad syscall pointers, memory hogs, fork bombs) die or get EFAULT/EAGAIN while a victim process and the kernel stay correct. A differential run of the same ELFs on Linux 6.12 matches line for line. See [`docs/m03/`](docs/m03/REPORT.md).
- **M04:** a VFS in Go: tmpfs filled from an embedded initramfs, Linux path resolution and permission rules, `/dev` nodes, file syscalls, `execve` (incl. `#!` and setuid), pipes/FIFOs, `ppoll`/`pselect6`, a console TTY with termios, line editing, echo, `^C` signals, sessions and controlling terminals. Userland inputs are pinned Alpine 3.21 packages (busybox-static 1.37.0, musl 1.2.5, libc++ 19), downloaded at build time. The same initramfs boots Linux 6.12 for a line-by-line differential (7 scenarios, 0 differences). See [`docs/m04/`](docs/m04/REPORT.md).
- **M05:** `PT_INTERP` loading with the unmodified musl `ld.so`, private file mappings, real `vfork`, `mount` with procfs/sysfs/tmpfs/devtmpfs, PID 1 semantics for a user init. BusyBox init boots the dynamic Alpine busybox; shared libraries, TLS, `dlopen` and a cgo Go binary work; the same initramfs on Linux 6.12 matches line for line. See [`docs/m05/`](docs/m05/REPORT.md).
- **M06:** virtio-mmio drivers in Go (virtio-blk, virtio-net) over small shim device primitives; ext2 with a page cache, MAP_SHARED and `mount -t ext2`; an IPv4 stack (ARP, ICMP, UDP, TCP with retransmission) and Linux sockets (AF_INET, AF_UNIX). A disk image survives reboots (`e2fsck` clean after every boot), TCP survives 1-in-7 segment loss, and the same image and network setup on Linux 6.12 give identical output over three boots. See [`docs/m06/`](docs/m06/REPORT.md).
- **M07:** the official Alpine 3.21 aarch64 minirootfs boots from a virtio disk (initramfs, `switch_root`); `apk` installs bash, python3, curl, openssl and OpenRC from a local copy of the signed repository; bash (interactive, job control), python3, curl with TLS 1.3, Go and accounts work; Alpine's own BusyBox init + OpenRC boot runs; output is identical to Linux 6.12 on the same disk. New kernel features: file locks (flock, POSIX, OFD), `MS_MOVE`, `/proc/<pid>/fd` magic links, `setitimer`, fs ids. See [`docs/m07/`](docs/m07/REPORT.md).
- **M07H:** Alpine boots with its own BusyBox init and OpenRC (syslog, DHCP networking, crond, sshd, nginx) and runs sshd/ssh/scp with ptys, nginx (epoll, sendfile, parallel clients), gcc/make, git, sqlite (WAL), tmux/vim and python multiprocessing with output identical to Linux 6.12; a 12-iteration soak shows no descriptor, pty or process growth. New kernel features: rtnetlink, AF_PACKET, Unix98 ptys, SCM_RIGHTS, rlimits, O_ASYNC, shared futexes, MAP_SHARED anonymous/tmpfs memory, mapped files outliving unlink. Remaining gaps are listed in [`docs/m07h/ABI_STATUS.md`](docs/m07h/ABI_STATUS.md). See [`docs/m07h/`](docs/m07h/REPORT.md).

- **M09:** unmodified Debian 13 arm64 packages (glibc 2.41): Bash, Python, Git, curl with TLS 1.3, SQLite, GCC, Debian's own Go toolchain and cgo, with output identical to Linux 6.12 on the same disk. New kernel features: robust and PI futexes, `/proc/<pid>/task`, signalfd, timerfd, POSIX timers, sealed memfds, pidfds, a vDSO, enforced `RLIMIT_AS`. See [`docs/m09/`](docs/m09/REPORT.md).
- **M10:** virtio-gpu and virtio-input drivers, `/dev/dri/card0` (legacy KMS, dumb buffers) and `/dev/input/eventN`, equal to Linux 6.12 line by line and pixel by pixel. On them runs Cookie Desktop, a Wayland compositor and applications in Go: graphical login, launcher, windows, terminal, file manager, settings, text editor. Debian's unmodified `weston-terminal` and other Wayland clients run on it too. If the compositor crashes, the login screen returns and the kernel runs on. Software rendering, QEMU only. See [`docs/m10/`](docs/m10/REPORT.md).

![Cookie Desktop: files and a terminal](docs/m10/evidence/09-files-copy.png)

## Quick start (macOS, Apple Silicon)

```bash
brew install qemu lld dtc
```

```bash
make toolchain verify-goroot   # fetch and verify the pinned official Go archive
```

```bash
make build                     # boot stub + stock Go kernel ELF + bootable image
```

```bash
make test-host test-m00 test-m01 test-m02 test-m03 test-m04 test-m05 test-m06 test-m07   # host unit tests and the QEMU boot gates
```

`./scripts/run.sh` boots the image on the serial console. Arguments after it go to the kernel command line, for example `./scripts/run.sh m01` or `./scripts/run.sh shim.trace=1`. Environment variables select the profile: `SMP=4`, `ACCEL=hvf CPU=host RNG=1`, or `MACHINE=virt,gic-version=3,virtualization=on`.

Every script takes `ARCH=amd64` for x86-64 (built into `build/amd64`, emulated on a Mac), for example `ARCH=amd64 make build` and `ARCH=amd64 ./scripts/run.sh m01`.

## Testing

Five tiers (`scripts/tier.sh`); each builds first and runs the host tests.

| Tier | When | What | Time (M4 Mac) |
|---|---|---|---|
| `make dev` | every edit | the suites of `quick` on the Mac's own CPU (HVF); the A/B test updates from this source under another version, not from the last release. For feedback, not evidence: emulation (TCG) is the reference | ~90 s |
| `make quick` | before a commit | host tests, each milestone suite once on 2 vCPUs, Linux 6.12 differentials (M03 to M10), 30 s stress; with 8 or more CPUs the long suites run beside each other | ~6 min |
| `make gate` | before a push and a release | what `quick` runs; on arm64 Debian, Alpine, Arch and the desktop on the Mac's own CPU (emulated they run in the x86-64 gate, `quick`, `deep` and `full`); a suite that fails beside the others is run once more alone, and the result says so | ~7 min arm64, ~12–20 min x86-64 |
| `make deep` | when asked for: after large changes to what CI has no inputs for (M09, M10, M11) | 1/2/4 vCPUs × 2 runs, one suite after the other; the deep set only for what changed since `origin/main` | ~35 min |
| `make full` | on CI, every night and for tags | the milestone gates as reported: 5 runs per profile, serialised TCG, HVF secondary, 3 × 600 s stress, sequential boots | ~1 h |

`ARCH=amd64 make quick` and `ARCH=amd64 make full` run the same suites on x86-64; `dev` is for arm64 only, since it needs the Mac's own CPU.

`quick` and `gate` run the suites beside each other in a fixed number of places (`SLOTS`, half the CPUs), and keep what the reference Linux said in M09 and M11 (`build/ref-cache`, only from runs in which Cookie said the same; a changed test, disk or kernel package starts it again; `REF_CACHE=0`: always).

Suites write to `artifacts/logs/`. When one passes, `scripts/sweep.sh` removes the disk images and programs it made and leaves the logs; a failed run is kept until the suite runs again (`KEEP=1` keeps everything).

CI runs `quick` for both architectures on every push and `full` nightly, on `m*-pass` tags and on manual dispatch (`gh workflow run m00.yml -f tier=full`). A milestone is closed, and a release goes to `stable`, only on a green `full` run; `testing` needs a green `gate` on both architectures and no unexplained failure of the last `full`. CI has no inputs for M09, M10 and M11 and skips them: they run on the Mac. Single gates stay available as `make test-m00` … `make test-m04`; their knobs are in `scripts/gatelib.sh`.

## Repository layout

| Path | Contents |
|---|---|
| `arch/` | CPU primitives (`_arm64`, `_amd64`); `arch/arm64/`, `arch/amd64/`: boot stubs (EFI, page tables, ELF loader) |
| `shim/` | Cookie Shim: exception entry, trap dispatch, memory, threads, futex, fds, epoll |
| `platform/` | Device-tree reader, QEMU virt devices (PL011, PL031, PSCI) |
| `cmd/` | Host tools: `mkimage` (image + provenance manifest), `shimcheck` (trap-path verifier) |
| `kernel/` | Kernel entry programs (currently the M00 test kernel) |
| `scripts/` | Reproducible toolchain, build, run and gate scripts |
| `docs/` | ADRs, milestone reports, runtime contract, evidence |

## Design documents

Written in Turkish. These are the binding specifications:

- [VISION.md](VISION.md): goals, scope, non-goals
- [ARCHITECTURE.md](ARCHITECTURE.md): layers, security and distribution boundaries
- [SHIM.md](SHIM.md): upstream runtime contract, bootstrap, feasibility gates
- [LINUX_ABI.md](LINUX_ABI.md): compatibility profile and testing
- [ROADMAP.md](ROADMAP.md): milestones and exit gates
- [AGENTS.md](AGENTS.md): working contract for contributors and coding agents
- [docs/adr/](docs/adr/): architecture decision records

## Roadmap

| Milestone | Topic | Status |
|---|---|---|
| M00 | Stock Go ARM64 runtime feasibility | ✅ passed |
| M01 | Shim foundations: memory, interrupts, timer, SMP | ✅ passed |
| M02 | Full Go runtime maturity (signals, async preemption, stress) | ✅ passed |
| M03 | Protected EL0, processes, Linux syscall dispatch | ✅ passed |
| M04 | Static musl/BusyBox userland: VFS, initramfs, execve, pipes, TTY | ✅ passed |
| M05 | Dynamic ELF, musl loader, procfs/sysfs, PID 1 init | ✅ passed |
| M06 | Persistent I/O, networking (VirtIO, ext2, page cache, sockets) | ✅ passed (gate); CI full: the serialised profile timed out; fixed (M08H report, section 9), CI full not run since |
| M07 | Alpine ARM64 userland | ✅ passed (gate; CI full pending) |
| M07.5 | Performance (measured; I/O and upcall paths) | gate passed |
| M07H | Alpine hardening: own init, real workloads, measured gaps | gate passed |
| M08 | Cookie OS/Base, copkg, kernel release | works locally; CI full pending |
| M09 | glibc: Debian 13 programs (Bash, Python, Git, curl, SQLite, GCC, native Go, cgo) | ✅ passed locally ([report](docs/m09/REPORT.md)) |
| M10 | Cookie Desktop (VirtIO GPU, DRM/KMS, evdev, Wayland) | ✅ passed locally ([report](docs/m10/REPORT.md)) |
| M10.5 | Public package repository, Cookie App Store, live medium and installation | ✅ passed locally ([report](docs/m10.5/REPORT.md)) |
| M12 | x86-64 (QEMU q35, UEFI), kernel and Cookie OS; done before M11 | see [report](docs/m12/REPORT.md) |
| M11 | Arch Linux ARM | planned |

See [ROADMAP.md](ROADMAP.md) for each milestone's exit criteria.

## License

[BSD-3-Clause](LICENSE). Cookie contains no Linux kernel (GPL) source. Linux is used only as a behavioural reference.
