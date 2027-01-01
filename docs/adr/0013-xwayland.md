# ADR-0013 — X11 uygulamaları: uygulama başına bir Xwayland

- **Durum:** Uygulandı (M20.1), yalnız QEMU'da iki mimaride sınandı; yayınlanmadı. Xwayland'in eklenmesi proje sahibinin kararıdır (2026-12-31); buradaki teknik seçimler o kararın içindedir.
- **Tarih:** 2027-01-01
- **Bağlam:** Yalnız X11 bilen uygulamalar Cookie OS'de açılmıyordu (ADR-0011, kapsam dışı). X11'in kendi güvenlik sınırı yoktur: aynı sunucuya bağlanan her program diğerlerinin tuşlarını okuyabilir, pencerelerini görebilir, onlara tuş gönderebilir.

## Kararlar

1. **Xwayland kaynak koddan derlenir ve değiştirilmeden kullanılır** (`recipes/xwayland`, 26.1.0; MIT). Gereken X kitaplıkları içine statik girer, sisteme ayrı paket olarak gelmez. `glamor`, GLX, DRI3, XDMCP, TCP, IPv6 kapalıdır. Derleme dosyalarında iki küçük uyarlama vardır, çalışan koda dokunmaz.
2. **Her çalışan uygulamanın kendi X sunucusu vardır.** İki X11 uygulaması aynı sunucuyu hiç görmez. Sunucu, uygulama ilk kez bağlandığında başlar, uygulamayla birlikte biter.
3. **Sunucu kendi kum havuzundadır** (`bubblewrap`): ağ, IPC, süreç ve dosya ad alanları ayrıdır, hiçbir yetkisi yoktur, kullanıcının dosyalarını görmez. Elinde yalnız kendi Wayland bağlantısı, uygulamanın soketi ve pencere yöneticisine giden soket vardır.
4. **Pencere yöneticisi masaüstünün kendisidir** (Go, `internal/server/x11.go`; X11 istemcisi `internal/x11`). Başka bir program yönetici olamaz: Xwayland uygulamayı ancak masaüstü yönetici olduktan sonra içeri alır. X pencereleri ile Wayland yüzeyleri `xwayland_shell_v1` ile eşlenir; bu arayüz yalnız bizim başlattığımız sunuculara gösterilir.
5. **Başlık çubuğunu masaüstü çizer**, Klasik ve Modern'de o stilin düğmeleriyle. Kendi çubuğunu çizen uygulamaya (Motif ipucu) ikinci bir çubuk konmaz.
6. **Pano Wayland'deki kurala uyar:** bir X11 uygulaması panoyu yalnız klavye ondayken değiştirebilir, içeriği de yalnız klavye ona geldiğinde öğrenir.
7. **Kim bağlanabilir:** soket 0600'dür, dizin sistemindir (`/tmp/.X11-unix`, 1777). Flatpak her uygulamaya yalnız kendi soketini gösterir. Sunucuya ayrıca "yalnız bu kullanıcı" kuralı bildirilir.
8. **Yalnız gerektiğinde:** Flatpak'ın `fallback-x11` kuralı korunur; Wayland bilen uygulama X sunucusu almaz. Xwayland kurulu değilse uygulama açılmaz ve mağazadaki paket gösterilir.

## Güvenlik sınırı

X11 konuşan bir uygulama, Wayland konuşan bir uygulamadan fazlasını göremez; sınır X protokolü değil, sunucunun tek uygulamaya ait olmasıdır. Aynı uygulamanın kendi süreçleri arasında ayrım yoktur. Xwayland'deki bir açık, saldırgana o uygulamanın pencerelerini ve boş bir kum havuzunu verir. Masaüstü X sunucusundan gelen her iletiyi güvenilmez sayar: uzunluklar denetlenir, pencere, özellik ve pano boyları sınırlıdır.

## Bilinen sınırlar

- 3B hızlandırma ve GLX yoktur; OpenGL isteyen X11 uygulaması çalışmaz.
- X11 ile Wayland pencereleri arasında sürükle-bırak ve orta tuşla yapıştırma (birincil seçim) yoktur.
- X sunucusunu yalnız Flatpak uygulamaları alır; Terminal'den başlatılan düz bir X11 programı almaz.
- Yüksek çözünürlükte ölçekleme yoktur.

## Seçilmeyenler

- **Herkese tek X sunucusu:** Diğer masaüstlerindeki yol budur; uygulamalar birbirinin tuşlarını okuyabilir.
- **Hazır pencere yöneticisi ya da `xwayland-satellite`:** ikinci bir süreç ve dil (Rust) getirir, başlık çubukları iki stile uymaz.
- **Xorg:** doğrudan donanıma erişir, gereksizdir.
