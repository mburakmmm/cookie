# M07H: Alpine sertleştirme: mühendislik raporu

```text
Milestone / date: M07H / 2026-12-23 (temel: M07.5, c8b991e)
Toolchain:        go1.27.5 resmi arşiv, GOROOT byte-identical; runtime fork/patch yok
QEMU / profile:   11.1.4; virt, gic-version=3, -cpu max, TCG -smp 2, virtio-blk + virtio-net
Linux reference:  6.12.107, aynı disk imajı, aynı paket seti, aynı ağ, aynı QEMU profili
Test:             scripts/test-m07h.sh: her çekirdekte taze disk, 1. boot paket kurulumu,
                  2. boot Alpine'ın kendi açılışı (BusyBox init PID 1 + OpenRC) ve iş yükleri;
                  her boot sonrası e2fsck -fn; Linux diferansiyeli; [abi] eksik envanteri
Exit condition:   ROADMAP M07H (aşağıda §1)
```

## 1. Sonuç

| Çıkış koşulu | Durum | Kanıt |
|---|---|---|
| Alpine kendi init'iyle açılır, iş yükleri Linux ile aynı sonuçla biter | **PASS**: 2. boot 11/11 senaryo status=0, Linux diferansiyeli 1. boot 29 satır / 2. boot 91 satır, 0 fark | `evidence/summary.txt`, `evidence/diff-b2.txt` |
| Uzun süreli yükte bellek/kaynak sızıntısı yok | **PASS**: 12 turluk soak; süreçlerin fd toplamı 94→94, pty 0→0, süreç 17→17; kapanışta çekirdekte TCP/UDP bağlantısı, futex anahtarı, netlink soketi veya paylaşımlı sayfa kalmıyor | `evidence/soak.txt` |
| Envanterdeki her açık giderilmiş ya da gerekçesiyle "desteklenmiyor" | **PASS**: 16 kaydın sınıflandırması ve kapatılmayan açıklar | [`ABI_STATUS.md`](ABI_STATUS.md) |
| M00–M07.5 kapıları yeşil | **PASS**: `make gate` 1163 s; m00, m02–m07 PASS (m07 8/8); m01'de bir test yarışı bulunup düzeltildi, ardından 46/46 (§6) | `evidence/gate.txt` |

Alpine'ın görünür iki açılış farkı kaldı: OpenRC bootmisc'in "/run temizlenemedi" uyarısı (bind mount yok) ve `hwclock` servisinin hatası (RTC ve ayarlanabilir saat yok). İkisi de açılışı durdurmuyor ve karşılaştırılan iş yükü çıktısına girmiyor. Kapatılmaları mimari iş gerektiriyor; proje sahibi kararına bırakıldı (`ABI_STATUS.md` §2).

## 2. İş yükleri (2. boot, Alpine'ın kendi açılışından sonra OpenRC `local` servisi)

| Betik | İçerik |
|---|---|
| `10-services` | PID 1, runlevel, OpenRC servisleri ve DHCP ağı (udhcpc: AF_PACKET + netlink) |
| `20-syslog` | `logger` → `/dev/log` (AF_UNIX datagram) → syslogd → `/var/log/messages` |
| `30-ssh` | OpenSSH anahtarla giriş, ayrıcalık ayrımı (fork, setuid, `/var/empty` chroot, SCM_RIGHTS, rlimit sandbox), `ssh -tt` (pty), scp |
| `40-nginx` | nginx master+worker, epoll, sendfile; 2 MB dosya (boyut + sha256), 404, 5 tur × 8 paralel istek |
| `50-gcc` | gcc/make, dinamik ve statik bağlama, pthread programı |
| `60-git` | git: nesne deposu, index, pack (gc, thread), yerel clone, fsck |
| `70-sqlite` | sqlite: rollback journal, WAL (`-shm` dosyasının MAP_SHARED eşlemesi), POSIX kilitleri |
| `80-tmux-vim` | tmux (AF_UNIX soketinde sunucu, pty) ve ex kipinde vim |
| `85-mapdel` | eşlenip silinen 1 MiB dosyanın tüm sayfaları eşlemeden okunur; munmap sonrası bloklar geri gelir |
| `90-python` | python3: multiprocessing (`/dev/shm` POSIX semaforları, süreçler arası futex), anonim paylaşımlı mmap, thread, subprocess |
| `95-soak` | yukarıdaki çekirdek yollarının 12 turu ve sızıntı ölçümü |

Paket seti `tests/m07h/packages.lock` (66 paket, resmi Alpine 3.21 aarch64 deposundan, imzalar `apk` tarafından doğrulanıyor).

## 3. Bulunan ve giderilen sorunlar

Her biri bir iş yükünün gerçek hatasından çıktı; düzeltmeden sonra aynı iş yükü Linux ile aynı.

| # | Belirti | Neden | Düzeltme |
|---|---|---|---|
| 1 | sshd/nginx worker fork'ta EAGAIN, execve ENOMEM | shim'de en fazla 15 süreç (16 adres alanı) | `maxMMs` 256 (8-bit ASID'in tamamı), `maxThreads` 512 |
| 2 | 1 sonrası M07 kapısı 4/8 FAIL, 529 s → 13 893 s | shim zamanlayıcı/futex/boşta taramaları her seferinde 512 yuvayı shim kilidi altında geziyordu | taramalar en yüksek kullanılan yuvayla (`slotHi`) sınırlı; yuvalar en düşükten alındığı için yoğun. M07 kapısı 8/8, 484 s |
| 3 | nginx worker başlamıyor (`ioctl(FIOASYNC)` ENOTTY) | O_ASYNC yok | O_ASYNC, F_SETOWN/F_GETOWN, FIOASYNC/FIOSETOWN, SIGIO |
| 4 | sshd sandbox `setrlimit(RLIMIT_FSIZE, 0)` EPERM | setrlimit yok | rlimit: NOFILE, FSIZE (SIGXFSZ), NPROC uygulanıyor |
| 5 | sshd `mm_receive_fd: no message header` | SCM_RIGHTS yok | SCM_RIGHTS, SO_PEERCRED |
| 6 | `ssh -tt` çıktı yok | Unix98 pty yok; sonra: `/dev/tty` üzerinden açılan pty slave sayılmıyordu, kapanışı sayılıyordu → master erken EIO | `/dev/ptmx` + devpts; slave açılışı her yoldan tek yerde sayılıyor |
| 7 | nginx `TCP_CORK` ENOPROTOOPT | — | TCP_CORK (200 ms tavan), gerçek FIONREAD |
| 8 | sftp "unable to make the process undumpable" | PR_SET_DUMPABLE yok | uygulandı |
| 9 | python `multiprocessing.Pool` takılıyor | paylaşımlı futex anahtarı adres alanına göreydi | MAP_SHARED nesnelerinde nesne+konum anahtarı |
| 10 | 2 MB dosya 196 355 baytta kesiliyor (nginx send_timeout) | kenar tetiklemeli epoll soket/pipe/pty'de hiç yeniden kurulmuyordu | G/Ç syscall'ları dosyanın üretimini artırıyor |
| 11 | soak: nginx worker her indirmede bir soket biriktiriyor | kenar yalnızca G/Ç ile oluşuyordu; ağdan gelen FIN yeni kenar sayılmıyordu | yeni hazırlık biti de kenar (Linux'ta her uyandırma bir kenar) |
| 12 | 40 paralel istekte ~1 boş yanıt (curl 52), nginx `epoll_ctl(ADD) EEXIST` | epoll öğesi yalnızca fd numarasıyla anahtarlanıyordu; kapatılıp yeniden kullanılan numara eski öğeye çarpıyordu (M03'ten beri) | anahtar (fd, açık dosya), Linux gibi |
| 13 | silinmiş ama eşli dosyada SIGBUS (M07.5'te kaydedildi) | son kapanışta bloklar serbest bırakılıyordu | dosya eşlendiği sürece yaşıyor; son eşleme gidince bırakılıyor |
| 14 | MAP_SHARED anonim/tmpfs (M07'den) | — | gerçek paylaşımlı çerçeveler (`shmObj`) |
| 15 | OpenRC networking ve BusyBox `ip` boş | rtnetlink yok (M07'den) | NETLINK_ROUTE; udhcpc için AF_PACKET |

Test fikstürü düzeltmesi: `user/evil.c` fork bombası çocukların yalnızca 64'ünü topluyordu; süreç sınırı yükselince `wait4` asılı kalıyordu (256'ya çıkarıldı).

## 4. Sızıntı ölçümü

- `95-soak.sh`: ısınma turundan sonra ve 12. turun sonunda örnek alınıyor. Önce süreç listesinin 1 s boyunca değişmemesi bekleniyor (en çok 20 s), böylece kapanmakta olan oturumlar ölçüme girmiyor. Karşılaştırılan değerler: tüm süreçlerin `/proc/<pid>/fd` toplamı, `/proc/sys/kernel/pty/nr`, süreç sayısı. Bellek rakamları ve `/proc/sys/fs/file-nr` `INFO` olarak basılıyor, karşılaştırılmıyor: Linux `struct file`'ları gecikmeli bırakıyor (delayed fput), bu yüzden `file-nr` orada sızıntı olmadan da oynuyor.
- Büyüme olursa hangi sürecin hangi fd'leri tuttuğu dökülüyor. 11 numaralı sorun bu dökümle bulundu.
- Çekirdek kapanışta `[res]` raporu basıyor (`kernel/linux/resources.go`): süreç, thread, kullanıcı sayfası, paylaşımlı sayfa, açık dosya, pty, futex anahtarı, O_ASYNC, netlink, TCP/UDP/packet bağlantısı. Son koşu: TCP/UDP/packet 0, futex anahtarı 0, netlink 0, paylaşımlı sayfa 0.
- Sınır: soak 12 tur (~80 s). Saatlerce süren bir yük testi yapılmadı. Sayfa önbelleği geri kazanımı olmadığı için uzun yoğun G/Ç'de bellek kullanımı artar; bu sızıntı değil, bilinen eksik (`ABI_STATUS.md` §2).

## 5. Güvenlik notları

- Netlink değişiklikleri, AF_PACKET, SOCK_RAW, SO_BINDTODEVICE ve rlimit tavanını yükseltmek EUID 0 istiyor (EPERM).
- SCM_RIGHTS: en fazla 253 fd; alınmayan fd'ler soket kapanınca bırakılıyor. Unix soketi çöp toplayıcısı (döngüsel referans) yok. Döngü kuran bir program fd sızdırabilir; kota NOFILE ile sınırlı.
- pty: kök olmayan kullanıcı yalnızca kendi açtığı pty'nin slave'ini açabiliyor (devpts kipi ve sahipliği). Master kapanınca oturum liderine SIGHUP gidiyor.
- Paylaşımlı futex anahtarı nesneye bağlı: farklı süreçler yalnızca aynı nesneyi eşlemişlerse birbirini uyandırabiliyor.
- Hiçbir değişiklik copyin/copyout doğrulamasını, izin denetimlerini veya adres alanı izolasyonunu atlamıyor. M03'ün düşmanca süreç testleri (`evil`) PASS.

## 6. Testler

| Test | Sonuç |
|---|---|
| `scripts/test-m07h.sh` (Cookie ×2 boot, Linux ×2 boot, e2fsck, diferansiyel) | PASS: 11/11, 0 fark, 4/4 fsck temiz (`evidence/`) |
| Host testleri `go test ./kernel/linux ./kernel/net ./shim` | PASS, 30 test (yeni: `TestNetlinkRoute`, `TestPacketSocket`, `TestUnixRights`, `TestPtyPair`, `TestShmRefs`, `TestEpollEdgeOnRisingBit`, `TestEpollFdReuse`) |
| `make gate` (M00–M07) | m00 6/6, m02 13/13, m03–m05 7/7, m06 8/8, m07 8/8 PASS; m01 21/22: `madvise-unmapped` smp4'te bir kez 0 döndü (aşağıda) |
| m01 yeniden, `RUNS=10`, CPU 1/2/4 | PASS 46/46 (`madvise-unmapped` 32/32) |
| CI tam katman | push sonrası |

`madvise-unmapped` hatası testin kendisindeydi. Test bölgeyi unmap edip hemen aynı adrese `madvise` uyguluyordu; 4 CPU'da başka bir runtime thread'i (GC, heap büyümesi) o arada aynı adresi `mmap` ile alabiliyordu (454 geçişten sonra ilk hata). Test artık yalnızca ortadaki sayfayı açıp o deliği yokluyor. Runtime 64 KiB'tan küçük ayırmadığı için delik boş kalıyor. Çekirdek davranışı değişmedi.

Duvar saati (TCG, -smp 2): Cookie 1. boot 60 s, 2. boot 175 s; Linux 10 s ve 48–93 s. Linux'taki aralığın nedeni soak'un süreç listesinin durulmasını beklemesi. Performans bu fazın konusu değildi (M07.5'te ≤ 3×). 2. boot'taki oran soak ve 40 paralel istek eklenince büyüdü.

## 7. Sonraki adım

M08 (Cookie OS/Base + copkg, release engineering) proje sahibi onayıyla. Release'e girip girmeyeceğine karar verilecek açıklar: bind mount, RTC + ayarlanabilir saat, sayfa önbelleği geri kazanımı, ASLR, IPv6, ext4, ince taneli kilitler.
