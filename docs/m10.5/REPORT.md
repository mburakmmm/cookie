# M10.5: Yayın deposu, Cookie App Store ve kurulum: mühendislik raporu

```text
Milestone / date: M10.5 / 2026-12-26 (temel: M10)
Toolchain:        go1.27.5 resmi arşiv, GOROOT byte-identical; runtime fork/patch yok
Çekirdek:         0.1.6 (imza ve yayım proje sahibini bekliyor)
Cookie OS:        cookie-os deposu, yalnızca yerelde; Go standart kütüphanesi, dış bağımlılık yok
QEMU / profiles:  virt; virtio-mmio ve virtio-pci; masaüstü, mağaza ve kurulum yalnızca HVF
Linux reference:  6.12
Exit condition:   yerel PASS (bölüm 4). Masaüstü, mağaza ve kurulum yalnızca HVF; açık kalanlar bölüm 5.
```

## 1. Ne yapıldı

**Çekirdek (0.1.6)**

- **VirtIO PCI üzerinde:** virtio-mmio sunmayan sanal makineler için. Yalnızca ECAM ve INTx; MSI ve köprü yok.
- **Canlı sistem:** EFI parçası sıkıştırılmış kök dosya sistemini çekirdeğin geldiği birimden okur, çekirdek bellekte açar.
- **Blok aygıtına yazma ve `BLKRRPART`:** kurulum için. Üstünde bağlı dosya sistemi olan aygıt yazmaya açılmaz.
- **`splice` ve `tee`.**
- **İki eski hata:** bekleyen TCP programı işlemciyi meşgul tutuyordu; rastgele sayı aygıtı gecikince çekirdek duruyordu. 0.1.5'e kadar bütün sürümler etkilenir.

**Cookie OS**

- **Depo:** Mac mini'de sürekli çalışır, `copkg.2mtechnology.org` adresinden Cloudflare tüneliyle okunur. Belirteçli yayın tarafı dışarıya kapalıdır.
- **Bağımsız paketler:** masaüstü on ayrı pakete bölündü. Hesap makinesi, resim görüntüleyici ve mayın tarlası eklendi.
- **Cookie App Store:** arama, ayrıntı, kurma, kaldırma, güncelleme (çekirdek dahil), geri alma, kanal seçimi.
- **Kanallar ve anahtar değişimi:** istemcide ve sunucuda.
- **Canlı ISO ve kurulum sihirbazı:** tek dosya hem CD hem disk imajı; bölümleme ve biçimlendirme kendi kodumuz.
- **Kök sertifikaları:** Mozilla listesi (curl.se, 2026-12-03) paket olarak; depoya HTTPS ile erişilir. Paketlerin doğruluğu yine imzalı indekse dayanır.
- **UTM:** `image/utm.sh` doğru ayarlı sanal makineyi üretir.
- **Toplu yayın:** bütün paketler tek imzayla.

## 2. Çıkış koşulları ve kanıt

| Koşul | Durum | Kanıt |
|---|---|---|
| ISO'dan sihirbazla boş diske kurulum, yeniden açılış, giriş | geçti | [disk seçimi](evidence/install-04-disk.png), [onay](evidence/install-06-confirm.png), [bitiş](evidence/install-08-installed.png), [kurulu sistem](evidence/install-10-desktop.png) |
| App Store: kurma, güncelleme, geri alma, kaldırma | geçti, **yerel test deposuyla** | [liste](evidence/store-01-discover.png), [güncellemeler](evidence/store-09-updates.png), [geri alma](evidence/store-13-go-back.png) |
| Aynısı gerçek depodan (`copkg.2mtechnology.org`, `testing`) | geçti | [güncellemeler](evidence/published-02-updates.png), [kurulan oyun](evidence/published-04-installed.png), [geri alma](evidence/published-05-back.png) |
| Çekirdek güncellemesi | geçti | 0.1.5'ten 0.1.6 paketine; App Store'dan [çekirdek](evidence/store-16-kernel.png) |
| Kesinti | geçti | çekirdek yazılırken ve onaylanırken güç kesintileri; paket güncellemesi ortasında kesinti |
| Bozuk paket | geçti | değiştirilmiş, sahte, eski ve yarım veri reddedilir |
| Yetkisiz kullanıcı | geçti | başka hesap ve yanlış parola reddedilir |

## 3. Linux ile karşılaştırma

`tests/m10/abi`, HVF, 2 CPU: 250 satır, 3 ekran, **0 fark**. Yeni bölümler: `splice`/`tee`, blok aygıtına yazma, bölüm tablosunu yeniden okuma, kökü yeniden bağlama.

## 4. Koşular

Hepsi 2026-12-26'da:

| Takım | Profil | Sonuç |
|---|---|---|
| `make quick` | TCG ağırlıklı | 11 takım PASS, 431 s |
| Uçtan uca: depo, bozuk paket, dört kesinti, geri alma, çekirdek 0.1.6 ve geri | TCG | geçti |
| Çekirdek 0.1.5'ten 0.1.6'ya, güç kesintileriyle | HVF | geçti |
| Masaüstü | HVF | 48/48 |
| App Store (yerel test deposu) | HVF | 23/23 |
| ISO'dan kurulum, CD olarak PCI üzerinde | HVF | 20/20 |
| Yayımlanmış ilk paketlerden ikinci yayına: `cookie-store` 0.1.0 → 0.1.1 ([resim](evidence/published2-02-updates.png)) | HVF | 16/16 |
| App Store gerçek depoyla: 8 paket ve çekirdek 0.1.5 → 0.1.6, kurma, kaldırma, geri alma | HVF | 16/16 |
| Gerçek sunucuya HTTPS; sertifikasız ret | HVF | 4/4 |
| UTM 5.0.9: canlı açılış, kurulum, diskten açılış, ağ | HVF, elle | çalıştı |

`make full` bu fazda koşmadı.

## 5. Açık kalanlar

- **`cookie-store` 0.1.0 kusuru:** kendi güncellemesinden sonra servis yeniden başlarken hata gösterir; "Try again" ya da pencereyi yeniden açmak geçirir. 0.1.1 düzeltir.
- **Eski paketlerin çoğu testte üretildi:** gerçek iki sürümü olan tek uygulama paketi `cookie-store`. Sekiz paketlik denemede sistem, bugünkü kaynaktan 0.0.9 numarasıyla paketlenmiş programlarla başladı; çekirdek ise gerçek 0.1.5'ti.
- **Yedek imza anahtarı:** yazılımı hazır, anahtar üretilmedi. Şu an tek anahtar kaybolursa kurulu sistemler yeni yayın alamaz.
- **CI:** masaüstü, mağaza ve kurulum CI'da koşmaz (cookie-os orada yok, SKIP yazar).

## 6. Sınırlar

- Mağaza, masaüstü ve kurulum TCG'de değil **yalnızca HVF'te** koştu.
- Çekirdek aygıt ağacı ve GICv3 ister, ACPI bilmez: UTM'nin varsayılan ayarlarıyla (hazır makine dosyası dışında), Parallels'ta ve VMware'de açılması beklenmemelidir; denenmedi. Gerçek donanım da denenmedi.
- Kurulum diskin tamamını siler; yanına kurulum ve şifreleme yok. Arayüz İngilizce.
- Kurulum sırasında güç kesintisi denenmedi.
- Depo tek makinede, yedeği aynı diskte. Mac mini'nin yeniden başlaması ve elektrik kesintisi denenmedi.
- Mağazada yalnızca kendi programlarımız var.

## 7. Yeniden üretme

cookie-os bu deponun yanında durmalı ve paketleri derlenmiş olmalı.

```bash
ACCEL=hvf CPU=host SMP=2 BUS=pci ../cookie-os/tests/kernel/install.sh OUTDIR cd
```

```bash
scripts/test-m10.sh
```
