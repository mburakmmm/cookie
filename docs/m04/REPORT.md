# M04: Statik musl/BusyBox kullanıcı alanı: mühendislik raporu

```text
Milestone / date: M04 / 2026-12-19 (temel: m03-pass)
Toolchain:        go1.27.5 resmi arşiv, GOROOT byte-identical; runtime fork/patch yok
Userland inputs:  Alpine 3.21 aarch64 resmi paketleri, sha256 sabitli (scripts/userland.sh):
                  busybox-static 1.37.0-r15 (değiştirilmemiş dağıtım binary'si), musl-dev 1.2.5-r12,
                  compiler-rt / libc++ / libc++abi / libunwind 19.1.4-r1
                  C/C++ test programları: Homebrew LLVM clang + lld → aarch64-linux-musl, statik
QEMU / profiles:  11.1.4; -M virt,gic-version=3 -cpu max -accel tcg -m 1G, -smp 1/2/4; tek iş parçacıklı TCG; HVF ikincil
Linux reference:  6.12.107 (Debian trixie cloud-arm64, M03'teki sabitli paket), aynı QEMU profili, AYNI initramfs ve konsol girdisi
Exit condition:   PASS (scripts/test-m04.sh; M00–M03 regresyon yeşil) — M05 proje sahibi onayıyla
```

## 1. Mimari (ADR-0005)

- **VFS (`kernel/linux`, normal Go):**
  - tmpfs kökü; inode'larda sahip, mode, nlink, zaman damgaları ve rdev.
  - Paylaşılan açık dosya tanımları: offset ve durum bayrakları dup/fork'ta paylaşılır.
  - `fs/namei.c` kurallarıyla yol çözümü: dirfd, `..`, sembolik bağ (40 adımda ELOOP), sondaki `/`, ENAMETOOLONG.
  - `generic_permission`: root DAC'yi aşar, ama exec için x biti gerekir; ek gruplar, sticky dizin, umask, setgid dizin ve chown/chmod kuralları.
- **initramfs:** cpio newc gömülür (`scripts/mkrootfs.py`, mtime 0, sahip/mode açık); çekirdek açılışta tmpfs'e açar. `/dev` düğümleri initramfs'ten gelir ve rdev ile sürücüye bağlanır: console, tty, null, zero, full, random, urandom.
- **execve:** VFS'ten statik ELF; `#!` betikleri; de_thread; yeni adres alanı; O_CLOEXEC; işleyiciler sıfırlanır; setuid/setgid ve AT_SECURE.
  - Görevin adres alanı yeni bir shim ilkeliyle değiştirilir (`SetTaskMM`). Shim'deki tek M04 değişikliği bu.
- **pipe/FIFO:** 64 KiB; PIPE_BUF atomik; EOF; EPIPE+SIGPIPE; O_NONBLOCK. Hazırlık bilgisi ppoll/pselect6/epoll'a gider.
- **Konsol TTY (n_tty alt kümesi):**
  - Linux varsayılan termios; kanonik düzenleme ve echo; ISIG ile ön plan grubuna sinyal; ONLCR; VMIN/VTIME.
  - Denetleyen terminal, oturumlar, SIGTTIN/SIGTTOU.
  - Tek okuyucu goroutine; M03'teki "kesilen okumada girdi kaybı" kısıtı kalktı.
- **Diferansiyel:** aynı initramfs ve aynı konsol girdisi (`scripts/feed.py`, guest `READY` yazdıktan sonra gönderir) Linux 6.12'de `/init` olarak koşar. Senaryo çıktıları ve çıkış kodları satır satır karşılaştırılır.

## 2. Senaryolar (`tests/m04/`, BusyBox `sh` ile)

| Senaryo | İçerik |
|---|---|
| 10-shell | Değişken, aritmetik, döngü, fonksiyon, case, komut ikamesi, alt kabuk, heredoc |
| 20-files | mkdir -p, cp -r, mv, ln/ln -s, readlink, stat, find, chmod, touch -d, rm -r, hard link'te veri |
| 30-pipeline | seq\|grep\|sort\|head, uniq -c, tr/sed/awk, xargs, yes\|head, dd /dev/zero, md5sum, gzip\|gunzip, tee, paste, od |
| 40-procs | Arka plan işleri ve wait, kill (143), `kill -9 $$` (137), trap USR1, timeout (143), paralel alt kabuklar, nproc |
| 50-perms | `perms` (21 negatif izin testi) ve kabuktan runas: root dizinine yönlendirme, gizli dosya okuma, yabancı dosyayı silme, x'siz exec |
| 60-programs | musl C: `fsops` (54 VFS/pipe/aygıt testi), `ttytest`, `chello` (stdio, malloc/realloc 8 MiB, qsort, getopt, getpwnam, popen); C++: `cxxhello` (libc++, exception, std::thread); Go: `gohello`; `#!` betiği; setuid BusyBox |
| 70-ttyinput | Gerçek konsol girdisi: kanonik + ERASE (`hello⌫⌫p me` → `help me`), ham mod (VMIN=3, echo yok), yeni oturum + TIOCSCTTY ve ^C → SIGINT ile read EINTR |

## 3. Test sonuçları

Ham kanıt yerelde `artifacts/logs/m04-20261219T142723Z/` (tam gate, M05'teki shim düzeltmesinden sonra yeniden alındı; serileştirilmiş TCG 484 s, HVF 2.4–2.6 s); seçili log'lar `docs/m04/evidence/`.

| Profil | Sonuç |
|---|---|
| m04, 1/2/4 CPU × 5 boot (7 senaryo `status=0`, hiçbir test satırı FAIL değil, init poweroff) | 15/15 PASS |
| Tek iş parçacıklı TCG, 4 vCPU | PASS |
| Linux 6.12 diferansiyeli (aynı initramfs ve konsol girdisi) | **7 senaryo, 226 satır, 0 fark** |
| HVF ikincil, 2 ve 4 CPU | PASS / PASS |
| Regresyon (aynı `make full` koşusu) | M00 13/13, M01 32/32, M02 33/33 (3 × 600 s stres), M03 17/17 (M03 diferansiyeli 0 fark) |
| Host: `make test-host` (yeni: initramfs + yol çözümü, izin kuralları, TTY satır disiplini) | PASS |

Ölçümler (yerel MTTCG, eşik değil):
- Bir boot (7 senaryo, init'ten poweroff'a): 1 CPU ~11 s, 2 CPU ~6–7.5 s, 4 CPU ~8 s; serileştirilmiş TCG 458 s; HVF 2.3–2.4 s.
- Bir koşuda çekirdek ~7 bin syscall servis etti: en sık read, close, writev, rt_sigprocmask, clock_gettime, wait4. Tam histogram kanıt log'larında; ABI tablosundaki "tested" etiketleri bu histograma dayanıyor.

## 4. Bulunan ve düzeltilen hatalar

| Hata | Bulgu | Düzeltme |
|---|---|---|
| cpio trailer başlığı 8 karakter kısaydı | İlk boot "bad initramfs" | Ortak başlık yazıcısı |
| Kullanıcı `rm` onay sorusuyla konsolu bekliyordu; `perms` uyuyan bir root çocuğu bırakıyordu | Gate takıldı (Linux'ta da takılırdı) | `rm -f`; ebeveyn root kalıp çocuğu temizliyor |
| M03 sinyal testi Apple clang ile düşüyordu | CI'da; Linux 6.12'de de düştü | Fault eden komut writeback'li (`strb …]!`) üretiliyordu; testte sabit asm erişimleri; CI LLVM clang kullanıyor |
| M01 testleri M02 sinyallerini hesaba katmıyordu | CI | Zamanlı futex EINTR'de yeniden deniyor; `smp-parallel` işçi payı yalnız ilerleme istiyor |

## 4a. Sonradan bulunan hata

M05 kanıt koşusunda, M03'ten beri var olan bir shim hatası bulundu: boştaki CPU'nun TTBR0'ı bitmiş bir sürecin serbest bırakılmış kök tablosunu gösteriyordu. Bu hata HVF'de abort ve takılma, serileştirilmiş TCG'de aşırı yavaşlık yapıyordu. Düzeltme ve ölçümler M05 raporunda (§4). M04 kanıtı düzeltmeden sonra yeniden alındı (17/17).

## 5. Kısıtlar ve uygulanmayanlar

Ayrıntılar `ABI_STATUS.md`'de.

- **Dosya sistemleri:**
  - procfs/sysfs yok: `/proc` ENOENT; `ps`, `free` ve `top` bu yüzden çalışmaz.
  - mount yok; kalıcı disk yok.
  - mmap ile dosya eşleme yok (dinamik ELF ile birlikte M05'te).
  - flock/fcntl kilitleri, inotify, timerfd/signalfd ve soketler yok.
- **TTY:** IXON akış denetimi ve hat hızı yok; tek konsol, pty yok.
- **Muhasebe:** times/getrusage yalnız EL0 süresini sayar, stime 0. sysinfo'da yük ortalaması yok.
- **Sınırlar:** tmpfs 256 MiB; ARG_MAX 128 KiB; O_TMPFILE EOPNOTSUPP.
- **Tetiklenmeyen yollar:** 15 syscall uygulandı ama gate'te hiç çağrılmadı, ABI tablosunda "untested" diye işaretli.
- **Diferansiyelin sınırları:** PID/oturum numarası, zaman damgası ve inode numarası yazdırılmıyor; Cookie'de `/init` PID 2, Linux'ta PID 1. BusyBox procfs isteyen applet'ler senaryolarda yok.
- **Lisans:** BusyBox (GPLv2) repoya girmiyor; build sırasında Alpine'den indiriliyor ve yalnız yerel build çıktısındaki initramfs'te bulunuyor.

## 6. Kalan riskler

1. Çekirdek tek bir Go mutex'iyle (`k.mu`) serileşiyor. Paralel iş yükünde (`make -j`, çok süreçli pipeline) darboğaz olacak. Ayrıntı kilitleri M05+'ta, ölçümle.
2. Kullanıcı sayfa hatası ve syscall başına upcall maliyeti büyük programlarda baskın olacak (M03 riski sürüyor).
3. tmpfs verisi Go heap'inde: büyük dosyalar GC baskısı yaratır. Sayfa önbelleği M05.

## 7. Test süresi

Proje sahibinin isteğiyle test düzeni üç katmana ayrıldı (README "Testing", `scripts/tier.sh`):

| Katman | Süre (yerel) |
|---|---|
| `make quick` | 62 s (CI: 107 s) |
| `make gate` | 135 s (shim değiştiği için bütün milestone'lar gate derinliğinde) |
| `make full` | 2216 s (bu raporun kanıtı) |

CI her push'ta `quick` koşar. `full` gece, `m*-pass` tag'lerinde ve elle tetiklemede koşar.

## 8. Token ekonomisi

- **Graphify:** M04 başında mevcut yapı için sorgulandı. Kod gezintisi oturum içinde yazılan dosyalarda doğrudan kaynakla yapıldı. Grafik kapanışta yerel olarak güncellendi (`GRAPHIFY_BACKEND=none`).
- **RTK:** komutlar `rtk` önekiyle çalıştırıldı (curl/grep/go test/proxy). Proje kapsamında 355 komut, ~27.6 K token tasarruf (%32.4).

## 9. Sonraki adım

M05 (dinamik ELF ve musl yükleyicisi, paylaşılan kütüphane eşlemeleri, procfs/sysfs, PID 1 uyumlu init/rootfs) proje sahibi onayıyla.
