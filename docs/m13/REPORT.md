# M13 — Performans (sürüyor)

Durum: Debian senaryolarında hedefler iki mimaride tuttu (bölüm 6). Açılış, disk ve ağ ölçüldü (bölüm 8). Masaüstü gecikmesi ölçülmedi. Bu belgede yalnızca koşmuş ölçümler var.

## 1. Başlangıç ölçümü (düzeltmeden önce, çekirdek 0.1.7)

ARM64, HVF, 4 CPU, 2 GiB; aynı Debian 13 diski, önce Linux 6.12, sonra Cookie, ardışık, birer koşu. Saniye, konuğun `/proc/uptime` değerinden.

| Senaryo | Linux | Cookie | Oran |
|---|---|---|---|
| 10-debian | 0,28 | 0,72 | 2,6× |
| 15-dpkg | 0,19 | 0,98 | 5,2× |
| 20-bash | 0,57 | 0,74 | 1,3× |
| 25-tools | 1,79 | 4,16 | 2,3× |
| 30-python | 0,62 | 1,14 | 1,8× |
| 40-git | 0,34 | 4,02 | 11,8× |
| 50-curl | 1,28 | 2,37 | 1,9× |
| 60-sqlite | 0,19 | 1,89 | 9,9× |
| 70-gcc | 2,79 | 11,01 | 3,9× |
| 80-go | 3,80 | 26,94 | 7,1× |
| Toplam | 11,85 | 53,97 | 4,6× |

x86-64 ölçümü ilk tur düzeltmelerden sonra yapıldı (bölüm 6).

## 2. Hedefler

Aynı ölçümde toplam en fazla 2,5×, hiçbir senaryo 4×'ten fazla değil. İlk turdan sonra proje sahibi toplam hedefini iki mimaride **2×** yaptı (2026-12-27).

## 3. 80-go profili (düzeltmeden önce)

28 s; CPU zamanı: %61 boşta, %5 kullanıcı kodu, %34 çekirdek (yarısından çoğu `runtime.futex`). 719 bin sistem çağrısı, 1,41 milyon sayfa hatası (1,28 milyonu anonim bellek), 2,5 milyon goroutine el değiştirmesi, 1,13 milyon sayfa fault-around ile. Shim içindeki süre profilde görünmez (kesmeler kapalı).

## 4. İlk tur düzeltmeler (ARM64, HVF, 4 CPU)

| Senaryo | Linux | Önce | Sonra | Oran |
|---|---|---|---|---|
| 10-debian | 0,28 | 0,72 | 0,52 | 2,6× → 1,9× |
| 15-dpkg | 0,19 | 0,98 | 0,62 | 5,2× → 3,3× |
| 20-bash | 0,57 | 0,74 | 0,66 | 1,3× → 1,2× |
| 25-tools | 1,79 | 4,16 | 3,37 | 2,3× → 1,9× |
| 30-python | 0,62 | 1,14 | 0,79 | 1,8× → 1,3× |
| 40-git | 0,34 | 4,02 | 1,89 | 11,8× → 5,6× |
| 50-curl | 1,28 | 2,37 | 1,94 | 1,9× → 1,5× |
| 60-sqlite | 0,19 | 1,89 | 0,95 | 9,9× → 5,0× |
| 70-gcc | 2,79 | 11,01 | 4,35 | 3,9× → 1,6× |
| 80-go | 3,80 | 26,94 | 11,09 | 7,1× → 2,9× |
| Toplam | 11,85 | 53,97 | 26,18 | 4,6× → 2,2× |

Birer koşu; bütün koşularda program çıktıları Linux ile aynı (437 satır, 0 fark).

| # | Değişiklik | Gerekçe (ölçüm) | Toplam |
|---|---|---|---|
| 1 | Anonim bellek hatası 64 KiB'lık pencereyi birden eşler; sayfalar bayt bayt değil sayfa olarak kopyalanır | 1,28 milyon anonim hata; kilit altında 1,1 milyon sayfa bayt bayt | 54,0 → 36,0 s |
| 2 | Shim'de iş parçacığı durumu başına bit kümesi | her trap'te beş tablo taraması | 36,0 → 35,6 s |
| 3 | Boş CPU uyumadan önce en fazla 200 µs iş bekler (uyarlanır pencere) | 3,2 milyon kesme ve 3,4 milyon uyku | 35,6 → 28,3 s; kesme 3,2 milyon → 140 bin |
| 4 | Dağıtıcı kısa çağrıları ve anonim hataları kendisi bitirir | goroutine el değiştirmesi | 28,3 → 26,9 s |
| 5 | virtio isteği uyumadan önce halkayı 50 µs izler; used index'ten sonra bariyer | istek başına bekleme | 26,9 → 26,7 s |
| 6 | ext4 commit yalnızca değişen inode'lara bakar | `fdatasync`'in 740 µs'sinin 477'si 2.115 inode'un taranması | SQLite 1,38 → 0,95 s |

Tek işlem süreleri (µs; 1-3 sonrası → 6 sonrası, Linux): `getppid` 12,2 → 6,6 (0,10); `fdatasync` 802 → 352 (50); `fork` 686 → 680 (98); program başlatma 981 → 859 (91); boru gidiş-dönüş 34,9 → 37,7 (13,9).

Denendi, geri alındı: dağıtıcının uyumadan önce 5 µs beklemesi (`getppid` 6,8 → 7,0 µs).

## 5. İkinci tur düzeltmeler

| # | Değişiklik | Gerekçe (ölçüm) | ARM64 toplam | x86-64 toplam |
|---|---|---|---|---|
| | Başlangıç (ilk turdan sonra) | | 26,2 s | 107,9 s |
| 7 | Zamanlayıcı ve uyandırma kesmesi kilit bırakıldıktan sonra, yalnızca gerekiyorsa kurulur/gönderilir | x86-64'te kilit beklemesi 106 s | 24,9 s | 88,6 s |
| 8 | Copy-on-write `fork`; özel dosya eşlemeleri sayfa önbelleğinin çerçevesini paylaşır; yazma hatası trap içinde çözülür | `fork` bütün sayfaları kopyalıyordu | 23,5 s | 83,5 s |
| 9 | Uyandırılan ama henüz işi almamış CPU sayılır | aynı iş için birden çok CPU uyandırılıyordu; x86-64'te `getppid` başına bir kesme ve bir uyku | 22,1 s | 72,1 s |
| 10 | Konsol portu yalnızca kesmesi geldiyse okunur; zamanlayıcı ve uyandırma kesmeleri kilitten önce onaylanır | konsolda okuyan varken her boşa çıkışta port kilit altında iki kez okunuyordu: kilit ortalama 10 µs tutuluyordu | **17,6 s** | **30,0 s** |

x86-64'te (KVM, WSL2 içinde iç içe sanallaştırma) sanal makineden çıkan her işlem ölçüldü: zamanlayıcı kurma, kesme onayı ve `CPUID` 3,7-3,9 µs; `CR3` yazma, `INVLPG`, `PAUSE` 0,07-0,1 µs.

Tek işlem süreleri, ARM64 (µs, ilk turdan sonra → şimdi, Linux): `getppid` 6,6 → 1,9 (0,10); 64 KiB sayfa hatası 11,2 → 4,7 (0,54); boru 37,7 → 11,2 (13,9); `fork` 680 → 117 (98); program başlatma 859 → 316 (91); `fdatasync` 352 → 312 (50).

`65-cow` senaryosu eklendi: fork sonrası yalıtım, çekirdeğin paylaşılan sayfaya yazması, `mprotect`, özel dosya eşlemesi, `mremap`, yazan iş parçacıkları altında 150 `fork`; çıktısı Linux ile karşılaştırılır. Bu senaryo M13'ten önce de var olan bir hatayı buldu ve düzeltildi: kullanılmış bir sayfaya `mprotect(PROT_NONE)` okumayı engellemiyordu.

## 6. Sonuç

Gerçek işlemci, 4 CPU, saniye, birer koşu; program çıktıları Linux ile aynı (437 satır, 0 fark).

| Senaryo | ARM64 Linux | ARM64 Cookie | Oran | x86-64 Linux | x86-64 Cookie | Oran |
|---|---|---|---|---|---|---|
| 10-debian | 0,28 | 0,41 | 1,5× | 0,49 | 0,73 | 1,5× |
| 15-dpkg | 0,19 | 0,33 | 1,7× | 0,51 | 0,87 | 1,7× |
| 20-bash | 0,57 | 0,58 | 1,0× | 0,54 | 0,58 | 1,1× |
| 25-tools | 1,79 | 3,00 | 1,7× | 2,74 | 4,40 | 1,6× |
| 30-python | 0,62 | 0,67 | 1,1× | 0,66 | 0,82 | 1,2× |
| 40-git | 0,34 | 0,84 | 2,5× | 0,69 | 1,61 | 2,3× |
| 50-curl | 1,28 | 1,68 | 1,3× | 1,41 | 1,93 | 1,4× |
| 60-sqlite | 0,19 | 0,52 | 2,7× | 1,06 | 2,09 | 2,0× |
| 70-gcc | 2,79 | 2,74 | 1,0× | 3,08 | 3,56 | 1,2× |
| 80-go | 3,80 | 6,84 | 1,8× | 7,38 | 13,40 | 1,8× |
| Toplam | 11,85 | 17,61 | **1,5×** | 18,56 | 29,99 | **1,6×** |

- Toplam ≤ 2×: iki mimaride tuttu. Her senaryo ≤ 4×: tuttu (en kötüsü SQLite, ARM64, 2,7×).
- Başlangıçla karşılaştırma: ARM64 4,6× → 1,5×. x86-64'ün 0.1.7 çekirdeğiyle tam ölçümü yok.
- Kalan maliyetler: her sistem çağrısı bir iş parçacığı değişimi (1,9 µs), program başlatma, journal commit.
- Bilinen fark: dosya kısaltıldığında özel eşlemedeki sayfalar kalır; Linux bunları geri alır (SIGBUS).

## 7. Doğruluk testleri

`quick` katmanı, TCG, iki mimaride. x86-64: 11/11 PASS. ARM64: ilk koşuda 10/11; M10'un iki işi başarısız sayıldı, çünkü takımlar yan yana koşarken ana makinenin diski doldu ("no space left on device"). M10 tek başına yinelendi: 5/5 PASS. `gate` ve `full` bu değişikliklerle koşmadı; `full` CI'dadır.

## 8. Açılış, disk ve ağ

Python ile küçük ölçümler (128 MiB dosya, aynı makine içi TCP), 4 CPU, gerçek işlemci. ARM64 HVF; "önce": bu bölümün düzeltmelerinden önce. x86-64 KVM'de son sütun kullanıcı kopyası dışında aynı koddur (o değişiklik yalnızca ARM64'ü ilgilendirir).

| | ARM64 Linux | önce | sonra | x86-64 Linux | önce | sonra |
|---|---|---|---|---|---|---|
| Yazma + fsync, MB/s | 2103 | - | 970 | 760 | 38 | 384 |
| Önbellekten okuma, MB/s | 32067 | 2555 | 5307 | 10483 | 3051 | 3030 |
| Dosya oluşturma, µs | 10,0 | 26,2 | 26,1 | 20,9 | 51,7 | 50,1 |
| Dosya silme, µs | 2,2 | 10,6 | 10,0 | 6,6 | 22,4 | 21,9 |
| TCP, MB/s | 21585 | 994 | 1920 | 9233 | 143 | 647 |
| TCP gidiş-dönüş, µs | 16,9 | 12,6 | 12,8 | 16,0 | 33,4 | 28,5 |

ARM64 "önce" değerleri dosya yazma ve TCP düzeltmelerinden sonra, kullanıcı kopyasından önce ölçüldü; daha önceki hali HVF'de ölçülmedi. Diskten okuma karşılaştırılmadı: Cookie `POSIX_FADV_DONTNEED`'i uygulamıyor, okuma önbellekten geliyor.

Açılış: ilk senaryonun başladığı an 0,08 s, Linux 0,09 s (ARM64, HVF).

| Değişiklik | Gerekçe |
|---|---|
| Dosya verisi ardışık bloklarda birleştirilip yazılır, istek başına en fazla 248 KiB | her 4 KiB ayrı bir virtio isteğiydi |
| TCP: pencere ölçekleme (RFC 7323), 256 KiB tampon, makine içinde 65.495 baytlık segment, yeniden kullanılan tampon, 8 baytlık sağlama toplamı | 64 KiB pencere, 1460 baytlık segment, her adımda yeni bellek |
| ARM64: çekirdek ile program arasındaki kopya 64 baytlık bloklarla | bayt baytaydı |

`65-cow` senaryosu her hizada, eşlenmemiş sayfanın sınırına kadar okuma ve yazmayı da denetler.

### Testlerin bulduğu hatalar

| Hata | Düzeltme | Test |
|---|---|---|
| x86-64, M12'den beri (0.1.7 dahil): `spinLock` kilidi aldıktan sonra, sahibini yazmadan `flushPoll` çağırıyordu. Bu çağrı goroutine yığınının hiç dokunulmamış bir sayfasına denk gelirse sayfa hatası kendi kilidini bekliyor, sistem duruyordu. vfat kontrol açılışında yaklaşık 350 açılışta bir görüldü | Sahip, kilit alınır alınmaz yazılır; `Snapshot` da aynı yolu kullanır | M02 `lock-on-new-stack`: eski çekirdekte takılır |
| Eski: başarılı `reboot` programa geri dönüyordu; `init` hemen çıkarsa yeniden başlatma yerine "init öldü" paniği seçilebiliyordu | Çağrı artık Linux'taki gibi dönmez | `tests/m08/ab`: "reboot returned" |
| Bu bölümün toplu yazması: başarısız istekten sonra sayfalar tek tek yazılınca hata `fsync`'e bildirilmiyordu | Hata bildirilir, sonraki `fsync` başarılı olur | `TestWriteRunError`; disk hatası ve ani kapanma testleri 4 KiB blokla da koşar |

M08'deki ext4 yazma hatası testi yazmaları sayar; dosya verisi artık daha az istek olduğu için bozulan yazma 26.'dan 24.'ye alındı. x86-64 M07 bir kez zaman aşımına uğradı: 180. saniyedeki gözcü dökümü, besleyicinin beklediği ekran yazısını böldü (test düzeneği, çekirdek değil).

### 0.1.8 için son koşu

`quick` katmanı, TCG, iki mimaride (bölüm 8'in bütün değişiklikleriyle). x86-64: 11/11 PASS. ARM64: 10/11; M08'de yeni eklenen "reboot returned" denetimi, bilerek eski 0.1.3 çekirdeğiyle açılan aşamalara konmuştu. Denetim yeni çekirdeğin aşamalarına taşındı (çekirdek değişmedi), M08 yalnız başına 27/27 PASS. Bundan önceki x86-64 koşusunda `watchdog-user` bir kez kaldı: 3 saniyelik sürenin 2. saniye satırı yük altında yazılamadı; sonraki koşuda geçti. `gate` ve `full` katmanları bu değişikliklerle koşulmadı.
