# M08H: Release hardening (0.1.2): mühendislik raporu

```text
Milestone / date: M08H / 2026-12-24 (temel: M08 dilim 3, 0.1.1 = 8fc046e)
Toolchain:        go1.27.5 resmi arşiv, GOROOT byte-identical; runtime fork/patch yok
QEMU / profile:   virt, gic-version=3, -cpu max, TCG -smp 2; UEFI testleri EDK2 ile
Linux reference:  6.12.107, aynı firmware, aynı disk imajları
Karar:            proje sahibi: "M08H'ye başla"; 0.1.1 yayımlanmadı, taslakta
Kaynak:           dış inceleme (statik); her iddia önce testle üretildi
```

## 1. Sonuç

| Çıkış koşulu | Durum | Kanıt |
|---|---|---|
| Bulunan kod hataları kapatıldı | **PASS** | §2, `kernel/linux/harden_test.go` |
| Ortak yazma doğrulaması | **PASS**: write, pwrite, writev, sendfile tek yoldan | `TestWriteLimits`, `linux-ext.txt` |
| Yeni davranışlar = Linux 6.12 | **PASS**: 0 fark | `fsdiff.txt` |
| Disk ve flush hata enjeksiyonu | **PASS**: host'ta her istekte; guest'te QEMU blkdebug ile 4 senaryo | §3, `hosttests.txt`, `fault.txt` |
| Güç kesintisi matrisi (ext4, FAT16, FAT32) | **PASS** | §3, `hosttests.txt` |
| 0.1.1 → 0.1.2 gerçek A/B, geri dönüş, kesinti | **PASS** | §4, `ab-summary.txt` |
| Donan denemeye karşı watchdog | **PASS**: donanım sıfırlar, gerçek 0.1.1 açılır | §5, `watchdog.txt`, `ab-summary.txt` |
| Kapı | **PASS**: `make gate` m00–m08, 0 fail (869 s); m08 27/27 | `gate.txt` |
| CI tam katman | push sonrası koşar | GitHub Actions `m00.yml`, tier=full |

## 2. Kapatılan hatalar

| Hata | Etki | 0.1.0 | 0.1.1 |
|---|---|---|---|
| tmpfs dosyasına 2^63 yakınında offset ile `sendfile` | Go panic: sıradan kullanıcı çekirdeği düşürür | var | var |
| `RENAME_EXCHANGE`: dizin ile üst dizini | ağaçtan kopan döngü, dosyalar kaybolur | var | var |
| ext4 journal commit'i başarısız olunca metadata bellekten siliniyor, birim devam ediyor | sessiz veri kaybı | var | var |
| Durmuş (salt okunura düşmüş) birimde `fsync` 0 dönüyor | uygulama verinin yazıldığını sanır | var | var |
| Tek bir yazılamayan blok bütün birimin sync'ini durduruyor | diğer dosyalar da diske inmez | var | var |
| ext2/3/4: sınır ötesi yazma hata veriyor ama dev boyut bırakıyor | bozuk inode boyutu | var | var |
| `sendfile` `RLIMIT_FSIZE`'ı atlıyor | kota aşımı | var | var |
| Yazmaya açık dosya varken `remount,ro` kabul ediliyor | salt okunur sanılan birime yazma | var | var |
| Dizin taşırken dizinin kendi yazma izni denetlenmiyor | izin aşımı | var | var |
| Salt okunur efivarfs'te `unlink` firmware değişkenini siliyor | boot değişkeni kaybı | yok | var |
| vfat başarısız flush'tan sonra bariyeri unutuyor | çökme sırası garantisi kalkar | yok | var |
| Salt okunur efivarfs'te `FS_IOC_SETFLAGS` | koruma bayrağı değişir | yok | var |
| Tanımlayıcı sınırında (`EMFILE`) `open`: dosya oluşturuluyor, pty ve aygıt açık kalıyor | artık dosya, pty sızıntısı | var | var |
| İmaj derlendiği dizine bağlı (gömülü cgo programının DWARF'ı) | başka dizinde aynı hash çıkmaz | var | var |

İlk iki madde ve efivarfs dış incelemeden geldi; ext4 journal, tek blok, `remount,ro`, dizin izni, `EMFILE` ve derleme bulguları bu çalışmada çıktı.

### Hata sonrası davranış (tasarım)

- Metadata yazması, journal commit'i veya aygıt flush'ı başarısız olursa birim **durur**: salt okunur olur, sonraki her `fsync`/`sync`/`msync` EIO, yazmalar EROFS döner. Journal diskte kalır; sonraki mount onu işler.
- vfat'ta tek bir metadata yazma hatası birimi durdurmaz: `fsync` EIO döner, değişiklik kirli kalır ve bir sonraki sync yeniden yazar.
- Dosya verisi yazılamazsa hata o dosyanın `fsync`'ine döner, sayfa kirli kalır ve yeniden denenir.
- Linux'tan bilinen fark: Linux flush hatasında vfat ve ext2'yi durdurmaz, durmuş ext4'te sonraki `fsync` hatası da EROFS olabilir. Cookie daha katıdır. Hata sonrası davranış Linux ile diferansiyel olarak **karşılaştırılmadı**.

## 3. Hata enjeksiyonu ve güç kesintisi

- **`TestFaultOnce`:** `yaz, fsync, rename, unlink, yaz, sync` işinin her aygıt isteği sırayla bir kez başarısız edilir. Çağıran mutlaka hata alır; dokunulmamış dosyalar sağlamdır; süren birim sonraki sync'te temizdir (fsck), duran birim başarı bildirmez.
- **`TestFaultDead`:** aygıt her noktada ölür. **`TestFaultBadBlock`:** kötü blok yalnızca kendi dosyasını etkiler.
- **`TestCrashMatrix`:** her istekte güç kesilir; son flush'tan beri yazılanların hepsi, yalnızca sonuncusu, biri eksik, ortadan yırtık veya rastgele bir alt kümesi diske inmiş sayılır. ext4 564, FAT16 102, FAT32 121 disk durumu.
- **Mutasyon denetimi:** beş düzeltme tek tek geri alındı, beşi de testleri kırdı.
- **Guest (`scripts/fault-test.sh`):** QEMU blkdebug ile gerçek virtio yolundan flush ve yazma hatası; ext4 ve vfat. Reboot sonrası `fsync`'i başarılı olan her dosya yerinde.
- **Sınır:** 1024 baytlık ext4 superblock'u ortadan yırtılırsa checksum tutmaz ve birim bağlanmaz; Linux da checksum'ı journal'dan önce denetler. Test bu yüzden ext4'te 1 KiB atomik yazma varsayar.

## 4. Gerçek A/B güncellemesi (`scripts/ab-test.sh`)

1. **0.1.1** (imzalı release paketi, sürüm anahtarıyla doğrulanır) çalışırken guest içindeki `cookie-release verify` 0.1.2 paketini doğrular, tek baytı değişmiş paketi reddeder, slotları kurar.
2. Panikleyen ve donan 0.1.2 denemelerinden firmware **gerçek 0.1.1 imajına** döner.
3. Sağlam 0.1.2 denemesi kalıcı yapılır, sonra çalışan 0.1.2 diğer slotu günceller.
4. Slot yazılırken altı güç kesintisi (kopyalama, sync, rename, umount anında QEMU SIGKILL): makine diğer slottan açılır, yazılan slot ya tam eski ya tam yeni, güncelleme yeniden çalıştırılabilir.

- 0.1.2 paketi testte geçici bir anahtarla imzalanır; gerçek sürüm imzası Touch ID ister.
- `dist/`'te imzalı 0.1.1 yoksa (CI) eski imaj aynı commit'ten derlenir; sonuç hangisinin kullanıldığını yazar (`old-release.txt`).
- SIGKILL host önbelleğini kaybettirmez; kaybolan yazmaları §3'teki matris kapsar.

## 5. Donanım watchdog'u (proje sahibi kararı: `i6300esb`)

Panik eden deneme zaten geri dönüyordu; artık **panik vermeden donan deneme de** dönüyor.

- **Kurma:** `cookie.watchdog=N` boot argümanı. Shim, aygıtı Go runtime başlamadan kurar ve çekirdek onu bir daha beslemez: kullanıcı alanı N saniye içinde devralmazsa donanım makineyi sıfırlar. UEFI `BootNext` tek seferlik olduğundan firmware eski sürümü açar.
- **Kullanıcı arayüzü:** `/dev/watchdog` ve `/dev/watchdog0`, Linux watchdog arayüzü (sihirli kapatma `V`, `WDIOC_*`, açılış durumunda `WDIOF_CARDRESET`). `reboot(2)` zamanlayıcıyı durdurur.
- **Aygıt:** PCI ECAM üzerinden yalnızca bus 0, fonksiyon 0. Firmware'in verdiği BAR korunur; `-kernel` ile açılışta BAR'ı shim atar.
- **Donma nasıl üretildi:** çekirdekte test kancası yok. `scripts/freeze.py` QEMU'nun GDB arayüzüyle bütün CPU'ları kesmeler kapalıyken sonsuz döngüye sokar.

| Test | Sonuç |
|---|---|
| A/B: 0.1.2 init'ten önce donar, donanım sıfırlar, firmware **gerçek 0.1.1**'i açar | **PASS** (`ab-summary.txt`, `ab-rollback.txt`) |
| Olumsuz kontrol: aynı donma, watchdog kurulmamış: makine donuk kalır | **PASS** (`watchdog.txt`) |
| Sihirli kapatma, besleme, süre dolması, `V`'siz kapatma, busybox `watchdog`, normal reboot | **PASS** |
| `/dev/watchdog` = Linux 6.12 (`softdog`) | **PASS** (`linux-ext.txt`) |
| Aygıt yok veya değer hatalı: bildirilir, boot sürer | **PASS** |

Sınırlar:
- Referans çekirdekte `i6300esb` sürücüsü derlenmemiş; arayüz bu yüzden aynı watchdog çekirdeğini kullanan `softdog` ile karşılaştırıldı.
- Pretimeout yok (`EOPNOTSUPP`; Debian çekirdeği yazılımla sunuyor) ve `/sys/class/watchdog` yok.
- EFI stub ile shim'in kurması arasındaki kısa aralık kapsanmıyor.
- Watchdog ile açılan sistemin init'i aygıtı devralmak zorunda; almazsa sağlam sistem de N saniyede sıfırlanır. Cookie OS init'i için gereklilik.
- Gerçek donanım kendi watchdog sürücüsünü ister.

## 6. Kalan sınırlar

- Alpine paket indeksi yukarı akışta değişti: `build/alpine` önbelleği olmadan **test** derlemesi durur (release derlemesi durmaz, §10). CI şu an önbellekle çalışıyor; önbellek düşerse paket kilidi yenilenmeli.
- tmpfs seyrek dosya desteklemiyor: sınır ötesi offset EFBIG döner, Linux kabul eder.
- macOS 15'in `newfs_msdos`'u (CI) normal dosyayı biçimlemiyor; `scripts/mkfat.sh` imajı ham disk olarak bağlar, sonuç birebir aynıdır.
- Secure Boot ve fiziksel donanım denenmedi.

## 7. Ek: 0.1.3 (Cookie Base denemesinin bulduğu hatalar)

Kernel, yalnızca kaynaktan derlenen musl 1.2.6, BusyBox 1.38.0 ve copkg'den oluşan bir kökte açıldı. İlk deneme durdu; altından şu hatalar çıktı. **Hepsi 0.1.0, 0.1.1 ve 0.1.2'de de var.**

| Hata | Etki | Düzeltme |
|---|---|---|
| `FUTEX_REQUEUE` ENOSYS dönüyordu, musl sonucu denetlemiyor | birden çok bekleyenli `pthread_cond_broadcast` uyandırma kaybediyor, program sonsuza dek uyuyor | REQUEUE, CMP_REQUEUE, WAKE_OP, BITSET |
| Zaman aşımıyla aynı ana gelen uyandırma | gönderen uyandırdım sanıyor, bekleyen ETIMEDOUT dönüyor | uyandırma kazanır |
| tmpfs'te dosya üstüne `rename` | eski dosyanın yeri geri verilmiyor; toplam 256 MiB sonra ENOSPC | yer, son bağ ve son açık dosyayla geri verilir |
| tmpfs `umount` | yer ve paylaşımlı çerçeveler sızıyor | örnek boşaltılır |
| tmpfs seçenekleri | `mode=` ve `size=` sessizce yok sayılıyordu | Linux davranışı |

- **Kanıt:** `tests/m08/futexprobe`, Cookie ve Linux 6.12'de aynı 150 satırı verir (`scripts/fsdiff.sh`, dördüncü önyükleme). WAKE_OP'un atomikliği sekiz iş parçacığıyla sınanır.
- **Sınırlar:** PI futex, `futex_waitv`, robust list ve `/proc/<pid>/task` yok. Varsayılan tmpfs boyutu Linux'taki gibi RAM'in yarısı değil, toplam 256 MiB.

## 8. Ek: Cookie Base'in bulduğu üç sorun (0.1.4)

| Sorun | Çözüm | Kanıt |
|---|---|---|
| Release çekirdeği 60, 180, 420 ve 900. saniyelerde konsola bütün goroutine'leri döküyordu | Döküm test imajlarında kaldı; release'te yalnız `cookie.hangdump=1` ile | 60 saniyeyi geçen iki açılış: argümansız 0, argümanla 1 döküm |
| Raw soketler veri taşımıyordu, `ping` çalışmıyordu | `kernel/net/raw.go`, `kernel/linux/rawsock.go` (IPv4, IPv6) | `TestRaw`; `netprobe` ve BusyBox `ping`: Linux 6.12 ile 354 satır aynı (`scripts/fsdiff.sh`, `net` aşaması) |
| `/sys/class/net` yoktu | `kernel/linux/sysnet.go`; arayüz sayaçları da artık gerçek | aynı karşılaştırma, arayüzler kapalı ve açıkken |

Karşılaştırmanın kapsamı: loopback ve QEMU'nun sanal ağ geçidi. Gerçek bir ağda ve başka bir `ping` uygulamasıyla denenmedi. Kısıtlar [ABI_STATUS](../m07h/ABI_STATUS.md) tablosunda.

## 9. Ek: tam CI katmanının kırmızı kalmasının nedenleri (run 51841230312, 77ae5ec)

| Bulgu | Neden | Çözüm | Kanıt |
|---|---|---|---|
| M06 `tcg-single-smp4` 3300 s'de bitmedi | QEMU bütün vCPU'ları tek thread'de sırayla çalıştırırken `WFE`, kilit bekleyen vCPU'nun sırasını (100 ms) bitirmiyor; kilidi tutan ilerleyemiyor | `SpinLock`: `WFE` ardından `YIELD` | yerelde QEMU 11.2.0, aynı açılış: `WFE` ile 60 s'de 0 test, `YIELD` ile 17 s'de tamamı. M03: CI'da 1277 s, yerelde 4,6 s |
| M07 ve M08 hiç koşmadı, özet yoktu | `set -e`: zaman aşımı test betiğini, `TOTAL` satırı olmayan test de `tier.sh`'ı sonlandırıyordu | sonuç kodu yakalanıyor; `tier.sh` çöken testin son satırlarını yazıyor | zorlanan zaman aşımı `FAIL` ve `TOTAL` üretti; `tier.sh` yapay testlerle |
| M01 `el2-entry` | `smp-parallel` tek ölçümde 1,15 örtüşme gördü (eşik 1,2): yüklü makinede vCPU'lar aynı anda host CPU'su bulamadı | eşik aynı, en çok beş ölçüm; `tries=` log'da | yerelde ilk ölçümde 1,94 |

Kilitlenme değil yavaşlama: gerçek donanımda ve çok thread'li QEMU'da `WFE` doğru çalışır. Düzeltmeden sonra M00–M08 yerelde geçti (2 ve 4 vCPU, seri profil dahil, birer koşu; HVF atlandı). CI'ın tam katmanı bu düzeltmeyle henüz koşmadı.

## 10. Ek: 0.1.4 sonrası dış inceleme ve tam CI (run 51923553258 ve 51923799745)

| İddia / bulgu | Sonuç | Kanıt |
|---|---|---|
| `BLKGETSIZE` 32 bit yazıyor | **Doğru değil.** Kod ilk commit'inden (4b4d5cf) beri 8 bayt yazıyor | `futexprobe blk`: `0xff` dolu tampon ve 3 TiB disk, Linux 6.12 ile aynı |
| (bu test sırasında bulundu) salt okunur disk `BLKROGET`'te 0 veriyor, yazılabilir bağlanıyordu | düzeltildi: 1 ve EACCES | aynı karşılaştırma |
| Release derlemesi Alpine'e bağlı | derleme sırası öyleydi, içerik değil. `make kernel` ayrıldı | temiz klon, ağ kapalı: imzalı 0.1.4 imajıyla bayt bayt aynı |
| ESP tekrarlanan kesintilerde dolar | yeniden üretilemedi. Yazma sırasına yayılan 30 kesintide kayıp küme yok; boş alan denetimi, çalışan yuvayı koruma ve yarım dosyayı silme zaten vardı | cookie-os `tests/kernel/upgrade.sh`, `again` |
| CI: M02 `tcg-single-smp4` 600 s'de bitmedi (iki koşuda da) | §9'daki düzeltmenin yan etkisi: `YIELD` boş kilitte de çalışıyordu | yerelde (QEMU 11.2.0) 14 s -> 5 s. CI'ın sürümü 11.1.4; orada **henüz doğrulanmadı** |
| CI: M07 `smp1` 900 s'de bitmedi (iki koşuda da) | **çekirdek hatası, bulundu (§12).** `recv`'de bekleyen program çekirdeği boşa döndürüyordu | tek CPU'lu açılış yerelde 153 -> 52 s; CI'da **henüz doğrulanmadı** |

FAT'te günlük yok: kötü bir anda kesilen yazma yine en çok bir imajlık (5,6 MB) sahipsiz küme bırakabilir; ESP'de yaklaşık 146 MiB boş. Onarım aracı yok.

## 11. Ek: geliştirme takımı ve gerçek işlemcide bulunan UEFI hatası

`make dev`, `make quick`'in takımlarını QEMU'nun öykünmesi yerine Mac'in işlemcisinde (HVF) koşar: **70 s** (quick: 193 s). M07'nin ilk açılışı 42 s -> 7,7 s. Referans ve kanıt öykünmedir (TCG); `dev` yalnızca hızlı geri bildirimdir.

| Bulgu | Neden | Çözüm | Kanıt |
|---|---|---|---|
| İlk UEFI değişken erişimi çekirdeği durduruyor (`ESR=0x96000046`, düzey 2 çeviri hatası, EFI yığınına ilk yazma) | EFI kökü ile çalışma kökü aynı ASID'i (0) kullanıyor. Açılış eşlemesi kaldırılırken boş ara tablolar kalıyor; işlemci bunları walk cache'te tutup yeni kökte de izliyor. TCG'de bu önbellek yok | `EFICall` kök değişiminden sonra da ASID 0'ı temizliyor (dönüşte zaten temizliyordu) | HVF'de efivarfs Linux 6.12 ile aynı (476 satır); A/B güncelleme takımı HVF'de geçti. Düzeltme geri alınınca `make dev` 53 s'de kırmızı |
| `fsdiff.sh` bazen 4,5 dakika sürüyor | macOS `cp`, seyrek 256 MB imajda işlemciyi tüketiyor | APFS klonu (`clone`, `scripts/common.sh`) | 288 s -> A/B dahil bütün M08 64 s |

- **Etkilenen sürümler:** `EFICall`'ı içeren 0.1.1-0.1.4, HVF'de. 0.1.3 ile görüldü; diğerleri koddan çıkarım. Fiziksel makinede denenmedi.
- **`dev`'in farkı:** A/B testinin eski sürümü aynı kaynağın 0.0.1 olarak derlenmişidir. Gerçek 0.1.3'ten güncelleme `quick` ve `full`'da, öykünmede sınanır (0.1.3 HVF'de bu hatayla durur).
- **Saniyeyle zamanlanan güç kesintileri** HVF'de yazma bittikten sonraya düşebilir; onların kanıtı TCG koşusudur.

## 12. Ek: M07 `smp1` zaman aşımının nedeni (run 51942222618)

- **Belirti:** `50-curl-tls` tek CPU'da 109 s, iki CPU'da 7 s sürüyordu. Bir TLS el sıkışması 15-19 s'ydi (iki CPU'da 0,2 s).
- **Neden:** `TCPConn.Read` veri bulamayınca da "hazır olma durumu değişti" bildirimi gönderiyordu. Bildirim aynı `Read`'i uyandırıyor, o da yenisini gönderiyordu. Dolu arabelleğe yazan `Write` da aynıydı. İki goroutine birbirini durmadan uyandırdığından, tek P'de sistem çağrılarını dağıtan goroutine'e sıra gelmiyordu. Çok CPU'da bedeli, bekleme boyunca boşa giden bir CPU'ydu.
- **Nasıl bulundu:** QEMU'dan 1800 PC ve yığın örneği; %74'ü Go'nun `findRunnable`'ında.
- **Çözüm:** yapacak iş bulamayan çağrı bildirim göndermez (`Stack.quiet`, `kernel/net/stack.go`).
- **Kanıt:** `TestWouldBlockIsQuiet` (düzeltme olmadan 1000 boş okumanın 1000'i bildirim gönderiyor). El sıkışması 16,9 -> 0,2 s. M07 tek CPU: 153 -> 52 s ve 135 -> 38 s, Linux ile 327 satırda 0 fark.
- **Aynı sınıf:** TCP, UDP, raw, packet, Unix soketi, pipe, `poll`, `select` ve `epoll` ile bekleyen bir program, tek CPU'da başka bir programı ölçülebilir biçimde yavaşlatmıyor (%97-103). pty bu ölçümde açılamadı, denenmedi.
- **Neden geç görüldü:** `dev` ve `quick` 2 CPU ile koşar; tek CPU yalnızca `gate` ve `full`'da var ve yerelde süre sınırına takılmıyordu.
- **Etkilenen sürümler:** 0.1.5 dahil hepsi.

## 13. Ek: yavaş yanıt veren virtio-rng çekirdeği durduruyordu

- **Belirti:** §12'nin `make dev` koşusunda M09, HVF'de `crypto/rand: failed to read random data` ile durdu. Ağ düzeltmesiyle ilgisi yok.
- **Neden:** `FEAT_RNG` olmayan işlemcide entropi virtio-rng'den gelir. Aygıt sınırlı yoklama süresinde yanıt vermezse `getrandom` `EAGAIN` dönüyordu; Go bunu ölümcül sayar.
- **İkinci hata (koddan görüldü, sahada görülmedi):** gecikmeden sonra ikinci bir istek gönderiliyordu. Geç gelen yanıt yeni sanılabilir, kullanılıp sıfırlanmış tampon rastgele diye verilebilirdi.
- **Çözüm:** aynı anda tek istek; `getrandom` (`GRND_NONBLOCK` yoksa) sırayı bırakıp bekler; aygıt 30 s susarsa açık bir mesajla durur. Sahte veri veya yedek kaynak yok.
- **Kanıt:** `TestFillLateAnswer` (eski kodla kırmızı). Her 4 KiB'ta 0,8 s geciken aygıtla: 0.1.5 açılışta duruyor, düzeltilmiş çekirdek TLS senaryosunu bitiriyor. 30 s sınırının kendisi denenmedi.
- **Etkilenen sürümler:** 0.1.5 dahil hepsi, yalnızca `FEAT_RNG` olmayan işlemcide.
- **İlk düzeltme eksikti:** beklemeden sonra kısa sonuç dönüyordu; M01'in `getrandom` testi yakaladı. Şimdiki kod istenen baytların hepsini verir.

## 14. Ek: test makinesinin kendi kilitlenmesi

`make dev` bir kez 16 dakika takıldı. Çekirdek değil, QEMU kilitlenmişti: HVF'de hata ayıklayıcı bağlanırken ana iş parçacığı, hipervizörde uyuyan CPU'yu bekliyordu ve `SIGTERM`'e de yanıt vermiyordu. `run.sh` artık süre dolunca 10 s sonra `SIGKILL` gönderir. `freeze.py` yanıt alamazsa QEMU'yu kapatır; bekçi testi o açılışı bir kez yineler ve bunu `NOTE` satırıyla yazar. A/B testinde yineleme yoktur, orada kırmızı olur.
