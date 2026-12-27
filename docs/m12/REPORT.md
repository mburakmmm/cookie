# M12: x86-64 portu: mühendislik raporu

```text
Milestone / date: M12 / 2026-12-27 (temel: M10.5, ceb3a66)
Toolchain:        go1.27.5 resmi arşiv, GOROOT byte-identical; runtime fork/patch yok
Çekirdek:         0.1.7 (imzalı; paketler depoda. x86-64 kilit hatası nedeniyle yerini 0.1.8 alır, docs/m13/REPORT.md)
Cookie OS:        cookie-os deposu, yalnızca yerelde
QEMU / profiles:  q35, UEFI (OVMF), virtio-pci, TCG = kanıt; KVM = geri bildirim
Linux reference:  6.12 amd64 (Debian çekirdek paketi)
Exit condition:   KOŞULLU: işlevler geçti; tam takım iki mimaride 11'de 9, kalanlar
                  düzeltmeden sonra gate ile kapandı (proje sahibinin kararı, bölüm 5)
```

Tasarım: [ADR-0009](../adr/0009-x86-64-runtime-domain.md).

## 1. Ne yapıldı

**Çekirdek**

- **Stok Go runtime'ı ring 0'da:** UEFI stub'ı, sayfalama, IDT/IST, APIC ve zamanlayıcı, 1/2/4 CPU, sinyaller, preemption. ARM64'teki M00–M02 takımları aynı betiklerle koşar (`ARCH=amd64`).
- **Programlar ring 3'te:** amd64 sistem çağrı tablosu, sinyal çerçevesi, FS/GS, XSAVE (AVX dahil), vDSO. x86-64'e özgü eski çağrılar yeni biçimlerine çevrilir; ikinci bir uygulama yoktur.
- **Aygıtlar:** VirtIO PCI, MSI-X ile: disk, ağ, ekran, girdi, rastgele sayı. ext4, efivarfs ve A/B güncelleme ortak koddur.
- **Ayrım:** mimariye özgü kod `_arm64` ve `_amd64` dosyalarında.

**Cookie OS**

- **Paketler:** bütün tarifler iki mimari için derlenir. amd64 paketleri aynı yalıtılmış derleme makinesinde çapraz derlenir.
- **Canlı ISO, kurulum sihirbazı, App Store:** aynı kod. `run-cookie-os.sh`, ISO'nun adından mimariyi anlar.
- **Depo:** her kanalın her mimari için ayrı imzalı dizini vardır (`testing/arm64`, `testing/amd64`).

## 2. Portun ortaya çıkardığı hatalar

| Hata | Etki | Durum |
|---|---|---|
| Sinyalle kesilen `splice`/`tee` yanlış argümanla yeniden başlıyordu | iki mimari, 0.1.6'da var | düzeltildi |
| Süreç belleğine kopyalama, TLB temizliğinden önce diğer CPU'lara duyurulmuyordu | x86-64 | düzeltildi |
| `statx` bağ sayısını ARM64 yapı konumundan okuyordu | x86-64 | düzeltildi |
| Bir kez `MAP_SHARED` eşlenen dosyanın bütün sayfaları her 5 saniyede yeniden diske yazılıyordu (salt okunur eşlemede ve eşleme kalktıktan sonra da) | iki mimari, önceki bütün sürümler | düzeltildi |
| VirtIO bekleme döngüsü ARM64 `futex` numarasını kullanıyordu | x86-64 | düzeltildi |

### QEMU'nun hatası: boş sayfada `cccccccc`

Yoğun denemelerde çekirdek birkaç kez durdu: boş bir sayfanın ilk 4 baytı `cc cc cc cc` olmuştu. Neden Cookie değil, **QEMU'nun x86 emülasyonu**. 80 bitlik x87 yazması sayfa sınırını aşınca kalan baytlar fiziksel olarak bitişik, başkasına ait sayfaya gidiyor.

- Değiştirilmemiş Linux 6.12'de, Cookie olmadan yinelendi: 10 durumun 7'si bozuk. İki QEMU sürümünde aynı (11.2.0 ve 10.2.1).
- KVM'de (gerçek işlemci) 10 durumun 10'u doğru.
- Kanıt programı ve ayrıntı: [qemu-x87](qemu-x87/README.md).

Sonuç: x86-64 TCG koşularında, seyrek olarak, `0x00000000cccccccc` içeren bir çekirdek durması bu hatadan gelebilir. Çekirdekte önlem yok; boş sayfaların denetimi sorunu gizlemek yerine görünür kılıyor. QEMU geliştiricilerine bildirilmedi.

## 3. Çıkış koşulları ve kanıt

| Koşul | Durum | Kanıt |
|---|---|---|
| ISO'dan boş diske kurulum, yeniden açılış, oturum | geçti | [disk](evidence/install-04-disk.png), [onay](evidence/install-06-confirm.png), [bitiş](evidence/install-08-installed.png), [kurulu sistem](evidence/install-10-desktop.png) |
| App Store: kurma, güncelleme, geri alma, kaldırma | geçti, **yerel test deposuyla** | [liste](evidence/store-01-discover.png), [güncellendi](evidence/store-11-updated.png), [geri alma](evidence/store-13-go-back.png) |
| Çekirdek güncellemesi | geçti | [App Store'da](evidence/store-17-kernel-ready.png) |
| Güç kesintisi | geçti | çekirdek yazılırken ve onaylanırken, paket güncellemesi ortasında |
| Masaüstü ve değiştirilmemiş Wayland programları | geçti | [masaüstü](evidence/desktop-02-desktop.png), [weston-terminal](evidence/wayland-03-weston-terminal.png) |

## 4. Linux ile karşılaştırma

Aynı testler Linux 6.12 amd64'te de koşar ve satır satır karşılaştırılır (düzeltilmiş çekirdek, TCG, `gate`):

| Takım | Karşılaştırılan | Fark |
|---|---|---|
| M03 sistem çağrıları | 238 satır | 0 |
| M05 dinamik programlar | 69 satır | 0 |
| M06 disk ve ağ | 202 satır | 0 |
| M07 Alpine | 327 satır, OpenRC 28 satır | 0 |
| M08 vfat, efivarfs, watchdog | 1.418 satır | 0 |
| M09 Debian 13 (Bash, Python, Git, curl, SQLite, GCC) | CPU sayısı başına 422 satır | 0 |
| M10 ekran ve girdi | 251 satır, 3 ekran | 0 |
| M09 Debian'ın Go araçları (ayrı koşu) | 15 satır | 0; x86-64 TCG'de 600 s sınırına **sığmadı**, 1500 s sınırla geçti |
| M07H Alpine sağlamlık | 17 senaryo | 0 (iki açılış, 29 + 229 satır) |

## 5. Koşular

**Tam takım iki mimaride de tümüyle PASS değildir.** Her birinde 11 takımın 9'u geçti; M08 ve M09 düştü. Nedenler giderildikten sonra proje sahibinin kararıyla (2026-12-27) tam takım yinelenmedi, düzeltilmiş çekirdekle `gate` koşuldu.

| Takım | ARM64 tam | ARM64 `gate` | x86-64 tam | x86-64 `gate` |
|---|---|---|---|---|
| M00–M07 | PASS | PASS | PASS | PASS |
| M08 | FAIL, yeniden 27/27 | PASS 27/27 | FAIL | PASS 27/27 |
| M09 | FAIL (yalnız Go) | PASS | FAIL (yalnız Go) | PASS |
| M10 | PASS | PASS | PASS | PASS |
| Süre | 63 dk | 23 dk | 72 dk | 39,5 dk |

- **M08, ARM64:** takım koşarken depoya commit atıldı; paketleme testi, son commit'ten derlenmemiş çekirdeği doğru olarak reddetti. Yeniden derlenince geçti.
- **M08, x86-64:** test betiği macOS'a özgü bir komut kullanıyordu, takım başlamadan durdu. Betikler Linux'ta da çalışır hale getirildi.
- **M09:** Go araçlarıyla derleme 4 işlemcide 600 s sınırını aştı. Bir nedeni bölüm 2'deki yazma hatasıydı (721 bin yazma 28 bine indi). M12'den önceki çekirdek de aynı testte sınırı aşıyordu. `gate` bu testi emülasyonda içermez; ayrı koşuldu (bölüm 4 ve 6).
- `gate`te M00–M02 `quick` derinliğindedir: `gate` bu takımları yalnız ilgili kod değişince derin koşar. Son çekirdekte 10 dakikalık dayanıklılık testi koşmadı; önceki çekirdekte iki mimaride de geçti.
- **Makineler:** ARM64 Apple Silicon Mac'te; x86-64 takımları bir x86-64 Linux makinesinde (WSL2), TCG ile. İki makinede clang sürümü farklıdır (23 ve 21), çekirdek dosyaları bu yüzden bayt bayt aynı değildir (olası neden, doğrulanmadı).
- **Koşmayanlar:** x86-64'te HVF bölümleri (donanım yok). Masaüstü bölümü Linux makinesinde atlandı, Mac'te TCG ile ayrı koştu.

Cookie OS, x86-64, TCG, düzeltilmiş çekirdek:

| Takım | Sonuç |
|---|---|
| Masaüstü | 48 denetim, 0 hata |
| App Store | 23 denetim, 0 hata |
| Kurulum | 20 denetim, 0 hata |
| Son ISO'nun kendisinden kurulum | 20 denetim, 0 hata |
| Debian'ın Wayland programları | 20 denetim, 0 hata |
| Paket işlemleri ve güç kesintisi | PASS |
| Çekirdek güncellemesi ve güç kesintisi | PASS |

Ham çıktılar: [evidence/runs](evidence/runs).

Önceki koşuların ham günlükleri geliştirme makinesinin 2026-12-27'deki yeniden başlamasında kayboldu; tablodaki sonuçlar yeniden koşulan takımlarındır.

## 6. Açık kalanlar

- **Hız:** Go araçlarıyla derleme, 4 işlemcide TCG'de ARM64'te 543 s (Linux 149 s). x86-64'te daha kötü: TCG'de 1108 s (Linux 154 s), gerçek işlemcide (KVM) 150 s (Linux 9 s). Sonuçlar Linux'la aynı, süreler değil. Kalan farkın nedeni araştırılmadı, M13'ün ilk işi.
- **QEMU hatası** (bölüm 2) TCG koşularında kalır; QEMU düzeltene kadar tek kesin çözüm gerçek işlemcide (KVM) koşmaktır.
- **A/B testi:** amd64'te daha eski yayımlanmış sürüm olmadığı için "eski" ve "yeni" çekirdek aynı kaynaktan, farklı numarayla üretildi.
- **Sunucu:** Mac mini'deki depo güncellendi; iki mimarinin paketleri yayında.

## 7. Sınırlar

- Yalnızca UEFI'li ve VirtIO aygıtlı sanal makineler. Gerçek bilgisayar denenmedi ve beklenmemelidir (AHCI, NVMe, USB, gerçek ekran kartı sürücüsü yok).
- Gerçek işlemcide (KVM) yalnızca bir Intel modeli denendi (12. nesil Core i5). Kodda işlemci markasına bakan bir yer yok, özellikler CPUID ile seçilir; AMD'de denenmedi.
- KPTI ve diğer spekülasyon önlemleri yok: etkilenen eski işlemcilerde bir program çekirdek belleğini okuyabilir.
- 32 bit programlar çalışmaz (`ENOEXEC`).
- Kanıt TCG'dendir. KVM yalnızca geri bildirim için kullanıldı. TCG SIMD kayan nokta istisnası (#XM) üretmez, o yol TCG'de sınanamaz.
- `image/run.sh` ve `image/utm.sh` yalnızca ARM64; x86-64 için `run-cookie-os.sh`.
