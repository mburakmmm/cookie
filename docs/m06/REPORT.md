# M06: Kalıcı I/O ve ağ: mühendislik raporu

```text
Milestone / date: M06 / 2026-12-20 (temel: m05-pass)
Toolchain:        go1.27.5 resmi arşiv, GOROOT byte-identical; runtime fork/patch yok
Host tools:       Homebrew e2fsprogs 1.47.4 (mke2fs, e2fsck: imaj üretimi ve doğrulama, guest'te yok)
QEMU / profiles:  11.1.4; virt, gic-version=3, -cpu max, TCG -smp 1/2/4; virtio-mmio v2
                  (force-legacy=false); -drive raw + virtio-blk-device; -netdev user (restrict=on,
                  guestfwd ile host eşi) + virtio-net-device; serileştirilmiş TCG; HVF ikincil
Linux reference:  6.12.107, aynı imaj/initramfs/netdev; virtio_mmio/blk/net modülleri ek cpio'dan
Exit condition:   PASS (scripts/test-m06.sh gate katmanında 8/8; M00–M05 gate yeşil) — milestone tag'i CI tam katmanı yeşil dönünce; M07 proje sahibi onayıyla
```

## 1. Mimari (ADR-0007)

- **Shim'in aygıt ilkelleri:**
  - FDT'den virtio-mmio listesi, Device-nGnRnE MMIO, MMIO okuma/yazma ve bariyerler, DMA çerçeveleri;
  - IRQ top-half: aygıtı onaylar ve sürücünün futex sözcüğünü uyandırır;
  - `MapFrame` ve önbelleğe ait PTE biti (MAP_SHARED için).

  Sürücü kodu IRQ bağlamında koşmaz.
- **`kernel/virtio` (normal Go):** VERSION_1 zorunlu özellik pazarlığı; aygıttan gelen used halkası verisinin doğrulanması (id, uzunluk, zincir); zaman aşımında aygıt resetlenir ve bir daha kullanılmaz.
  - virtio-blk: bounce çerçeveleri ve flush.
  - virtio-net: alımlar kullanılan halka sırasıyla yığına verilir.
- **ext2 ve sayfa önbelleği (`kernel/linux`):** inode'lar VFS inode'una bağlanır, dosya verisi önbellek çerçevelerinde tutulur.
  - Bloklar yazma anında ayrılır; ENOSPC `write()`'tan döner.
  - Dizinler ilk erişimde okunur, sync'te bütün olarak doğrusal biçimde yeniden yazılır.
  - Geri yazma sync, fsync, syncfs ve umount'ta, ayrıca her 5 s'de olur.
  - Crash-safe değildir, journal yoktur.
- **Ağ yığını (`kernel/net`, normal Go, host'ta `-race` ile test edilir):** Ethernet, ARP, IPv4, ICMP echo, loopback, UDP, TCP. Linux soket katmanı yığını bloklamayan çağrılarla sürer ve hazırlığı `Changed` kanalından alır.

## 2. Senaryolar

| Senaryo | İçerik |
|---|---|
| `10-storage` (3 boot) | Aşama 0 yazar: dizinler, 20 000 satırlık dosya, hard/sembolik bağ, 200 girdili dizin, chown/chmod, FIFO ve `diskio write` (6 MiB dosya, delik, O_APPEND, MAP_SHARED + msync, rename, açıkken silme, EXDEV, statfs). Aşama 1 doğrular ve değiştirir: `rm -r`, `mv`, ENOSPC'ye kadar doldurup boşaltma, ftruncate. Aşama 2 doğrular, ro remount ile EROFS'u dener, rw'ye döner. |
| `20-net` (her boot) | `ifconfig`/`route`; `nettest`: guestfwd arkasındaki host eşiyle 256 KiB eko ve banner; bloklamayan connect; guest içinde 10.0.2.15 ve 127.0.0.1 üzerinden sunucu/istemci (epoll, accept4, EOF, EADDRINUSE); DNS fikstürü ve musl `getaddrinfo` (A ve NXDOMAIN); UDP; AF_UNIX (socketpair, isimli, soyut datagram); negatif durumlar; BusyBox `nc`. |

## 3. Test sonuçları

| Profil | Sonuç |
|---|---|
| M06 gate (gate katmanı): 1/2/4 CPU × 2 dizi, her biri 3 boot, her boot sonrası `e2fsck -fn` temiz | **6/6 dizi PASS** (18 boot) |
| Kayıplı ağ: `net.drop=7` | PASS: 92 kayıp segment, 7 RTO, veri bozulmadı |
| HVF ikincil (2 CPU, 3 boot, ayrı profil) | PASS; her boot 2.5–4.5 s, `e2fsck` temiz |
| Regresyon (gate katmanı, son shim değişikliğinden sonra) | M00–M05 PASS (233 s toplam) |
| Linux 6.12 diferansiyeli: aynı imajla 3 boot, boot boot karşılaştırma; Linux'un `e2fsck`'i de temiz | **202 satır, 0 fark** |
| Host: `kernel/net` (`-race`: ARP+UDP, 1 MiB TCP, %5 kayıpla 256 KiB, ECONNREFUSED, EHOSTUNREACH, loopback), `kernel/linux` | PASS |

### 3a. Test katmanı notu

**CI tam katmanı (2026-12-21, run 50884180125):** M00–M05 PASS; M06 11/12: `tcg-single-smp4` (serileştirilmiş TCG, 4 vCPU) ilk boot'ta 2 senaryodan biri status≠0. `m06-pass` tag'i konmadı. (Neden, 2026-12-26: [M08H raporu §9](../m08h/REPORT.md). O koşunun kendi log'u incelenmedi.)

Bu fazda tam katman yerelde fazla sık başlatıldı (her biri ~2 saat, çoğu küçük düzeltmelerden sonra). Proje sahibiyle kararlaştırıldı: milestone'un tam koşusu CI'da yapılır (`workflow_dispatch tier=full`), `m06-pass` tag'i o koşunun yeşil sonucuna bağlanır. Yerelde gate katmanı ve HVF profili yeterli kanıttır. Ham kanıt yerelde `artifacts/logs/m06-20261221T194421Z/`, seçili log'lar `docs/m06/evidence/`.

## 4. Bulunan ve düzeltilen hatalar

| Hata | Bulgu | Düzeltme |
|---|---|---|
| **Shim:** bir API `bigLock`'u aldıktan hemen sonraki ilk çağrısında (`cpuIndex()`) goroutine yığınının dokunulmamış sayfasına düşünce trap işleyicisi aynı kilidi bekliyordu: iki CPU birden kilitleniyordu. Kod yerleşimine bağlıydı, M03'ten beri vardı. | M04 hızlı katmanı: 4 boot'ta 3 takılma. QEMU monitöründe iki CPU'nun `lockShim` içinde döndüğü görüldü. | CPU numarası kilitten önce alınıyor; kilit alındıktan sonra hiçbir çağrı yapılmadan sahip (`lockOwner`) yazılıyor. Takılmayı tetikleyen aynı kodla 4/4 geçti; sonrasında 24 + 24 boot'ta takılma olmadı. |
| İlk düzeltme denemesi (yığın yoklaması) yığının alt sınırının altını okuyabiliyordu. | Tam katman: M04'te bir boot'ta runtime SIGSEGV (`probeStack`). | Yoklama kaldırıldı. Kilidi tutan CPU'da oluşan runtime alanı demand-paging hatası artık kilidi yeniden almadan karşılanıyor; başka her istisna teşhisli fatal veriyor. **Bu yol savunma amaçlı ve guest'te hiç tetiklenmedi** (`locked_faults=0`, 24 boot). |
| virtio-net alımları sıra dışı işleniyordu: tampon başına ayrı goroutine vardı. | Eko aktarımı 48 s sürüyordu (Linux 72 ms). QEMU `filter-dump` pcap'inde kopya ACK'ler ve slirp'in 3 s'lik RTO'ları görüldü. | Tek alım goroutine'i ve tamamlanma sırasını koruyan kanal: 138 ms. |
| `getdents` konumu dizindeki sıraydı; silme sırasında girdiler atlanıyordu. | Diferansiyel: `rm -r` 200 girdilik dizinde ENOTEMPTY verdi. | Girdi başına kalıcı konum (cookie). |
| Hızlı sembolik bağların `i_size` değeri 0 yazılıyordu. | `e2fsck`: "Symlink invalid". | Hedef uzunluğu yazılıyor. |
| Bağlanmamış TCP soketine `send` ENOTCONN dönüyordu. | Diferansiyel | Linux gibi EPIPE (`sk_stream_wait_connect`). |
| Referans initramfs'te modül dizini oluşturulmamıştı; Linux diski göremedi. | Diferansiyel boştu | `mkcpio.py` üst dizinleri oluşturuyor. |

## 5. Kısıtlar

Ayrıntılar `ABI_STATUS.md`'de.

- **ext2:** journal ve crash safety yok; yalnız temiz kapanış doğrulanır. Üçlü dolaylı blok, ext4, fsck/onarım yok.
- **Bellek:** tmpfs/anonim MAP_SHARED yok; sayfa önbelleğinde boşaltma yok.
- **Ağ:** IPv6, DHCP, netlink (`ip`), raw/ICMP soketleri (`ping`) yok. TCP'de SACK, pencere ölçekleme, tıkanıklık kontrolü ve keepalive yok; sıra dışı segmentler düşürülür.
- **Soketler:** SCM_RIGHTS ve SO_PEERCRED yok.
- **TLS kullanıcı programı:** M07'ye (Alpine paketleri: curl/openssl) bırakıldı. Entropi çekirdekte hazır (`getrandom`).
- **Ağ eşi:** QEMU user-net (slirp), `restrict=on`. Dış ağa erişim yok; testler deterministik.

## 6. Sonraki adım

M07 (Alpine ARM64 temel userland: apk/rootfs, bash/python/curl senaryoları) proje sahibi onayıyla.
