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
| Kilitlenmeye karşı watchdog | **YAPILMADI**: tasarım kararı bekliyor | §5 |
| Kapı | **PASS**: `make gate` m00–m08, 0 fail (915 s); m08 son haliyle 21/21 | `gate.txt` |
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
| İmaj derlendiği dizine bağlı (gömülü cgo programının DWARF'ı) | başka dizinde aynı hash çıkmaz | var | var |

İlk iki madde ve efivarfs dış incelemeden geldi; ext4 journal, tek blok, `remount,ro`, dizin izni ve derleme bulguları bu çalışmada çıktı.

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
2. Panikleyen 0.1.2 denemesinden firmware **gerçek 0.1.1 imajına** döner.
3. Sağlam 0.1.2 denemesi kalıcı yapılır, sonra çalışan 0.1.2 diğer slotu günceller.
4. Slot yazılırken altı güç kesintisi (kopyalama, sync, rename, umount anında QEMU SIGKILL): makine diğer slottan açılır, yazılan slot ya tam eski ya tam yeni, güncelleme yeniden çalıştırılabilir.

- 0.1.2 paketi testte geçici bir anahtarla imzalanır; gerçek sürüm imzası Touch ID ister.
- `dist/`'te imzalı 0.1.1 yoksa (CI) eski imaj aynı commit'ten derlenir; sonuç hangisinin kullanıldığını yazar (`old-release.txt`).
- SIGKILL host önbelleğini kaybettirmez; kaybolan yazmaları §3'teki matris kapsar.

## 5. Watchdog: açık karar

Panik eden deneme geri dönüyor; **panik vermeden donan deneme dönmüyor**. Seçenekler:

| Seçenek | Yakaladığı | Maliyet |
|---|---|---|
| Yazılımsal (kernel zamanlayıcısı) | kullanıcı alanı donması; kernel kesme alabildiği sürece | küçük; kesmeler kapalı donmayı ve boot'un ilk adımlarını yakalamaz |
| QEMU `i6300esb` (PCI) + standart `/dev/watchdog` | çekirdeğin tamamen donması dahil, kurulduğu andan sonra her şey | küçük bir PCI ECAM katmanı ve sürücü; gerçek donanımda başka sürücü gerekir |

QEMU `virt` kendiliğinden watchdog sunmuyor; `sbsa-gwdt` sistem veri yolu aygıtı ve `virt`'te kullanılabildiği doğrulanmadı.

## 6. Kalan sınırlar

- Alpine paket indeksi yukarı akışta değişti: `build/alpine` önbelleği olmadan derleme durur. CI şu an önbellekle çalışıyor; önbellek düşerse paket kilidi yenilenmeli.
- tmpfs seyrek dosya desteklemiyor: sınır ötesi offset EFBIG döner, Linux kabul eder.
- Secure Boot ve fiziksel donanım denenmedi.
