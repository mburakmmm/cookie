# ADR-0007: VirtIO, block layer, ext2, page cache and networking (M06)

- Durum: Kabul edildi (M06 uygulaması; proje sahibi M06'yı başlattı, 2026-12-19)
- İlgili: ARCHITECTURE.md §5 (DMA/MMIO), §6 (IRQ top-half), §7 (VFS/device/net); ADR-0002 (IRQ), ADR-0005/0006 (VFS)

## Karar

1. **Bölüşüm.** Sürücüler normal Go kodudur (`kernel/virtio`, `kernel/linux`). Shim yalnız güvenle yapılamayan kısmı sağlar:
   - FDT'den `virtio,mmio` düğümlerinin listesi (taban adresi, boyut, INTID);
   - MMIO penceresinin physmap'te Device-nGnRnE olarak, EL1-only eşlenmesi; 32 bitlik MMIO okuma/yazma ilkelleri ve bariyerler;
   - DMA çerçeveleri: PMM'den alınan, sıfırlanmış, Go heap'i dışındaki 4 KiB sayfalar; çekirdek rezervine dahil, açıkça serbest bırakılır;
   - IRQ top-half: INTID'yi tanır, aygıtın `InterruptStatus`'unu okuyup `InterruptACK`'e yazar (seviye hattı düşer) ve aygıt başına bir olay sayacını artırıp onda bekleyen runtime thread'lerini futex ile uyandırır. Hiçbir sürücü kodu IRQ bağlamında koşmaz.
2. **VirtIO-MMIO sürüm 2** (QEMU: `-global virtio-mmio.force-legacy=false`).
   - Özellik pazarlığı: VERSION_1 zorunlu; yalnız sürücünün bildiği bitler kabul edilir. FEATURES_OK sonrası geri okunur.
   - Kuyruklar ayrık sayfalarda: tanımlayıcı, avail ve used halkaları.
   - Tanımlayıcı zincirleri ve used kayıtları sınır kontrolünden geçer: bilinmeyen id ya da aşırı uzunluk aygıt hatası sayılır, aygıt resetlenir.
   - İstek başına zaman aşımı vardır; aygıt yanıt vermezse reset ve EIO.
3. **Blok katmanı + ext2.**
   - virtio-blk: 512 B sektör, okuma/yazma/flush; flush VIRTIO_BLK_F_FLUSH varsa kullanılır.
   - ext2 rev 1: 1–4 KiB blok, doğrudan, tek ve çift dolaylı bloklar (üçlü dolaylı yok), dizinler (`filetype` özelliği), sembolik bağlar (hızlı ve blok), sahip/izin/zaman, bitmap ile blok ve inode ayırma.
   - Bilinmeyen `incompat` özelliği → mount EINVAL; `ro_compat` → yalnız salt okunur.
   - Temiz durum `s_state` ile işaretlenir; umount/sync'te süperblok ve grup tanımlayıcıları yazılır.
   - **Crash-safe değildir**, journaling yoktur. "Temiz kapanış" senaryosu host'ta `e2fsck -fn` ile doğrulanır.
4. **Sayfa önbelleği.**
   - ext2 ve tmpfs dosyaları için sayfa başına önbellek. Çerçeveler PMM'dendir; çekirdek okur/yazar, MAP_SHARED eşlemeleri aynı çerçeveyi süreç tablosuna koyar (sayfa paylaşımı).
   - Bu yüzden shim, kullanıcı sayfası için var olan bir çerçeveyi eşleyen ve referans sayan bir ilkel alır: `MapFrame`.
   - MAP_PRIVATE dosya sayfaları, ilk yazıya kadar paylaşılan çerçeveyi salt okunur gösterir; yazmada kopyalanır (COW).
   - Kirli sayfalar fsync, umount, sync ve periyodik writeback ile diske yazılır.
5. **Ağ** (`kernel/net`, normal Go):
   - virtio-net (MAC, MRG_RXBUF yok, csum offload yok), Ethernet, ARP, IPv4 (parçalama yok, DF), ICMP echo;
   - UDP ve TCP: üç yollu el sıkışma, sıralı teslim, yeniden iletim (RTO), pencere, FIN/RST, TIME_WAIT kısaltılmış; (2026-12-28: alma penceresi 256 KiB'den 2 MiB'ye, gönderme tamponu 1 MiB'ye büyür, SACK gönderilir, pencere yoklaması Linux'taki gibi veri taşımaz, birlikte gelen paketler tek onay alır; karşı tarafın SACK'i ve tıkanıklık denetimi hâlâ yok)
   - AF_INET soketleri: socket/bind/listen/accept4/connect/send/recv/sendto/recvfrom/shutdown/getsockname/getpeername/get/setsockopt (SO_REUSEADDR, SO_RCVTIMEO/SNDTIMEO, TCP_NODELAY), O_NONBLOCK, poll/epoll hazırlığı;
   - AF_UNIX (yerel, akış) BusyBox syslog için.
   - Yapılandırma: QEMU user-net (10.0.2.15/24, ağ geçidi 10.0.2.2, DNS 10.0.2.3); DHCP yerine sabit adres (`ip`/`ifconfig` ioctl'leri sonraki fazda).
   - **Eş:** host'ta test sunucusu (`scripts/netpeer.py`), slirp `guestfwd` ve `hostfwd` ile. Paket kaybı ve zaman aşımı testleri bu eşte kontrollü yapılır.

## Sonuçlar

- Disk imajı yeniden başlatmada kalıcıdır; ext2 host araçlarıyla (mke2fs, e2fsck, debugfs — Homebrew e2fsprogs 1.47) üretilir ve doğrulanır.
- Linux diferansiyeli aynı disk imajı ve aynı ağ eşiyle koşulur.
- IPv6, DHCP, netlink, ext4, journaling ve fsck→repair kapsam dışıdır; raporda listelenir.
