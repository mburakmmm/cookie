# M09: glibc ve ilk geniş uygulama MVP'si: mühendislik raporu

```text
Milestone / date: M09 / 2026-12-26 (temel: M08H, 679f308)
Toolchain:        go1.27.5 resmi arşiv, GOROOT byte-identical; runtime fork/patch yok
Userland:         Debian 13.8 arm64 (glibc 2.41), 185 değiştirilmemiş paket, 166 MB; InRelease imzası
                  Debian'ın iki resmi arşiv anahtarıyla (parmak izi sabit), Packages ve her .deb sha256 ile
                  doğrulanır; liste tests/m09/packages.lock. Yalnızca test girdisidir, Cookie OS'ye girmez.
Kurulum:          Debian'ın kendi dpkg'si, Linux 6.12 referansı altında (scripts/mkdebian.sh), 2 GiB ext4
QEMU / profiles:  virt, gic-version=3; TCG referans, HVF geliştirme (ayrı etiketli)
Linux reference:  6.12, aynı disk, aynı ağ, satır satır karşılaştırma
Exit condition:   yerel PASS (aşağıdaki tablo). CI bu takımı koşmaz: paketler orada yok, SKIP yazar.
```

## 1. Uygulama matrisi

Her satır iki çekirdekte aynı diskte koştu ve çıktısı birebir aynı çıktı.

| Uygulama | Senaryo | Sonuç | Profil |
|---|---|---|---|
| Debian tabanı | kullanıcılar, `su`, PAM, `mount`, `ip`, `ps` | verified | TCG, HVF |
| dpkg | paket denetimi, kaldırma, yeniden kurma | verified | TCG, HVF |
| Bash 5.2 | iş kontrolü, süreç ikamesi, tuzaklar, `script` ile pty | verified | TCG, HVF |
| coreutils, tar, xz, awk, perl, procps | sıralama, özetler, seyrek dosya, `df`, `ps`, `top` | verified | TCG, HVF |
| Python 3.13 | thread, süreç havuzu, soket, `memfd`, sqlite modülü | verified | TCG, HVF |
| Git 2.47 | depo, dallanma, rebase, bisect, yerel klon | verified | TCG, HVF |
| curl / OpenSSL | yerel ağ, HTTPS (TLS 1.3), aralık isteği, zaman aşımı | verified | TCG, HVF |
| SQLite 3.46 | WAL, eşzamanlı yazarlar | verified | TCG, HVF |
| GCC 14, ld, make | derleme, LTO, statik/dinamik, `dlopen` | verified | TCG, HVF |
| `threads.c` | robust ve PI mutex, `/proc/self/task`, POSIX zamanlayıcı, TLS | verified | TCG, HVF |
| `abi.c` | bu fazda eklenen çağrıların tek tek denetimi | verified | TCG, HVF |
| **Yerel Go araç zinciri** (Debian go1.24) | `go build`, `vet`, `test`, `run` | verified | TCG (4 CPU), HVF |
| **cgo** | pthread, geri çağrı, glibc `getpwnam` | verified | TCG (4 CPU), HVF |

musl tarafı değişmedi: M03–M08 takımları aynı imajla geçiyor.

## 2. Çekirdeğe eklenenler

- **Robust futex:** `set_robust_list`/`get_robust_list`. Thread veya süreç nasıl biterse bitsin (exit, öldürme, exec) sahip olduğu kilitler `OWNER_DIED` olarak işaretlenir ve bir bekleyen uyandırılır.
- **PI futex:** `LOCK_PI`, `LOCK_PI2`, `TRYLOCK_PI`, `UNLOCK_PI`. Kilit bekleyene doğrudan devredilir; EDEADLK, EPERM, ESRCH Linux'taki gibi.
- **`/proc`:** `/proc/<pid>/task/<tid>`, `mountinfo`, `limits`, `statm`, `fdinfo`, `thread-self`, thread adları, `boot_id`, `uuid`.
- **Dosya tanımlayıcıları:** `signalfd4`, `timerfd`, `memfd_create` (mühürler uygulanır), `pidfd_open`, `pidfd_send_signal`, `CLONE_PIDFD`.
- **Zaman:** POSIX zamanlayıcılar (taşma sayacıyla); süreçler için gerçek **vDSO**.
- **Süreç:** `clone3`, `waitid`, çıkış sinyali, `__WALL`/`__WCLONE`, `rt_sigqueueinfo`.
- **Zamanlama:** `nice` zaman dilimini 1,25 oranıyla değiştirir; CPU maskesi zamanlayıcıda uygulanır; `mlock` ailesi sayfaları getirir.
- **Dosya:** `copy_file_range`, `fallocate`, `preadv/pwritev(2)`, `sendmmsg/recvmmsg`, `fadvise64`, `readahead`, `ETXTBSY`.
- **Sınırlar:** `RLIMIT_AS` ve `RLIMIT_DATA` uygulanır.
- **`execve`:** program bütünüyle kopyalanmaz; sayfaları dokunuldukça gelir.

## 3. Bulunan ve düzeltilen hatalar

- **ext4:** büyük dizinlerin (htree) kök bloğu yanlış sağlama ile denetleniyordu; `/usr/bin` boş görünüyordu.
- **Haksız OOM:** sayfa sayacı bellek geri verildiğinde azalmıyordu. Ömrü boyunca toplam 256 MiB'a dokunan bir süreç öldürülüyordu. `abi.c` bunu 800 MiB ile sınıyor.
- **tmpfs:** silinmiş ama hâlâ eşlenmiş bir dosyanın içeriği son kapanışta bırakılıyordu.
- **`st_dev`:** bütün tmpfs ve proc/sys bağlamaları aynı aygıt numarasını gösteriyordu; `df` yanlış satırı seçiyordu.
- **`si_status`:** `rt_sigtimedwait` SIGCHLD için boş bırakıyordu.

## 4. Süreler (HVF, 4 CPU, aynı disk)

| Senaryo | Cookie | Linux 6.12 |
|---|---|---|
| 10–70 toplamı | 21,8 s | 6,9 s |
| Git | 4,3 s | 0,4 s |
| Go araç zinciri + cgo | 28,0 s (vDSO öncesi 39,3 s) | 4,3 s |

vDSO ve dokunuldukça yüklenen `execve` sistem çağrısı sayısını 5,0 milyondan 1,2 milyona indirdi. Kalan farkın ana kaynağı, her sistem çağrısı ve sayfa hatasının ayrı bir goroutine'e el değiştirmesi ve `fork`'un sayfaları kopyalaması.

Kapanış koşusu, M10 ile birlikte (2026-12-26, `1590c5d`): `make dev`, `make quick` ve `make full` yeşil. Tam takımın M09 bölümü (1322 s):

| Profil | Senaryo | Sonuç |
|---|---|---|
| TCG, 1 ve 2 CPU | 9 | 422 satır, 0 fark |
| TCG, 4 CPU | 10 (yerel Go ve cgo dahil) | 437 satır, 0 fark |
| HVF | yerel Go ve cgo | 15 satır, 0 fark |

## 5. Sınırlar

- **Sağlanmıyor (ENOSYS):** `rseq`, `futex_waitv`, `FUTEX_WAIT_REQUEUE_PI`, `FUTEX_CMP_REQUEUE_PI`, `inotify`, `io_uring`, `fsopen` ailesi, Landlock, ad alanları.
- **PI futex:** tek zamanlama ilkesi SCHED_OTHER olduğundan devralınacak öncelik yok; sahip hızlandırılmaz.
- **Zamanlama:** `SCHED_FIFO/RR` isteği EPERM alır; BATCH, IDLE ve DEADLINE EINVAL alır (Linux BATCH ve IDLE'ı kabul eder).
- **`capset`:** yetenekler yalnızca uid 0'a bağlı; kısmi küme EPERM.
- **`fallocate`:** delik açma, daraltma ve dosya sonundan sonrası için KEEP_SIZE EOPNOTSUPP.
- **CPU saatli zamanlayıcılar** (`timer_create` ile) EINVAL; `RLIMIT_CPU`, `STACK`, `MEMLOCK`, `SIGPENDING` ve `NICE` değiştirilemez.
- **`signalfd` + `poll`:** hazır olma, dosyayı açan sürecin bütün thread'lerine göre hesaplanır; Linux yalnızca soran thread'e bakar.
- **`fork`** sayfaları hemen kopyalar (copy-on-write yok).
- **CI:** M09 takımı yalnızca yerelde koşar.
- Bu tablo "Debian destekleniyor" demek değildir; yukarıdaki senaryolar doğrulandı.

## 6. Yeniden üretme

```bash
python3 scripts/debian.py fetch build/debian
```

```bash
scripts/test-m09.sh
```
