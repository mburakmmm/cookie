# M07: Alpine ARM64 temel kullanıcı alanı: mühendislik raporu

```text
Milestone / date: M07 / 2026-12-22 (temel: M06, 93189d6)
Toolchain:        go1.27.5 resmi arşiv, GOROOT byte-identical; runtime fork/patch yok
Userland:         Alpine 3.21.10 aarch64 minirootfs (sha256 fc957a82…) + Alpine 3.21 main
                  deposundan 32 paket ve imzalı APKINDEX; hepsi tests/m07/packages.lock'ta sha256 ile kilitli
                  (scripts/alpine.py); libc fork'u yok, ikililer değiştirilmeden
Host tools:       Homebrew e2fsprogs 1.47.4 (mke2fs -d, debugfs, e2fsck: imaj üretimi ve doğrulama)
QEMU / profiles:  11.1.4; virt, gic-version=3, -cpu max, TCG -smp 1/2/4; virtio-blk (256 MiB ext2),
                  virtio-net (user, restrict=on, guestfwd ile host HTTP eşi); HVF ikincil
Linux reference:  6.12.107, aynı disk imajı, aynı stage-1 initramfs, aynı ağ
Exit condition:   PASS (scripts/test-m07.sh gate katmanında 8/8; M00–M06 gate yeşil; HVF ikincil PASS)
                  — milestone tag'i CI tam katmanı yeşil dönünce; M07.5 proje sahibi onayıyla
```

## 1. Yaklaşım (ADR-0008)

- **Disk:** pinlenmiş minirootfs, yerel imzalı depo kopyası (`/cookie/repo/main/aarch64`: resmi APKINDEX ve paketler) ve test dosyaları tek bir tar'da birleştiriliyor. Bu tar `mke2fs -d` ile ext2'ye yazılıyor; sahip, izin ve zamanlar `debugfs` ile tar'dakine eşitleniyor (Homebrew `mke2fs` tar okuyamıyor, host'taki açma işlemi ayrıcalıksız). Her boot'tan sonra `e2fsck -fn`.
- **Açılış (iki çekirdekte aynı):** initramfs'teki stage-1 `/init` (BusyBox), Linux'ta virtio modüllerini yüklüyor. Ardından `/dev/vda`'yı `/newroot`'a bağlıyor, `/dev`'i Alpine initramfs'i gibi `mount -o move` ile yeni köke taşıyor ve `switch_root` yapıyor. Hedef iki seçenekten biri:
  - test koşucusu `/cookie/stage2` (varsayılan);
  - diskte `/cookie/use-openrc` varsa Alpine'ın kendi `/sbin/init`'i: BusyBox init + `/etc/inittab` + OpenRC.
- **Paketler:** ilk boot'ta `apk add bash python3 curl openssl openrc` çalışıyor. apk bağımlılıkları kendisi çözüyor; imzalı index'i ve her paketi `/etc/apk/keys` ile doğruluyor (`--allow-untrusted` yok). İkinci boot aynı diskte kurulumun kalıcı olduğunu denetliyor.

## 2. Bu fazda çekirdeğe eklenenler

Ayrıntılar `docs/m07/ABI_STATUS.md`'de. Hepsi Alpine'ın gerçekten çağırdığı ve log'da ENOSYS/EINVAL ile görünen eksiklerden çıktı:

- `mount(MS_MOVE)`; `remount,ro` kökün temiz kapanışı (ext2 süperbloğu `clean`).
- `/proc/mounts` yalnızca sürecin kökünden görünen bağlamaları gösteriyor (switch_root sonrası `rootfs` yok).
- `/proc/<pid>/fd/N` artık bir "magic link": dosyanın kendisine ya da pipe'ın pipefs inode'una çıkıyor (bash `<(...)`). pipefs açılışı FIFO gibi beklemiyor.
- Init bir `#!` betiği olabiliyor. `comm` artık execve'ye verilen dosya adından alınıyor (Linux `bprm->filename`).
- **Dosya kilitleri:**
  - `flock`;
  - POSIX kayıt kilitleri (bölme ve birleştirme, kapanışta düşme, EDEADLK);
  - OFD kilitleri.

  apk veritabanı ve `adduser` bunları kullanıyor.
- **Zamanlayıcı ve kimlik çağrıları:**
  - `setitimer/getitimer` ITIMER_REAL (musl `alarm()`). VIRTUAL/PROF sahte başarı yerine EINVAL dönüyor.
  - `setfsuid/setfsgid` ve FSUID/FSGID: tüm dosya izin denetimleri artık bu kimliklerle yapılıyor.
- **xattr:** xattr işleyicisi olmayan bir Linux dosya sistemi gibi davranıyor (listeleme boş, okuma/yazma EOPNOTSUPP).
- **Küçük düzeltmeler:**
  - Varsayılan hostname `(none)`.
  - Raw kipten canonical kipe geçerken okunmamış tty girdisi hemen okunabiliyor (n_tty).

## 3. Test sonuçları

| Kontrol | Sonuç |
|---|---|
| `scripts/test-m07.sh` gate katmanı: 1/2/4 CPU × 2 dizi, her dizi 2 boot (kurulum + kalıcılık), her boot sonrası `e2fsck` | **6/6 dizi PASS** (12 boot) |
| Linux 6.12 diferansiyeli (2 boot, 10 senaryo) | **PASS**: 327 satır, 0 fark; Linux tarafında `e2fsck` temiz |
| OpenRC profili (Alpine `/sbin/init`, Linux ile satır satır) | **PASS**: 28 satır aynı, iki diskte `e2fsck` temiz |
| HVF ikincil (2 CPU, 2 boot, ayrı profil) | PASS: 10/10 senaryo, `e2fsck` temiz, Linux ile 0 fark; boot 11 s / 9 s |
| Yük altında 4 × 4 CPU paralel (8 boot) | 4/4 dizi PASS; diferansiyel 327 satır, 0 fark; OpenRC 28 satır aynı |
| Host testleri (`-race`): kilit aralıkları, setfsuid, tty kip geçişleri | PASS |
| Regresyon: M00–M06 gate katmanı | PASS (toplam gate 1334 s) |

### 3a. Gate koşusu

Ham kanıt yerelde `artifacts/logs/m07-20261221T215228Z/`, seçili log'lar `docs/m07/evidence/`. Gate'te boot'lar 4'er paralel koştuğu için yavaş: 1 CPU'da 5–7 dakika, 2 ve 4 CPU'da 1,7–2,5 dakika (`timing.txt`). Tek başına 2 CPU boot'u ~56 s. Milestone'un tam koşusu CI'da (`workflow_dispatch tier=full`), `m07-pass` tag'i ona bağlı.

### 3b. Zamanlama (bilgi amaçlı; M07.5'in girdisi)

Aynı QEMU/TCG profili ve aynı imaj, tek boot (paralel yük yok):

| Boot | Cookie (2 CPU) | Linux 6.12 (2 CPU) |
|---|---|---|
| Kurulum boot'u (apk add + 10 senaryo) | 55–58 s | 13–14 s (QEMU'nun tamamı) |
| İkinci boot (kalıcılık + 10 senaryo) | 39–40 s | 11–12 s |
| OpenRC boot'u | 12 s | — |

Cookie aynı işi yaklaşık 3–4 kat yavaş yapıyor. Shim sayaçlarına göre olası nedenler:
- her EL0 olayı Go'ya bir upcall (bir boot'ta yaklaşık 167 bin);
- tek blokluk disk istekleri (yaklaşık 90 bin);
- fault-around olmaması;
- büyük shim kilidinde bekleme (bir OpenRC boot'unda 2 s `lock_wait_us`).

Bu M07.5'in konusu (ROADMAP).

## 4. Bulunan ve düzeltilen hatalar

- **Çekirdek (Linux farkı olarak bulunanlar):**
  - `/dev/fd/63` yoktu (magic link);
  - pipefs açılışı yazar bekliyordu (bash `<(...)` takılıyordu);
  - `comm` argv[0]'dan alınıyordu;
  - `rootfs` `/proc/mounts`'ta görünüyordu;
  - hostname `cookie` idi;
  - raw kipten canonical kipe geçişte girdi askıda kalabiliyordu.
- **Test altyapısı:**
  - disk yapımında paralel koşuların ortak geçici dizini ezmesi;
  - `guestfwd` eşinin isteği okumadan kapanması (Linux'ta arada bir `curl=56`);
  - TLS adımındaki uyku tabanlı bekleme ve çıplak `wait` (yük altında takılma);
  - durdurulmuş bir işin öldürülmesinde bash bildirimlerinin zamanlamaya bağlı olması (testi `fg` ile deterministik yaptım);
  - 60 saniyelik watchdog dökümünün çıktıya karışması (artık `[watchdog]` işaretleri arasında ve karşılaştırmada çıkarılıyor; döküm 60/180/420/900 s'de tekrarlanıyor ve tty ile süreç tablosunu içeriyor).

## 5. Kısıtlar ve açık riskler

- **Bir kez görülen takılma:** 4 CPU'lu bir dizinin ikinci boot'unda etkileşimli bash'e gönderilen ilk satır yankılanmadı ve boot zaman aşımına düştü. Bu, o gate koşusundaki 12 boot'tan biriydi; elimdeki döküm takılmadan önce alınmıştı.
  - Yeniden üretme denemesi: 8 boot, tekrar etmedi.
  - Aday neden olarak raw→canonical tty düzeltmesi yapıldı, ama ilişkisi kanıtlanmadı.
  - Watchdog artık takılma anının durumunu kaydediyor; tekrar ederse kanıt olacak. Açık risk olarak işaretli.
- **Eksik özellikler:**
  - AF_NETLINK yok: BusyBox `ip` boş çıkıyor, OpenRC `networking` kullanılamıyor.
  - `membarrier` ENOSYS.
  - ITIMER_VIRTUAL/PROF yok.
  - xattr saklanmıyor.
  - `/proc/locks` yok.
  - OpenRC'nin `dev` sağlayıcısı (mdev/udev) kurulmadı: iki çekirdekte de aynı uyarı.
- **Paket kaynağı:** Alpine CDN 3.21 dalında eski paket sürümlerini ve APKINDEX'i değiştiriyor. Kilit dosyası tam baytları sabitliyor; upstream değişirse indirme açık bir hatayla durur ve `alpine.py lock` yeniden koşulup senaryolar yeniden doğrulanmalı. CI bunun için `build/alpine`'ı kilit dosyasının hash'iyle önbelleğe alıyor. Kalıcı bir ayna kurmak (GPL kaynak yükümlülükleriyle) M08 release altyapısının konusu.
- **Performans:** bkz. §3b ve M07.5.

## 6. Sonraki adım

M07.5 (performans), proje sahibi onayıyla.
