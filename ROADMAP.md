# Cookie — Geliştirme roadmap'i (v0.2)

**Durum (2026-12-18):** M00 PASS (`docs/m00/REPORT.md`), M01 PASS (`docs/m01/REPORT.md`), M02 PASS (`docs/m02/REPORT.md`), M03 PASS (`docs/m03/REPORT.md`), M04 PASS (`docs/m04/REPORT.md`, 2026-12-19); M05 PASS (`docs/m05/REPORT.md`), M06 PASS (`docs/m06/REPORT.md`), M07 PASS (`docs/m07/REPORT.md`), M07.5 PASS (`docs/m07.5/REPORT.md`, 2026-12-22), M07H PASS (`docs/m07h/REPORT.md`, 2026-12-23), M07R PASS (`docs/m07r/REPORT.md`); M08 devam ediyor (dilim 1, 2 (UEFI, efivarfs, A/B rollback) ve 3 (vfat, ESP güncellemesi): `docs/m08/REPORT.md`); M06–M08 CI tam katmanı bekleniyor. v0.2 değişikliği: M00 raporunda bulunan ve önceki sürümde bir faza bağlanmamış işler ilgili fazlara eklendi (aşağıda "v0.2 eki" ile işaretli) ve depo/CI kuralı tanımlandı.

**İlk aktif milestone: M00.** Süre tahmini değil; gözlemlenebilir çıkış kriterleri ve bağımlılıklarla ilerleme planı. Her milestone sonunda kullanıcıya kanıt, known gaps ve karar gerektiren riskler sunulur. Belge, gerçekleştirilmiş işlerin listesi değildir. Tüm fazlar başlangıçta NOT STARTED durumundadır.

## Genel faz sırası

| Faz | Amaç | Önkoşul |
|---|---|---|
| M00 | Stock Go ARM64 runtime fizibilitesi | Tasarım kabulü |
| M01 | Cookie Shim, memory, interrupts, SMP | M00 PASS |
| M02 | Tam Go kernel runtime yeterlilik suite | M01 PASS |
| M03 | Protected EL0, process/thread, Linux dispatch | M02 PASS |
| M04 | Static musl ELF ve CLI | M03 PASS |
| M05 | Dynamic musl, VFS ve temel rootfs | M04 PASS |
| M06 | Kalıcı disk, network, VirtIO device core | M05 PASS |
| M07 | Alpine ARM64 ve ölçülen uygulama uyumu | M06 PASS |
| M07.5 | Performans: ölçüm, G/Ç ve upcall yolu (proje sahibi kararı, 2026-12-21) | M07 PASS |
| M07H | Alpine hardening: kendi init'iyle gerçek kullanım, ölçülen eksiklerin giderilmesi (proje sahibi kararı, 2026-12-22) | M07.5 PASS |
| M07R | Release öncesi tamamlama: M07H'da kapatılmayan açıklar (proje sahibi kararı, 2026-12-23) | M07H PASS |
| M08 | Cookie Base/OS + copkg + bağımsız kernel release | M07R PASS |
| M08H | Release hardening: 0.1.2 (proje sahibi kararı, 2026-12-24) | M08 dilim 3 |
| M09 | glibc ve ilk geniş application MVP | M07 PASS, M08 release altyapısı |
| M10 | Go-native Cookie Desktop / graphics | M08–M09 |
| M10.5 | Yayın deposu, Cookie App Store, kurulum (proje sahibi kararı, 2026-12-26) | M10 PASS |
| M12 | x86-64/QEMU q35 port, Cookie OS iki mimaride | ARM64 stable core; M07+; **M11'den önce** |
| M13 | Performans turu: çekirdek ve Cookie OS | M12 |
| M14 | Gerçek donanım A: açılış, disk, USB, ekran, kablolu ağ | M13 |
| M11 | Arch Linux (iki mimari) ve yalıtım: namespace, cgroup v2, seccomp | M09, M12; **M14'ten sonra** |
| M11.5 | Fizibilite: TUN, Tailscale denemesi, Flatpak (proje sahibi kararı, 2026-12-29) | M11, 0.1.10; **M16'dan önce** |
| M15 | Modernizasyon: tasarım dili, Türkçe arayüz, temel uygulamalar | M11 |
| M16 | Geliştirici platformu: API düzeyi, izinler, SDK, kurallar | M11, M15 |
| M17 | Cookie ID, tanıtım sitesi, geliştirici portalı, inceleme | M16 |
| M17.1 | Cookie Connect: cihaz kaydı, doğrudan (P2P) şifreli ağ (proje sahibi kararı, 2026-12-29) | M11.5, M17 |
| M17.2 | Cookie Connect: uzaktan kurma, günlük, kabuk | M16, M17.1 |
| M18 | Gerçek donanım B: ses, dizüstü, Wi-Fi | M14, M15 |
| M19+ | Seçilebilir ileri kapsam | Sadece ayrı onaylanan kapsam |
| M20 | Flatpak: çalışma ortamı, lisans denetimi, Cookie deposu, birleşik mağaza, bot (proje sahibi kararı, 2026-12-29) | M11.5, M16, M17, M17.2 |

**Test kararı (2026-12-30, proje sahibi):** yayın öncesi `gate` hafif takımdır (her takım bir kez, iki mimaride); derin koşu (`full`) CI'da her gece yapılır. `testing` için yeşil gate ve son `full`'da açıklanmamış hata olmaması, `stable` için yeşil `full` gerekir. CI'da girdisi olmayan M09–M11'in uzun koşusu (`make deep`) yerelde, büyük değişikliklerden sonradır.

**Sıra kararı (2026-12-29, proje sahibi):** M11 → 0.1.10 → M11.5 → M16 → M17 → M17.1 → M17.2 → M20. Dosya paylaşımı, uzak masaüstü ve büyük Linux uygulamaları bunlardan sonradır.

M12 sonrasındaki sıra proje sahibinin kararıdır (2026-12-27): M13 → M14 → M11 → M15 → M16 → M17 → M18. 2026-12-29 kararıyla M15 öne alındı ve M18'in bir bölümü ona katıldı: masaüstü turu → 0.1.10 yayını ve gerçek dizüstünde toplu deneme → ses ve pil → yeni uygulamalar → parlaklık, Bluetooth, uyku; sonra M11, M16, M17.

## Depo, CI ve yayın kuralı (v0.2 eki)

- Resmi depo: `github.com/mburakmmm/cookie`. Her ana milestone çıkışında (gate PASS + rapor) ve anlamlı ara noktada commit + push yapılır; milestone kapanışı `mNN-pass` tag'i ile işaretlenir.
- `docs/mNN/evidence/` altına seçili ham kanıtlar (summary, checksum, env, temsilî serial log) yerel yol bilgisi temizlenerek commit edilir; tam ham log'lar `artifacts/logs/` altında yerelde kalır.
- CI (GitHub Actions macOS arm64 runner) host testlerini ve TCG boot gate'ini koşar. CI sonucu, yerel kanıtın yerine geçmez; farklı QEMU/runner sürümü env kaydında ayrıca belirtilir. M01'den itibaren gate'in CI'da yeşil olması çıkış kanıtına eklenir.

## M00 — Runtime fizibilitesi (GATE 0)

- Resmi Go 1.27.x patch seçimini release/checksum ile pin; QEMU host profile, TCG baseline, macOS commands ve artifact manifest. Go ELF inspection, boot wrapper, UART/DTB, EL1 vector/stack, minimum memory host services, initial stack/auxv ve entry.
- Stock Go programı `linux/arm64`, `CGO_ENABLED=0`; runtime fork/patch yok. SHIM.md A planı. Actual runtime syscall trace ile ilk contract manifest.
- Allocation/write/startup/controlled shutdown, goroutine smoke, exception log. Herhangi diagnostic runtime bypass açıkça test profili olarak etiketlenir. M00 full GC/SMP/preemption iddiası yok.
- **Exit:** SHIM.md M00 kanıtları, 10 clean startup, actual serial output ve checksum. A başarısızsa sebep + B fallback ADR ile kullanıcı onayını bekle; ileri phase başlamaz.

## M01 — Shim foundations (GATE 1)

- PMM/reserved memory, VMM/MMU, supervisor mapping, 4 KiB page, bootstrap/trap/emergency stacks; GICv3, timer, IRQ top-half, bounded event queue; QEMU DTB, PSCI uygunluğu, CPU 1/2/4.
- Runtime VM services, M thread context/TLS/lifecycle, futex atomicity/wakeup, task arbitration, clocks, timer, architecture fault diagnostics. Go source diff/checksum korunur.
- (v0.2 eki) EL2→EL1 boot yolu `-M virt,virtualization=on` ile gerçekten test edilir; sayfa tablosu frame'lerinin geri kazanımı; CPU-time saatleri (`CLOCK_*_CPUTIME_ID`) gerçek muhasebe ile.
- (v0.2 eki) Entropi: FEAT_RNG bulunmayan CPU'lar (HVF dahil) için minimal virtio-rng (virtio-mmio, polling) — yalnız runtime'ın `AT_RANDOM`/`getrandom` ihtiyacı için dar kapsamlı; genel VirtIO device core M06'da kalır. Sahte/öngörülebilir entropi fallback'i yasak.
- **Exit:** SHIM.md M01 testleri, SMP startup, real memory map, thread and futex semantic tests; no recursion, no stub success, failure scenarios; gate CI'da yeşil.

## M02 — Go runtime maturity (GATE 2)

- Default GC, async signals/preemption, stack growth, M/G/P progress, sync/atomic, timers/select, GC pressure, concurrent worker/IRQ; 1/2/4 CPU TCG, HVF mümkünse secondary.
- CPU-bound tight loop'ta preemption, no lost wakeup, FP/TLS restoration, stable timer, memory high-water/refcount diagnostics. Diagnostic `asyncpreemptoff=1`/`GOGC=off` acceptance değil.
- (v0.2 eki) HVF secondary profili M01 virtio-rng'ye bağlıdır; HVF ve TCG sonuçları ayrı raporlanır.
- **Exit:** SHIM.md M02 suite; minimum 25 clean boot, her CPU profile 10 min stress, failures=0, ölçülen pause/throughput/memory (threshold baseline raporu), stock runtime provenance; başarısızsa M03'e geçilmez.

## M03 — EL0 ve Linux process model

- Per-process address space, EL0 entry/return, Linux SVC dispatcher ayrı shim vector, syscall validate/copyin/out, credentials; task/thread scheduler ile single CPU arbitration.
- PID/TID, exit/wait, basic clone, signals ve interruption, fd table, user ELF static loader, args/env/auxv, mmap/brk/stack mapping ve errors; COW/fork gerektiği ölçüde.
- Crash/isolation tests: kernel map read/write, malicious syscall pointers, invalid ELF, wrong privilege frames, unauthorized signal, process fault.
- **Exit:** En az iki ayrı EL0 process, bad process kernel/peer'i etkilemez; Linux reference differential L1 syscall tests, actual user entry/exit/stdio, user cannot call private shim contract. No privileged user memory access.

## M04 — Static musl CLI

- Statik musl ELF C/C++ ve Go app testleri; tmpfs/initramfs/devfs, file/path/fd primitives, pipes, wait/child, terminal UART/TTY; minimum process semantics.
- BusyBox ARM64 static binary, shell/file utilities/pipeline; Go pure binary goroutine/file/stdio smoke. Kısıtlar açık.
- (v0.2 eki, M03'ten) execve ve dosya ad alanı (initramfs), TTY katmanı (ioctl/termios; konsol girdisinin kesilen okumada kaybolmaması), COW fork, MAP_SHARED anonim eşleme, futex BITSET/REQUEUE/WAKE_OP (glibc), rusage muhasebesi, setpgid/setsid; kullanıcı sayfa hatası yolu hızlandırması.
- **Exit:** Unmodified selected static BusyBox/musl apps, CLI scenarios, Linux differential test, negative permissions. L2 status yalnızca doğrulanan kapsam.

## M05 — Dynamic ELF, musl, VFS

- PT_INTERP/ET_DYN/TLS auxv/initial stack, musl loader, shared object mappings, permissions; richer threads/futex/signals, poll/epoll, procfs/sysfs/devfs; PID1 compatible init/rootfs.
- Dynamic musl C/Go test, shared libs, threading/time, file/mount behavior. Kernel API compatibility manifest genişletilir.
- (v0.2 eki, M04'ten) mmap ile dosya eşleme ve sayfa önbelleği, mount, flock/fcntl kilitleri, inotify/timerfd/signalfd, pty, times/getrusage'ta stime muhasebesi, çekirdek kilidinin ayrıştırılması (`k.mu`), M04'te uygulanıp gate'te tetiklenmeyen syscall'ların testleri (ABI_STATUS "untested").
- **Exit:** Seçilen unmodified dynamic musl binary + loader, minimal rootfs working; runtime error handling ve isolation test. L3 henüz network/persistent FS olmadan partial.

## M06 — Kalıcı I/O ve networking

- VirtIO block/net/rng, feature negotiation, descriptor checks, barriers/DMA, queue reset/timeout. ext2 initial persistent disk, mount/path/fsync/locking tests; ext4 journaling daha sonra.
- Ethernet/ARP/IPv4, UDP/TCP, sockets, DNS fixture, epoll/nonblocking, socket options; entropy integration ve TLS kullanıcı programı. Crash consistency sınırları açıklanır.
- **Exit:** QEMU disk image restart persistence, network peer integration, packet loss/timeout kontrollü, fd/pointer negative tests, no corruption in defined clean-shutdown scenario. ext2'yi crash-safe ilan etme.

## M07 — Alpine ARM64 temel userland

- Uygun Alpine aarch64 rootfs/paketlerini exact source/hash manifest ile yükle, libc fork yok; PID1/TTY, filesystem, apk veya offline rootfs package integration (test edilen yöntem), network ve permissions.
- BusyBox, musl dynamic, basic bash/python (varsa L4'ten önce musl build), Go and curl scenarios; package availability ve unsupported flags kayıt. `apk` çalışmıyorsa rootfs boot'u apk-complete diye sunma.
- **Exit:** Alpine test rootfs boot, interactive shell, selected installed binary + persistent file + local network, L3 compatibility report. Standart Alpine boot/service kapsamını ayrıca belirt.

## M07.5 — Performans (proje sahibi kararı, 2026-12-21)

Neden: M07'de aynı QEMU/TCG profili ve aynı Alpine imajında Cookie aynı senaryoları Linux 6.12'den yaklaşık 3 kat yavaş koşuyor (`docs/m07/REPORT.md`, zamanlama tablosu). Doğruluk açığı değil; ölçülüp kapatılacak bir maliyet.

- Önce ölçüm: senaryo başına Cookie/Linux süreleri; upcall başına maliyet, sayfa hatası, disk isteği ve kilit bekleme sayaçları (shim STATS'a eklenir, raw kanıt dosyada).
- Ölçümün gösterdiği yerlere iyileştirme (aday): disk readahead ve istek birleştirme, dosya mmap'te fault-around, sık syscall'larda upcall yolunun kısaltılması, shim kilidinde bekleme azaltımı. Her değişiklik ölçümle gerekçelendirilir; sahte hız (atlanan kontrol, cache tutarsızlığı) yasak.
- **Exit:** M07 senaryolarının Cookie toplam süresi Linux'un ≤ 3 katı (ikinci, kurulu boot; aynı TCG profili); M00–M07 kapıları ve Linux diferansiyelleri yeşil; güvenlik kontrolleri (copyin/copyout, izinler, izolasyon) değişmeden. Oran ilk ölçümden sonra proje sahibiyle kesinleşti (2026-12-22): taslaktaki ≤ 1,5×, upcall mimarisi ve büyük çekirdek kilidi değişmeden TCG altında ulaşılabilir değil; bu iki iş ileride ayrı onayla ele alınır.

## M07H — Alpine hardening (proje sahibi kararı, 2026-12-22)

Neden: M07, Alpine'i bir test betiğiyle (`stage2`) sürdü. Kernel release'ten (M08) önce Alpine kendi init'i, servisleri ve gündelik araçlarıyla serbest kullanımda denenir; eksikler tahminle değil ölçümle listelenip giderilir.

- Gerçek kullanım: Alpine kendi init'iyle (PID 1) açılış, getty ile oturum, syslogd, udhcpc, crond, sshd; ardından apk ile çok paket kurulumu, gcc/make derlemesi, git, python, nginx+curl, sqlite, tmux/vi.
- Eksik envanteri: her açılışta ENOSYS/EINVAL/ENODEV/EOPNOTSUPP dönen syscall ve bayrakların otomatik kaydı; Linux diferansiyellerinin genişletilmesi; uygun LTP alt kümesi.
- Bilinen eksikler (M07/M07.5 raporlarından): paylaşımlı anonim ve tmpfs MAP_SHARED eşlemeleri; eşlemenin dosyayı canlı tutması (silinen çalışan dosya); sayfa önbelleği geri kazanımı (eviction); ASLR. ext4 ve ince taneli kilitler büyük kalemlerdir; release'e girip girmeyeceklerine proje sahibi karar verir.
- **Exit:** Alpine kendi init'iyle açılır ve yukarıdaki iş yüklerini Linux ile aynı sonuçlarla bitirir; uzun süreli yük testinde bellek/kaynak sızıntısı yok; envanterdeki her açık ya giderilmiş ya da gerekçesiyle "desteklenmiyor" olarak belgelenmiş; M00–M07.5 kapıları yeşil.

## M07R — Release öncesi tamamlama (proje sahibi kararı, 2026-12-23)

Neden: M07H envanterinde gerekçesiyle açık bırakılan kalemler, Linux AIO hariç, kernel release'inden önce kapatılır (`docs/m07h/ABI_STATUS.md` §2).

- Sıra (küçük ve bağımsızdan büyüğe): ASLR; RTC (QEMU virt PL031) + `settimeofday`/`clock_settime` (vDSO dahil); `membarrier`; bind mount ((mount, inode) yol yürüyüşü); sayfa önbelleği geri kazanımı; IPv6; ext4 (journal dahil); ince taneli kilitler.
- Linux AIO (`io_setup` ailesi) kapsam dışı: ENOSYS, belgelenmiş.
- Test politikası (proje sahibi kararı): geliştirme sırasında her kalem kendi doğruluk testleriyle (host testleri, hedefli guest testi, gerektiğinde M07H denemesi) ilerler; `make gate` ve CI tam katmanı faz sonunda koşar.
- **Exit:** her kalem Linux 6.12 davranışıyla doğrulanmış (diferansiyel ya da semantik test); M07H denemesi 0 fark ve sızıntısız; M00–M07H kapıları yeşil.
- **Durum (2026-12-23):** tüm kalemler doğrulandı; ince taneli kilitler kısmi (anonim sayfa hataları `k.mu` dışında; dosya sistemi kilidi ve kilit dışı blok G/Ç ayrı karar). `make gate` PASS; rapor: `docs/m07r/REPORT.md`.

## M08 — Cookie OS/Base + copkg ve release engineering

Kernel hâlâ bağımsız kullanılabilir, Cookie OS ayrı repo. Resmi boot artifact, UEFI/FAT ESP + recovery/rollback, config + artifact provenance; kernel versions kendi release manifest'inde.

- Cookie Base: Go init/service management, basic admin/user/session tools, directory layout, standard Linux ABI only. Distinct Cookie branding ve kernel package bağımlılığı.
- copkg client: `search`, `install`, `remove`, `update`, `upgrade`, `upgrade kernel`, `rollback`, `publish` çalışma modeli; paket dependency solver/conflicts/file ownership, multiarch+libc metadata, hash+signature, immutable manifest, transactional install.
- copkg Server: Go API, PostgreSQL, OrbStack isolated workers; external SSD paths sources/artifacts/packages/cache/backups; authentication & publish policy, no arbitrary build host execution, quota, signed release, restore-tested backup; secrets/key storage ayrı. ARM64 native, AMD64 cross/emulated veya native worker; architecture-matched tests required.
- Kernel upgrade: new version install, retain previous boot entry, signature/checksum, boot health marker, reboot, fallback. Live patching yok. Stable/testing/nightly channels; independent component SemVer (compat break documented).
- **Exit:** Clean Cookie OS image + package install/update/remove, tam sahte olmayan registry roundtrip, interrupted transaction/rollback, iki kernel boot revision ve rollback, package tamper reject. Kernel independently bootable with non-Cookie rootfs.
- **Durum (dilim 1, 2026-12-23):** kernel 0.1.0 imzalı release artifact'ı (`cmd/cookie-release`) ve GPT `root=PARTUUID` ile initramfs'siz Alpine kök boot'u PASS; ince taneli kilitler faz 2 release'te. UEFI/ESP + A/B rollback, Cookie OS reposu ve copkg sonraki dilimler (`docs/m08/REPORT.md`).
- **Durum (2026-12-26):** çıkış koşulunun bütün adımları yerelde geçti: Cookie OS reposunda `tests/kernel/e2e.sh` (gerçek registry, kurma/güncelleme/kaldırma, kesinti, geri alma, iki kernel, bozuk paket reddi), burada `scripts/test-m08.sh` (Alpine kökü ile bağımsız boot, sürümler arası A/B). Eksik: CI tam katmanı. Bu kapsamın dışında kalanlar: AMD64 paketleri, herkese açık registry.

## M08H — Release hardening (proje sahibi kararı, 2026-12-24)

Neden: copkg yoğun olarak dosya oluşturma, taşıma, değiştirme ve senkronlama yapacak; dosya sistemi ve hata yolu açıkları ondan önce kapatılır. 0.1.1 yayımlanmaz, ilk herkese açık sürüm 0.1.2'dir.

- İncelemede bulunan VFS, efivarfs, yazma yolu ve hata yönetimi açıkları; disk hata enjeksiyonu ve güç kesintisi matrisi; 0.1.1 → 0.1.2 gerçek A/B güncellemesi ve geri dönüşü; donan denemeye karşı donanım watchdog'u (`i6300esb`, `/dev/watchdog`; proje sahibi kararı).
- **Exit:** her bulgu için regresyon testi; yeni davranışlar Linux 6.12 ile aynı; iki gerçek sürüm arasında güncelleme, geri dönüş ve kesinti PASS; `make gate` ve CI tam katmanı yeşil.
- **Durum (2026-12-24):** CI tam katmanı dışında tamam; rapor: `docs/m08h/REPORT.md`.

## M09 — glibc ve ilk geniş uygulama MVP'si (GATE 3)

> **Proje sahibi kararı (2026-12-26):** M09 ve M10 art arda yapılır; M08'in tam CI kapısı açıkken başlanır. Geliştirme `make dev` ile yürür; uzun takımlar (`quick`, `full`, CI) az sayıda ve faz sonunda koşar. glibc uygulamaları değiştirilmemiş Debian 13 arm64 paketleridir (en çok 500 MB, imzalı listeyle doğrulanır, kilitlenir); yalnızca test girdisidir, Cookie OS'ye girmez.

- Dynamic glibc ELF/loader, TLS, process/thread flags/signals, file/locks/network/epoll/clock/error semantics, compatibility gaps reference tests. musl desteği korunur.
- VISION.md/LINUX_ABI.md uygulama matrix: BusyBox, Bash, Python, Go application + native toolchain build için ayrı test, curl, Git, SQLite; test specific versions/arch/libc/hash. Kontrol edilen local network ve HTTPS endpoint. Native compiler execution ve cgo testleri ayrı etiketli.
- **Exit:** Her named application için gerçek işlevsel scenario `verified`, limitations raporu, regression suite; Go native toolchain henüz yoksa bunu ilk MVP eksikliği olarak açıkça raporla ve gerekirse alt faz. Tüm Linux özellikleri destekli demek değil.

**Durum (2026-12-26):** yerel PASS. Bütün adlandırılmış uygulamalar, yerel Go araç zinciri ve cgo doğrulandı; ayrıntı ve sınırlar [docs/m09/REPORT.md](docs/m09/REPORT.md).

## M10 — Cookie Desktop

> **Proje sahibi kararı (2026-12-26):** çekirdek arayüzü Linux DRM/KMS (dumb buffer, yazılımla çizim) ve evdev. Compositor Go ile yazılır ve Wayland çekirdeğini (`wl_shm`, `xdg-shell`) konuşur; kendi uygulamalarımız da Wayland istemcisidir.

- VirtIO GPU/input, framebuffer/DRM benzeri gerekli user-facing interface (herhangi Linux graphics ioctl uyumu ayrı test), compositor architecture, window management, input, terminal, settings, file manager. Cookie Desktop Go-native ayrı userspace process; graphics servers kullanıcı hatasını kernel failure'a dönüştürmez.
- Wayland protocol uyumluluğu aşamalı hedef, GPU acceleration ve mevcut GUI apps ayrı kapsam. İlk milestone minimal compositor + native clients; desktop standard Linux ABI kullanır.
- **Exit:** Session login + display/input, en az terminal/launcher/window interaction, test edilmiş clients, clean logout; kernel unstressed/isolated. Bu yetenek tam Wayland/GPU compatibility değildir.

**Durum (2026-12-26):** yerel PASS. Oturum açma, masaüstü, uygulamalar, çökme ve oturum kapatma denetimleri geçti; Debian'ın Wayland istemcileri de compositor'da çalışıyor. Ayrıntı ve sınırlar: [docs/m10/REPORT.md](docs/m10/REPORT.md).

## M10.5 — Yayın deposu, Cookie App Store ve kurulum

> **Proje sahibi kararı (2026-12-26):** "herşeyin kendi içinde sürümlü ve güncellenebilir olması" gerçek kullanıma açılır. Depo sunucusu Mac mini'de çalışır (veriler şimdilik kendi diskinde; harici SSD'nin kutusu güvenilir değil). copkg'nin grafik mağazası **Cookie App Store** adıyla sisteme girer. Kurulum için ISO/IMG ve basit bir kurulum sihirbazı eklenir.

- **Depo:** Mac mini'deki `cookie-registry` sürekli çalışır; `testing` kanalı donanım anahtarıyla imzalanır. Kurulu sistem depoyu hazır tanır. Nightly, testing ve stable arasında geçiş sınanır.
- **Bağımsız sürümler:** çekirdek, copkg, Base, masaüstü ve her uygulama ayrı pakettir; biri diğerini yükseltmeden güncellenir.
- **İmza anahtarı:** yedek anahtar ve anahtar değişimi (rotasyon) istemcide ve sunucuda.
- **Cookie App Store:** arama, ayrıntı, kurma, kaldırma, güncelleme (çekirdek dahil), geri alma, ilerleme ve hata gösterimi. Masaüstü kullanıcısı root değildir: işlemi yetkili ve dar arayüzlü bir servis yapar, yönetici parolası ister.
- **Kurulum:** UEFI ile açılan ISO ve IMG; diski seçen, onay almadan hiçbir şey silmeyen, hesap, dil/klavye ve makine adını soran sihirbaz. Kök bölümü diske göre boyutlanır; her kurulumun disk kimlikleri kendine özgüdür.
- **Exit:** ISO'dan sihirbazla boş diske kurulum, yeniden açılış, oturum açma; App Store'dan gerçek depodan uygulama kurma, güncelleme, geri alma ve kaldırma; çekirdek güncellemesi; kesinti, bozuk paket ve yetkisiz kullanıcı denemeleri. Hepsi ekran görüntüsü ve test çıktısıyla.

**Durum (2026-12-26):** yerel PASS. Depo yayında (`testing`), App Store gerçek depodan kurma, güncelleme, geri alma ve kaldırmayı geçti; ISO'dan kurulum QEMU'da ve UTM'de çalışıyor. `stable` boş, yedek imza anahtarı üretilmedi, `make full` bu fazda koşmadı. Ayrıntı: [docs/m10.5/REPORT.md](docs/m10.5/REPORT.md).

## M11 — Arch Linux ve yalıtım

**Durum (2026-12-29):** yazıldı ve iki mimaride Linux 6.12 ile karşılaştırıldı: yalıtım (dokuz bölüm), değiştirilmemiş Arch Linux paketleri, PID 1 olarak systemd. Kanıt, eksikler ve sapmalar: [docs/m11/REPORT.md](docs/m11/REPORT.md). Gerçek makinede denenmedi. Proje sahibinin plan eklemesi alındı: M11.5, M17.1, M17.2 ve M20.

**Kapsam kararı (2026-12-27, proje sahibi):** M14'ten sonra yapılır. systemd'nin istediği namespace, cgroup v2 ve seccomp burada gelir; M16'daki uygulama izinleri de bunlara dayanır.

**Sıra kararı (2026-12-26, proje sahibi):** M12, M11'den önce yapılır. Kullanıcı arayüzü ve programlar Go ile yazıldığı için iki mimaride aynıdır; çekirdek iki mimaride tam çalışır hale gelmeden dağıtım kapsamı genişletilmez. Arch Linux'un iki mimarideki testi M11'de birlikte ele alınır.

- Arch Linux ARM aarch64 rootfs, glibc/pacman, service manager gereksinimleri ve pseudo-filesystem coverage. Minimal rootfs vs standard init/systemd boot açık ayrı baseline.
- **Exit:** Exact Arch Linux ARM profile, shell/pacman operations ve servis hedefleriyle ölçülen compatibility. Bazı systemd features eksikse full Arch success yazma. Standart Arch Linux x86-64 aynı ölçütle burada (M12 sonrasında) test edilir.

## M11.5 — Fizibilite: ağ tüneli ve Flatpak (proje sahibi kararı, 2026-12-29)

M16'dan önce gelir: uygulama izinlerimiz Flatpak'ın izinleri ve portallarıyla uyumlu kurulmazsa mağazada iki ayrı izin dili oluşur ve SDK'dan sonra düzeltmek uygulamaları bozar.

- Çekirdek: standart `/dev/net/tun` (`TUNSETIFF`), Linux 6.12 ile karşılaştırmalı; ayrıca adres ve yönlendirme için gereken netlink yüzeyi. Cookie'ye özel arayüz yoktur.
- Değiştirilmemiş Tailscale istemcisi Cookie'de denenir. Hesaba giriş ve gerçek makinede kurulum proje sahibinindir.
- Flatpak'ın değiştirilmemiş hâli (dağıtım paketi) ve bir basit GTK uygulaması denenir; Flathub yalnız test girdisidir. Eksikler (FUSE, xattr, D-Bus, portal, X11, ses, grafik) ölçülür ve M16 ile M20 için listelenir.
- **Exit:** TUN iki mimaride Linux ile farksız; Tailscale ve Flatpak denemelerinin sonucu, çalışmayanlar nedenleriyle, raporda; M16'nın izin adları Flatpak'ınkilerle eşlenmiş.

**Durum (2026-12-30):** tamam, yalnız QEMU'da. Sonuç, eksikler ve izin adları: `docs/m11.5/REPORT.md`. Gerçek Tailscale hesabıyla giriş proje sahibini bekliyor.

## M12 — x86-64 port

- arch/amd64 ve QEMU q35 platformu: boot/UEFI, paging, APIC/timing, syscall entry (Ring0 runtime vs Ring3 user discrimination, stack/GS/context; x86 architecture-specific), separate ABI tables/signal frame/TLS. User developer Windows WSL2; TCG baseline, acceleration optional.
- Stock `GOOS=linux GOARCH=amd64 CGO_ENABLED=0` shim variant; M00–M02 suite tekrar, Linux ABI differential AMD64; VirtIO drivers reuse transport/common logic. Keep ARM64 regressions.
- Alpine x86_64 ve Debian 13 amd64 programları (değiştirilmemiş paketler, yalnızca test girdisi) Linux 6.12 amd64 ile karşılaştırılır. Cookie OS'nin bütün paketleri amd64 için de derlenir; masaüstü, App Store, canlı ISO ve kurulum sihirbazı orada da çalışır; depo iki mimariyi taşır. Standart Arch Linux M11'e geçti.
- **Adımlar:** (1) fizibilite: stok Go runtime ring 0'da, M00–M02'nin x86 karşılığı; geçmeden (2) başlamaz. (2) Çekirdek: ring 3, syscall, sinyal, FPU, vDSO, VirtIO PCI, ext4, ağ, SMP, efivarfs, A/B. (3) Linux, Alpine ve Debian karşılaştırması. (4) Cookie OS.
- **Exit:** x86-64 ve ARM64 tam takımı aynı kodla PASS; Linux 6.12 amd64 karşılaştırmasında açıklanmamış fark yok; ISO'dan kurulum, App Store ve çekirdek güncellemesi ekran görüntüleriyle. TCG kanıttır, KVM geri bildirim.
- **Durum (2026-12-27):** işlevler iki mimaride geçti ([rapor](docs/m12/REPORT.md)). Tam takım iki mimaride 11'de 9 PASS verdi; M08 ve M09'un nedenleri giderildi ve proje sahibinin kararıyla tam takım yerine `gate` yinelendi: iki mimaride 11/11. Açık kalan: Go araçlarıyla derleme x86-64 TCG'de 600 s sınırına sığmıyor (sonuç doğru); M13'te. İmza ve yayım bekliyor.

## M13 — Performans turu (proje sahibi kararı, 2026-12-27)

- Önce ölçüm: açılış, program başlatma, disk, ağ, Go ve GCC derlemesi, masaüstü gecikmesi; aynı makinede Linux 6.12 ile yan yana, iki mimaride. TCG ile gerçek işlemci (HVF, KVM) sonuçları ayrı yazılır.
- Test süresi: x86-64 için KVM ile hızlı geliştirme döngüsü, takımların yan yana koşması.
- Sonra en büyük birkaç neden. İlk aday: Debian'ın Go araçlarıyla derleme, 4 işlemci ve TCG'de Linux'tan ARM64'te 3,6, x86-64'te 7 kat yavaş; gerçek işlemcide (KVM) 16 kat (M12 raporu).
- **Exit:** Hedef sayılar ölçümden sonra, düzeltmelerden önce yazılır ve tutturulur; doğruluk testlerinde gerileme yok.
- **Hedefler (2026-12-27, ilk ölçümden sonra, düzeltmelerden önce):** Debian senaryoları (`scripts/m09run.sh`, gerçek işlemci, 4 CPU) toplamda Linux'un en fazla 2,5 katı, hiçbiri 4 katından fazla değil. Başlangıç ARM64: toplam 4,6×, en kötüsü 11,8× (Git). Sonra proje sahibi toplam hedefini iki mimaride 2× yaptı; sonuç: ARM64 1,5×, x86-64 1,6×, en kötü senaryo 2,7×. Ölçümler: `docs/m13/REPORT.md`.

## M14 — Gerçek donanım A (proje sahibi kararı, 2026-12-27)

- Marka sürücüsü yerine ortak standartlar: UEFI ve ACPI, NVMe, AHCI, xHCI, USB depolama ve HID, UEFI ekranı (GOP), yaygın kablolu ağ kartları, güç düğmesi ve kapatma. USB bellekten açılış ve kurulum.
- DMA sınırları (IOMMU) ve aygıt hataları güven sınırıdır. Linux'un GPL sürücüleri kopyalanmaz; belgeler ve izin veren lisanslı kaynaklar kullanılır, notice yükümlülüğü yazılır.
- Deneme makinesi: proje sahibinin bu iş için ayıracağı ayrı bir x86-64 bilgisayar. Faz başında modeli, diskleri ve ağ kartı sorulur; diskin silinebileceği yazılı onayla kesinleşmeden kurulum yapılmaz.
- Hızlandırılmış ekran kartı ve Secure Boot kapsam dışıdır. Fiziksel Apple donanımı kapsam dışı kalır.
- **Deneme makinesi:** Acer Swift 3 SF314-42 (Ryzen 5 4500U, 6 çekirdek; NVMe disk; iki AMD xHCI; PS/2 klavye; I2C dokunmatik yüzey; Intel AX200 Wi-Fi; kablolu ağ yok). Proje sahibi diskin tamamen silinebileceğini yazılı olarak onayladı (2026-12-28); önce USB'den açılış ve donanım kontrolü, sonra kurulum.
- **Sıra** (her adım QEMU'da biter; proje sahibi kararı, 2026-12-27: makinede ara deneme yok, denemeye bütün sürücüler QEMU'da bitince geçilir. Yalnızca makinede geliştirilebilen Wi-Fi ondan sonra gelir):
  1. ✅ (QEMU) Ekranda çekirdek günlüğü (UEFI ekranı): makinede seri port yok, onsuz hiçbir hata görülemez. Ardından aynı ekran masaüstü için `/dev/dri/card0`.
  2. ✅ (QEMU) PCI köprüleri ve firmware'in numaraladığı bütün veri yolları, en fazla 128 işlev; MSI ve MSI-X (x86-64).
  3. ✅ (QEMU) PS/2 klavye.
  4. ✅ (QEMU) xHCI, USB hub, HID (fare, klavye, tablet) ve USB depolama; canlı sistem USB bellekten açılıyor, sonradan takılan fareyi masaüstü görüyor.
  5. ✅ (QEMU) NVMe ve AHCI. İç diskler salt okunur açılır; yazma `cookie.disks=rw`, kurulum sihirbazındaki açık izin ya da Cookie'nin kendi kurulu diski olmasıyla açılır; Acer'da yazma ancak silme onayından sonra.
  6. ✅ (QEMU) Ağ: USB üzerinden CDC ECM; NCM yalnızca taklit aygıtla denendi (QEMU'da yok). Intel 82574L (e1000e) ve 82576 (igb) yalnızca QEMU'da denendi, desteklenen diye yazılmaz.
  7. ✅ (QEMU) Güç düğmesi, kapatma, yeniden başlatma; USB'den NVMe ve SATA diske kurulum, çekirdek güncellemesi ve geri dönüş. ACPI bayt kodu (AML) okunmaz: düğmesi yalnızca orada tanımlı makinelerde çalışmayabilir.
  8. Wi-Fi (proje sahibi kararı): AX200 sürücüsü ve WPA. İzin veren lisanslı açık kaynak sürücüler temel alınabilir (aday: OpenBSD `iwx`); lisansı ve Intel firmware'inin dağıtım koşulları işe başlarken doğrulanır, notice yazılır. QEMU'da denenemez, yalnızca makinede. Öneri: Acer USB'den Linux ile açılır, kart VFIO ile KVM'deki Cookie'ye verilir; IOMMU desteği makinede doğrulanmadı.
- **Boş bellekte `cc cc cc cc` çökmesi (x86-64): çözüldü, Cookie'nin hatası değil (2026-12-28).** M12'de bulunan QEMU hatasıdır: TCG'de sayfa sınırını aşan 80 bitlik x87 yazması, fiziksel olarak sonraki sayfaya gider ([qemu-x87](docs/m12/qemu-x87/README.md)). Canlı sistemde doğrudan kanıtlandı: QEMU eklentisi, iki çökmenin ikisinde de bozulan sayfanın hemen önce taşan `fstpt`'nin sayfası olduğunu gösterdi. KVM'de (gerçek işlemci) 53 kurulumda ve hatayı tetikleyen programın 42.100 çalıştırmasında çökme yok. TCG koşularında seyrek olarak yine görülür. (Yine görüldü, 2026-12-28: `pc.sh` koşularının ikisinde, aynı imzayla: bir sürecin bıraktığı sayfanın yalnızca ilk 4 baytı.)
- **Gate (2026-12-28, `a3a0199`):** ARM64 12 takım temiz. x86-64 (başka makine, Linux, QEMU 10.2.1) M09 ve M14 dışında temiz; bu ikisinin kayıtları test düzeneğini gösteriyor, düzeltildi ve ikisi gate derinliğinde yeniden koşuldu (`3b7ec0a`, çekirdek kodu aynı): M09 6/0/1, M14 44/0/1 (geçen/kalan/atlanan). Böylece her takım aynı çekirdek koduyla en az bir kez temiz geçti; tek seferde temiz bir gate koşulmadı.
- **Açık (x86-64, QEMU TCG, bir kez):** kurulum denemesinde `cookie-desktop control state` SIGTRAP ile bitti (PC 0x48db2d, `runtime.exit` sonrasındaki dolgu); çekirdek çalışmaya devam etti. Nedeni bilinmiyor. KVM'de 28.800, TCG'de 1.260 başlatmada yinelenmedi.
- **İlk gerçek makine sonucu (Acer Swift 3 SF314-42, 2026-12-28, proje sahibinin gözlemi):** USB bellekten açılış, UEFI ekranında masaüstü, USB fare, sihirbazla iç diske kurulum ve diskten yeniden açılış çalıştı. Fare ilk dakikada yanıt vermedi, sonra çalıştı; nedeni bilinmiyor. Windows saat çipinde yerel saati bıraktığı için saat 3 saat ileri göründü (Cookie UTC bekler). `dmesg` kaydı alınmadı. **Denenmeyen:** ağ ve güncelleme (makinede kablolu ağ yok, Wi-Fi sürücüsü 8. adım); bu yüzden M14'ün çıkış ölçütü henüz dolmadı.
- Bu makinede kapsam dışı: hızlandırılmış grafik, uyku.
- **Dokunmatik yüzey (2026-12-28):** sürücü `kernel/touchpad` (HID over I2C; DesignWare I2C, AMD GPIO), sürümü 0.1.0. AML çalıştırılmaz: DSDT'deki sabit kaynak tanımlarından veriyolu, kesme bacağı ve hat okunur, adres bilinen parçalar tablosundan gelir. Bu yüzden tabloda olmayan yüzeyler bulunmaz. Masaüstü hareketleri cookie-os'tadır (`internal/touch`). **Denenen:** aynı sürücü kodu Acer'da Ubuntu altında program olarak (`tests/m14/touchpad`) gerçek yongayla konuştu, tanım Linux'unkiyle aynı; evdev'in çoklu dokunma arayüzü QEMU'da Linux 6.12 ile farksız; paylaşılan seviye tetiklemeli kesme hattı QEMU'da ACPI zamanlayıcısıyla; masaüstü hareketleri Ubuntu'nun uinput aygıtıyla. **Gerçek makine (proje sahibinin gözlemi, canlı sistem USB'den):** sürücü yüzeyi buldu, Ayarlar sayfası çıktı, denenen hareketler ve iki parmakla kaydırma çalıştı. **Doğrulanmayan:** kesmenin geldiği; günlükte "no interrupt" yoktu, ama o sürüm hattın hiç açılamadığı durumu yazmıyordu. Artık günlük kesmenin gelip gelmediğini açıkça söyler.
- **Exit:** İçinde önemli veri olmayan en az bir gerçek x86-64 bilgisayarda USB'den açılış, diske kurulum, yeniden açılış, masaüstü, ağ ve güncelleme. Yalnızca denenen modeller desteklenen olarak yazılır.

## M15 — Modernizasyon (proje sahibi kararı, 2026-12-27)

- Ortak tasarım dili ve arayüz kitaplığı, Türkçe arayüz, bildirimler, ekran kilidi, ağ ve ses ayarları, erişilebilirlik.
- Var olan uygulamaların yenilenmesi; ek adaylar: sistem izleyici, takvim, arşiv açıcı, PDF ve medya oynatıcı, ekran görüntüsü. Tarayıcı ayrı karardır.
- **Wi-Fi durumu (2026-12-28, gerçek AX200, KVM içinde Cookie OS):** arama, WPA2 ile bağlanma, yanlış parolanın reddi, DHCP, indirme, bağlıyken arama, ayrılma, kendiliğinden geri bağlanma çalıştı. Programlara Linux nl80211 arayüzü sunulur; Ubuntu'nun değiştirilmemiş `iw` programı `dev`, `phy`, `scan`, `disconnect` için çalışır, `link` istasyon bilgisi olmadığı için hatayla biter. **Hız (aynı gün):** 802.11n/ac, iki anten, 160 MHz, iki yönde paket demetleri; aynı ağdaki Mac'e telsiz hızı 1733 Mbit/s, veri 550–640 alma ve 225–360 gönderme (aynı makinede Ubuntu yaklaşık 640 ve 580–630), 2,4 GHz'te tek bağlantıyla yaklaşık 100. Gönderme neden Ubuntu'nun yarısı, bulunmadı. **WPA3 (aynı gün):** SAE (P-256, iki yöntem) ve korumalı yönetim paketleri yazıldı; wpa_supplicant'ın erişim noktasına karşı Linux'un sanal radyosunda denendi (`tests/m14/air`), gerçek kartta WPA3 ağıyla **henüz denenmedi** (menzilde yoktu). **Eksik:** 802.11ax (Wi-Fi 6), WPA3'ün gerçek kartta denemesi, istasyon bilgisi, uzun süreli deneme, sanal makinesiz deneme.
- **Sıra (proje sahibiyle, 2026-12-28):** 0.1.9 (saat düzeltmesi, USB bellekten iç güncelleme) → Wi-Fi (M14'ün 8. adımı) → dokunmatik yüzey → donanımın masaüstünde görünmesi (disk ve USB bildirimleri, takılan bellek, aygıt listesi) → yeni görünüm → temel özellikler → uygulamalar. Güncellemeler yeniden kurulumla değil, copkg ile gelir. M11 bundan sonradır.
- **Donanımın masaüstünde görünmesi (2026-12-28, QEMU'da):** çekirdek aygıtları `/sys` altında ve uevent ile Linux gibi duyurur (`kernel/linux/sysdev.go`; `scripts/m14dev.py` Linux 6.12 ile farksız). Oturum yöneticisi USB'den takılan diskleri oturumdaki kullanıcı için `/run/media` altına bağlar (cookie-os `internal/disks`): bildirim, Dosyalar'da yer ve çıkarma, çıkarılmadan çekilince uyarı; Ayarlar'da aygıt listesi. **Yok:** NTFS (bildirimle söylenir), kart okuyucu; exFAT ve biçimlendirme sonra geldi (aşağıda). **Denenmeyen:** gerçek makine ve gerçek bellekler.
- **Yeni görünüm (2026-12-28, QEMU'da):** proje sahibinin kararıyla bugünkü görünüm "Classic" olarak kalır, yanına "Modern" gelir (cookie-os `docs/ARCHITECTURE.md`, "Stiller"): üst satır, gizlenen dok, ızgara başlatıcı, yeni renkler, simgeler ve duvar kâğıtları; açık ve koyu. Türkçe arayüz, üst satırda Wi-Fi ve ızgara görünüm sonraki turda geldi (aşağıda). **Denenmeyen:** gerçek makine.
- **Masaüstü turu (2026-12-29, QEMU'da, iki stilde):** kontrol merkezi (Wi-Fi seçme ve aç/kapat, koyu renkler, rahatsız etme, klavye, bellek çıkarma, kilit ve kapatma), takvimle bildirim geçmişi, parolalı ekran kilidi (Super+L ve süreyle), Türkçe arayüz (kurulum, giriş, bütün programlar), Dosyalar'da ızgara görünüm (cookie-os `docs/ARCHITECTURE.md`, "Paneller, kilit ve dil"). **Yok:** parlaklık (sürücüsü yok), canlandırmalar, üçüncü dil. **Denenmeyen:** gerçek makine; Wi-Fi aç/kapat gerçek kartta.
- **Ses ve pil (2026-12-29, QEMU'da):** HD Audio sürücüsü (`hda` 0.1.0), ALSA arayüzü, çekirdekte 16 programa kadar karıştırma; Alpine'ın değiştirilmemiş `aplay`, `arecord`, `amixer` programları çalışır, `/dev/snd` yanıtları Linux 6.12 ile karşılaştırıldı (`scripts/m14sound.py`). Pil, şarj ve kapak için ACPI bayt kodu yorumlayıcısı (`kernel/aml`) ve sürücüsü (`acpi` 0.1.0, x86-64); uydurma pille Linux 6.12 ile karşılaştırıldı (`scripts/m14battery.py`), Acer'ın tabloları host testinde çalışıyor. İkisi de kontrol merkezinde ve Ayarlar'da, iki stilde ve iki dilde. **Yok:** HDMI sesi, ikiden çok kanal, kodekten başka yongaya bağlı mikrofon, şarj sınırı. **Yazıldı, gerçek makinede denenmedi.** Ses testi 2026-12-31'den beri QEMU'nun sanal saatiyle (`-icount`) koşuyor: gerçek saatle QEMU'nun kodeği, konak onu 40 ms kadar çalıştırmadığında 2048 çerçeve atıyor, Linux 6.12'nin çaldığından da (60 ms'lik duraklarla ikisinde gösterildi); GitHub'daki hatalar buydu. Karşılığı: bu testte iki vCPU aynı anda değil sırayla yürür. **Açık:** `shift=2` ile bir kez 2 ms'lik, çekirdeğin "geç kaldım" demediği bir boşluk görüldü; `shift=1` ile görülmedi, nedeni bulunmadı.
- **Küçük eksikler (2026-12-29):** exFAT okuma ve yazma (Linux 6.12 ile 460 satır farksız, `fsck_exfat` temiz); Ayarlar'dan exFAT ya da FAT32 biçimlendirme, onay sorarak (QEMU'da; macOS okudu ve kusur bulmadı); `O_EXCL` ile açılan disk gerçekten tek başına tutulur; boşluklu adlar `/proc/mounts`'u bozmaz. **Wi-Fi (`iwx` 0.2.0):** çok paket beklerken birkaçı tek iletide gider (A-MSDU; Linux'un iki kat hızının beklenen nedeni, kanıtlanmadı), Wi-Fi 6 yetenekleri ve hızları, istasyon bilgisi (`iw link` için `GET_STATION`; Ayarlar'da hız). **Yazıldı, host testlerinden geçti, gerçek kartta denenmedi;** gönderme hızı ve Wi-Fi 6 ancak AX200'de ölçülebilir.
- **Parlaklık, uyku, Bluetooth (2026-12-29, QEMU'da):** ekran ışığı ACPI ile (Linux 6.12 ile 151 satır farksız) ve AMD Renoir ailesinde yonganın kendisinden (`backlight` 0.1.0; yalnız taklit yazmaçlarla sınandı). Uyku Linux'un "s2idle" türüdür: düğme, kapak, süre ve menüyle uyur; tuş, güç düğmesi, kapak ya da saatle uyanır, kilitli açılır. Bluetooth'ta çekirdek yalnız taşır (USB sürücüsü, HCI kullanıcı kanalı, `/dev/uhid`, `/dev/vhci`; Linux 6.12 ile 42 satır farksız); eşleştirme, klavye, fare ve kulaklık cookie-os'taki `cookie-bluetooth` servisindedir ve Linux 6.12'nin kendi Bluetooth yığınına karşı sınandı (39 denetim: beş yolla eşleşen Low Energy fare, klasik klavye, kulaklık). Hepsi iki stilde ve iki dilde. **Yok:** S3 ve S4 uykusu, derin işlemci dinlenmesi (uykuda pil Linux'takinden hızlı biter), Bluetooth mikrofonu ve dosya gönderme, Intel grafikte ACPI'siz parlaklık. **Yazıldı, gerçek makinede denenmedi.**
- **Gereksinim (proje sahibi, 2026-12-28):** sürücüler de işletim sistemi ve çekirdek gibi sürümlenir ve güncellenebilir. Nasıl yapılacağı ayrı karardır: bugün sürücüler çekirdeğin içinde derlenir ve onunla güncellenir (ARCHITECTURE.md), stok Go ile çalışan çekirdeğe sonradan kod yüklenemez. **Kabul edilen yol (2026-12-28):** (1) her sürücünün kendi sürüm numarası olur; çekirdek günlüğünde, Ayarlar'da ve sürüm notlarında görünür, güncellemesi çekirdek paketiyle gelir; (2) donanım yazılımları (firmware) ayrı copkg paketidir, ilki Intel Wi-Fi. İkisi de yazıldı (2026-12-28), henüz yayımlanmadı: `scripts/driver-versions.sh`, `/sys/module/<ad>/version`, `firmware-intel-wifi`. Sürücülerin çekirdek dışına, ayrı programlara taşınması mimari değişikliktir ve ayrıca onay ister.
- **Exit:** Uygulama listesi faz başında onaylanır; her biri iki mimaride test ve ekran görüntüsüyle.

## M16 — Geliştirici platformu (proje sahibi kararı, 2026-12-27)

- ABI: Linux uygulama ABI'si; Cookie'ye özel sistem çağrısı yoktur. API: sürümlü platform düzeyi, Go arayüz kitaplığı, dosya seçme ve bildirim gibi servisler; başka diller Wayland ile.
- İzinler paket bildiriminde yazar, kullanıcı onaylar, sistem zorlar (M11'deki yalıtımla). Üçüncü taraf uygulama root yetkisi almaz.
- Kurallar: adlandırma, lisans, gizlilik, güvenlik, iki mimari, kullanımdan kaldırma ve geri çekme.
- `copkg` macOS, Linux ve Windows'ta geliştirici aracıdır; başka Linux dağıtımlarında ayrıca kendi klasörüne paket kurar, sistemin dosyalarına dokunmaz.
- **Durum (2026-12-30):** yazıldı ve QEMU'da denendi: API düzeyi 1, izinler, kum havuzu (Linux 6.12 ile 286 satır farksız, iki mimari), portal, SDK, `cookie` aracı, kurallar, başka Linux'ta `copkg`. Kanıt ve eksikler: [docs/m16/REPORT.md](docs/m16/REPORT.md). **Denenmeyen:** gerçek makine.
- **Exit:** Depo dışında, yalnızca SDK ve belgelerle yazılmış örnek uygulama kurulur; izin vermediğimiz erişimleri gerçekten engellenir.

## M17 — Cookie ID, site ve geliştirici portalı (proje sahibi kararı, 2026-12-27)

- Tek hesap (site, portal, App Store, `copkg login`); şifresiz giriş (passkey) önerilir. Ücretsiz paket kurmak hesap istemez.
- Roller: kullanıcı, geliştirici, inceleyici, yönetici. Kişiyi ve uygulamayı yönetici onaylar; kritik işlem yeniden doğrulama ister ve kayda geçer.
- Yol: geliştirici imzasıyla yükleme → otomatik denetim → inceleme kuyruğu → onay → indeksin proje sahibinin donanım anahtarıyla imzalanması → yayın; gerekirse askıya alma. Sunucuda imza anahtarı bulunmaz. Topluluk uygulamaları sistem paketlerinden ayrı depodadır.
- **Başlamadan önce kararlar:** kalıcı alan adı (passkey ona bağlıdır), hesapların nerede barınacağı ve ayrı diskte yedeği, KVKK/GDPR metinleri, e-posta servisi.
- **Exit:** Dışarıdan bir geliştirici hesabı başvurudan yayına kadar bütün yolu geçer; ret, askıya alma, hesap silme ve yetkisiz erişim denemeleri test edilir.
- **Durum (2026-12-30):** yazıldı ve yalnız yerelde denendi: geçiş anahtarıyla hesap, site, portal, inceleme ve yönetici onayı, sahibin bilgisayarında imza, mağazada başka geliştiricilerin uygulamaları ve geri çekme. Kanıt: [docs/m17/REPORT.md](docs/m17/REPORT.md). Yayına almadan önceki kararlar (alan adı, hesapların yeri ve yedeği, metinler, e-posta) proje sahibini bekliyor.

## M17.1 — Cookie Connect: güvenli ağ (proje sahibi kararı, 2026-12-29)

Cookie ID ile kaydedilen cihazlar arasında uçtan uca şifreli ağ. `copkg` ile ayrıca güncellenen bir kullanıcı alanı servisidir; çekirdekte yalnız standart TUN, yönlendirme ve soketler bulunur.

- Şifreleme `wireguard-go` ile; yeni protokol yazılmaz. NAT aşma ve relay `wireguard-go`'da yoktur: yazmadan önce açık kaynak Tailscale istemcisi ve Headscale (BSD-3) incelenir, seçim ADR ile kaydedilir.
- Her cihazın kendi anahtarı vardır ve cihazdan çıkmaz. Yeni cihaz onay ister, kayıp cihaz iptal edilir. GitHub yalnız giriş yoludur; belirteci ağ anahtarı olmaz. Yerel oturum sunucusuz da çalışır.
- **Karar (proje sahibi, 2026-12-30): önce yalnız doğrudan bağlantı (P2P).** İlk sürümde relay yoktur; sonra ayrıca düşünülür ve tasarımda yeri boş bırakılır. Anahtar ve adres değiş tokuşu mevcut tünelin arkasındaki küçük bir HTTPS servisindedir; dış adres için ücretsiz, herkese açık bir STUN sunucusu kullanılır (adresi ayarlanabilir; kullanım koşulları işe başlarken doğrulanır). İki uç da kısıtlayan bir NAT'ın arkasındaysa bağlantı kurulamayabilir: bu açıkça söylenir, başarı gibi gösterilmez. Ek ücretli hizmet kullanılmaz.
- **Exit:** Aynı ağdaki ve iki ayrı (kısıtlamayan) NAT arkasındaki cihazlar doğrudan konuşur; doğrudan yol yoksa nedeni söylenir; iptal edilen ve onaylanmamış cihaz bağlanamaz.
- **Durum (2026-12-30):** yazıldı ([ADR-0010](docs/adr/0010-cookie-connect.md)); iki Cookie, benzetilmiş iki yönlendiricinin arkasından doğrudan konuşuyor. Kanıt: [docs/m17.1/REPORT.md](docs/m17.1/REPORT.md). Gerçek iki ağ arasında denenmedi.

## M17.2 — Cookie Connect: uzaktan geliştirme (proje sahibi kararı, 2026-12-29)

- `cookie deploy`, `logs`, `shell`, `debug --device`. Cihazda varsayılan olarak kapalıdır; açılınca görünür, sınırlı ve kayıtlıdır.
- **Exit:** SDK ile derlenen uygulama başka bir bilgisayardan cihaza kurulur ve günlüğü okunur; kapalıyken her erişim reddedilir.
- **Durum (2026-12-30):** yazıldı; Mac'teki araçlar QEMU'daki Cookie'ye uygulama kurdu, çalıştırdı, günlüğünü okudu. Kanıt aynı raporda. Adım adım hata ayıklama M20.1'de eklendi (`ptrace`, Delve).

## M18 — Gerçek donanım B (proje sahibi kararı, 2026-12-27)

- **Öne alındı (2026-12-29, proje sahibi):** ses ve pil, 0.1.10'dan hemen sonra; parlaklık, Bluetooth ve uyku yeni uygulamalardan sonra.
- **Durum (2026-12-29, `7a4ab76`):** ses (HD Audio, ALSA arayüzü, çekirdekte karıştırma), pil/şarj/kapak (ACPI), parlaklık (ACPI ve AMD), uyku ve uyanma (s2idle), USB Bluetooth taşıması, exFAT, Wi-Fi 6 ve istasyon bilgisi yazıldı ve QEMU'da ya da sanal aygıtla iki mimaride denendi. **Hiçbiri henüz gerçek makinede denenmedi.** Intel ekranlarda ACPI yolu yoksa parlaklık değişmez.
- **Gate (2026-12-29, iki mimari, TCG):** M00–M07 ve M09 temiz; M08, M10 ve M14'te beş adım düştü. Üçü testin kendisindeydi (FAT hacmine sığmayan büyük dosya, takvimin açılış dosyası, dışarıda değişen paket dizini), biri dört işlemcide 3–4 ms ses boşluğuydu ve düzeltildi, biri yük altında zamanlamaydı. Düşen adımlar düzeltmeden sonra tek tek yeniden koşuldu ve geçti; bütün gate yeniden koşulmadı.
- Ses, dokunmatik yüzey, pil, parlaklık, uyku, Wi-Fi, Bluetooth. Wi-Fi üretici başına sürücü ve firmware ister; desteklenecek yongalar faz başında seçilir, firmware lisansı denetlenir.
- **Exit:** Seçilen gerçek dizüstünde her madde denenir; çalışmayanlar açıkça yazılır.

## M18.1 — Acer turu 2 (proje sahibi kararı, 2026-12-31)

Sıra: belleğin tamamı; donma bekçisi ve sıcaklık; disk günlüğü; kamera, dahili mikrofon, HDMI sesi; IPv6 ve swap; Cookie Connect ile dosya paylaşımı; ekran kartı araştırması; saatle uyanan uyku denemesi. Kanıt: [docs/m18.1/REPORT.md](docs/m18.1/REPORT.md).

- **Durum (2026-12-31):** sekiz madde bitti. HDMI sesi yapılmadı; [ekran kartı planına](docs/gpu/PLAN.md) bağlandı, o planın uygulanması proje sahibinin kararıdır. Acer saatle üç kez uyuyup uyandı. Yapılmayan ve denenmeyenler raporda.

## M19+ — Seçilebilir ileri kapsam

advanced namespaces/cgroups, seccomp, OCI containers, io_uring, Linux graphics compatibility, netlink coverage, secure boot, additional drivers. Her biri ayrı ADR, workload, risks ve gate; eklemeleri otomatik tamamlanmış sayma. Linux proprietary kernel modules veya physical Mac support bu planın implicit hedefi değildir.

## M20 — Flatpak ve birleşik mağaza (proje sahibi kararı, 2026-12-29)

**Durum (2026-12-30):** beş madde yazıldı ve yalnız QEMU'da sınandı. Sonuçlar, sınırlar ve indirilenler: `docs/m20/REPORT.md`; kararlar: ADR-0011. Hiçbir şey imzalanmadı ve yayımlanmadı: canlı sunucunun güncellenmesi, imza ve GNOME çalışma ortamının yayını proje sahibini bekliyor.

`copkg` ana sistem paket yöneticisi kalır; Flatpak yeniden yazılmaz, uygulamaları sistem paketlerinden ayrı tutulur. Sıra:

1. Çalışma ortamı: M11.5'te ölçülen eksikler, D-Bus, portallar, ses; değiştirilmemiş gerçek uygulamalarla sınanır. Sandbox'ı kapatan çözüm kabul edilmez.
2. Lisans kaydı ve denetimi: portalın parçasıdır. Belirsiz lisans yönetici onayına gider; lisans değişikliği yayını durdurur.
3. Kendi imzalı Flatpak depomuz ve elle paketlenen beş uygulama.
4. App Store'da ortak kaynak arayüzü (copkg, Cookie Flatpak; ileride Flathub). Aynı uygulama başka kaynaktan onaysız değiştirilmez.
5. En son paket botu: sürümü izler, derler, sınar, testing'e **hazırlar**. İmza proje sahibinindir; sunucuda ve derleme makinesinde imza anahtarı bulunmaz. Yabancı kod canlı sitelerin bulunduğu Mac mini'de derlenmez.

- **Karar (proje sahibi, 2026-12-31): video ve ses biçimleri Fedora'daki gibi.** AV1, VP9 ve Opus doğrudan dağıtılır. H.264 için Cisco'nun derlediği OpenH264, kullanıcının onayıyla Cisco'nun sunucusundan iner; biz dağıtmayız ve kendimiz derlemeyiz. AAC'nin yalnız AAC-LC türü eklenir. H.265 yoktur. Eklemeden önce güncel koşullar resmi kaynaklardan doğrulanır.
- Flathub'ı mağazada sunmak ayrı karardır. Proje sahibi 2027-01-02'de Flathub'dan izin gelene kadar bekletti (site koşullarının 2. maddesi yazılı izin ister). Tarayıcı olarak önce GNOME Web (Epiphany, WebKitGTK) kaynaktan paketlenecek; Chromium tabanlı kendi tarayıcımız sonraki iştir. Grafik hızlandırma olmadan ağır 3B uygulamalar hedef değildir.
- **Exit:** 10–20 başvuru uygulaması iki mimaride kurulur, işlevleri sınanır, güncellenir ve geri alınır; izin verilmeyen erişim gerçekten engellenir; bozuk ya da lisansı değişmiş paket stable'a ulaşmaz.

## M20.1 — Büyük uygulamalar (proje sahibi kararı, 2026-12-31)

Sıra: LibreOffice, GIMP, Firefox; Chromium ve Blender; video ve ses biçimleri; kamera, ekran paylaşımı, yazdırma ve uyanık tutma izinleri; X11 uygulamaları (Xwayland, [ADR-0013](docs/adr/0013-xwayland.md)); küçük açıklar ve `ptrace`. Flathub uygulamaları yalnız test girdisidir. Kanıt, sınırlar ve uygulama tablosu: [docs/m20.1/REPORT.md](docs/m20.1/REPORT.md).

- Sonraya kalan: ekran okuyucu arayüzü (AT-SPI), UPower, GlobalShortcuts/PowerProfileMonitor/Secret portalları, yazıcı sürücüsü, WebGL ve 3B (grafik sürücüsü kararına bağlı), `rseq` ve `mincore`.
- Sonraya kalan: çekirdekte bir olayda yalnız ilgili bekleyeni uyandırmak (ölçüm raporda).
- **Exit:** Her uygulama iki mimaride açılır ve asıl işini yapar; yapamadığı yazılır. Güvenlik kutusu kapatılarak geçen deneme sayılmaz.
- **Durum (2027-01-01):** sekiz madde bitti, yalnız QEMU'da sınandı. LibreOffice, GIMP ve Firefox iki mimaride, Chromium iki mimaride güvenlik kutusu açık çalışır. Blender (yalnız x86-64) pencere açar ama içi 48 saniyede çizilmedi; penceresiz çalışır. Kamera, ekran paylaşımı, yazdırma ve uyanık tutma iki mimaride geçti. `cookie-desktop`'ın bir kez görülen SIGTRAP çökmesinin nedeni bulunmadı. 0.1.15 2027-01-01'de proje sahibince imzalandı; paketler `testing` kanalında yayında, GitHub sürümü henüz yok.

## Her milestone için kanıt şablonu

```text
Milestone / commit / date:
Toolchain + SHA / QEMU + machine profile / arch:
Implemented behaviors:
Actually executed commands/tests:
PASS / FAIL / SKIP counts and reasons:
Linux comparison + sample application provenance:
Security / negative tests:
Measured performance or memory metrics (not guessed):
Known limitations / regressions / decisions needed:
Exit condition: PASS | FAIL | BLOCKED
Next authorized work:
```

Kernel/ABI/runtime acceptance gate başarısızsa sonraki milestone'u başlatma. Farklı mimari/acceleration/compiler üzerinde bir testin geçtiğini başka platformun kanıtı olarak sunma. CI ve exact boot commands gerçek uygulama sırasında oluşturulur; dokümandaki hedefler yapılmış işler değildir.
