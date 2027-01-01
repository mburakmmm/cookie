# Cookie M06: Linux/arm64 ABI durumu (kalıcı I/O ve ağ)

Bu tablo [M05 tablosunun](../m05/ABI_STATUS.md) üzerine M06'da eklenen veya değişen davranışları listeler. Referans: Linux 6.12.107 aynı QEMU profilinde, aynı disk imajı, aynı initramfs ve aynı `-netdev user` yapılandırmasıyla; virtio sürücüleri referans çekirdeğin kendi modüllerinden yüklenir.

| Alan | Durum | Not |
|---|---|---|
| virtio-mmio v2, virtio-blk | tested | Özellik pazarlığı (VERSION_1 zorunlu), used halkası doğrulaması (id, uzunluk, zincir), istek zaman aşımı ve reset, flush. Bounce DMA çerçeveleri; çekirdek rezervi dahil. |
| mount -t ext2 / umount2 | tested (diff, e2fsck) | `/dev/vda` (devtmpfs, 254:0, `brw-------`). Bilinmeyen incompat özellik EINVAL, ro_compat salt okunur. ro/rw remount (EROFS), umount EBUSY (cwd, açık dosya, eşleme). Temiz umount, birimi geçerli işaretler. |
| ext2 veri yolu | tested (diff, e2fsck) | 4 KiB blok; doğrudan, tek ve çift dolaylı blok (6 MiB dosya); delikler; O_APPEND; pwrite; ftruncate; rename; hard/sembolik bağ (hızlı ve yavaş); açıkken silinen dosya; ENOSPC write'tan (bloklar yazma anında ayrılır); EXDEV; statfs (0xEF53). **Kısıt:** üçlü dolaylı blok yok (>4 GiB dosya EFBIG/EIO); journaling yok, **crash-safe değil**. |
| Sayfa önbelleği, MAP_SHARED, msync | tested (diff) | ext2 dosyaları için. Paylaşılan eşleme önbellek çerçevesini doğrudan eşler, fork paylaşır. Salt okunur fd ile PROT_WRITE → EACCES. **Kısıt:** tmpfs ve anonim MAP_SHARED hâlâ ENODEV; önbellek boşaltma (eviction) yok, çerçeveler umount'a kadar kalır. |
| fsync / fdatasync / syncfs / sync | tested | Geri yazma, ayrıca her 5 s'de periyodik. |
| getdents64 | tested (diff) | Konumlar kararlı: listeleme sırasında silinen girdiler başka girdileri atlatmaz. |
| virtio-net | tested | MAC config'ten; offload yok; alımlar kullanılan halka sırasıyla yığına verilir. |
| ARP / IPv4 / ICMP | tested (host + guest) | ARP önbelleği ve 3 deneme (sonra EHOSTUNREACH); IPv4 sağlama toplamı, parçalanmış paket düşürülür, DF; ağ geçidi; ICMP echo yanıtı. **Kısıt:** ICMP/raw soket yok (`ping` çalışmaz), IPv6 yok. |
| TCP | tested (host -race, guest, kayıplı boot) | El sıkışma, MSS, sıralı alım, go-back-N yeniden iletim ve RTO geri çekilmesi, kalıcılık sondası, FIN/RST, TIME_WAIT 2 s, backlog. `net.drop=7` boot'unda 87 kayıp segment, veri bozulmadı. **Kısıt:** sıra dışı segmentler tamponlanmaz (yeniden iletimle gelir); SACK, pencere ölçekleme, zaman damgası, tıkanıklık kontrolü ve Nagle yok (keepalive sondaları 0.1.15 ile geldi). |
| UDP | tested (diff) | bind/connect/sendto/recvfrom, kısaltma (MSG_TRUNC), 256 KiB kuyruk. |
| 198–212, 242 | socket, socketpair, bind, listen, accept(4), connect, getsockname, getpeername, sendto, recvfrom, set/getsockopt, shutdown, sendmsg, recvmsg — tested (diff) | AF_INET akış/datagram; AF_UNIX akış/datagram (isimli, soyut, socketpair). EINPROGRESS ve SO_ERROR, O_NONBLOCK, SO_RCVTIMEO/SNDTIMEO, MSG_PEEK/DONTWAIT/NOSIGNAL/TRUNC, SIGPIPE, root dışında <1024 port EACCES. **Kısıt:** AF_INET6/NETLINK/PACKET EAFNOSUPPORT; SCM_RIGHTS ve SO_PEERCRED yok; SO_RCVBUF/LINGER kabul edilir ama etkisizdir. |
| Arayüz ioctl'leri | tested (diff: ifconfig, route) | SIOCGIF*/SIOCSIF* (flags, addr, netmask, brdaddr, mtu, hwaddr, index), SIOCGIFCONF, SIOCADDRT/DELRT (yalnız varsayılan ağ geçidi), `/proc/net/dev`, `/proc/net/route`. **Kısıt:** DHCP ve netlink (`ip` komutu) yok. |
| DNS | tested (diff) | Kullanıcı alanında: musl çözümleyicisi, guest içindeki UDP fikstürüne (`dnsd`) gider. |
