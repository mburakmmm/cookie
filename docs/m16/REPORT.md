# M16 raporu — geliştirici platformu

## Sonuç

Sistemin parçası olmayan bir program artık yalnızca SDK ve belgelerle yazılıp paketleniyor, kuruluyor ve ondan esirgenen her şeye karşı kapalı bir kum havuzunda çalışıyor. İzinleri kullanıcı veriyor, çekirdek zorluyor. Root ya da setuid yardımcı yok; çekirdeğe Cookie'ye özel bir çağrı eklenmedi.

Hepsi QEMU'dadır. **Gerçek makinede denenmedi.** Kod cookie-os deposundadır (yerel).

## Ne var

| Parça | Ne yapar |
|---|---|
| API düzeyi 1 | `cookie-platform=1`; izin tablosunu ve SDK'nın 262 adını testler dondurur |
| İzinler | ağ, beş klasör ya da bütün dosyalar (`:ro` ile salt okunur), ses çalma, mikrofon, bildirim; adları Flatpak'ınkilerle eşli |
| Kum havuzu | ad alanları, özel kök, sıfır yetki, Landlock, seccomp |
| Portal | dosya seçtirme, kaydetme, bildirim, mikrofon; dosyanın yolu değil kendisi verilir |
| SDK ve `cookie` aracı | `cookie new`, `build`, `check`; macOS, Linux, Windows; dış bağımlılığı yok, tek dosya 94 KB |
| Mağaza, Ayarlar | istenen izinler kurmadan önce görünür, sonradan değiştirilir; iki stil, iki dil |
| Kurallar | `docs/platform/KURALLAR.md`, `RULES.md` (cookie-os) |
| `copkg` başka Linux'ta | kullanıcının kendi klasörüne kurar, sisteme dokunmaz |

## Kanıt

| Test | arm64 | x86-64 |
|---|---|---|
| Kaçış denemeleri, Cookie ve Linux 6.12 satır satır (`sandbox.py`: dört izin durumu, 286 satır) | 0 fark, izinsiz açılan 0 | 0 fark, izinsiz açılan 0 |
| Masaüstünde: izin sorusu, ret, izin, portal, mikrofon, Ayarlar, Mağaza (`desktop.sh … platform`), Classic ve İngilizce | 32/32 | 32/32 |
| Aynısı, Modern ve Türkçe | 33/33 | 33/33 |
| `copkg` yalnız Linux 6.12 çekirdeği olan bir sistemde, root olmadan (`guest.py`) | 11/11 | 11/11 |
| Paket denetleyicisi: 21 kötü paket, her yerinden kesilmiş ve bozulmuş paketler | geçti (ana makinede) | — |

Depo dışında deneme: SDK arşivi boş bir dizine açıldı, `cookie new` ile yeni bir uygulama üretildi ve paketlendi; aynı kaynaktan iki derleme aynı baytları verdi. Örnek uygulama (`examples/words`) depodan kurulup açıldı.

![İzin sorusu](evidence/01-question.png)
![Dosya seçici](evidence/03-choose-open.png)
![Ayarlar](evidence/08-settings.png)
![Mağaza](evidence/09-store.png)

## Bulunan ve düzeltilenler

- Kullanıcı kimliğini koruyan ad alanında yetkiler `exec` ile kayboluyordu: kurulum için gereken üçü "ambient" yapıldı, program başlamadan hepsi bırakılıyor.
- Hiç uygulama kurulu değilken kum havuzu kurulamıyordu.
- Programın önerdiği `../../ad` gibi dosya adları gizli dosya adına dönüşebiliyordu.

## Yok ya da eksik

- Bellek ve işlemci sınırı; kamera, konum, ekran paylaşma, USB, Bluetooth, arka planda çalışma izinleri; seçilen dosyaya kalıcı erişim.
- İzin gerekçeleri yalnız geliştiricinin yazdığı dilde görünür.
- SDK yalnız Go içindir. Başka diller belgelenen Wayland ve portal protokolünü kullanır; bununla yazılmış bir örnek yok.
- SDK'nın modül adresi (`cookie-sdk`) geçicidir: kalıcı alan adı bekler.
