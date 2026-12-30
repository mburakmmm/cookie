# M20 raporu — Flatpak ve birleşik mağaza

## Sonuç

**M20'nin kodu ve testleri tamam; canlıya alınması proje sahibini bekliyor.** 16 değiştirilmemiş başvuru uygulaması ve kendi derlediğimiz beş uygulama iki mimaride kurulur ve kullanılır; güncelleme, geri alma, izin engeli ve mağaza denenmiştir.

Hepsi QEMU'dadır (arm64 HVF, x86-64 TCG); gerçek makinede denenmedi. Hiçbir şey imzalanmadı ve yayımlanmadı; canlı sunucu değişmedi. Kararlar: [ADR-0011](../adr/0011-flatpak.md); parçalar: cookie-os `docs/ARCHITECTURE.md`, bölüm 18.

## Ne yapıldı

| ROADMAP maddesi | Yapılan |
|---|---|
| 1. Çalışma ortamı | Çekirdekte `/dev/fuse` ve `O_PATH` (Linux 6.12 ile karşılaştırıldı). Kaynaktan derlenen `flatpak` 1.18.6 ve bağımlılıkları copkg paketi. `cookie-flatpak`: oturum D-Bus'ı, portallar, belge dosya sistemi, PulseAudio protokolü. Sandbox hiçbir yerde kapatılmaz |
| 2. Lisans | Sunucu ve `copkg publish` SPDX lisansını denetler. Tanınmayan ya da öncekinden farklı lisans, elle onaylanmadan yayımlanmaz |
| 3. Depo ve beş uygulama | `.flatpak` dosyaları mevcut sunucuda, donanım anahtarıyla imzalanan copkg dizininde. ASCII Draw 1.3.0, Telegraph 0.1.8, Drawing 1.0.2, Mousam 3.1.0, Foliate 3.3.0: kaynaktan, ağsız makinede, iki mimari için |
| 4. Mağaza | Tek liste, her uygulamada kaynağı. Başka depodan kurulmuş uygulama bizimkiyle değiştirilmez |
| 5. Bot | Sürümü izler; lisansı, derleme bildirimini, izinleri karşılaştırır; iki mimaride derler, rapor bırakır. İmzalamaz, yayımlamaz |

## Testler

| Test | arm64 | x86-64 |
|---|---|---|
| Başvuru uygulamaları (`flatrefs`) | 54/54: 16 uygulama, 8'i güncellendi ve geri alındı | 16'sı kuruldu ve kullanıldı; koşu, disk boyutunu sayan komutun süresi dolunca kesildi. Süre uzatıldı, güncellenen 8 uygulama ayrı koşuda baştan sona 38/38 |
| Mağaza, izinler, engelleme (`flatstore`) | 28/28 | 28/28 |
| Ses (Flatpak içinden iki ton) | 5/5 | Yük altında iki kez kaldı (ikinci ton kesildi), tek başına 5/5 |
| Botun denemesi (ASCII Draw 1.2.0 → 1.3.0 → geri) | 10/10 | 10/10 |
| Masaüstü | 48/48 | 48/48 |
| Modern stil, paneller, mağaza, platform, Wayland | 29/29, 76/76, 23/23, 32/32, 20/20 | bu turda koşulmadı |
| Uygulamalar (`apps`) | 65/66; kalan müzik çalar denetimi yük altındaydı, tek başına 10/10 | bu turda koşulmadı |

Başvuru uygulamaları (Flathub'dan değiştirilmeden, yalnız test girdisi) ve kendi beşimiz tek tek kurulur, menüden açılır, kullanılır (yazı, çizim, tıklama; Loupe, Papers ve Foliate bir dosya açar) ve kapatılır. İki sürümü olanlar güncellenir, açılır, eski sürüme döndürülür ve yine açılır. Testin geçmesi için pencerenin içeriği gerçekten değişmelidir; imleç sayılmaz.

## Testlerin bulduğu ve düzeltilen hatalar

- Masaüstü bir pencerenin başka pencereye ait olduğunu (`xdg_toplevel.set_parent`) dikkate almıyordu: soru penceresi ana pencerenin arkasında kalabiliyor, uygulama donmuş görünüyordu. Artık üstünde kalır, onunla küçülür ve görev çubuğunda ayrı yer tutmaz.
- Ses kartı olmayan makinede ses servisi hiç açılmıyordu; ses çıkışı bulamayınca kapanan uygulamalar (Quadrapassel) açılmıyordu. PulseAudio'daki gibi sessiz bir çıkış var artık.
- İzin sorusundaki uyarı işareti yazı tipinde yoktu, boş kutu görünüyordu.
- Engeli kaldırılan uygulama, topluluk deposu kapalıyken engelli kalıyordu.

## Çalışmayan ve bilinen sınırlar

- **GNOME Contacts** açılmaz: GNOME'un adres defteri servisini (Evolution Data Server) sistemden bekler. Bu servis Cookie'de yoktur; uygulama listeden çıkarıldı.
- X11 isteyen uygulamalar, grafik hızlandırma, kamera, konum, ekran paylaşımı yoktur.
- Mousam'ın hava durumu servisine bağlanması denenmedi: test ağı dışarı kapalıdır.
- `org.freedesktop.portal.Inhibit` yoktur; GTK bunu yazar ve sürdürür.
- Saatin yanındaki güncelleme sayısı Flatpak'ları saymaz; mağaza sayar.
- `.flatpak` dosyasının baytları yeniden üretilebilir değildir (içinde zaman vardır), commit'i öyledir.

## İndirilenler

| Ne | Nerede yazılı |
|---|---|
| Kaynak arşivleri: 44 dosya, 101,6 MB | [downloads/sources.txt](downloads/sources.txt) |
| Alpine 3.21 derleme paketleri: 64 dosya, 27,4 MB | [downloads/alpine.txt](downloads/alpine.txt) |
| Flathub başvuru uygulamaları: 40 dosya, 186 MB | [downloads/flathub-apps.txt](downloads/flathub-apps.txt); commit'leri [downloads/flathub-commits.txt](downloads/flathub-commits.txt) |
| Yayımlanmış kendi 0.1.8 paketlerimiz: 36 dosya, 73 MB (yükseltme testi) | copkg.2mtechnology.org |
| GNOME 51 çalışma ortamı, x86-64 (Flathub; M11.5 raporundaki commit'ler) | yaklaşık 0,4–0,7 GB; indirilen bayt ölçülmedi |

## Proje sahibini bekleyenler

- Canlı sunucunun güncellenmesi (veritabanı şeması 2) ve Flatpak dizininin Touch ID ile imzalanıp yayımlanması.
- GNOME çalışma ortamının hangi commit'ten yayımlanacağı ve sunucuda yaklaşık 1–2 GB yer.
- Flathub'ın mağazada gösterilip gösterilmeyeceği (ayrı karar).
