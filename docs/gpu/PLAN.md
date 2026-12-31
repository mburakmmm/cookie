# Ekran kartı hızlandırma: araştırma ve plan

Tarih: 2026-12-31. Durum: **yalnız araştırma; kod yazılmadı, hiçbir şey denenmedi.** Hedef makine Acer (AMD Ryzen 5 4500U, "Renoir").

## Kısa sonuç

Mümkün ve lisans engeli yok. Ama iki ayrı iştir ve sırası önemlidir:

1. **Ekran motoru:** dış ekran, HDMI sesi, yırtılmasız görüntü. Tek başına işe yarar, 3B'ye bağlı değildir. Önce bu önerilir.
2. **3B çizim motoru:** OpenGL ve Vulkan. Çok daha büyüktür; kernel sürücüsünün yanında Mesa'nın Cookie OS'ye alınmasını gerektirir.

## Bugünkü durum

- Çizimin tamamını işlemci yapar. `kernel/screen`, UEFI'nin bıraktığı görüntü belleğine kopyalar; tek boyut, tek ekran vardır.
- Bu yüzden dış ekran, HDMI sesi, donanım imleci, kipi değiştirme ve OpenGL yoktur. Flatpak'taki 3B programlar da işlemciyle çizer.
- `/dev/dri/card0` vardır (dumb buffer, sayfa çevirme); çizim düğümü (`renderD128`) ve `dma-buf` yoktur.

## Donanımın parçaları

Dosya adları ve boyutları Linux v6.12 `drivers/gpu/drm/amd` ağacından ölçüldü; işin büyüklüğü hakkında kaba bir fikir verir, süre tahmini değildir.

| Parça | Ne için | Linux'taki karşılığı |
|---|---|---|
| DCN 2.1, DMCUB | Ekran motoru ve onun yardımcı işlemcisi | `display/dc` 16,5 MB (bütün nesiller); yalnız `dcn21` klasörü 17 KB, `dcn10` ve `dcn20` üstüne kurulu |
| SMU 12 | Saat ve güç | `renoir_ppt.c` 46 KB, `smu_v12_0.c` 12 KB |
| PSP 12 | Firmware'i doğrulayıp yükler | `amdgpu_psp.c` 111 KB, `psp_v12_0.c` 11 KB |
| GMC 9, VM | Ekran kartının sayfa tabloları | `gmc_v9_0.c` 68 KB, `amdgpu_vm*.c` 119 KB |
| GFX 9 | 3B ve hesap | `gfx_v9_0.c` 261 KB |
| SDMA 4 | Kopyalama | `sdma_v4_0.c` 88 KB |
| VCN 2 | Video çözme | `vcn_v2_0.c` 69 KB |

Ağacın 486 MB'ının 450 MB'ı yazmaç tanımıdır. Cookie'ye yalnız kullanılan yazmaçlar elle alınır (`amdmic` sürücüsünde yapıldığı gibi).

## Lisans

- **amdgpu:** bakılan dokuz dosya (yukarıdaki çekirdek parçalar) MIT türü izinli. DRM ortak kodundan bakılanlar da öyle; `ttm_bo.c` "GPL-2.0 OR MIT". Ağacın tamamı bakılmadı: kaynak alınacak her dosyanın başlığı tek tek denetlenmeli. Kod Go ile yeniden yazılır, telif bildirimi `THIRD_PARTY` kayıtlarına girer.
- **Firmware:** 12 `renoir_*.bin` dosyası, toplam 1,4 MB. `LICENSE.amdgpu` değiştirilmemiş ikili dağıtıma izin verir. Wi-Fi firmware'i gibi ayrı bir copkg paketi olur.
- **Mesa:** çekirdek kütüphane MIT; başka lisanslı parçaları paketlenirken listelenir. Kullanıcı alanında çalışır, kernel'deki "CGO yok" kuralına dokunmaz.

## Aşamalar

Her aşama kendi başına yayımlanabilir; hiçbiri sonrakine söz vermez.

### G1. Ekran motoru

| Adım | Kabul ölçütü |
|---|---|
| G1.1 Yalnız okuma: PCI aygıtı, hangi boru hattı açık, EDID | Acer'da panelin EDID'i ve açık kip doğru okunur; ekrana dokunulmaz |
| G1.2 Var olan kipte arabellek çevirme ve donanım imleci | Yırtılma yok; `kernel/screen` geri dönüş yolu olarak kalır |
| G1.3 HDMI takılmasını görmek, dış ekranda kip kurmak | Dış ekranda masaüstü; çıkarınca dahili ekran etkilenmez |
| G1.4 HDMI sesi | Ekranın hoparlöründen ses; `hda` sürücüsünün ikinci kartı |
| G1.5 Masaüstünde ekran düzeni | Ayarlar'da iki ekran, Klasik ve Modern, Türkçe ve İngilizce |

G1.3'ün zor yanı kablonun fiziksel katmanı ve saatlerdir: DMCUB firmware'i, VBIOS'taki komut tabloları ve SMU ile konuşmak gerekir.

### G2. Belleği ve kuyrukları ayağa kaldırmak

PSP ile firmware yükleme, sayfa tabloları, kesmeler, SDMA ile bir kopya, GFX ile bir işaret (fence) yazdırma. Kabul: 24 saat kopya ve doğrulama; kasıtlı bozuk komutta kart sıfırlanır, sistem ayakta kalır.

### G3. Linux arayüzü

`renderD128`, amdgpu ioctl'leri (GEM_CREATE, GEM_MMAP, CTX, BO_LIST, CS, INFO, GEM_VA, WAIT_CS, FENCE_TO_HANDLE ve ötekiler), `drm_syncobj`, `dma-buf` paylaşımı, libdrm'in okuduğu sysfs dosyaları. Kabul: aynı test programı Linux 6.12'de ve Cookie'de aynı Acer'da aynı sonucu verir. Bunlar var olan Linux arayüzüdür; yeni syscall gerekmez.

### G4. Mesa ve masaüstü

`cookie-mesa` paketi (radeonsi, RADV), compositor'da `linux-dmabuf`, compositor'un isteğe bağlı olarak kartla çizmesi, Flatpak'a düğümün izinle verilmesi. Kabul: Mesa'nın kendi testlerinden seçilmiş bir küme; kart yoksa bugünkü yazılımla çizim aynen sürer.

### G5. Video çözme

VCN. H.264/H.265 için patent kararı proje sahibinindir; o karar olmadan başlanmaz.

## Test sorunu

- Bu Mac'teki QEMU'da yalnız 2B `virtio-gpu` aygıtı var, hızlandırmalı (`-gl`) türü yok. QEMU belgesindeki gereksinimler de Linux ev sahibi içindir. Yani 3B yolu burada denenemez.
- amdgpu'nun kendisi QEMU'da hiç yoktur. G1 ve G2 yalnız Acer'da denenebilir: tek seferlik deneme çekirdeği, kararan ekranda bekçi ya da elle kapatma. **Her adımda birinin ekrana bakması gerekir.**
- Donanımsız denenebilecekler: EDID çözümü, sayfa tablosu yazımı, komut denetimi, ioctl sınırları (birim testi ve fuzz).

## Güvenlik

- Kart belleğe kendi başına erişir. Cookie bir IOMMU sürmüyor; süreçleri birbirinden ayıran tek şey kernel'in yazdığı kart sayfa tablolarıdır. Bu yüzden kullanıcı kart adresi seçer ama fiziksel adresi hiçbir zaman göremez ve veremez.
- Komut arabellekleri kullanıcıdan gelir: yalnız kendi sanal alanında, ayrıcalıksız kuyrukta çalışır. Takılan iş zaman aşımıyla sıfırlanır.
- Bir sürece verilen kart belleği önce sıfırlanır; aksi hâlde başka sürecin görüntüsü okunabilir.

## Seçenekler ve öneri

| Seçenek | Kazanç | Bedel |
|---|---|---|
| A. Hiçbir şey yapmamak | Risk yok | Dış ekran ve HDMI sesi olmaz |
| **B. Yalnız G1 (önerilen ilk iş)** | Dış ekran, HDMI sesi, yırtılmasız görüntü | Acer başında denemeler; Intel'de ayrı sürücü ister |
| C. G1–G4 | OpenGL ve Vulkan, oyun ve 3B programlar | Projenin bugüne kadarki en büyük sürücüsü ve C/C++ ile yazılmış Mesa'nın bakımı |

Öneri: B'ye G1.1 ile başlamak. Ekrana dokunmayan okuma adımı, işin geri kalanının ne kadar zor olduğunu ucuza gösterir. C'ye G1 bitince karar verilir.

## Proje sahibinin kararı gerekenler

1. G1'e başlanıp başlanmayacağı ve denemelerde Acer başında kimin olacağı.
2. Mesa'nın (C/C++, kullanıcı alanı) Cookie OS paketleri arasına girmesi.
3. Video kodekleri.

## Kaynaklar

- Linux v6.12 ağacı, `drivers/gpu/drm/amd` ve `include/uapi/drm/amdgpu_drm.h`: https://github.com/torvalds/linux/tree/v6.12/drivers/gpu/drm/amd
- Ekran motoru: https://docs.kernel.org/gpu/amdgpu/display/dcn-overview.html
- Çizim düğümleri: https://docs.kernel.org/gpu/drm-uapi.html
- QEMU virtio-gpu: https://www.qemu.org/docs/master/system/devices/virtio/virtio-gpu.html
- Mesa lisansı: https://docs.mesa3d.org/license.html
- linux-firmware `WHENCE` ve `LICENSE.amdgpu`, commit `9a2a3333228a`: https://gitlab.com/kernel-firmware/linux-firmware

Boyutu okunan firmware dosyaları indirilmedi. İndirilen metinler (`build/gpu`, depoya girmez) 1,5 MB'tan azdır.
