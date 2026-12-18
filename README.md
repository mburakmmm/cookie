# Cookie

**Cookie** is an independent operating-system kernel written in Go (with Assembly where Go cannot be used safely) that targets the **Linux application ABI**. The goal is that ordinary Linux/arm64 binaries run on it, so there is no new syscall interface and no separate software ecosystem. **Cookie OS** will be the official distribution, but the kernel stands on its own.

> **Status:** early research. Milestone **M00** (stock Go runtime feasibility) has **passed**. **M01** (shim foundations: interrupts, timer, SMP) is in progress. Cookie does not run user programs yet.

[![m00](https://github.com/mburakmmm/cookie/actions/workflows/m00.yml/badge.svg)](https://github.com/mburakmmm/cookie/actions/workflows/m00.yml)

## Key ideas

- **Unmodified upstream Go.** The kernel is an ordinary `GOOS=linux GOARCH=arm64 CGO_ENABLED=0` Go binary, built by the pinned official toolchain. Cookie does not fork or patch the compiler, linker or runtime, and it has no custom `GOOS`. `scripts/verify-goroot.sh` checks that the toolchain is byte-identical to the official archive.
- **Cookie Shim.** A small layer between the hardware and the Go runtime. It provides the Linux services the stock runtime expects (memory, threads, futex, time, epoll, and more) on bare metal. Shim code that runs at trap time is machine-checked by `cmd/shimcheck` on every build: it may not enter the runtime, grow the stack, emit write barriers or use `g`.
- **Linux ABI by behaviour.** Compatibility is judged by semantic tests against a Linux 6.12 reference, not by how many syscall numbers exist. Unimplemented calls fail honestly; they never return fake success.
- **ARM64 first.** The primary platform is QEMU `virt` (TCG) on Apple Silicon macOS. x86-64 is a later target.
- **Modular monolith.** EL1 kernel plus shim; Linux applications run at EL0.

## What works today (M00)

The stock Go runtime boots at EL1 under the shim on QEMU virt and runs these smoke tests: GC, goroutines, channels, mutexes, timers, `select`, stack growth and multiple OS threads. It then shuts down cleanly through PSCI. Evidence for 10/10 consecutive boots plus panic and fault diagnostics is in [`docs/m00/`](docs/m00/REPORT.md).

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
make test-host test-m00        # host unit tests and the QEMU boot gate
```

`./scripts/run.sh` boots the image on the serial console. Arguments after it go to the kernel command line, for example `./scripts/run.sh shim.trace=1`.

## Repository layout

| Path | Contents |
|---|---|
| `arch/arm64/` | Boot stub (Linux Image protocol, page tables, ELF loader), CPU primitives |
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
| M01 | Shim foundations: memory, interrupts, timer, SMP | 🚧 in progress |
| M02 | Full Go runtime maturity (signals, async preemption, stress) | planned |
| M03 | Protected EL0, processes, Linux syscall dispatch | planned |
| M04–M07 | static/dynamic musl, VFS, VirtIO, Alpine ARM64 | planned |
| M08+ | Cookie OS, packages, glibc, desktop, x86-64 | planned |

See [ROADMAP.md](ROADMAP.md) for each milestone's exit criteria.

## License

[BSD-3-Clause](LICENSE). Cookie contains no Linux kernel (GPL) source. Linux is used only as a behavioural reference.
