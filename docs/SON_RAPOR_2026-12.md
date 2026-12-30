# M19 dışındaki işler — son rapor (2026-12-30)

Hedefin dokuz maddesi ile sonradan eklenen M11.5, M17.1, M17.2 ve M20'yi kapsar. M19 kapsam dışıdır. Ayrıntılar her maddenin kendi raporundadır.

**Bütün sonuçlar QEMU'dandır** (arm64: HVF, x86-64: TCG). Yeni işlerin hiçbiri gerçek makinede denenmedi. 0.1.10, proje sahibinin imzasıyla 2026-12-30'da yayımlandı (`testing` kanalı ve GitHub); sonraki işler (Flatpak, ortak mağaza) 0.1.11 içindir ve yayımlanmadı.

## Yapılanlar

| İş | Rapor |
|---|---|
| Masaüstü turu ve 0.1.10 (paketler, notlar, yükseltme testi, deneme listesi) | `docs/m14/ACER_GUNCELLEME.md` |
| Ses, pil, exFAT, biçimlendirme, Wi-Fi 6, yeni uygulamalar, parlaklık, Bluetooth, uyku | [m18](m18/REPORT.md) |
| Ad alanları, cgroup v2, seccomp, Arch Linux | [m11](m11/REPORT.md) |
| Ağ tüneli, Flatpak fizibilitesi | [m11.5](m11.5/REPORT.md) |
| Uygulama izinleri, SDK, geliştirici kuralları | [m16](m16/REPORT.md) |
| Cookie ID, site, geliştirici portalı | [m17](m17/REPORT.md) |
| Cookie Connect ve geliştirici erişimi | [m17.1](m17.1/REPORT.md) |
| Flatpak, imzalı depo, ortak mağaza, paket botu | [m20](m20/REPORT.md) |

## Son gate

Test düzeni 2026-12-30'da hafifletildi (ROADMAP, "Test kararı"): gate her takımı bir kez koşar, derin koşu (`full`) CI'da her gecedir.

| | Sonuç | Süre |
|---|---|---|
| arm64 (`3c8170c`) | 13 takımın 13'ü geçti; M11'de Tailscale'in bir denemesi yük altında kaldı, tek başına tekrarda 16/16 | 6 dk |
| x86-64 (`312b391`) | 13 takımın 11'i ilk koşuda geçti; M11 ve M14'te birer test kaldı | 20 dk |
| x86-64, kalanlar | M14 24/24 (`d756c4b`). M11'de Arch ve systemd geçti (`d756c4b`), son kalan `fuse` 218 satır, 0 fark (`3c8170c`). M02 7/7 (`3c8170c`) | parça parça |

x86-64 bu yüzden **tek bir koşuda** baştan sona yeşil değildir; her takım son halinde geçmiştir. `312b391`'den sonra çekirdekte yalnız M02'nin testi değişti. Kalan testlerin nedenleri testlerin kendisindeydi: yavaş öykünmede dar süre, seste yük, `fuse`'da Linux'un zamanlamaya bağlı iki yanıtı.

M09 ve M10'un masaüstü koşuları arm64'te HVF iledir; x86-64'te M10 yalnız ABI karşılaştırmasıdır, masaüstü cookie-os testlerinde denendi.

CI'ın bu değişikliklerden önceki son gecelik `full` koşusu kırmızıdır (M02, M05, M14; nedenleri bulundu ve düzeltildi). Düzeldiği CI'da henüz görülmedi.

## Kalan ve atlananlar

- `internal/disk TestExt4` (200 GB'lık seyrek dosya) bu Mac'te boş yer yetmediği için sonuna kadar koşmuyor; 5 GB'tan fazla boş yer ister.
- GNOME Contacts Cookie'de açılmaz (GNOME'un adres defteri servisi yoktur); başvuru listesinden çıkarıldı.
- Çekirdek yalnız ilk ağ kartını kullanır.
- Cookie Connect'te relay yoktur (proje sahibinin kararı): iki taraf da kısıtlayıcı yönlendirici arkasındaysa bağlantı kurulmaz ve nedeni söylenir.
- Nedeni bulunmayan tek olay: `cookie-desktop control state` bir kez SIGTRAP ile bitti, yinelenmedi.

## Gerçek makinede denenmeyenler

Ses ve mikrofon, pil/şarj/kapak, parlaklık, uyku ve uyanma, Bluetooth, WPA3, Wi-Fi 6 ve gönderme hızı, istasyon bilgisi, gerçek USB belleklerde exFAT ve biçimlendirme, uygulama izinleri, Cookie Connect, Flatpak. Liste: `docs/m14/ACER_GUNCELLEME.md`.

## Proje sahibini bekleyenler

1. **Dizüstü:** güncelleme belleğiyle yükseltme ve deneme listesi.
2. **M17'yi açmak:** kalıcı alan adı (geçiş anahtarları ve SDK adresi ona bağlıdır), hesapların duracağı yer ve ayrı diskte yedeği, KVKK/GDPR metinleri, e-posta servisi, GitHub OAuth uygulaması, topluluk dizininin gerçek anahtarla imzası, gerçek DNS ile alan adı kanıtı.
3. **Cookie Connect:** gerçek iki ağ ve gerçek STUN sunucusuyla deneme; Tailscale'e kendi hesabıyla giriş.
4. **M20:** canlı sunucunun güncellenmesi (şema 2), Flatpak dizininin imzası, GNOME çalışma ortamının yayını, Flathub'ın mağazada olup olmayacağı.
5. H.264, H.265 ve AAC için lisans kararı.
6. Depo dizinlerinin 2027-01-26'dan önce yeniden imzalanması.
