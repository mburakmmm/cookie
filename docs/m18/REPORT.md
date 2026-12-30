# Ses, pil, küçük eksikler, yeni uygulamalar, parlaklık, Bluetooth ve uyku

Tarih: 2026-12-30. ROADMAP'te M15 ve M18'in öne alınan bölümü (proje sahibinin 2026-12-29 sırası, 2–6. maddeler). Çekirdek kodu bu depoda, masaüstü ve uygulamalar cookie-os'tadır.

**Hepsi QEMU'da ya da taklit aygıtla denendi. Hiçbiri henüz gerçek makinede denenmedi.** Deneme listesi: [ACER_GUNCELLEME.md](../m14/ACER_GUNCELLEME.md).

## Ne var, nasıl sınandı

| Konu | Yapılan | Kanıt |
|---|---|---|
| Ses | HD Audio sürücüsü (`hda`), ALSA arayüzü, çekirdekte 16 programa kadar karıştırma, kontrol merkezi ve Ayarlar | `scripts/m14sound.py`: Alpine'ın değiştirilmemiş `aplay`, `arecord`, `amixer` programları; yanıtlar Linux 6.12 ile karşılaştırıldı |
| Pil, şarj, kapak | ACPI bayt kodu yorumlayıcısı (`kernel/aml`), `acpi` sürücüsü (x86-64) | 934 küçük program ACPICA ile aynı sonucu verdi; `scripts/m14battery.py` |
| exFAT, biçimlendirme | Okuma, yazma, onay sorarak biçimlendirme | Linux 6.12 ile 460 satır farksız; macOS `fsck_exfat` kusur bulmadı |
| Wi-Fi | Gönderirken A-MSDU, Wi-Fi 6 hızları, istasyon bilgisi (`iwx` 0.2.0) | Yalnız ana makinedeki testler; hız ancak gerçek AX200'de ölçülür |
| Parlaklık | ACPI ve AMD Renoir ailesinin yongası (`backlight`) | ACPI: Linux 6.12 ile 151 satır farksız. AMD: yalnız taklit yazmaçlar |
| Uyku | "s2idle": düğme, kapak, süre, menü; tuş, güç düğmesi, kapak, saat ile uyanma | iki mimaride QEMU |
| Bluetooth | Çekirdekte USB taşıması ve HCI; eşleştirme, klavye, fare, kulaklık cookie-os servisinde | çekirdek arayüzü 42 satır farksız; servis Linux 6.12'nin Bluetooth yığınına karşı |
| Uygulamalar | Sistem İzleyici, Takvim, Arşiv, PDF, Müzik, Video; her biri ayrı copkg paketi | VP8 ve VP9 çözücüleri WebM vektörleriyle bit düzeyinde aynı; Opus RFC 8251 vektörlerinden geçti; ZIP, tar, xz, bzip2, zstd |

Masaüstü denemeleri (cookie-os `tests/kernel/desktop.sh`), iki stil ve iki dil:

| Takım | arm64 | x86-64 |
|---|---|---|
| Masaüstü, panel, stil, düzeyler, Wi-Fi, mağaza | 229, hatasız | 241, hatasız |
| Uygulamalar | 66, hatasız (takvim ve müzik ilk koşuda birer hata verdi; tek başına yeniden koşuldu) | 66; ilk koşuda ikisi hata verdi (müzikte duyulan ses, videoda tam ekran): makine yüklüydü, ikisi tek başına yeniden koşulup geçti |
| Bluetooth | 47/47 | 47/47 |

## Olmayanlar

- **Ses:** HDMI, ikiden çok kanal, kodekten başka yongaya bağlı mikrofon (bazı AMD dizüstülerde dahili mikrofon böyledir).
- **Pil:** şarj sınırı ayarı.
- **Parlaklık:** ACPI yolu olmayan Intel ekranlar.
- **Uyku:** S3 ve S4; işlemcinin derin dinlenmesi (uykuda pil Linux'takinden hızlı biter).
- **Bluetooth:** mikrofon, dosya gönderme.
- **Video:** H.264, H.265 ve AAC. Patent lisansı kararı proje sahibinindir. Oynatılanlar: VP8, VP9, Opus, Vorbis, MP3, FLAC, WAV.
- **Wi-Fi:** gönderme hızının neden Ubuntu'nun yarısı olduğu kanıtlanmadı; A-MSDU beklenen nedendir.

## İndirilenler

Koda GPL lisanslı hiçbir kaynak alınmadı; GPL olanlar yalnız test girdisidir. Dosya özetleri `downloads/` dizinindedir; dosyaların kendisi depoda değildir (firmware ve `NOTICE`'ta yazılı olanlar dışında).

| Ne | Kaynak | Lisans | Özetler |
|---|---|---|---|
| Alpine 3.21 `alsa-utils` ve bağımlılıkları (test girdisi) | dl-cdn.alpinelinux.org | GPL/LGPL, yalnız test | `tests/m14/sound/packages.lock`, `packages.amd64.lock` |
| `acpica` 20260408, 3,4 MB (test aracı) | Homebrew | BSD-3/GPL çift | sha256 `a7e2fb29d02e6e6414598a46cf2e72cf289b385491681bd16e43e2bae8310f6f` |
| `iwlwifi` başlıkları, 14 dosya, 0,7 MB | Linux 6.12 | BSD-3 seçeneği | `iwlwifi.txt` |
| AMD ekran yongası başlıkları | Linux 6.12 | MIT | `amd-display.txt` |
| `iwmbtfw` | FreeBSD | BSD-2 | `bluetooth-kernel.txt` |
| `libsbc` | Google | Apache-2.0 | `libsbc-and-more.txt` |
| Intel Bluetooth firmware, 26 dosya, 9,2 MB | linux-firmware 20260309 | Intel, yeniden dağıtılabilir | `firmware-intel-bluetooth.txt` |
| pdf.js (inceleme ve test dosyaları) | GitHub, `7d3ced35021fb72cc6838b9e1629fcd2e76fefdf` | Apache-2.0 | commit |
| `minimp3.h` | GitHub | CC0 | sha256 `5fb296a7…` (`downloads/minimp3.txt`) |
| Vorbis örnekleri (20) | FFmpeg fate-suite | yalnız test | `audio-fate.txt` |
| VP8 vektörleri (17), VP9 vektörleri (217) | WebM projesi / fate-suite | yalnız test | `vp8-vectors.txt`, `vp9-vectors.txt` |
| libvpx 1.15.0, 40 dosya | WebM projesi | BSD-3 | `libvpx.txt` |
| RFC 6386, 6716, 8251 | rfc-editor.org | IETF Trust | `video.txt` |
| Opus vektörleri, 71,2 MB | opus-codec.org | yalnız test | sha256 `6b26a22f9ba87b2b836906a9bb7afec5f8e54d49553b1200382520ee6fedfa55` |
