# M10: Cookie Desktop: mühendislik raporu

```text
Milestone / date: M10 / 2026-12-26 (temel: M09, 0e176fc)
Toolchain:        go1.27.5 resmi arşiv, GOROOT byte-identical; runtime fork/patch yok
Çekirdek arayüzü: Linux DRM/KMS (dumb buffer, yazılımla çizim) ve evdev; yeni syscall yok
Masaüstü:         cookie-os deposu (şimdilik yalnızca yerelde), Go standart kütüphanesi, dış bağımlılık yok
QEMU / profiles:  virt, virtio-gpu, virtio-keyboard, virtio-tablet; TCG referans, HVF ayrı etiketli
Linux reference:  6.12 (Debian çekirdek paketi, virtio_gpu ve evdev modülleriyle), aynı program, aynı aygıtlar
Exit condition:   yerel PASS (bölüm 5). CI masaüstünü koşmaz: cookie-os ve paketler orada yok, SKIP yazar.
```

## 1. Ne yapıldı

**Çekirdek**

- **VirtIO GPU ve girdi sürücüleri** (`kernel/virtio/gpu.go`, `input.go`), Go ile.
- **`/dev/dri/card0`:** kip okuma ve ayarlama, dumb buffer, `mmap`, framebuffer, sayfa çevirme ve olayları, DIRTYFB, master hakkı.
- **`/dev/input/eventN`:** olay okuma, yetenek ve durum sorguları, `EVIOCGRAB`, `EVIOCREVOKE`.
- **Masaüstünün ortaya çıkardığı hatalar:** `/proc/self/exe` `fork` sonrasında kayboluyordu; `wait4` ve `waitid` `__WCLONE` ile yanlış davranıp zombi bırakıyordu; her `devtmpfs` bağlaması ayrı bir kopyaydı, Linux'ta tektir. Üçü de düzeltildi ve Linux karşılaştırmasına eklendi.

**Masaüstü** (tek program: `/usr/bin/cookie-desktop`)

- **Oturum yöneticisi** (root): aygıtları açar ve yetkisiz compositor'a dosya tanımlayıcısı olarak verir. Giriş ekranı kendi kullanıcısıyla (uid 990), masaüstü oturum açan kullanıcıyla çalışır. Oturum bitince aygıt erişimi geri alınır, oturumun süreçleri kapatılır, `/run/user/UID` silinir.
- **Compositor:** Wayland çekirdeği (`wl_compositor` 4, `wl_shm`, `wl_seat` 5, `wl_output` 3, `xdg_wm_base` 2, `wl_data_device_manager` 3).
- **Uygulamalar:** terminal, dosya yöneticisi, ayarlar, metin düzenleyici. Hepsi sıradan Wayland istemcisidir.
- **Paket:** `cookie-desktop`, copkg ile kurulur; `desktop.service` yalnızca `/dev/dri/card0` varsa başlar.

## 2. Çıkış koşulları ve kanıt

Masaüstü resimleri tam takımın TCG koşusundan ([evidence/](evidence/)). Test, sonuçları resimden değil sistemden okur: süreç listesi, dosyalar, compositor'ın durum soketi.

| Koşul | Kanıt |
|---|---|
| copkg paketi olarak kurulum | konukta HTTP deposundan `copkg install cookie-desktop`, sonra UEFI ile yeniden açılış |
| Grafik oturum açma | [ilk hesap](evidence/01-first-start.png), [yanlış parola](evidence/18-wrong-password.png) |
| Masaüstü ve başlatıcı | [masaüstü](evidence/02-desktop.png), [başlatıcı](evidence/03-launcher.png) |
| Pencere taşıma, boyutlandırma, büyütme | [taşıma](evidence/05-window-moved.png), [boyut](evidence/06-window-resized.png), [tam ekran](evidence/07-window-maximized.png) |
| Pencere kapatma | düğme ve Alt+F4; pencere ve süreç gider |
| Terminal | [terminal](evidence/04-terminal.png): kabuk oturum açan kullanıcının |
| Dosya yöneticisi | [klasör](evidence/08-files.png), [kopyalama](evidence/09-files-copy.png), [silme](evidence/10-files-delete.png) |
| Metin düzenleyici, pano | [düzenleyici](evidence/11-text.png) |
| Ayarlar | [koyu tema](evidence/12-settings-dark.png), [Türkçe klavye](evidence/13-settings-keyboard.png), [1024×768](evidence/14-display-1024x768.png) |
| Uygulama çöker | [bildirim](evidence/15-program-crashed.png); diğer pencereler kalır |
| Uygulama yanıt vermez | [algılanır](evidence/16-program-hangs.png), zorla kapatılabilir |
| Compositor çöker | [giriş ekranına dönüş](evidence/17-compositor-crashed.png); `boot_id` aynı, yani çekirdek yeniden başlamadı |
| Temiz oturum kapatma | [onay](evidence/20-logout.png), [kaydedilmemiş metin](evidence/21-logout-unsaved.png), [sonrası](evidence/22-after-logout.png); süreç kalmaz |
| Kapatma | `e2fsck` temiz |

## 3. Linux ile karşılaştırma

`tests/m10/abi` aynı programı iki çekirdekte koşar: DRM ve evdev çağrılarının sonuçları ve hataları, yetki kuralları, `/proc/self/exe`, `devtmpfs`; ayrıca ekranın üç görüntüsü piksel piksel. Sonuç: 192 satır, 3 ekran, **0 fark** (TCG'de 1, 2 ve 4 CPU).

Masaüstünün kendisinin Linux karşılığı yoktur; o yüzden karşılaştırılmadı.

## 4. Bize ait olmayan Wayland programları

Protokolün iki ucu da bizim olunca aynı yanlış anlama iki tarafta da kalabilir. Bu yüzden Debian 13'ün değiştirilmemiş programları (libwayland, libxkbcommon, cairo) compositor'ımızda çalıştırıldı. Yalnızca test girdisidir; kilit: `tests/m10/packages.lock` (55 paket, 14 MB).

| Program | Doğrulanan |
|---|---|
| `wayland-info` | bütün arayüzler, ekran, klavye, işaretçi, piksel biçimleri |
| `weston-simple-shm` | animasyon, kapanış |
| `weston-flower` | kendi isteğiyle taşınma ([resim](evidence/02-flower.png)) |
| `weston-terminal` | klavye, büyütme, çıkış ([resim](evidence/03-weston-terminal.png)) |
| `weston-eventdemo` | düğme ve tuş olayları, Alt+F4 |

Hiçbirinde protokol hatası olmadı. Bu test **yalnızca HVF'te** koştu.

## 5. Koşular

Hepsi 2026-12-26'da, aynı kodla (`1590c5d`):

| Takım | Sonuç | Süre |
|---|---|---|
| `make dev` (HVF) | 11 takım PASS | 86 s |
| `make quick` (TCG ağırlıklı) | 11 takım PASS | 359 s |
| `make full` (sırayla) | 11 takım PASS, atlanan yok | 3703 s |

Tam takımın M10 bölümü:

| Test | Profil | Sonuç |
|---|---|---|
| Linux karşılaştırması | TCG, 1, 2 ve 4 CPU | 192 satır, 3 ekran, 0 fark |
| Masaüstü | TCG, 2 CPU | 48/48 denetim, 237 s |
| Masaüstü | HVF | 48/48 denetim, 62 s |
| Debian'ın Wayland programları | **yalnızca HVF** | 20/20 denetim, 21 s |

Bu sonuca ilk denemede varılmadı. Önceki koşularda çıkan kırmızılar ve düzeltmeleri:

- **FAT (çekirdek hatası):** yeniden adlandırma ortasında güç kesilince iki ad aynı kümeleri gösteriyordu; yeniden deneme bunları serbest bırakıyor ve birim duruyordu. Test artık güncellemeyi her kesinti noktasından sonra yeniden koşuyor.
- **M02 bellek testi (test hatası):** seyrek örnekleme çöp toplayıcının anlık tepesini sızıntı sayıyordu. Artık taban karşılaştırılıyor; kasıtlı bir sızıntıyı yakaladığı denendi.
- **M08 hata testi (test hatası):** arka plandaki yazma, sayılan yazmayı kaydırıyordu. `dirty_writeback_centisecs` eklendi, test bunu kapatıyor.
- **M09 (test hatası):** `abi.c` sinyali geç yok sayıyordu; Linux'taki test diski artakalan süreçler yüzünden temiz kapanmıyordu.

## 6. Sınırlar

**Çekirdek**

- Yalnızca eski KMS arayüzü: atomic, universal plane, imleç düzlemi, PRIME ve syncobj yok.
- Yalnızca 32 bit XRGB ve ARGB, tek ekran; ekran takıp çıkarma ve QEMU penceresini boyutlandırma izlenmez.
- Titreşim (force feedback) yok; `/sys/class/drm` ve `/sys/class/input` yok. libudev/libinput kullanan programlar aygıt bulamaz.
- Arabelleğinden büyük framebuffer `EINVAL` alır; Linux'un virtio_gpu'su kabul edip reddi sunucuya bırakır. Bilinçli fark.
- GPU hızlandırması yok.

**Masaüstü**

- Yalnızca ölçek 1; alt yüzeyler (subsurface) ve sürükle-bırak yok. Pano yalnızca metin taşır.
- Yazı tipi Latin alfabesini ve Türkçeyi kapsar; Çince, Japonca, Korece ve sağdan sola yazı yok.
- XWayland yok: X11 programları çalışmaz. GTK ve Qt uygulamaları denenmedi.
- Ses, ağ ayarı, ekran kilidi, çoklu oturum ve erişilebilirlik araçları yok.
- Bu sonuç "Wayland destekleniyor" demek değildir; yukarıdaki istemciler doğrulandı.
- Gerçek donanımda denenmedi, yalnızca QEMU.
- `cookie-desktop` tarifinin kaynağı henüz sabitlenmedi; paket yayımlanmadan önce sabitlenmeli.

## 7. Yeniden üretme

cookie-os bu deponun yanında durmalı ve paketleri derlenmiş olmalı.

```bash
scripts/test-m10.sh
```
