# Cookie M03: EL0 Linux/arm64 syscall durumu (L1 profili)

Kapsam: `kernel/linux` (EL0 süreçleri). Runtime alanının özel sözleşmesi ayrıdır: [`docs/m00/RUNTIME_CONTRACT.md`](../m00/RUNTIME_CONTRACT.md).

Referans: Linux 6.12.107 (Debian trixie `linux-image-6.12.107+deb13-cloud-arm64-unsigned`), aynı QEMU `virt` profilinde. Bu kernel `scripts/linux-ref.sh` ile koşulur ve `scripts/diff-linux.py` ile karşılaştırılır.

Durumlar:
- `tested`: guest testinde çağrıldı ve davranışı doğrulandı; işaretliyse Linux diferansiyelinde de.
- `partial`: çalışıyor ama kısıtı yazılı.
- `refused`: Linux'un kullandığı dürüst bir hata kodunu döner; iş yapılmış gibi davranılmaz.
- `ENOSYS`: yok.

| nr | syscall | durum | not |
|---|---|---|---|
| 63 / 64 / 66 | read / write / writev | tested (diff) | Konsol, eventfd. Hatalı işaretçide EFAULT (çekirdek VA'sı, physmap, NULL, taşma). Konsol okuması bloklar; sinyalle kesilirse SA_RESTART ile yeniden başlar. **Kısıt:** kesilen okumanın arka planda okuduğu girdi kaybolabilir (M04 TTY katmanıyla çözülecek). |
| 57 / 23 / 24 / 25 | close / dup / dup3 / fcntl | tested (diff) | F_DUPFD(_CLOEXEC), F_GET/SETFD, F_GET/SETFL (O_NONBLOCK). |
| 56 / 221 | openat / execve | refused | Dosya ad alanı M04'e kadar boş: ENOENT. Yol işaretçisi yine doğrulanır (EFAULT). Yeni imajı yalnız çekirdek başlatır. |
| 29 | ioctl | refused | Konsolda TTY katmanı yok: ENOTTY (M04). |
| 17 | getcwd | tested | "/" |
| 19 / 20 / 21 / 22 | eventfd2 / epoll_create1 / epoll_ctl / epoll_pwait | tested (host birim testleri + Go netpoller üzerinden diff) | Sayaç ve semafor modu, O_NONBLOCK, taşma sınırı. LT/ET/ONESHOT, zaman aşımı, geçici sinyal maskesi. Kapanan dosya kümeden düşer. İç içe epoll yok (EINVAL). |
| 93 / 94 | exit / exit_group | tested (diff) | Son thread süreci kapatır. CLEARTID + futex wake. |
| 96 | set_tid_address | tested (diff) | |
| 98 | futex | tested (diff) | Yalnız WAIT/WAKE (private/shared). Zaman aşımı, EAGAIN/ETIMEDOUT/EINVAL/EFAULT, SA_RESTART ile yeniden başlatma. **Kısıt:** BITSET, REQUEUE, WAKE_OP ve PI ENOSYS (glibc BITSET kullanır; musl ve Go kullanmaz). |
| 101 | nanosleep | tested (diff) | Kesilirse EINTR ve `*rem` yazılır. |
| 113 / 114 | clock_gettime / clock_getres | tested (diff) | REALTIME/MONOTONIC/RAW/COARSE/BOOTTIME; task başına PROCESS/THREAD_CPUTIME. **Kısıt:** vDSO yok, saatler syscall ile okunur. |
| 123 / 124 | sched_getaffinity / sched_yield | tested (diff) | |
| 129 / 130 / 131 | kill / tkill / tgkill | tested (diff) | Hedefler: pid, grup, -1; check_kill_permission kuralı; zombi biçilene kadar hedeftir; init'e (PID 1, runtime alanı) root dışında EPERM. Standart sinyaller birleşir; RT sinyalleri kendi siginfo'larıyla kuyruklanır (sınır 1024, aşılırsa EAGAIN). |
| 132 / 134 / 135 / 139 | sigaltstack / rt_sigaction / rt_sigprocmask / rt_sigreturn | tested (diff) | Linux rt_sigframe. SA_SIGINFO/RESTORER/ONSTACK/RESTART/NODEFER/RESETHAND. SA_RESTORER yoksa çekirdek trampolin sayfası kullanılır (vDSO rolü). Geçersiz PSTATE'li frame: SIGSEGV (Linux valid_user_regs). |
| — | hata sinyalleri | tested (diff) | Hatalar şu sinyallere dönüşür: abort → SIGSEGV MAPERR/ACCERR (si_addr); hizalama → SIGBUS; BRK → SIGTRAP; tanımsız, ayrıcalıklı, HVC veya SMC komutu → SIGILL. Engellenmiş ya da yok sayılan hata sinyali Linux gibi süreci öldürür. |
| — | iş kontrolü | tested (diff) | SIGSTOP/TSTP/TTIN/TTOU durdurur, SIGCONT sürdürür; wait4 WUNTRACED/WCONTINUED raporlar. Terminal (TTY) kaynaklı durdurma M04'te gelecek. |
| 146 / 144 | setuid / setgid | setuid tested (diff), setgid untested | root: üç id birden; diğerleri: yalnız uid veya suid'e geçebilir. |
| 160 | uname | tested (diff) | Linux / aarch64 / 6.12.0-cookie-m03 |
| 172–178 | getpid / getppid / getuid / geteuid / getgid / getegid / gettid | tested (diff) | PID 1 init'tir (runtime alanı); süreçler 2'den başlar. Runtime thread kimlikleri ayrı bir ad alanındadır. |
| 155 | getpgid | partial, untested | setpgid / setsid yok (ENOSYS). |
| 163 / 261 | getrlimit / prlimit64 | partial (prlimit STACK tested) | Okuma: STACK 8 MiB, NOFILE 1024, diğerleri sınırsız. Ayarlama EPERM. |
| 167 | prctl | partial (Go runtime PR_SET_VMA yolu) | PR_SET/GET_NAME. PR_SET_VMA EINVAL (CONFIG_ANON_VMA_NAME=n gibi). Diğer seçenekler EINVAL. |
| 214 | brk | tested (diff) | |
| 215 / 222 / 226 / 233 | munmap / mmap / mprotect / madvise | tested (diff) | Anonim private eşleme, ipucu, MAP_FIXED/FIXED_NOREPLACE, POPULATE, demand-zero, DONTNEED. **Refused:** MAP_SHARED anonim → ENODEV (fork sayfa paylaşımı yok); dosya eşleme → EBADF/ENODEV (M04). (W+X M20'ye kadar EACCES idi: ADR-0012.) |
| 220 | clone | tested (diff) | CLONE_THREAD kümesi (SETTLS, PARENT_SETTID, CHILD_SETTID, CHILD_CLEARTID), fork, vfork. **Kısıt:** fork adres alanını hemen kopyalar, COW yok (M04+). Namespace, pidfd ve ptrace EINVAL. |
| 260 | wait4 | tested (diff) | pid / -1 / grup, WNOHANG, ECHILD, EINVAL. **Kısıt:** rusage sıfırlarla döner, kaynak kullanımı muhasebesi yok. Core dosyası yazılmadığı için WCOREDUMP hiç set edilmez. |
| 278 | getrandom | tested (diff) | Çekirdeğin entropi kaynağı. |
| diğerleri | | ENOSYS | İlk çağrı loglanır. pipe, socket, timer, setitimer, sched_setaffinity, getrusage vb. M04+. |

Süreç ortamı:
- **Kullanıcı alanı:** 47 bit (`0x10000`..`0x8000_0000_0000`). Stack tepesi `0x7fff_ffff_0000` (8 MiB, tembel). Statik ELF ET_EXEC veya ET_DYN (static-pie, bias `0x5555_5555_0000`); PT_INTERP ENOEXEC (M05).
- **auxv:** PHDR, PHENT, PHNUM, PAGESZ, BASE, FLAGS, ENTRY, UID/EUID/GID/EGID, HWCAP (CPUID biti maskeli), CLKTCK, PLATFORM, SECURE, RANDOM, HWCAP2, EXECFN, MINSIGSTKSZ.
- **EL0 izinleri (Linux gibi):** CNTVCT/CNTFRQ, CTR_EL0, DC ZVA ve VA ile cache bakımı. WFI ve WFE tuzaklanmaz.
- **Kaynak sınırları:** en fazla 15 eşzamanlı süreç (mm/ASID tablosu); runtime ile paylaşılan 64 girdilik thread tablosu. Süreç başına 256 MiB yerleşik sayfa kotası; aşılırsa SIGKILL (OOM). Çekirdek için 64 MiB rezerv: süreçler bu rezervin altına inemez.
