# M07H — Linux ABI durumu ve eksik envanteri

Kaynak: Cookie'nin her boot sonunda bastığı `[abi]` envanteri. Envanter, kullanıcıya ENOSYS, EINVAL, ENODEV, EOPNOTSUPP, EAFNOSUPPORT, ENOTTY ya da ENOPROTOOPT dönen her (syscall, errno) çiftini ilk çağıranla birlikte kaydediyor (`kernel/linux/perf.go`). Bu tablo `scripts/test-m07h.sh`'ın son koşusundan alındı; sayılar ikinci boot'a ait. "Linux ile aynı" ifadesi yalnızca aynı diskte koşan Linux 6.12.107 diferansiyeline dayanıyor.

## 1. Envanter (ikinci boot, 16 kayıt)

| syscall / errno | Çağıran | Durum | Gerekçe |
|---|---|---|---|
| `rt_sigaction` EINVAL ×32 | init | **Linux ile aynı** | SIGKILL/SIGSTOP için işleyici kurulamaz; BusyBox init tüm sinyalleri dener |
| `prctl(PR_CAPBSET_READ)` EINVAL ×88 | start-stop-daemon | **Linux ile aynı** | CAP_LAST_CAP (40) üstündeki yetenek numarası; program sınırı bu hatayla buluyor |
| `readlinkat` EINVAL ×826 | mountinfo, add-shell | **Linux ile aynı** | sembolik bağ olmayan yol |
| `lseek(fd, -1, SEEK_END)` EINVAL ×1 | ssh | **Linux ile aynı** | boş `known_hosts`: konum negatif olurdu (satır sonu denetimi) |
| `sendfile` EINVAL ×2 | cat | geri çekilme, çıktı aynı | kaynak normal dosya değil (pipe/aygıt); BusyBox `cat` read/write'a dönüyor. Errno'nun Linux'la birebir aynı olduğu ayrıca doğrulanmadı |
| `mount(MS_BIND)` EINVAL ×1, ardından `umount` EINVAL ×1 | OpenRC bootmisc | **desteklenmiyor** | bind mount yok (aşağıda §2). Alpine'ın görünür etkisi: "Could not clean up underlying /run on /" uyarısı (Linux'ta yok); açılış sürüyor |
| `settimeofday` ENOSYS ×1 | hwclock | **desteklenmiyor** | ayarlanabilir CLOCK_REALTIME ve RTC aygıtı yok (§2). Etkisi: OpenRC `hwclock` servisi hata veriyor; saat QEMU'nun verdiği değerde kalıyor |
| `socket(AF_INET6)` EAFNOSUPPORT ×31 | sshd, curl, nginx, python | **desteklenmiyor** | IPv6 yok; programlar IPv4'e dönüyor, çıktılar aynı |
| `io_setup` ENOSYS ×2 | nginx | **desteklenmiyor** | Linux AIO yok; nginx'in `aio` ayarı kapalı, eventfd yoklaması geri çekiliyor |
| `membarrier` ENOSYS ×15 | gcc ile derlenen pthread programı (musl) | **desteklenmiyor** | gerçek `PRIVATE_EXPEDITED`, shim'de çapraz-CPU bariyer IPI'si ister. Sahte başarı dönülmüyor; musl sinyal tabanlı bariyere dönüyor, çıktı aynı |

## 2. Bu fazda kapatılmayan açıklar (proje sahibi kararı bekliyor)

> **M07R güncellemesi (2026-12-23):** Linux AIO dışındaki tüm kalemler M07R'de kapatıldı; ayrıntı ve kanıt [`docs/m07r/REPORT.md`](../m07r/REPORT.md). İnce taneli kilitlerde yalnızca ilk ayrıştırma (anonim sayfa hataları `k.mu` dışında) yapıldı; kalan büyük tutucular orada listeleniyor. Aşağıdaki tablo M07H anındaki durumdur.

| Açık | Neden kapatılmadı | Etki |
|---|---|---|
| Bind mount (`MS_BIND`) | VFS'te bağlama kökü inode'a bağlı (`inode.mntOf`); `..` çözümü inode'un tek bağlamasından geçiyor. Aynı dizinin iki bağlamanın kökü olması (mount, inode) çifti ile yol yürüyüşü ister (Linux vfsmount+dentry). Mimari değişiklik | OpenRC bootmisc uyarısı; chroot/konteyner kurulumları |
| RTC + `settimeofday`/`clock_settime` | QEMU virt PL031 sürücüsü yok; CLOCK_REALTIME ayarı vDSO verisini de değiştirmeyi gerektiriyor | `hwclock` servisi |
| `membarrier` | shim'de bariyer IPI'si + onay | yok (musl geri çekiliyor) |
| IPv6 | ayrı ağ yığını işi | IPv4'e dönüş |
| Linux AIO (`io_setup`…) | kapsam dışı | yok |
| Sayfa önbelleği geri kazanımı (eviction) | M07.5'ten açık; bellek baskısında önbellek boşaltma politikası ayrı iş | uzun süreli yoğun G/Ç'de bellek |
| ASLR | M07.5'ten açık | güvenlik sertleştirmesi |
| ext4, ince taneli kilitler | ROADMAP: release kapsamına proje sahibi karar verecek | — |

## 3. Bu fazda eklenen veya değişen davranışlar

| Alan | Durum | Kanıt |
|---|---|---|
| AF_NETLINK / NETLINK_ROUTE | Link/adres/rota dökümü; IFF_UP; tek IPv4 adres; varsayılan rota; değişiklik EUID 0; multicast bildirimleri. Yeniden adlandırma, MTU ve diğer rotalar EOPNOTSUPP | `TestNetlinkRoute`; BusyBox `ip`, OpenRC networking |
| AF_PACKET | kök; cooked/raw; protokol filtresi; sockaddr_ll | `TestPacketSocket`; udhcpc |
| AF_INET, AF_INET6 SOCK_RAW | gönderme, alma, bind, connect, `IP_HDRINCL`, TTL/TOS, `ICMP_FILTER`, `ICMP6_FILTER`, `IPV6_CHECKSUM`, `IP_RECVTTL`/`IPV6_RECVHOPLIMIT`; `ping` çalışır. Yok: parçalama (EMSGSIZE), hata kuyruğu (`IP_RECVERR`), `IP_PKTINFO`, `SO_TIMESTAMP`. Fark: AF_INET6 soketten `::ffff:a.b.c.d` adresine gönderme EINVAL (Linux paketi IPv6 yoluna verir) | `TestRaw`; `netprobe` Linux 6.12 ile aynı |
| ICMP datagram soketi | EACCES: `ping_group_range` Linux öntanımlısında ("1 0"), dosyası yok | `netprobe` |
| `/sys/class/net` | `lo` ve `eth0`: öznitelikler ve `statistics` (salt okunur; Linux'ta root'un yazabildikleri yazılamaz). Sayılmayan hata sayaçları 0 | `netprobe` |
| Blok aygıtı dosyaları (`/dev/vda`, `/dev/vda1`) | yalnızca okuma: `read`, `pread`, `lseek`, `BLKGETSIZE64`, `BLKGETSIZE`, `BLKSSZGET`, `BLKPBSZGET`, `BLKBSZGET`, `BLKROGET`. Yazmak için açmak `ENXIO`; `mmap` ve aygıttan `sendfile` yok | `TestBlkRange`; `fsdiff` `futex` aşaması |
| Unix98 pty (`/dev/ptmx`, devpts) | TIOCGPTN/TIOCSPTLCK, kapanışta SIGHUP, devpts seçenekleri (gid/mode/ptmxmode); 256 pty. TIOCPKT ve TIOCGPTPEER yok | `TestPtyPair`; `ssh -tt`, tmux |
| SCM_RIGHTS, SO_PEERCRED | ≤253 fd, MSG_CTRUNC, MSG_CMSG_CLOEXEC. SCM_CREDENTIALS ve unix GC yok | `TestUnixRights`; sshd ayrıcalık ayrımı |
| rlimit | NOFILE, FSIZE (SIGXFSZ), NPROC uygulanıyor; CORE/LOCKS/MSGQUEUE/RSS her değeri kabul ediyor; diğerleri yalnızca mevcut değere yeniden ayarlanabiliyor (EINVAL) | sshd sandbox |
| O_ASYNC / F_SETOWN / FIOASYNC | hazırlık artışında SIGIO; F_SETSIG yok | nginx |
| TCP_CORK, FIONREAD (TCP/UDP/unix) | gerçek değerler | nginx |
| PR_SET/GET_DUMPABLE | uygulandı (procfs sahipliği) | sftp |
| Paylaşımlı futex | MAP_SHARED shm/sayfa önbelleğinde nesne+konum anahtarı (süreçler arası) | python `multiprocessing.Pool` |
| futex işlemleri (0.1.3) | WAIT, WAKE, REQUEUE, CMP_REQUEUE, WAKE_OP, WAIT/WAKE_BITSET, CLOCK_REALTIME. PI işlemleri, `futex_waitv` ve robust list yok (ENOSYS) | `tests/m08/futexprobe` = Linux 6.12; `TestFutexQueues` |
| tmpfs seçenekleri (0.1.3) | size, nr_blocks, nr_inodes, mode, uid, gid, inode32/64, remount; bütün örneklerin toplam sınırı 256 MiB; `huge` yalnızca `never` | `tests/m08/futexprobe`; `TestTmpfsAccounting` |
| `/proc/<pid>/task` | yok | — |
| MAP_SHARED anonim ve tmpfs | gerçek paylaşımlı çerçeveler | `TestShmRefs` |
| Eşlenmiş silinmiş dosya | dosya eşlendiği sürece yaşıyor; son eşleme gidince bloklar geri veriliyor | `85-mapdel` |
| epoll kenar tetikleme | yeni kenar = dosyada G/Ç ya da yeni hazırlık biti (ağdan gelen FIN/veri) | `TestEpollEdgeOnRisingBit`; nginx sızıntısı (`95-soak`) |
| `/proc/<pid>/fd` soket adı, `st_ino` | `socket:[N]`; soket ve pipe'a özgü inode numarası | `95-soak` dökümü |
| `/proc/sys/fs/file-nr`, `/proc/sys/kernel/pty/{nr,max}` | gerçek değerler | `95-soak` |
| close_range, syslog(2), PR_CAPBSET_READ | uygulandı | OpenRC, syslogd |
