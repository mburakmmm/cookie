# M11.5 raporu — ağ tüneli ve Flatpak fizibilitesi

## Sonuç

1. **Ağ tüneli çalışıyor.** Çekirdekte standart `/dev/net/tun`, yönlendirme tabloları ve kurallar (`ip rule`) var. Değiştirilmemiş Tailscale 1.106.6, Cookie ile Cookie ve Cookie ile Linux arasında iki yönde şifreli bağlantı kuruyor, iki mimaride.
2. **Flatpak uygulanabilir.** Değiştirilmemiş `flatpak` 1.18.6 (Arch paketi) Cookie'de Flathub'dan uygulama indirip imzasını denetliyor, kuruyor, sandbox içinde çalıştırıyor ve kaldırıyor. GNOME Hesap Makinesi (GTK 4) Weston'da iki mimaride, Cookie'nin kendi masaüstünde arm64'te açıldı ve klavyeden kullanıldı.
3. **M20 için eksikler bellidir** (aşağıda). Hiçbiri temel mimari değişikliği istemiyor.

Hepsi QEMU'dadır; gerçek makinede denenmedi. Flatpak denemesi bir fizibilitedir, ürün özelliği değildir: Cookie OS'de Flatpak yoktur.

## Ağ tüneli

| Ne | Sonuç |
|---|---|
| `/dev/net/tun`, adresler, yollar, tablolar, kurallar, `readv`/`writev` | Linux 6.12 ile 465 satır, iki mimaride 0 fark (`scripts/m11.py`, `tun`) |
| Tailscale: Cookie–Cookie, Linux–Cookie, Cookie–Linux | giriş, `ping`, IPv4 ve IPv6 üzerinden sayfa, 20 MB dosya (sha256), kapatıp açma: iki mimaride geçti (`scripts/m115ts.py`) |

Denemede hesap kullanılmadı: denetim sunucusu olarak kendi makinelerimizde çalışan Headscale 0.29.9 kullanıldı. Gerçek Tailscale hesabıyla giriş denenmedi.

Bu iş sırasında bulunan ve düzeltilen hata: datagram soketlerinde `writev` her parçayı ayrı paket olarak gönderiyordu.

**Yok:** `nftables`/`iptables` (Tailscale `--netfilter-mode=off` ile çalışır), TAP, çok kuyruk, paket yönlendirme (çıkış düğümü ya da alt ağ yönlendiricisi olunamaz). Tam liste: [LINUX_ABI.md](../../LINUX_ABI.md).

## Flatpak

x86-64'te denenen: sandbox, izinler, D-Bus süzgeci, Weston'da pencere, kaldırma. Flathub'dan kurma (Linux'taki kurulumun aynısı) ve Cookie masaüstünde pencere yalnız arm64'te denendi.

Deneme iki yerde yapıldı: Arch diskinde Weston ile (Linux 6.12'nin yanında) ve Cookie OS'de, dağıtımın sistemi ikinci diskten kendi ad alanlarında açılarak (cookie-os `tests/kernel/desktop.sh OUT flatpak`).

| Adım | Linux 6.12 | Cookie |
|---|---|---|
| Kurma, imza denetimi, `repair`, kaldırma | ✓ | ✓ |
| Sandbox: `/usr` ve `/app` salt okunur, ev dizini gizli, yetki yok, seccomp açık, yeni kullanıcı ad alanı ve `ptrace` yasak | ✓ | ✓ |
| `--filesystem=home` ile izin verilen dosya; `--unshare=network` ile ağsız | ✓ | ✓ |
| D-Bus süzgeci (`xdg-dbus-proxy`) | ✓ | ✓ |
| Pencere (Weston, yazılımla çizim) | ✓ | ✓, aynı görüntü |
| Cookie masaüstü: pencere, klavye, büyütme, ipucu penceresi, kapatma | — | ✓ |

Çekirdekte bunun için eklenenler: kullanıcı ve ad alanı başına ad alanı sınırları (`/proc/sys/user`, 495 satır farksız), bağlanan `tmpfs`'in bağlayana ait olması.

### Eksikler (M20 için)

| Eksik | Etkisi | Nerede çözülür |
|---|---|---|
| FUSE (`/dev/fuse`) | Belge portalı çalışmaz: uygulama, dosya seçicinin verdiği tek dosyaya erişemez. Uygulama uyarı yazıp yine açılır | çekirdek |
| Oturum D-Bus'ı ve portallar (dosya seçici, bildirim, ayarlar, ekran görüntüsü) | Cookie OS'de yok; denemede dağıtımınki kullanıldı. Uygulama kendi dosya seçicisini açar ve yalnız izinli yerleri görür | cookie-os |
| Ses (PulseAudio/PipeWire arayüzü) | Flatpak uygulamaları ALSA'ya doğrudan erişmez: ses çıkmaz | cookie-os |
| X11 (Xwayland) | Yalnız X11 bilen uygulamalar açılmaz | M20'de karar |
| Grafik hızlandırma (`linux-dmabuf`, `/dev/dri/renderD*`) | Her şey işlemciyle çizilir; oyun ve ağır 3B uygulama beklenmez | kapsam dışı |
| `xattr` | Kullanıcı kurulumunda gerekmedi; sistem geneline kurulum denenmedi | çekirdek, gerekirse |
| `keyctl`, `get_mempolicy`, `rseq` | `ENOSYS` döner; programlar onsuz sürdürüyor | gerekirse |
| Uygulama simgesi ve başlatıcı kaydı | `.desktop` ve simge dosyaları okunmalı | cookie-os |

Yer: GNOME 51 çalışma ortamı ve grafik eklentileriyle kullanıcı dizini 2,5 GB. Mağazada kurmadan önce gösterilmelidir.

## İzin adları (M16'nın temeli)

Kendi uygulamalarımız ve Flatpak uygulamaları mağazada aynı izin adını gösterir. Kendi bildirimimiz soldaki adları kullanır; Flatpak bildirimi (`metadata`) sağdakinden çevrilir.

| Cookie izni | Kullanıcıya | Flatpak karşılığı | Verilme |
|---|---|---|---|
| (hep var) | Pencere açar | `sockets=wayland` | sorulmaz |
| `network` | İnternete ve yerel ağa bağlanır | `shared=network` | kurarken gösterilir |
| `files.documents`, `files.downloads`, `files.pictures`, `files.music`, `files.videos` | O klasörü okur ve yazar (`:ro`: yalnız okur) | `filesystems=xdg-documents` … | kurarken gösterilir |
| `files.home` | Bütün dosyalarını görür | `filesystems=home`, `host` | kurarken ayrıca uyarılır |
| (izin gerekmez) | Senin seçtiğin dosyayı açar | `org.freedesktop.portal.FileChooser`, `Documents` | her seçimde |
| `sound.play` | Ses çalar | `sockets=pulseaudio` | sorulmaz |
| `sound.record` | Mikrofonu dinler | `sockets=pulseaudio` (Flatpak ikisini ayırmaz) | ilk kullanımda |
| `camera` | Kamerayı kullanır | `org.freedesktop.portal.Camera` | ilk kullanımda |
| `notifications` | Bildirim gösterir | `org.freedesktop.portal.Notification` | ilk kullanımda |
| `bluetooth` | Bluetooth aygıtlarını kullanır | `features=bluetooth` | kurarken gösterilir |
| `usb` | USB aygıtına doğrudan erişir | `usb-devices`, `devices=all` | kurarken ayrıca uyarılır |
| `background` | Pencere kapalıyken çalışır | `org.freedesktop.portal.Background` | ilk kullanımda |
| `screen` | Ekranın görüntüsünü alır | `org.freedesktop.portal.Screenshot`, `ScreenCast` | her seferinde |
| `location` | Konumunu öğrenir | `org.freedesktop.portal.Location` | ilk kullanımda |
| `system.<ad>` | Adı geçen sistem servisini kullanır | `Session Bus Policy`, `System Bus Policy` | kurarken gösterilir |

Karşılığı olmayan bir Flatpak izni gizlenmez, ham adıyla "bilinmeyen izin" olarak gösterilir. Flatpak'ta `sound.play` ve `sound.record` ayrılamadığı için mağaza böyle uygulamada ikisini de yazar.

## İndirilen test girdileri

Depoda değiller, dağıtılmazlar.

| Ne | Kaynak, lisans | Boyut | SHA-256 ya da commit |
|---|---|---|---|
| `tailscale_1.106.6_arm64.tgz` | pkgs.tailscale.com, BSD-3 | 38,5 MB | `76acc25127c51ea02241030e996e986144d8b9e1097140bba84bd37853ed0c28` |
| `tailscale_1.106.6_amd64.tgz` | aynı | 41,8 MB | `c5913f5e0ffe507759df6bdc318c6668b808dd798dd48ccdb085403c3b702eb7` |
| `headscale_0.29.9_linux_arm64` | GitHub sürümü, BSD-3 | 49,2 MB | `06a6bd3a64847786bac16c1ee27a9fbd77e9bdeae2341c53b076e32acf30cea9` |
| `headscale_0.29.9_linux_amd64` | aynı | 52,4 MB | `b40becb5d94675a05fa7ec11a5ccd0c5c92ecaf03aee80afd3b0c05ef1cfe746` |
| Arch paketleri: flatpak, weston ve bağımlılıkları | Arch ve Arch Linux ARM | 113 ve 129 MB | `tests/m11/flatpak/packages*.lock`; `pacman` imzaları denetler |
| `org.gnome.Calculator` stable | Flathub, GPL-3.0-or-later | 2 MB | `40a4a730925db4404a8682525594caaa2989d4e00b281f3ca1b5b0d5bb17d3bc` (arm64), `00516a24d410ad62ed3e955fa5deb5af221ab6b181ed5549103f3670d10d2fca` (x86-64) |
| `org.gnome.Platform` 51 | Flathub | yaklaşık 0,4 GB | `84e184cec0a7d6fcb48298ab5e8621d11e15a94d14596438c2ffcaeeb97da911` (arm64), `18d6cb3c63a9e3578f1ae8607f67c8889bce00df7d7b57b60b282a9947a3bc1a` (x86-64) |
| Tailscale'in üç kaynak dosyası (yalnız okundu) | GitHub, `v1.106.6`, BSD-3 | 0,15 MB | — |

`org.gnome.Platform` ile gelen grafik ve codec eklentileri de aynı yerden, iki mimari için indirildi (yaklaşık 0,3 GB).

## Yeniden koşmak için

```bash
scripts/fetch-tailscale.sh
scripts/m11.py build/out tun
scripts/m115ts.py build/out cookie linux
scripts/mkflatpak.sh
scripts/m115flatpak.py build/out
```
