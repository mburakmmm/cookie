# M07 — Linux ABI durumu (Alpine 3.21 aarch64 temel sistemi)

Bu fazda eklenen veya değişen davranışlar. "Linux ile aynı" sütunu yalnızca gerçekten koşan diferansiyel testlere dayanır (`scripts/test-m07.sh`, Linux 6.12.107 referansı, aynı disk/initramfs/ağ).

| Alan | Durum | Kanıt / not |
|---|---|---|
| `mount(MS_MOVE)` | Uygulandı: bir bağlama noktasını taşır; kendi altına taşımaya ELOOP; kaynak bağlama kökü değilse EINVAL | `switch_root`, `mount -o move /dev` (stage 1) |
| `mount -o remount,ro /` (ext2) | Yazma geri alınır, süperblok `clean` işaretlenir (kök için kapanış) | her boot sonrası `e2fsck -fn` temiz |
| `/proc/mounts` | Sürecin kökünden görünmeyen bağlamalar (switch_root sonrası `rootfs`) listelenmez | 10-alpine, Linux ile aynı |
| `/proc/<pid>/fd/N` | "Magic link": izlenince dosyanın kendisine (silinmiş olsa bile) ya da pipe'ın pipefs inode'una gider; pipefs açılışı FIFO gibi beklemez | bash `<(...)` → `/dev/fd/63` |
| init betiği (`#!`) | `SpawnInit` yorumlayıcıyı çalıştırır (execve ile aynı kural) | stage 1 `/init` |
| `comm` (execve) | execve'ye verilen dosyanın adı (`#!` betiğinde de), argv[0] değil — Linux `bprm->filename` | `/proc/1/comm` = `stage2` |
| `flock(2)` | Paylaşımlı/özel, LOCK_NB, dönüşüm (önce bırakır), açık dosya tanımına ait, son kapanışta düşer, sinyalle EINTR/SA_RESTART | `locktest` (15-locks), Linux ile aynı |
| POSIX kayıt kilitleri `F_GETLK/F_SETLK/F_SETLKW` | Bayt aralıkları, sahip = fd tablosu, bölme/birleştirme, herhangi bir fd kapanınca sahibin kilitleri düşer, okuma/yazma kipine göre EBADF, EDEADLK (bekleme döngüsü) | `locktest`, Linux ile aynı |
| OFD kilitleri `F_OFD_*` | Sahip = açık dosya tanımı, `l_pid≠0` → EINVAL, GETLK `l_pid=-1` | `locktest`, Linux ile aynı |
| Zorunlu kilit (mandatory locking) | Yok (Linux 6.12'de de kaldırıldı); kilitler danışma niteliğinde | — |
| `/proc/locks` | **Yok** | kullanan senaryo bulunmadı |
| `setitimer/getitimer` ITIMER_REAL | Uygulandı: SIGALRM (SI_KERNEL), interval yeniden kurma, execve'de kalır, fork'ta miras yok, çıkışta durur | `alarm()` → kesilen `flock` (EINTR) |
| ITIMER_VIRTUAL / ITIMER_PROF | **Yok: EINVAL** (CPU zamanı örneklemesi yok; sahte başarı yerine hata) | — |
| `setfsuid/setfsgid` + fs kimlikleri | Uygulandı: tüm dosya izin denetimleri ve yeni dosya sahipliği FSUID/FSGID kullanır; effective id değişince fs id onu izler | host testi `TestSetfs`, `/proc/<pid>/status` Uid/Gid 4. alan |
| xattr çağrıları (`*setxattr`, `*getxattr`, `*listxattr`, `*removexattr`) | Hiçbir Cookie dosya sistemi xattr saklamıyor: list → boş liste, get/set/remove → EOPNOTSUPP (xattr işleyicisi olmayan Linux dosya sistemiyle aynı). Yol/fd önce çözülür | Linux referansındaki ext2 xattr destekli: xattr yazan bir program fark görür |
| `membarrier` | **Yok: ENOSYS** (CONFIG_MEMBARRIER=n çekirdekle aynı); çağıran Alpine programları geri çekilme yolunu kullanıyor | log: 1 çağrı |
| AF_NETLINK (rtnetlink) | **Yok**: BusyBox `ip route/addr/link` boş çıkar (ifconfig/route ioctl yolu çalışıyor). OpenRC `networking`/ifupdown netlink ister | M08 öncesi açık iş |
| Varsayılan hostname | `(none)` (Linux UTS_NODENAME) | OpenRC profili |
| pipe inode sahibi | Oluşturanın FSUID/FSGID'i, 0600 | `/dev/fd/N` kök olmayan kullanıcıyla |

## Uygulama senaryoları (L3)

| Senaryo | Cookie | Linux ile aynı |
|---|---|---|
| Alpine minirootfs 3.21.10'dan diskten açılış (initramfs → `switch_root`) | çalışıyor | evet |
| `apk add bash python3 curl openssl openrc` (yerel imzalı depo, imzalar doğrulanır) | çalışıyor | evet |
| `apk info/-W/-L`, `apk audit`, `apk fix` | çalışıyor | evet |
| bash: diziler, `<(...)`, coproc, pipefail, extglob, trap, `[[ =~ ]]` | çalışıyor | evet |
| etkileşimli bash: istem, ^Z, `jobs`, `fg`, geçmiş (`!!:0`), çıkış kodu | çalışıyor | evet |
| python3 3.12: sqlite, thread, subprocess, json, hashlib/zlib, ssl, socketpair, TCP | çalışıyor | evet |
| curl: yerel HTTP (python http.server), 404, TLS 1.3 (openssl s_server, kendinden imzalı sertifika), doğrulama hatası (60), host eşi | çalışıyor | evet |
| Go: stok statik + cgo (musl) | çalışıyor | evet |
| hesaplar: `adduser`, `su`, `/etc/shadow` erişimi reddi, ev dizini | çalışıyor | evet |
| kalıcılık: kurulu paketler ve dosyalar ikinci boot'ta | çalışıyor | evet |
| Alpine'ın kendi açılışı: BusyBox init + `/etc/inittab` + OpenRC sysinit/boot/default, `local` servisi, `poweroff` (::shutdown → `openrc shutdown`) | çalışıyor | evet (banner'daki çekirdek sürümü hariç) |
| OpenRC `dev` sağlayıcısı (mdev/udev), `hwdrivers`, `machine-id` | Kurulmadı (minirootfs'te yok): iki çekirdekte de "needs non existent service 'dev'" | evet |
| VT getty'leri (tty1–6) | Seri konsollu makinede yorum satırı yapıldı (test fikstürü) | — |
