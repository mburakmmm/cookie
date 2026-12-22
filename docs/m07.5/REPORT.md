# M07.5: Performans: mühendislik raporu

```text
Milestone / date: M07.5 / 2026-12-22 (temel: M07, 902cbcb)
Toolchain:        go1.27.5 resmi arşiv, GOROOT byte-identical; runtime fork/patch yok
QEMU / profile:   11.1.4; virt, gic-version=3, -cpu max, TCG -smp 2; M07 disk imajı ve senaryoları
Linux reference:  6.12.107, aynı disk imajı, aynı initramfs, aynı ağ, aynı QEMU profili
Measurement:      scripts/perf-m07.sh: her çekirdekte taze diskte iki boot, sırayla (biri koşarken
                  öteki koşmaz), her boot sonrası e2fsck -fn; senaryo süresi guest /proc/uptime'dan
Exit condition:   PASS: ikinci (kurulu) boot 2,85× ≤ 3× (proje sahibiyle 2026-12-22'de kesinleşti);
                  M00–M07 gate yeşil (make gate 718 s, 8/8 milestone)
```

## 1. Sonuç

| Ölçüm | Kurulum boot'u (1.) | Kurulu boot (2.) |
|---|---|---|
| Başlangıç (M07, 902cbcb) | 66,93 s, 5,94× | 46,37 s, 4,62× |
| 1. tur: ext2 önbellekleri, vDSO, dağıtıcı | 45,60 s, 4,00× | 33,01 s, 3,22× |
| 2. tur: fault-around, exec, fsync, readahead | **41,45 s, 3,65×** | **28,21 s, 2,85×** |
| Linux 6.12 (aynı profil) | 11,36 s | 9,91 s |

Dört boot'ta da `e2fsck` temiz, 10 senaryonun hepsi status=0 ve Linux diferansiyeli aynı. Senaryo bazında son ölçüm `evidence/perf.txt`'de.

Çıkış oranı: ROADMAP taslağındaki ≤ 1,5× ilk ölçümden sonra kesinleşecekti. Kalan maliyetin büyük kısmı iki yapısal kalemde: upcall başına ~45 µs'lik goroutine el değiştirmesi ve tüm syscall'ları tek sıraya sokan büyük çekirdek kilidi (`k.mu`). İkisini değiştirmeden TCG altında 1,5×'e inmek gerçekçi değil. Proje sahibiyle eşik ≤ 3× olarak kesinleşti; bu iki iş ayrı onayla ileride ele alınacak.

## 2. Ölçüm altyapısı

- **Çekirdek sayaçları** (`kernel/linux/perf.go`, boot sonunda `[perf]`): syscall numarası başına sayı ve süre, sayfa hatası süresi, `k.mu` bekleme süresi, dağıtıcı aşamaları, fault-around sayfaları, ext2 G/Ç (veri, dolaylı blok, inode okuma/yazma, değişmediği için atlanan inode yazımı, readahead istekleri).
- **Shim sayaçları** (`[shim] STATS`): upcall → çekirdeğin okuması, upcall → Resume, Resume → EL0'da tekrar koşma, dağıtıcı thread'in uyanma gecikmesi.
- **Örnekleyici profiler** (`shim/prof.go`, `shim.prof=1` boot argümanı): her CPU'da EL1 fiziksel zamanlayıcısıyla 1 kHz örnek; boşta / EL0 / EL1 ayrımı ve EL1 PC'leri. `scripts/prof.py`, PC'leri `go tool addr2line` ile sembollere çeviriyor. Profiler varsayılan olarak kapalı.
- **`scripts/perf-m07.sh`**: Cookie ve Linux'u aynı koşullarda sırayla koşturup senaryo tablosunu çıkarıyor. `COOKIE_ONLY=1`, `PROF=1` ve `KARGS=` seçenekleri var.

## 3. Değişiklikler ve etkileri

Her değişiklik bir ölçümden çıktı. Kazanç sütunu, kurulu boot'ta (2.) değişiklikten önceki ve sonraki ölçümler.

| # | Değişiklik | Gerekçe (ölçüm) | Etki |
|---|---|---|---|
| 1 | ext2 dolaylı blok ve inode tablosu blok önbellekleri; değişmeyen inode'un yazılmaması | boot başına 67 bin disk okuması, 58 bin yazma | okuma 8,2 bin, yazma 27 bin; 46,4 → 41,5 s |
| 2 | vDSO (`__kernel_clock_gettime`, AT_SYSINFO_EHDR) | profilde `runtime.nanotime1` %22,9; 3,06 M shim syscall'ının 2,2 M'si `clock_gettime` | trap 3,56 M → 0,94 M; 41,5 → 36,4 s |
| 3 | Dağıtıcı: uyumadan önce `Gosched`, görev tablosu atomik (k.mu'suz) | upcall → çekirdeğin alması ort. 146 µs | ort. 80 µs; 36,4 → 33,0 s |
| 4 | Fault-around (64 KiB pencere, yalnızca önbellekteki sayfalar) | boot başına ~58 bin sayfa hatası, her biri bir upcall | 2. turdaki 4 değişiklik birlikte: 33,0 → 28,2 s |
| 5 | `exec`: ELF sayfalarının bayt bayt yerine tek `copy` ile doldurulması | `mapSegments` EL1 profilinde ilk sıralarda; `execve` ort. 25,7 ms | ort. 16,6 ms |
| 6 | `fsync`/`fdatasync`: tüm dosya sistemi yerine yalnızca o dosya | `fsync` ort. 600 ms | en pahalı çağrılar listesinden çıktı |
| 7 | Sıralı readahead (8 sayfaya kadar, diskte ardışık bloklar tek istekte) | 4 KiB blok: her sayfa ayrı istek | boot başına 2,8 bin çok sayfalı istek |

Ayrıntılar ve güvenlik/tutarlılık sınırları:

- **ext2 önbellekleri:** önbellekteki kopya ancak cihaz yazması başarılı olunca güncelleniyor, hata olursa kayıt siliniyor. `readBlock` her zaman özel bir kopya döndürüyor. Serbest bırakılan blok önbellekten çıkarılıyor.
- **vDSO:** salt-okunur, çalıştırılabilir bir sayfa. İçeriği: ELF başlığı, dinamik tablo, sürüm tanımı (Go runtime `vdsoFindVersion`'da bunu zorunlu okuyor), sembol ve kod. Kod, shim'in kullandığı `ticksToNs` hesabının aynısı. Desteklenmeyen saat kimliklerinde gerçek `clock_gettime` syscall'ına düşüyor. vDSO kurulamazsa auxv'ye `AT_SYSINFO_EHDR` konmuyor (SHIM.md). Host testleri (`shim/vdso_test.go`) kodu ve imajı, runtime'ın ayrıştırıcısını taklit ederek doğruluyor.
- **Fault-around:** yalnızca okuma ve çalıştırma hatalarında devrede. Yalnızca VMA içinde, EOF'tan önce ve sayfa önbelleğinde zaten bulunan sayfalara uygulanıyor (yeni G/Ç yok). Kota aşılmıyor, zaten eşli sayfaya dokunulmuyor. Her sayfa, o sayfaya gerçek bir hata gelseydi kurulacak özel kopyanın aynısı. Böylece sonraki `mprotect`/`munmap`/yazma davranışı değişmiyor (Linux `filemap_map_pages`).
- **`fsync`:** dosyanın dizin girdileri, kirli sayfaları, dolaylı blokları ve inode'u yazılıp cihaz flush ediliyor. Blok ve inode bitmap'leri ile grup tanımlayıcıları bir sonraki `sync`'te yazılıyor; Linux ext2'nin `generic_file_fsync` davranışı da bu. ext2'de günlük olmadığı için çökme sonrası tutarlılığı `e2fsck` sağlar.
- **Readahead:** yalnızca sıralı erişimde (önceki sayfa önbellekte ya da dosyanın ilk sayfası). Okuma veya bellek hatasında hiçbir şey önbelleğe alınmıyor ve tek sayfalık yola dönülüyor.
- **Hiçbir değişiklik** copyin/copyout doğrulamasını, izin kontrollerini, adres alanı izolasyonunu veya kotaları atlamıyor.

## 4. Denenen ve geri alınan

- `GOMAXPROCS=1` (yalnızca boot argümanı, kod değişikliği yok): kurulu boot 33 s → 130 s, el değiştirme 52 → 126 µs. Varsayılan korundu.

## 5. Kalan maliyet (son profil, kurulu boot)

- CPU: %55 boşta, %12 EL0 (kullanıcı kodu), %33 EL1. EL1'in çoğu Go runtime'ının kendisi: zamanlayıcı, futex/usleep ile boşta dönme, GC. Kalan dağılım `evidence/prof-b2.txt`'de.
- Upcall el değiştirmesi: kanal sinyalinden `serve` goroutine'inin koşmasına ort. 45 µs, boot başına ~119 bin kez. Kaldırmak upcall mimarisinde değişiklik (her thread'in shim'de doğrudan beklemesi) ve bir ADR gerektiriyor. Proje sahibi bu fazda kapsam dışı bıraktı.
- `k.mu` beklemesi: boot başına 2–4 s. İnce taneli kilitler ayrı bir iş.
- Kısa betikler (`30-bash`, `70-persist`, `80-perms`) hâlâ 8–10×: süreç başlatma (`exec` 16,6 ms, `clone` 7 ms) ve syscall başına sabit maliyet (`fstat` ~160 µs) baskın.
- Tüm sayılar TCG'den. M07'de aynı Cookie boot'u HVF'de ~5 kat hızlıydı; Linux HVF'de henüz ölçülmedi, gerçek donanımdaki oran bilinmiyor.

## 6. Bulunan ve kaydedilen sorunlar

- **TCP kayıp altında takılma (M06'dan; CI kırmızısının nedeni):** `TestTCPTransferWithLoss` yerelde 20 koşuda 2 kez takıldı. Alıcı sırasız segmentleri atıyordu; gönderici RTO'da tüm pencereyi yeniden gönderiyordu. Düzeltme: sırasız alım kuyruğu (pencereyle sınırlı), 3 yinelenen ACK'te hızlı yeniden gönderim (RFC 5681) ve NewReno kısmi ACK (RFC 6582). Sonuç: 30/30 PASS; `kernel/net` paketi `-race` ile PASS.
- **Silinmiş ama eşli dosya (M07H'a aktarıldı):** çalışan bir programın dosyası silinip kapatılınca henüz dokunulmamış sayfalar SIGBUS veriyor; Linux dosyayı eşleme sürdükçe canlı tutar. Başka dosyanın verisi sızmıyor (`release` boyutu sıfırlıyor). Bu nedenle `exec` tembel eşlemeye çevrilmedi.
- **Sayfa önbelleği geri kazanımı yok (M07H'a aktarıldı):** readahead önbelleği daha hızlı büyütüyor. Kurulu boot'ta 18 bin sayfa okundu, readahead'den önceki ölçümde 7,7 bindi.

## 7. Testler

| Test | Sonuç |
|---|---|
| `make gate` (M00–M07, Linux diferansiyelleri dahil) | PASS: m00 6/6, m01 22/22, m02 13/13, m03–m05 7/7, m06 8/8, m07 8/8 (her birinde 1 skip: tam katmana ait test); M07 gate 640 s → 529 s |
| `scripts/perf-m07.sh` (Cookie ×2, Linux ×2, e2fsck) | PASS, 10/10 senaryo, 4/4 fsck temiz |
| `go test ./shim` (vDSO kod + imaj) | PASS |
| `go test ./kernel/net -race`, `TestTCPTransferWithLoss` ×30 | PASS |
| CI tam katman | bekleniyor |

## 8. Sonraki adım

M07H (Alpine hardening; ROADMAP). Alpine kendi init'iyle gerçek kullanımda denenecek, otomatik eksik envanteri çıkarılacak, bilinen açıklar giderilecek.
