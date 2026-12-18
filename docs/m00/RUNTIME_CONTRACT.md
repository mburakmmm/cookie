# Cookie Shim — Go 1.27.5 linux/arm64 runtime sözleşme manifesti (M00; M01 ve M02 güncellemeleri)

> **M02 güncellemesi (2026-12-19):** sinyal teslimi var (`shim/signal.go`, ADR-0003). Bloklu futex (zaman aşımı yok), konsol ve eventfd okuması SA_RESTART ile yeniden başlar; zamanlı futex, nanosleep ve epoll_pwait EINTR döner; epoll_pwait'in geçici `sigmask`'ı uygulanır. Bellek hataları SIGSEGV/SIGBUS (si_addr; MAPERR/ACCERR/ADRALN), tanımsız komut SIGILL, BRK SIGTRAP olarak teslim edilir. Uygulanmayanlar (ENOSYS): rt_sigsuspend, rt_sigtimedwait, rt_sigqueueinfo, rt_sigpending, signalfd, iş kontrolü durdurmaları.

> **M01 güncellemesi (2026-12-18):** futex/zamanlama SMP'de büyük shim kilidi altında atomik; CPU-time saatleri gerçek; `sched_getaffinity` online CPU maskesi; `getrandom`/`AT_RANDOM` FEAT_RNG veya virtio-rng. M01 guest suite'i (`kernel/m00/m01.go`, mod `m01`) aşağıdaki "implemented-tested" satırlarının hata yollarını Linux 6.12 errno'larıyla doğrular. (Sinyal teslimi M02'de eklendi.)

Kaynak: `go1.27.5` `src/runtime/sys_linux_arm64.s`, `os_linux.go`, `fds_unix.go`, `netpoll_epoll.go`, `set_vma_name_linux.go` + gerçek guest trace (`shim.trace=1`, `artifacts/logs/m00-20261218T201922Z/trace.log`, 1994 çağrı, smoke profili). Bu tablo **runtime alanı** (EL1t) sözleşmesidir; EL0 Linux kullanıcı ABI'si değildir (LINUX_ABI.md L0).

Durumlar: `implemented-tested` (guest'te çağrıldı + davranış testi geçti), `implemented-untested` (kod var, guest'te tetiklenmedi), `partial`, `unsupported` (dürüst hata kodu, iş yapılmış gibi davranılmaz).

| nr | syscall | trace sayısı | semantik (shim) | durum |
|---|---|---|---|---|
| 222 | mmap | 30 | Anonim private/shared; hint (boşsa) / top-down yerleşim; MAP_FIXED (replace + frame free), FIXED_NOREPLACE; PROT_NONE rezervasyon; ilk dokunuşta sıfır sayfa (demand paging); fd'li mapping → EBADF/ENODEV; PROT_EXEC → EPERM (W^X politikası) | implemented-tested (guest + host `TestMmapSemantics`) |
| 215 | munmap | 0 | VMA bölme/kırpma + frame serbest bırakma + TLBI | implemented-untested (guest), host-tested |
| 233 | madvise | 12 | DONTNEED/FREE: frame serbest, sonraki erişim sıfır sayfa; NORMAL/RANDOM/SEQ/WILLNEED: ipucu; HUGEPAGE/NOHUGEPAGE/COLLAPSE → EINVAL (THP yok) | implemented-tested (227 çağrı / smoke boot, frames_used 4597→1697) |
| 226 | mprotect | 0 | — | unsupported (ENOSYS + log); M00 sözleşmesinde çağrılmadı |
| 220 | clone | 4–6 | Thread grubu içinde: VM\|FS\|FILES\|SIGHAND\|THREAD\|SYSVSEM (+SETTLS, PARENT/CHILD_SETTID, CHILD_CLEARTID); tam register/FP/TPIDR_EL0 kopyası, x0=0, yeni SP; sigmask miras, altstack temiz; process oluşturma → EINVAL | implemented-tested |
| 93 | exit | 0 | Thread çıkışı, CLEARTID + futex wake; son thread → shutdown | implemented-untested |
| 94 | exit_group | 1 | İstatistik + PSCI SYSTEM_OFF | implemented-tested |
| 178 | gettid | 9 | | implemented-tested |
| 172 | getpid | 0 | TGID=1 | implemented-untested |
| 98 | futex | 27 | WAIT/WAKE (private/shared aynı anahtar: tek adres alanı), değer karşılaştırması atomik (tek CPU, maskeli), göreli timeout → ETIMEDOUT, EAGAIN, EFAULT/EINVAL; WAIT+CLOCK_REALTIME → ENOSYS; diğer op'lar ENOSYS | implemented-tested (M01: SMP'de büyük kilit altında atomik, çapraz-thread wait/wake testi) |
| 101 | nanosleep | 6 | Deadline'a kadar blok; EINVAL/EFAULT; **M02:** sinyalle kesilince EINTR ve kalan süre `*rem`'e yazılır (SA_RESTART'tan bağımsız, Linux gibi) | implemented-tested |
| 113 | clock_gettime | 1722 | REALTIME(_COARSE): PL031 epoch + sayaç; MONOTONIC/_RAW/_COARSE/BOOTTIME: CNTVCT; PROCESS/THREAD_CPUTIME_ID: thread başına çalışma süresi muhasebesi (M01); dinamik (negatif) CPU clock id'leri → EINVAL | implemented-tested (vDSO yok → syscall yolu) |
| 124 | sched_yield | 0 | Round-robin sıradaki thread | implemented-untested |
| 123 | sched_getaffinity | 1 | Online CPU maskesi (M01: PSCI ile açılan tüm CPU'lar), 8 döner | implemented-tested |
| 134 | rt_sigaction | 114 | Gerçek tablo (handler/flags/restorer/mask), SIGKILL/STOP koruması | implemented-tested (durum); teslim yok |
| 135 | rt_sigprocmask | 14 | Thread başına maske | implemented-tested (durum) |
| 132 | sigaltstack | 10 | Thread başına, MINSIGSTKSZ, SS_DISABLE/AUTODISARM; **M02:** SS_ONSTACK raporlanır, alt stack kullanılırken değişiklik → EPERM | implemented-tested |
| 131 / 129 | tgkill / kill | 0 (smoke) | **M02:** gerçek üretim. tgkill thread'e, kill sürece yönelik (hedef PID 1 veya 0; -1 → ESRCH). Standart sinyaller birleşir; RT sinyali hedefte zaten bekliyorsa EAGAIN. PID 1 (init) kuralı: SIG_DFL eylemli zorlanmamış sinyal üretimde düşürülür. Başka CPU'daki hedefe SGI gider, bloklu hedefin syscall'u kesilir | implemented-tested (M02 suite) |
| 139 | rt_sigreturn | 0 (smoke) | **M02:** Linux rt_sigframe'i doğrular ve geri yükler: x0–x30, sp, pc, PSTATE (yalnız NZCV; mod/DAIF zorla runtime değeri), fpsimd_context (tam bir kez zorunlu), uc_sigmask, uc_stack (alt stack üzerinde değilken). Bozuk frame → SIGSEGV (SI_KERNEL) | implemented-tested |
| 64 | write | 20 | Konsol (PL011, polled), eventfd sayaç | implemented-tested |
| 63 | read | 0 (smoke) | Konsol RX (blocking/nonblocking), eventfd (sem modu dahil) | implemented-untested (guest) |
| 56 | openat | 3 | Runtime alanında dosya ad alanı boş → ENOENT (`/sys/.../hpage_pmd_size`, `/proc/self/cgroup`, `/etc/localtime`) | implemented-tested |
| 57 | close | 0 | fd tablosu + epoll setlerinden çıkarma | implemented-untested |
| 25 | fcntl | 6 | F_GETFD/SETFD/GETFL/SETFL(O_NONBLOCK) — `checkfds` ve `os` init | implemented-tested |
| 19 | eventfd2 | 1 | CLOEXEC/NONBLOCK/SEMAPHORE | implemented-tested (netpollBreak) |
| 20 | epoll_create1 | 1 | | implemented-tested |
| 21 | epoll_ctl | 1 | ADD/MOD/DEL, EEXIST/ENOENT/EBADF/EINVAL, LT/ET/ONESHOT; iç içe epoll → EINVAL (unsupported) | implemented-tested (temel) |
| 22 | epoll_pwait | 36 | Hazır olay toplama; timeout ms ile blok; eventfd/konsol ile uyanma | implemented-tested (timer'lar bu yoldan uyur) |
| 278 | getrandom | 0 | FEAT_RNG (RNDR) veya virtio-rng (M01); kaynak yoksa boot reddedilir, sahte entropi yok | implemented-tested (M01 suite) |
| 167 | prctl | 1 | PR_SET_VMA → EINVAL (CONFIG_ANON_VMA_NAME=n eşdeğeri; runtime isimlendirmeyi kapatır); diğerleri EINVAL + log | partial |
| 261 | prlimit64 | 1 | — (`syscall` paketi RLIMIT_NOFILE init; hata yok sayılır) | unsupported (ENOSYS) |

## Başlangıç (auxv / initial stack)

`argc, argv[], NULL, envp[], NULL, auxv` (Linux/arm64 ELF ABI). auxv: `AT_PHDR, AT_PHENT=56, AT_PHNUM, AT_PAGESZ=4096, AT_BASE=0, AT_FLAGS=0, AT_ENTRY, AT_UID/EUID/GID/EGID=0, AT_PLATFORM="aarch64", AT_HWCAP, AT_CLKTCK=100, AT_SECURE=0, AT_RANDOM (16 B, FEAT_RNG veya virtio-rng), AT_EXECFN`. `AT_SYSINFO_EHDR` **verilmez** (vDSO yok; runtime syscall fallback'i gerçekten kullanılıyor). `AT_HWCAP2` verilmez (runtime kullanmıyor; eksik raporlama ≠ sahte özellik). `AT_HWCAP` ID register'larından türetilir; yalnız runtime alanında gerçekten kullanılabilir özellikler (SVE/SME bildirilmez: CPACR ZEN/SMEN kapalı). QEMU TCG `-cpu max` değeri: `0x212209fb`.

Bootargs (`-append`): `shim.*` shim seçenekleri, `k=v` → envp, diğerleri → argv (Linux init ayrımı).
