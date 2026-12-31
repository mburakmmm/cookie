# M03: EL0 ve Linux süreç modeli: mühendislik raporu

```text
Milestone / date: M03 / 2026-12-19 (temel: m02-pass)
Toolchain:        go1.27.5 resmi darwin-arm64 arşivi, GOROOT byte-identical; runtime fork/patch yok
                  kernel ELF: stock linker "-T 0x800000011000" (belgelenmiş seçenek)
                  kullanıcı programları: Homebrew clang + lld (freestanding C, libc yok) ve stock Go (gohello)
QEMU / profiles:  11.1.4; -M virt,gic-version=3 -cpu max (FEAT_PAN) -accel tcg -m 1G, -smp 1/2/4;
                  tek iş parçacıklı TCG 4 vCPU; cortex-a72 (PAN yok, bilgi amaçlı); HVF ikincil
Linux reference:  6.12.107 (Debian trixie linux-image-6.12.107+deb13-cloud-arm64-unsigned,
                  .deb sha256 26e8cba2…787cf), aynı QEMU virt profilinde, initramfs + refinit
Exit condition:   PASS (scripts/test-m03.sh; M00/M01/M02 regresyon yeşil) — M04 proje sahibi onayıyla
```

## 1. Mimari (ADR-0004)

```text
 EL0  Linux süreçleri (statik ELF: C, Go)      TTBR0 alt yarı, ASID 1..15, nG, PXN
  │  SVC / abort / undef  → lower-EL vektörü (SP_EL1 trap stack)
  ▼
 shim  task'ı tsUpcall'a alır, halkaya yazar, futex(upcallSeq) uyandırır   (nosplit)
  │
  ▼
 kernel/linux (normal Go): dispatcher goroutine → task başına goroutine
   syscall / fault / sinyal → SetRegs + Resume  (bloklayan syscall = bloklayan goroutine)
 runtime alanı (stock Go runtime + çekirdek)    TTBR0 üst yarı, EL1-only, global, PAN=1
```

- **VA bölmesi:** runtime alanı (çekirdek ELF'i, Go heap, mmap'ler, stack) `[0x8000_0000_0000, 2^48)` aralığına taşındı. Runtime'ın alt yarıya düşen arena ipuçları Linux'taki gibi yok sayılıyor ve stock runtime kendi fallback yolunu kullanıyor.
  - M00–M02 gate'leri bu düzende yeniden koştu ve hepsi yeşil.
  - Süreç kökleri çekirdek yarısının L0 girdilerini paylaşıyor; yeni L0 girdileri yayılıyor, bu L1 tabloları budanmıyor.
- **CPU sahipliği:** tek arbitration katmanı var (shim scheduler). Kullanıcı task'ları runtime'ın M'leriyle aynı tabloda, aynı zaman dilimi ve IRQ preemption kurallarıyla koşuyor. TTBR0 her geçişte yazılıyor, ASID'ler sayesinde TLB boşaltılmıyor.
- **Upcall yolu:** yeni bir özel syscall eklenmedi. Çekirdek, runtime sözleşmesindeki futex ile bekliyor; EL0 SVC'leri hiçbir zaman runtime'ın syscall dispatcher'ına ulaşmıyor.
- **Kullanıcı belleği erişimi:** yalnız `CopyIn`/`CopyOut` üzerinden. Bunlar LDTRB/STTRB (EL0 yetkisi) kullanıyor; fault fixup ile EFAULT dönüyor.
  - Kopyalama sürerken thread'in TTBR0'ı `copyMM` ile korunuyor.
  - PAN açıkken çekirdeğin doğrudan erişimi fault eder.
  - Süreç sayfaları hep PXN, yani çekirdek kullanıcı kodu çalıştıramaz.
- **Shim/kernel ayrımı:** shim yalnız MMU/ASID/task/upcall/kopya ilkellerini sağlıyor. VMA, ELF, syscall, sinyal, kimlik ve fd mantığının hepsi `kernel/linux`'ta; normal Go ile yazıldı, mantık katmanı host'ta test ediliyor.
- **Linux eşdeğeri EL0 izinleri:** CNTVCT/CNTFRQ (`CNTKCTL_EL1.EL0VCTEN`), CTR_EL0, DC ZVA, VA ile cache bakımı. Bunlar olmadan stock Go runtime'ı `procyield` içinde SIGILL alıyordu.

## 2. Uygulanan davranışlar

Ayrıntılı syscall tablosu: [`ABI_STATUS.md`](ABI_STATUS.md).

| Alan | Davranış | Kanıt |
|---|---|---|
| Giriş/çıkış/stdio | Statik ELF yükleyici (ET_EXEC, static-pie; PT_INTERP ENOEXEC), argv/envp/auxv, 8 MiB tembel stack, konsola stdout, exit kodu | `el0-hello` (exit 7) |
| L1 syscall semantiği | 59 test: kötü işaretçiler (NULL, çekirdek VA'sı, physmap, taşma) → EFAULT; fd, kimlik, zaman, getrandom, affinity, mmap/munmap/mprotect/madvise/brk hata yolları ve semantiği; sinyal argümanları | `el0-l1`, diff |
| Sinyaller | Linux rt_sigframe; siginfo (SI_USER/SI_TKILL, gönderen pid/uid, CLD_*); sa_mask, NODEFER, RESETHAND, ONSTACK, RESTART; trampolin sayfası; geçersiz PSTATE'li frame → SIGSEGV; RT kuyruğu; iş kontrolü (STOP/CONT, WUNTRACED/WCONTINUED); EINTR/restart | `el0-sig` (29 test), diff |
| Hata sinyalleri | abort → SIGSEGV MAPERR/ACCERR + si_addr; çekirdek VA'sı; UDF/MRS EL1/HVC/SMC → SIGILL; BRK → SIGTRAP; handler bağlamı düzenleyip devam edebiliyor | `el0-sig`, diff |
| Süreç modeli | fork (eager kopya, izolasyon), vfork, CLONE_THREAD (TLS, PARENT_SETTID, CHILD_CLEARTID + futex), wait4 (WNOHANG, ECHILD, durum kodları), setuid ve kill izni (EPERM) | `el0-proc` (18 test), diff |
| Go programı | Değiştirilmemiş statik Go binary'si EL0'da: 8 goroutine, GC, kanal, netpoller (epoll+eventfd) ile `time.Sleep`, exit 3 | `el0-gohello`, diff |
| Kötü işaretçiler | 18 syscall × 5 düşmanca adres + wait4: 91/91 EFAULT | `el0-evil` (ptrs), diff |
| İzolasyon | 9 düşmanca süreç bir kurbanla eşzamanlı: çekirdek okuma/yazma/zıplama, physmap, stack'i çekirdeğe kaydırma, DAIF/TTBR yazma, PSCI SYSTEM_OFF (HVC/SMC), sahte sigreturn. Her biri beklenen sinyalle öldü; kurbanın hash'i doğru; sonsuz döngü preempt edilip aynı uid'li süreç tarafından öldürüldü | `isolation-*` |
| Kaynak sınırları | Süreç başına sayfa kotası (OOM → SIGKILL); çekirdeğin 64 MiB rezervi (çekirdek belleği rezervin hemen üstüne itilip kotasız süreç koşturuldu; süreç öldü, çekirdek ayırmaya devam etti); fork bombası EAGAIN; süreçler bitince bütün sayfalar geri döndü | `oom-*`, `forkbomb-eagain`, `process-memory-released` |
| Çekirdek bütünlüğü | Saldırılardan sonra çekirdek canary'si, heap ve GC sağlam | `kernel-intact` |

## 3. Test sonuçları

Ham kanıt `artifacts/logs/m03-20261219T073540Z/` (yerel); seçili log'lar `docs/m03/evidence/`.

| Profil | Sonuç |
|---|---|
| m03 suite, 1/2/4 CPU × 5 boot (her biri 14 guest kontrolü + program içi T satırları) | 15/15 PASS |
| Tek iş parçacıklı TCG, 4 vCPU | PASS |
| Linux 6.12 diferansiyeli (16 program, 233 satır; çıkış durumları dahil) | **0 fark** |
| PAN'sız CPU (cortex-a72), bilgi amaçlı | PASS (PAN=false) |
| HVF ikincil, 2 ve 4 CPU | PASS / PASS |
| Regresyon: M00 / M01 / M02 gate (yeni VA düzeni ve PAN ile; M02 10 dk stres dahil) | 13/13, 32/32, 33/33 |
| Host: `make test-host` (yeni: `kernel/linux`: ELF doğrulama 15 durum, VMA, kimlik, fd, epoll ET/LT/ONESHOT) | PASS |

Ölçümler (yerel MTTCG; eşik değil):
- **Süre:** suite boot başına 1 CPU'da ~5.7 s, 2 CPU'da ~2.9 s, 4 CPU'da ~3.3 s; serileştirilmiş TCG'de dakikalar.
- **Upcall maliyeti:** bir suite koşusu ~10.8 bin upcall üretiyor (8.6 bin sayfa hatası, 2.2 bin syscall). Kullanıcı sayfa hatası en sık upcall; her biri kernel goroutine'ine gidip geliyor. Hızlandırma M04+.

## 4. Bulunan ve düzeltilen hatalar

| Hata | Bulgu | Düzeltme |
|---|---|---|
| Stock Go user binary `procyield` içinde SIGILL | `mrs cntvct_el0` EL0'da tuzaklanıyordu | Linux'un EL0 izinleri (EL0VCTEN, UCT, DZE, UCI) |
| Go netpoller başlatılamadı | epoll/eventfd yoktu | Linux semantiğiyle eventfd + epoll (LT/ET/ONESHOT, timeout, sigmask) |
| Zombiye `kill` ESRCH dönüyordu | Serileştirilmiş TCG'de kardeş süreç önce bitti | Linux gibi zombi biçilene kadar hedef; izin kontrolü uygulanıyor |
| RT sinyalleri birleşiyordu | Tasarım incelemesi | Örnek başına siginfo ile kuyruk; sınır 1024, aşılırsa EAGAIN |
| `rt_sigreturn` geçersiz PSTATE'i temizleyip devam ediyordu | Linux kaynağıyla karşılaştırma (valid_user_regs) | badframe → SIGSEGV; Linux diferansiyeli doğruluyor |
| WCOREDUMP biti set ediliyordu | Linux'ta core dosyası yazılmadan bit set edilmez | Bit kaldırıldı (diff test eşleşti) |
| OOM testi 60 s'de bitmedi | Kotasız süreç belleğin tamamını tek tek upcall ile dolduruyordu | Süreç başına kota; rezerv ayrı test ediliyor |
| Fork bombası ve izin testi zamanlamaya bağlıydı | Serileştirilmiş TCG | Çocuklar ebeveyn öldürene kadar yaşıyor |
| nosplit sınırı: özyinelemeli tablo yürüyüşü | Linker reddetti | İç içe döngüler |

## 5. Kısıtlar, sapmalar, uygulanmayanlar

Ayrıntılar `ABI_STATUS.md`'de.

- **Dosya ad alanı yok (M04):** openat/execve ENOENT; konsolda TTY yok (ioctl ENOTTY). Kesilen bir konsol okumasının arka planda okuduğu girdi kaybolabilir.
- **Bellek:**
  - fork eager kopya, COW yok.
  - MAP_SHARED anonim → ENODEV.
  - W+X eşleme ve PT_LOAD reddediliyor (EACCES/ENOEXEC), çünkü SCTLR.WXN açık. Linux W+X'e izin verir; bu bilinçli bir sapma. (M20'de kaldırıldı: ADR-0012.)
- **futex:** yalnız WAIT/WAKE. BITSET/REQUEUE/WAKE_OP/PI ENOSYS; glibc programları için M04+.
- **Muhasebe ve süreç grupları:** wait4 rusage sıfır; setpgid/setsid ENOSYS; prlimit ile ayarlama EPERM.
- **vDSO yok:** saatler syscall ile okunur. Sigreturn trampolini çekirdeğin sabit sayfasında.
- **Sınırlar:** 15 eşzamanlı süreç (8 bit ASID / mm tablosu); runtime M'leriyle paylaşılan 64 task'lık tablo.
- **Diferansiyel referansın sınırı:** Linux 6.12 *cloud* yapılandırması (VA_BITS=52) ile koşuldu. OOM, fork bombası ve spinner senaryoları ortama bağlı olduğu için yalnız Cookie'de koşuyor.
- **PAN'sız CPU'da** (cortex-a72) yanlışlıkla doğrudan erişim donanımca yakalanmıyor. İzolasyon kanıtı PAN'lı profillerden alındı.

## 6. Kalan riskler

1. Sayfa hatası ve syscall yolu her seferinde goroutine'e gidiyor. Bellek yoğun programlarda (BusyBox, Go) gecikme yüksek; M04'te ölçülüp hızlandırılmalı (fault-around veya shim içi demand-zero).
2. Büyük shim kilidi (M02: 4 CPU'da %34 çekişme) artık kullanıcı sayfa tablosu işlemlerini de serileştiriyor.
3. Eager fork kopyası büyük süreçlerde pahalı; COW M04/M05'te.

## 7. Token ekonomisi

- **Graphify:** yerel olarak güncellendi (`GRAPHIFY_BACKEND=none graphify update .`). Assembly (vektörler, LDTR/STTR kopyaları, PAN/sistem register'ları) kaynak üzerinden doğrulandı.
- **RTK:** proje kapsamında 297 komut, ~23.8 K token tasarruf (%31.5).

## 8. Sonraki adım

M04 (statik musl/BusyBox, initramfs/tmpfs/devfs, pipe'lar, TTY) proje sahibi onayıyla.
