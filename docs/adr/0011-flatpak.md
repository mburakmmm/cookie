# ADR-0011 — Flatpak: çalışma ortamı, güven ve mağaza

- **Durum:** Yazılıyor (M20). Kapsam ve sıra proje sahibinin kararıdır (2026-12-29); buradaki teknik seçimler o kapsamın içindedir.
- **Tarih:** 2026-12-30
- **Bağlam:** M11.5, değiştirilmemiş Flatpak'ın Cookie'de çalıştığını gösterdi. Eksikler: FUSE, oturum D-Bus'ı ve portallar, ses arayüzü, mağaza kaydı.

## Kararlar

1. **Flatpak yeniden yazılmaz.** `flatpak`, `ostree`, `bubblewrap`, `xdg-dbus-proxy`, `dbus` ve bağımlılıkları kendi kaynak kodundan, derleme makinemizde musl ile derlenir ve copkg paketi olur. Temel sisteme girmez: kullanıcı ilk Flatpak uygulamasını kurarken mağaza bunları da kurar. `copkg` sistemin paket yöneticisi olarak kalır.
2. **Çekirdek standart arayüzü verir.** `/dev/fuse` Linux 6.12 ile satır satır karşılaştırılır. Cookie'ye özel arayüz yoktur.
3. **Portallar Go ile bizimdir.** `org.freedesktop.portal.*` (dosya seçici, belgeler, bildirim, ayarlar, adres açma) M16'daki portalın sahibi olan masaüstü servisinde uygulanır. Böylece kullanıcı kendi uygulamalarımızda da Flatpak'ta da aynı pencereyi ve aynı izin kaydını görür. Uygulanmayan portal D-Bus'ta yok görünür; boş yanıt vermez.
4. **Belge portalı** kendi FUSE dosya sistemimizdir (Go): uygulama yalnız kullanıcının seçtiği dosyaları, kendi adına ayrılmış dizinde görür.
5. **Ses:** çekirdeğin ALSA aygıtının (karıştırma çekirdektedir) önünde PulseAudio'nun yerel protokolünü konuşan küçük bir Go sunucusu vardır. Çalmak serbesttir; kayıt, uygulama başına sorulur. Flatpak ikisini ayırmadığı için bu ayrımı sunucu yapar.
6. **Sandbox hiç kapatılmaz.** Flatpak'ın kendi kum havuzu (ad alanları, seccomp, D-Bus süzgeci) olduğu gibi kullanılır. Bir uygulama onsuz çalışıyorsa o uygulama mağazaya alınmaz.
7. **Güven zinciri copkg ile aynıdır.** Depodaki her dalın tam commit'i, donanım anahtarıyla imzalanan dizinde yazar. Cihaz önce dizinin imzasını denetler, sonra yalnız o commit'i ister; ostree, içeriğin tamamını bu özete göre denetler. Ayrı bir GPG anahtarı yoktur. Sunucuda ve derleme makinesinde imza anahtarı bulunmaz.
8. **Lisans:** her uygulamanın SPDX lisans kaydı yayından önce denetlenir. Belirsiz ya da tanınmayan lisans yönetici onayına gider; lisansı değişen sürüm kendiliğinden yayımlanmaz.
9. **Mağaza:** copkg ve Cookie Flatpak tek listede görünür, her uygulamanın kaynağı yazar. Kurulu uygulama, kullanıcı istemeden başka bir kaynağa geçmez. İzinler M11.5'teki adlarla gösterilir; karşılığı olmayan izin ham adıyla yazılır.
10. **Bot yalnız hazırlar:** yeni sürümü bulur, yalıtılmış makinede derler, dener ve denetim için bırakır. İmza ve yayın proje sahibinindir.

## Kapsam dışı

- Flathub'ın mağazada gösterilmesi ayrı bir karardır.
- X11 (Xwayland) ve grafik hızlandırma yoktur. Yalnız X11 bilen uygulama kurulmadan önce "bu bilgisayarda açılmaz" diye söylenir.
- Kamera, konum ve ekran paylaşımı portalları.

## Seçilmeyenler

- **`xdg-desktop-portal`:** PipeWire ve GStreamer'a bağlıdır, kendi arayüzümüz için yine bir arka uç ister.
- **PipeWire:** tek ihtiyacımız ses çalmak ve kaydetmektir; karıştırma çekirdekte zaten vardır.
- **GPG imzası:** ikinci bir anahtar ve ikinci bir güven zinciri demektir.
