# Cookie — Linux ABI uyumluluk sözleşmesi (v0.1)

## 1. Amaç

Cookie'nin public application ABI'si Linux/arm64'tür; ikinci port Linux/amd64. Linux 6.12 kaynak ve çalıştırılabilir Linux reference ortamı başlangıç karşılaştırma profili, **tam uyumluluk iddiası değil**. Syscall sayısı tek başına KPI değildir: desteklenen feature/semantics, gerçek ELF uygulama senaryosu ve izolasyon birlikte ölçülür. Go runtime için ayrı private shim contract (SHIM.md) bu user ABI'yi otomatik olarak sağlamaz.

## 2. ABI yüzeyleri

- **Syscalls:** arch-specific numbers, argument convention, exact raw return, errno, flags, struct sizes/layout/alignment, time32/time64 ilgili mimariye göre. ARM64 x8 number, x0–x5 args, x0 raw result. AMD64 port farklı ABI kullanır; ARM tablosu reuse edilmez.
- **ELF:** ELF64 little-endian EM_AARCH64; ET_EXEC ve test edilen ET_DYN/PIE, PT_LOAD, PT_INTERP, PT_TLS, GNU stack/protection flags, entry point, initial stack/auxv, dynamic linker ve shared libraries. Relocation'ların çoğunu userspace loader uygular; kernel tüm ELF dinamik linker işini üstlenmez. Header/segment/string bounds ve mapping permissions test edilir. Default ASLR daha sonraki security gate'te uygulanır; dev image'ta devre dışı ise açıkça belirtilir.
- **Process:** Linux PID/TID/thread groups, parent-child, exit/wait status, execve, clone ve desteklenen flags, COW fork/vfork semantics, fd inheritance/CLOEXEC, signals, process group/session, credentials, rlimits. ARM64 libc'deki `fork()` çağrısı clone tabanlı olabilir; exact syscall profilini ölç.
- **Memory:** mmap shared/private/anonymous/file, munmap/mprotect/brk/mremap madvise variants, page-alignment, zero-fill, offset, permissions, fault semantics. Shared mapping ve futex key oluşturma; user pointers güven sınırıdır.
- **Files:** path resolution, symlink, inode/file descriptions, fd duplication, stat/statx, openat, directory iteration, rename/unlink/permissions, pipes, device files, poll/select/epoll. VFS mount ve pseudo-filesystem semantiği önemlidir.
- **Network/IPC:** Linux socket ABI, Unix sockets, TCP/UDP/IP, select/poll/epoll, options, ancillary data, nonblocking, timeouts, signal interruptions; gerekli netlink ve `ioctl` subset'leri. Eventfd/timerfd/signalfd gibi fd primitives.
- **Timing/signals:** clock_gettime, timers, sleep, monotonic time, signal action/mask/altstack, tgkill/kill, rt_sigreturn, EINTR/restart semantics; exact frame ve return context.
- **System interfaces:** /proc, /sys, /dev, uname, sysinfo, getrandom, getauxval through auxv, identity and capabilities. Uname compatibility mode belgeli olacak; Linux release string feature desteğinin kanıtı değildir. Hostname, kernel identity ve Cookie version ayrı diagnostics ile görünür tutulur.
- **Kamera (M18.1):** `/dev/videoN`, V4L2'nin tek düzlemli yakalama arayüzü: `QUERYCAP`, biçim/boyut/kare süresi sayımı ve seçimi, `REQBUFS`/`QBUF`/`DQBUF`/`STREAMON` (yalnız `V4L2_MEMORY_MMAP`), denetimler (`G/S_CTRL`, `EXT_CTRLS`), poll. Yok: `EXPBUF`, `USERPTR`, `DMABUF`, `CREATE_BUFS`, olaylar, `read()`. Linux ile satır satır karşılaştırılmadı; birim testi ve gerçek kamera ile denendi.
- **Display/input (M10):** `/dev/dri/card0` DRM/KMS'in eski (atomic olmayan) arayüzü ve dumb buffer; `/dev/input/eventN` evdev. Karşılaştırma: `tests/m10/abi`, 6.12 ile satır satır ve piksel piksel. Eksikler: [docs/m10/REPORT.md](docs/m10/REPORT.md), bölüm 6.

## 3. Uygulama stratejisi

```text
Linux syscall trap frame → arch syscall decoder
       → ABI type/flags/pointer translation
       → kernel API (Task, MM, VFS, Socket, Signal, …)
       → ABI-specific result / error / frame
```

Linux UAPI struct'larının binary layout'u ile Go struct'larının doğal layout'unu karıştırma; explicit marshal/validation veya size/offset assertions kullan. `unsafe` ve user pointer cast sınırlandırılır; copyin/copyout explicit task/mm ownership ile. Syscall handler EL0 source için privilege ve credential kontrol eder; runtime shim private host contract'ını user request ile çağırmak yasaktır. `ioctl` request number ve pointed buffer semantics device bazında doğrulanır; bilinmeyen request doğru Linux error döndürür.

Unsupported syscall → `-ENOSYS` (raw ABI). Unsupported flags/features için referans Linux ve syscall contract'a göre `-EINVAL`, `-EOPNOTSUPP`, `-ENOTTY`, vb. Başarı sahte döndürülmez. Bir libc fallback'i çalıştırmak için unsupported syscall'a varmış gibi davranma; probed features/auxv/capabilities gerçek destekle tutarlı olmalı. `getrandom` gerçek entropy; güvenli seed yoksa doğru block/error, release'de deterministik fake RNG yok.

## 4. Compatibility tiers

| Tier | Beklenen çıktı | Öne çıkan işler |
|---|---|---|
| L0 | Shim contract, user ABI henüz yok | Go runtime M00–M02 |
| L1 | Statik ARM64 ELF, temel C/Go smoke | exec entry, EL0 process, read/write/exit, mmap/brk, clock/getrandom |
| L2 | Statik musl BusyBox, process/fs primitives | openat, stat, getdents, pipes, dup, clone/wait, signal basics, TTY |
| L3 | Dynamic musl ve Alpine minimal rootfs | PT_INTERP, TLS/auxv, filesystem, thread/futex, epoll, socket, /proc/dev/sys, init, terminal |
| L4 | glibc, Bash, Python, Go, curl, Git, SQLite senaryoları | dynamic glibc loader, thread/TLS, rseq/futex probes, richer signal, files/network/locking; native Go toolchain ayrı test |
| L5 | Arch Linux ARM (sonra native AMD64 Arch) | glibc/pacman, geniş UAPI, mount, service manager/systemd gereksinimleri (ayrı test) |
| L6 | Container workload subset | namespaces/cgroups, access control/seccomp, mount/netlink, OCI integration |
| L7 | İleri Linux yüzeyi | io_uring, advanced device ioctls, BPF, tracing, ileri isolation — ayrı kapsam/onay |

**Durum (2026-12-26):** L4 satırındaki adlandırılmış uygulamalar, yerel Go araç zinciri ve cgo dahil, Debian 13 paketleriyle `verified`; `rseq` yok (ENOSYS, glibc onsuz çalışır). Kanıt ve sınırlar: [docs/m09/REPORT.md](docs/m09/REPORT.md).

**Durum (2026-12-29):** L5 satırı ölçülen kapsamda (`pacman`, systemd PID 1) ve L6 satırından `bubblewrap` ile `crun`, Arch Linux'un değiştirilmemiş paketleriyle iki mimaride çalışır.

**Bilinen sapma (uyku, 2026-12-29):** `CLOCK_MONOTONIC` uykuda ilerler; Linux'ta durur, uykuyu yalnız `CLOCK_BOOTTIME` sayar. Uykudan uzun süreli zamanlayıcılar bu yüzden uyanınca hemen dolar. `AF_BLUETOOTH` ailesinde yalnız `BTPROTO_HCI` kullanıcı kanalı vardır; öbür protokoller `EPROTONOSUPPORT`, öbür kanallar hata döndürür.

**Yalıtım (M11, 2026-12-29).** Ad alanları, cgroup v2, seccomp, Landlock, bağlama arayüzü ve `mqueue` 6.12 ile satır satır karşılaştırılır ([docs/m11/REPORT.md](docs/m11/REPORT.md)). Olmayanlar ve sapmalar:

- **Çağrılar (`ENOSYS`):** `bpf`, `io_uring`, `keyctl`, `rseq`, `statmount`, `listmount`, System V IPC, `fanotify`.
- **`ptrace` (2027-01-01):** 6.12 ile satır satır karşılaştırılır (`tests/m11/ptrace`), Debian'ın `strace` ve `gdb`'si de (`tests/m09/disk/cookie/tests/75-debug.sh`). Donanım kesme ve izleme noktası yoktur (yuva sayısı 0, yazma `ENOSPC`; `gdb` yazılımla izler). Yok: `PTRACE_PEEKSIGINFO`, `SECCOMP_GET_FILTER`, `GET_RSEQ_CONFIGURATION`, `SINGLEBLOCK`, x86 `SYSEMU`, arm64 `PAC`/`MTE`/`SVE` yazmaç kümeleri. Çekirdek dökümü (core dump) dosyası yazılmaz.
- **cgroup v2:** yalnız `cpu`, `memory`, `pids`. `io`, `cpuset`, PSI yoktur; takas `memory.swap.{current,max,high,events}` ile sayılır ve sınırlanır (`high` yavaşlatmaz, yalnız saklanır), `zswap` dosyaları yoktur; iş parçacığı düzeyinde gruplar `EOPNOTSUPP`. `memory.stat` yalnız anon, file, shmem sayar.
- **Ad alanları:** zaman ad alanı yoktur. `veth`, köprü ve ağ kartını başka ad alanına taşıma yoktur. Çok iş parçacıklı süreçte `unshare(CLONE_FILES)` `EINVAL`. Ad alanı sayısının sınırları (`/proc/sys/user/max_*_namespaces`) her kullanıcı ad alanında ve kullanıcı başına sayılır; inotify sınırları kullanıcı ad alanı başına değildir. İlk sürecin grup ve oturum numarası 1'dir (Linux'ta 0).
- **Yetkiler:** dosya yetkileri yoktur (xattr yok).
- **seccomp:** strict kip x86'da TSC'yi kapatmaz.
- **Bağlama:** `RESOLVE_CACHED` hep `EAGAIN`; kimlik eşlemeli bağlama `EINVAL`; dosya tanıtıcıları yalnız cgroup2 için; paylaşılan üst bağlamanın altına bağlama yoktur; `O_TMPFILE` ve soket `mknod` `EOPNOTSUPP`.
- **inotify:** `execve` ile ya da eşlenmiş dosyadan okuma bildirilmez.
- **unix soketleri:** `MSG_OOB` ve `SO_PEEK_OFF` yoktur; yalnız birbirine gönderilmiş soketler toplanmaz.
- **`mqueue`:** iletiler cgroup'un belleğine sayılmaz (kullanıcının `RLIMIT_MSGQUEUE` sınırına sayılır).
- **`ioprio_set`:** saklanır ve söylenir; disk istekleri buna göre sıralanmaz.
- **Terminaller:** sanal konsol (`/dev/tty1`…) yoktur; `/sys/class/tty` yalnız konsolu, `tty`, `ptmx` ve seri hattı gösterir.
- **CPU topolojisi:** her CPU, tek paketin ayrı bir çekirdeği olarak bildirilir.

**Sanal ağ arayüzü (M11.5, 2026-12-30).** `/dev/net/tun`, arayüz adresleri, yollar, başka tablolar ve kurallar (`ip rule`) 6.12 ile satır satır karşılaştırılır (`scripts/m11.py`, `tun` bölümü). Değiştirilmemiş Tailscale, Cookie ile Linux arasında dört yönde denenir (`scripts/m115ts.py`). Olmayanlar ve sapmalar:

- **TUN:** yalnız IP düzeyi (`IFF_TUN`). `IFF_TAP`, çok kuyruk (`IFF_MULTI_QUEUE`), UDP parçalama (`TUN_F_USO*`) ve BPF süzgeçleri hata döndürür.
- **Kurallar:** hizmet türü, port, protokol, kullanıcı aralığı, `goto` ve bölge (`realms`) `EOPNOTSUPP`. Yerel tablonun 0 numaralı kuralı silinemez, yerel tablo değiştirilemez.
- **Yollar:** `ip route get`, çok yollu yönlendirme ve yol başına MTU yoktur.
- **Paket süzme:** nftables ve iptables yoktur. Tailscale bu yüzden `--netfilter-mode=off` ile çalıştırılır; Cookie paketleri arayüzler arasında iletmez (yönlendirici değildir).
- **IPv6:** aşağıdaki bölüme bakın.

**IPv6 ve takas alanı (M18.1, 2026-12-31).** İkisi de 6.12 ile satır satır karşılaştırılır (`scripts/m11.py`, `ip6` ve `swap` bölümleri). Olmayanlar ve sapmalar:

- **IPv6 var:** parçalama ve birleştirme, yol MTU'su, komşu denetimi (NUD), MLDv2, yönlendirici bildirimleri (yol önceliği, ad sunucuları `RTNLGRP_ND_USEROPT` ile), kalıcı özel adresler (`addr_gen_mode`, `stable_secret`), `disable_ipv6`. `/proc/sys/net/ipv6/conf` altında yalnız bu üçü yazılır; öbürleri salt okunur.
- **IPv6'da olmayanlar:** DHCPv6 (kullanıcı programı işidir; Cookie OS'de yok), programların çok noktaya yayın grupları (`IPV6_JOIN_GROUP`, `IP_ADD_MEMBERSHIP`), geçici adresler (RFC 8981). 1280 baytın altını isteyen "Packet Too Big" iletileri yok sayılır.
- **Takas:** `swapon`, `swapoff`, `/proc/swaps`; disk, bölüm ya da ext4 dosyası. Yazılan her sayfa şifrelenir ve değişikliğe karşı denetlenir; anahtar her `swapon`'da yenidir, bu yüzden uykuya diskten dönüş (hibernation) yoktur. `SWAP_FLAG_DISCARD` kabul edilir ama bir şey atılmaz.
- **Takasa gitmeyenler:** paylaşılan bellek ve tmpfs, `fork` sonrası hâlâ paylaşılan sayfalar, `mlock` ile kilitlenenler. Blok boyu 4 KiB olmayan dosya sistemindeki takas dosyası `EINVAL`.
- **`/proc/vmstat`:** yalnız `nr_free_pages`, `pswpin`, `pswpout`. `/proc/sys/vm/swappiness` 0–200; yalnız dosya önbelleği ile süreç sayfaları arasındaki sırayı değiştirir, Linux'taki oranı vermez.

**Programların dosya sistemleri (M20, 2026-12-30).** `/dev/fuse` (sürüm 7.41) 6.12 ile satır satır karşılaştırılır (`scripts/m11.py`, `fuse` bölümü): bağlama, adlar, okuma ve yazma, izinler, bildirimler, kesilen istekler, biten sunucu, oradan çalıştırılan program. Olmayanlar ve sapmalar:

- **Önbellek:** okunan içerik saklanmaz, her `read` programa gider (`FUSE_WRITEBACK_CACHE`, `FUSE_CACHE_SYMLINKS` önerilmez). Eşlenen ya da çalıştırılan dosya bütün olarak okunur; en çok 256 MB.
- **`mmap`:** yazmaya açık bir dosyanın paylaşılan eşlemesi `ENODEV`.
- **Olmayanlar:** `ioctl`, `poll`, xattr, kilitleri programa sorma (`flock` ve POSIX kilitleri çekirdektedir), `splice` ile taşıma, passthrough, DAX, `fuseblk`, `cuse`, virtiofs. `copy_file_range` `EXDEV` döner; `cp` o zaman okuyup yazar.
- **Sıra:** aynı dizinde aynı anda birden çok ad aranabilir; Linux'ta bunu program ister (`FUSE_PARALLEL_DIROPS`).
- **`umount -l`:** açık dosyalar çalışmayı sürdürür; çalışma dizini orada olan programa `ENOTCONN` döner.

**Bilinen sapma (vfat, 2026-12-29):** vfat'ta dosyayı büyüten bir `truncate` yer bitince başarısız olursa Cookie o çağrının aldığı kümeleri geri verir ve dosya eski boyunda kalır; Linux 6.12 dosyayı yarım büyümüş bırakır. İkisi de `ENOSPC` döner. Karşılaştırma testi (`tests/m08/fsdiff`) bu adımı bu yüzden yalnız exFAT'ta koşar.

Tiers strict öncelik rehberidir; bir sonraki tier için gerekli syscall önceden eklenebilir ancak tier tamamlandı diye etiketlenmez. Linux 6.12 referansındaki her syscall uygulanana kadar 100% sayı kullanılmaz; tam uygulama davranışı bile Linux iç kernel modules ABI'si anlamına gelmez.

## 5. Syscall backlog (örnek aileler, tam liste değil)

| Aile | Öncelikli syscalls / davranışlar |
|---|---|
| L1 memory & entry | mmap, munmap, mprotect, brk, execve, exit, exit_group, uname, getrandom, clock_gettime |
| L2 files & process | openat, close, read, write, readv/writev, lseek, fstat/newfstatat, getdents64, unlinkat, renameat, mkdirat, readlinkat, pipe2, dup/dup3, fcntl, clone, wait4/ waitid (gerektiğinde), kill, tgkill, getpid/gettid |
| L3 threading, terminal & I/O | futex, set_tid_address, set_robust_list, rt_sigaction, rt_sigprocmask, rt_sigreturn, sigaltstack, ioctl TTY subset, poll/ppoll, pselect6, epoll_create1, epoll_ctl, epoll_pwait, eventfd2, timerfd, nanosleep |
| L3 network | socket, bind, listen, accept4, connect, sendmsg/recvmsg, get/setsockopt, sendto/recvfrom, shutdown, getsockname/getpeername |
| L4+ probes & modern variations | clone3, openat2, statx, rseq, prlimit64, memfd_create, fsync/fdatasync, flock/fcntl locks, robust futex, prctl, scheduling/affinity, mount/unshare as required |

Bazı syscalls arch'a göre mevcut değildir veya libc alternatifi kullanır; Linux ARM64 syscall tablosundan doğrula, bir x86 syscall ismini ARM'a zorla ekleme. Futex variants, clone flags ve ioctl komutlarının tek bir handler'la görünmesi bütün alt semantiği tamamlamaz.

## 6. libc / language compatibility

Upstream unmodified musl Linux/arm64 binary'leri önce; mümkünse Alpine public rootfs ve in-tree-free build artifact kullan. Statik ELF (interpreter yok) ve dynamic ELF (PT_INTERP path ve dependencies) testleri ayrıdır. Dynamic musl loader, then glibc loader, TLS, relocation, symbol versions, file mapping, signal/thread behavior. libc userland bileşenidir; Linux ABI doğruysa özel libc fork'u gerekmemeli.

Go kernel toolchain CGO_ENABLED=0 olabilir; normal Linux userspace Go uygulamaları cgo'lu da olabilir, bunun desteği glibc/musl ve dinamik linking profiliyle ayrı ölçülür. Python extensions, Rust/C/C++ std runtime'ları, Go pure-Go/CGO seçenekleri ayrı. İlk MVP testleri guest içinde gerçekten çalıştırılır:

| Uygulama | Kanıt örneği |
|---|---|
| BusyBox | ls/cat/cp, pipeline, shell child process |
| Bash | script, subshell, signal/job control ve redirect |
| Python | Python process, stdlib import, file I/O, socket, threading |
| Go | unmodified binary + goroutines/timer/net/http; sonra guest native build test |
| curl | local controllable HTTP ve TLS endpoint, DNS veya resolver senaryosu |
| Git | init, commit (test identity), status, local clone ve kontrollü HTTPS fetch |
| SQLite | db create, transaction commit/rollback, restart persistence ve locking |

Test binary'lerinin target architecture, hash, compiler/libc, paket kaynağı/sürümü ve dependencies kaydedilir; Linux reference aynı binary'yi test eder. Public internet gerekmeyen deterministik network fixture tercih edilir. Başarı iddiası tam distribution boot, kernel module veya hardware driver desteğini kapsamaz.

## 7. Differential testing

QEMU Linux ARM64 reference (6.12 profile, config/version sabit) ve Cookie guest aynı test binary'leri ile çalıştırılır. Deterministik stdout/stderr, exit status, errno, bytes, file layout, scheduling bağımsız state ve externally observed behavior karşılaştırılır. PID, VA (ASLR), timestamp, concurrency ordering gibi değişken değerler semantik invariants ile normalize edilir; başarısızlığı gizlemek için diff ignore edilmez. Syscall microtests, libc integration, musl libc-test, seçili Linux Test Project testleri (lisans ve asset yönetimiyle) ve program-level fixtures eklenir.

Security tests: invalid/misaligned pointers, overflow, cross-page/protection, file descriptor use-after-close, malformed ELF, invalid signal frames, resource exhaustion, credential/path symlink race, concurrent clone/exit, network malformed inputs. Cookie kernel'i user crash ile düşürmemeli; unknown/unimplemented returns belgelenir.

## 8. Compatibility manifest ve yayın

Her release için machine-readable manifest (örn. `compat/linux-arm64.json`) ve okunabilir rapor üret. Durumlar: `unimplemented`, `partial`, `implemented-untested`, `verified`, `regression`. Bir syscall için supported flags, error behavior, reference tests, kernel commit, arch, Linux version, pass/fail/skipped, known deviations belirtilir. `verified` ancak işlevsel ve ilgili güvenlik/negatif testler geçerse. Kullanıcı uygulama uyumluluğu tier ve gerçek test profili ile birlikte raporlanır.

Linux syscall/UAPI tablolarını resmi referanslardan doğrula; farklı lisanslı kernel implementation kodunu doğrudan kopyalama. gVisor, Linux ABI semantic coverage yaklaşımı için yararlı referanstır; Cookie Linux syscall pass-through yapan bir host sandbox değildir, kendi kernel primitive'lerini uygular.

## Referanslar

- Linux userspace API: https://docs.kernel.org/userspace-api/
- Linux 6.12 kaynak tag: https://git.kernel.org/pub/scm/linux/kernel/git/torvalds/linux.git/tag/?h=v6.12
- gVisor compatibility: https://gvisor.dev/docs/user_guide/compatibility/
- musl: https://musl.libc.org/ ve https://wiki.musl-libc.org/getting-started
- Alpine: https://alpinelinux.org/
- Arch Linux ARM: https://archlinuxarm.org/about ; Arch Linux: https://archlinux.org/about/
- Linux Test Project: https://linux-test-project.github.io/
