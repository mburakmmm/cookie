# M08 (dilim 1): Kernel release ve bağımsız kök boot: mühendislik raporu

```text
Milestone / date: M08 dilim 1 / 2026-12-23 (temel: M07R, bd112cc)
Toolchain:        go1.27.5 resmi arşiv, GOROOT byte-identical; runtime fork/patch yok
QEMU / profile:   11.2.0; virt, gic-version=3, -cpu max, TCG -smp 2, virtio-blk + virtio-net
Karar:            proje sahibi: "ince taneli kilitler release e girsin m08 e başla"
Exit condition:   ROADMAP M08 (bu dilim: "Kernel independently bootable with non-Cookie
                  rootfs", imzalı kernel artifact'ı + manifest; kalanlar §5)
```

## 1. Sonuç

| Kalem | Durum | Kanıt |
|---|---|---|
| İnce taneli kilitler, faz 2 (disk G/Ç'si `k.mu` dışında) release'e girdi | **PASS** | §2, `evidence/m07h-lock2.txt`, `evidence/ext4crash-lock2.txt` |
| Kernel, Cookie'ye ait olmayan bir kökten (Alpine 3.21 ext4) initramfs olmadan boot ediyor | **PASS**: GPT diskinde `root=PARTUUID=…`; iki boot (kurulum, kalıcılık) 10/10 senaryo, her boot sonrası bölüm e2fsck temiz | `evidence/summary.txt`, `evidence/boot2-serial.txt`, `evidence/b*.fsck` |
| Var olmayan kök açıkça raporlanıyor | **PASS**: `root-mount FAIL … no such block device`, init başlatılmıyor | `evidence/noroot-serial.txt` |
| Sürümlü, imzalı release artifact'ı | **PASS**: `cookie-release pack/verify`, OpenSSH imzalı manifest (testing/stable yalnız FIDO2 donanım anahtarı), tek bayt değişikliği reddediliyor, iki paketleme bayt bayt aynı | §3.3, `TestPackVerify`, `TestReproducible`, `TestTamperRejected`, `TestHardwareSignature` |
| Kapılar | **PASS**: `make gate` 829 s, m00–m08 PASS, 0 fail; m07 Linux diferansiyeli 327 satır 0 fark, OpenRC boot Linux ile aynı | `evidence/gate.txt` |

## 2. İnce taneli kilitler, faz 2

M07R'de (§3.8) anonim sayfa hataları `k.mu`'dan çıkarılmıştı; uzun tutucu olarak disk G/Ç'sini kilit altında bekleyen okuma yolları ve execve kalmıştı. Bu fazda sayfa önbelleğinin diskten doldurulması kilit dışına alındı (`kernel/linux/pageio.go`):

1. `k.mu` altında: eksik sayfaların disk blokları eşlenir, çerçeveler ayrılır, inode'un veri kuşağı (`dgen`) not edilir.
2. `k.mu` bırakılır, bitişik blok dizileri tek istekle okunur.
3. `k.mu` yeniden alınır. Sayfa yalnızca hâlâ önbellekte değilse, inode o arada yazılmamış/kesilmemişse (`dgen` aynı), serbest bırakılmamışsa ve dosya sistemi ayrılmamışsa eklenir; aksi hâlde okunan veri atılır (bayat veri önbelleğe giremez).

Kullanıldığı yerler: `read`/`pread` (istenen aralık, en çok 32 sayfa), dosya eşlemli sayfa hatası (fault-around penceresi), execve (ELF ve yorumlayıcı, okuma süresince inode sabitlenir).

Kanıt:
- Host: `TestPrefetchUnlocked` üç alt testi: okuma sürerken `k.mu.TryLock` başarılı; araya giren yazma 16 sayfayı düşürüyor ve okuma doğru; araya giren unlink sonrası inode sabitleme bırakılınca serbest kalıyor, e2fsck temiz.
- Guest M07H 2. boot: 17/17 senaryo, e2fsck temiz; `prefetch pages=46367 dropped=6`; kilit dışı okuma süresi 5,5 s; `k.mu` bekleme toplamı 24,4 s (önceki 23,7–26,9 s aralığında); wall 245 s.
- ext4 çökme matrisi: Cookie→Cookie (23 blok replay), Cookie→Linux, Linux→Cookie (381 blok replay); üçünde de e2fsck temiz, yabancı veya bayat bayt yok.

Açık not: aynı denemenin Linux 6.12 referans koşusu, Linux tarafında `apk` "package mentioned in index not found" verdikten sonra 33 dakika boşta takıldı (18 s CPU), bu yüzden durduruldu. Cookie tarafının sonucu bundan bağımsız. Linux diferansiyeli faz sonu kapısındaki m07 koşusunda ölçüldü: 327 satır, 0 fark (§4).

## 3. Release mühendisliği

### 3.1 Sürüm
- `VERSION` = `0.1.0` (SemVer, Cookie OS'den bağımsız); `CHANGELOG.md`.
- Sürüm ve commit, kernel'e stok linker seçeneğiyle gömülüyor (`-ldflags -X cookie/kernel/linux.Version=… -X …Commit=…`; runtime'a dokunulmuyor).
- Boot banner'ı `Cookie Kernel 0.1.0 (commit …)` basıyor; `/proc/version` sonuna Cookie sürümünü ekliyor.
- `uname -r` Linux ABI profilini (`6.12.0-cookie`) göstermeye devam ediyor: uygulamalar Linux sürümüne göre davranır.

### 3.2 Kök dosya sistemi boot'u (`kernel/linux/gpt.go`, `boot.go`)
- GPT okuyucu (UEFI 2.10 §5.3): başlık ve giriş dizisi CRC32'leri denetleniyor; birincil kopya bozuksa son LBA'daki yedeğe dönülüyor (Linux'un efi bölüm kodu gibi). Bölümler `vdaN` adını ve minor `disk*16+N` değerini alıyor (virtio-blk'nin 15 bölüm sınırı).
- Ek olarak: `/proc/partitions` ve `/proc/filesystems` (artık ext3/ext2/ext4).
- Bölüm G/Ç'si bölüm sınırı dışına çıkamıyor. Bir bölüm bağlıyken onunla çakışan bir aygıt (ör. bütün disk) `EBUSY` döndürüyor.
- Boot argümanları Linux'takiyle aynı: `root=PARTUUID=<guid>` veya `root=vdaN`, `rootfstype=`, `ro`/`rw`, `init=`.
- UEFI argüman vermezse (`\EFI\BOOT\BOOTAA64.EFI`) kök, arm64 kök türündeki tek GPT bölümüdür (0.1.3 sonrası).
- Kernel kökü kendisi bağlıyor ve kökte `/dev` varsa devtmpfs'i oraya bağlıyor (CONFIG_DEVTMPFS_MOUNT gibi). init, bağlanan kökte başlıyor.
- Kanıt, bağımsız araçlarla:
  - `TestGPT`: macOS `hdiutil`'in yazdığı bir GPT okunuyor (UUID, tür ve sınırlar `hdiutil imageinfo` ile aynı); bozuk başlık ve bozuk dizi yedeğe düşüyor; ikisi de bozuksa bölüm yok.
  - `TestMountRoot`: `mke2fs -d` ile yazılmış ext4, o diskin bölümünde; PARTUUID büyük/küçük harf duyarsız eşleşiyor.
  - `cmd/mkgpt`'nin yazdığı diskler `hdiutil imageinfo` ile doğrulandı (bölümler, türler, UUID'ler, yedek tablo).

### 3.3 Release artifact'ı (`cmd/cookie-release`, `scripts/release.sh`)

`pack` şu dosyaları üretiyor: `Image`, `kernel.elf` (debug sembolleri), `provenance.json` (mkimage manifest'i), `config.txt` (toolchain kilidi, commit, dirty), `abi.json` (dispatcher'ın yönlendirdiği 159 syscall numarası, go/ast ile kaynaktan), `CHANGELOG.md`, `LICENSE`, `NOTICE`, `SHA256SUMS`, `manifest.json` ve `manifest.json.sig`. Ayrıca bunların deterministik bir tar'ını yazıyor.

`pack` reddettiği durumlar:
- imaj veya ELF, mkimage provenance kaydıyla uyuşmuyorsa;
- ELF verilen commit'ten veya sürümden derlenmemişse;
- sürüm SemVer değilse;
- kanal geçersizse ya da stable sürüm bir ön sürümse;
- CHANGELOG'da o sürümün bölümü yoksa.

Kanal kuralları:
- testing ve stable imzasız olamaz ve kirli bir çalışma ağacından paketlenemez.
- nightly imzasız olabilir.

İmza (proje sahibi kararı: **donanım anahtarı**; FIDO2 cihaz olmadığı için Mac'in Secure Enclave'i, `docs/RELEASE_KEYS.md`):
- `manifest.json.sig` bir OpenSSH imzasıdır (PROTOCOL.sshsig, ad alanı `cookie-release`). `pack`, `ssh-keygen -Y sign`'ı çağırır: FIDO2 `ed25519-sk` anahtarında özel anahtar cihazdan çıkmaz ve her imza dokunma (ve PIN) ister. Araç hiçbir zaman özel anahtar görmez.
- `verify` dışarıdan verilen güvenilir açık anahtarla Go stdlib'de doğrular; paketin içindeki bir anahtara güvenmez. Reddettiği durumlar: imza, anahtar, ad alanı, her dosyanın boyutu ve SHA-256'sı, eksik dosya, fazla dosya, tar içinde dizin dışı giriş.
- testing ve stable için anahtar bir güvenlik anahtarı olmalı (`sk-ecdsa-sha2-nistp256@openssh.com`: Secure Enclave veya FIDO2 P-256; `sk-ssh-ed25519@openssh.com`: FIDO2) ve imzada kullanıcı varlığı bayrağı bulunmalı. Bu kural imzalı kanal alanına bağlıdır, yani paketin her kopyasında geçerlidir.
- Depo içindeki bir anahtar yolu reddedilir.

Kanıt:
- `TestHardwareSignature`: benzetilmiş bir authenticator'ın FIDO2 imza düzenini OpenSSH'nin `ssh-keygen -Y verify`'ı da kabul ediyor. Mesaj değişirse reddediliyor; dokunmasız imza testing'de reddediliyor.
- `TestChannelKeyPolicy`: yazılım anahtarı stable'da kabul edilmiyor; yazılım imzalı bir testing paketi doğrulanmıyor.
- `TestPackVerify` ve `TestTamperRejected`: gerçek `ssh-keygen -Y sign` imzası.
- `test-m08.sh`: OpenSSH de imzayı doğruluyor.

Not: `ssh-keygen -Y verify` dokunma bayrağını denetlemiyor; bu kuralı yalnızca `cookie-release verify` uyguluyor.

Anahtar (proje sahibinin izniyle kuruldu):
- Secure Enclave'de `p-256-ne` (dışarı aktarılamaz), erişim `bio` (Touch ID).
- Açık anahtar `keys/cookie-release.pub`, parmak izi `SHA256:1EZrXvNqmz6szMK/t+Y8by6e4LWTBhZ9QSJMKmhPTaI`.

Gerçek cihazla uçtan uca deneme:
- `cookie-release verify`: "hardware key, flags=0x21 counter=1".
- OpenSSH `-Y verify`: "Good signature".
- Tek bayt değiştirilmiş imaj reddedildi.

Ek kanıt: `TestSecureEnclaveSignature`; P-256 imza düzeni OpenSSH ile aynı sonuca varıyor, `r`/`s` en üst biti olan ve olmayan durumlar dahil.

Kalan:
- Yedek anahtar ve rotasyon uygulanmadı.
- Anahtar bu Mac'e bağlı; kaybolursa yeni anahtar ve CHANGELOG duyurusu gerekir.

## 4. Test düzeni ve kapı

- Host: `go test ./kernel/linux ./kernel/net ./shim` 61 test, `./cmd/...` 8 test, 0 fail. `make host-tests` artık `./cmd/...`'ı da kapsıyor.
- Guest: `scripts/test-m08.sh` (yeni; `make test-m08`, `tier.sh` gate listesinde).
- Faz sonu `make gate`: `evidence/gate.txt`.

## 5. Kalan M08 dilimleri ve kararlar

| Konu | Durum |
|---|---|
| UEFI boot, A/B kernel girdileri, sağlık onayı, rollback | **dilim 2'de yapıldı** (§6); ESP'yi Cookie'nin kendisi yazıyor (vfat, **dilim 3**, §7) |
| Cookie OS ayrı repo, Cookie Base (Go init/servis yönetimi) | sonraki dilim. Yeni GitHub reposu proje sahibinin onayını gerektiriyor |
| copkg istemci/sunucu, registry, transactional install/rollback | sonraki dilimler |
| Üretim imzalama anahtarı | Secure Enclave anahtarı kuruldu ve gerçek imza doğrulandı (`keys/cookie-release.pub`); yedek anahtar ve rotasyon yok, anahtar tek Mac'e bağlı |
| MBR bölüm tabloları | okunmuyor (belgelenmiş); release diski GPT |
| CI tam katman: m02 tcg-single-smp4 (a4cb155) | yerelde 4/4 tekrar edilemedi; CI ham log artifact'ı indirilmedi |

## 6. Dilim 2: UEFI boot, firmware değişkenleri, A/B ve rollback

```text
Tarih / temel:  2026-12-23, 9f707ce (EFI stub) üstüne
Karar:          proje sahibi: "Kendi EFI stub'ımız (Önerilen)" (PE/COFF başlığı + Assembly
                EFI girişi; A/B seçimi UEFI boot değişkenleriyle: BootNext deneme,
                sağlıklı boot'ta BootOrder onayı; çekirdekte dar runtime-services köprüsü)
Firmware:       QEMU'nun EDK2 derlemesi (edk2-stable202608), virt acpi=off, pflash değişken deposu
Kanıt:          docs/m08/slice2/evidence/ (ham loglar: artifacts/logs/m08-20261223T130302Z)
```

### 6.1 Sonuç

| Kalem | Durum | Kanıt |
|---|---|---|
| `Image` aynı zamanda bir PE32+ EFI uygulaması; EDK2 onu doğrudan başlatıyor | **PASS**: M00 smoke, m01 (37 test), m02 (22 test) UEFI üzerinden; `-kernel` yolu değişmedi | release-boot-3, `evidence/boot3-uefi-serial.txt` |
| Alpine GPT diski UEFI ile, argümanlar UEFI load options'tan | **PASS**: 10/10 senaryo, e2fsck temiz | `summary.txt` (release-boot-3), `b3.fsck` |
| UEFI runtime services (GetVariable/SetVariable/GetNextVariableName), fiziksel kip | **PASS**: 6 runtime bölgesi, 36 memory-attributes girdisi, 18 289 sayfa kimlik eşlemeli; gerçek değişkenler okunup yazılıyor | `ab-*.txt` |
| Linux uyumlu efivarfs (`/sys/firmware/efi/efivars`) | **PASS**: host testleri (5) + guest: mount, okuma, yazma, oluşturma, doğrulama (bozuk BootNext → EINVAL), mkdir → EPERM | `TestEfivarfs*`, `ab-install.txt` |
| A/B: kurulum → BootNext ile deneme → sağlıklı boot'ta BootOrder onayı | **PASS** | `ab-install.txt`, `ab-trial.txt` |
| Rollback: bozuk slot (init yok) → `panic=-1` → reset → firmware onaylı slota dönüyor | **PASS**: tek QEMU oturumunda 2 reset (reboot, panic) | `ab-rollback.txt` |
| Kapı | **PASS**: `make gate` m00–m08, 0 fail (m07 551 s; m08 8/8, A/B dahil) | `slice2/evidence/gate.txt` |

### 6.2 Tasarım

- **EFI stub** (`arch/arm64/boot/efi.S`, Assembly, PE/COFF ve UEFI 2.10 belgelerinden; Linux kodu alınmadı). LoadedImage protokolünden UCS-2 load options alınıp ASCII komut satırına çevriliyor. FDT konfigürasyon tablosundan, memory attributes tablosu da (`EFI_MEMORY_ATTRIBUTES_TABLE`) okunuyor. İmajın kopyası **en büyük boş aralığın** 2 MiB hizalı başına konuyor. Ardından GetMemoryMap + ExitBootServices (bir kez yeniden deneme), cache temizliği, MMU kapalı, ve normal boot yolu çalışıyor (`x1` = komut satırı, `x2` = handoff bloğu). Handoff bloğu 16 KiB: SystemTable, kernel'e verilen RAM, runtime tanımlayıcıları, attributes tablosunun kopyası (`bootinfo.h`). Firmware yüklenen imajı W^X eşliyor, bu yüzden stub'ın tüm değişkenleri yığında tutuluyor.
- **Runtime services köprüsü** (`shim/efirt.go`, `arch/arm64` `EFICall`). Kernel `SetVirtualAddressMap` çağırmıyor; firmware fiziksel kipte (VA = PA) kalıyor, UEFI buna izin veriyor. Ayrı bir TTBR0 kökü kuruluyor. Alt yarısında yalnız runtime bölgeleri, argüman tamponu ve 64 KiB'lık bir yığın kimlik eşlemeli. Kod sayfaları attributes tablosuna göre ya RO+X ya RW+XN eşleniyor, hiçbir zaman RWX değil, çünkü SCTLR.WXN açık. MMIO, Device bellek olarak eşleniyor. Üst yarı her çağrıdan önce runtime kökünden kopyalanıyor. Çağrı sırasında tüm istisnalar maskeli; çağrıdan sonra TTBR0, SP ve DAIF geri yükleniyor ve ASID 0 TLB girdileri siliniyor. Çağrılar `sync.Mutex` ile sıralanıyor. Attributes tablosu yoksa runtime services "kullanılamaz" raporlanıyor; RWX'e geri düşülmüyor. Firmware içindeki bir istisna, register dökümüyle birlikte FATAL oluyor.
- **efivarfs** (`kernel/linux/efivarfs.go`) Linux 6.12 davranışını izliyor:
  - Dosyalar `<Ad>-<GUID>` biçiminde; içerik 4 bayt öznitelik + veri; her write() tek bir SetVariable.
  - Bilinen global değişkenler doğrulanıyor: BootNext/Timeout 2 bayt, BootOrder çift uzunluk, Boot#### load option + device path, Con*, Lang.
  - Silinebilir listesi dışındaki değişkenler `FS_IMMUTABLE_FL` taşıyor: yazma ve unlink EPERM döner; bayrağı yalnız root `FS_IOC_SETFLAGS` ile kaldırabilir.
  - EFI durum kodları Linux'taki errno eşlemesiyle çevriliyor; mkdir, mknod, symlink, link ve rename EPERM.
  - `/sys/firmware/efi` dizini yalnız UEFI boot'unda görünüyor. Bu boot'ta firmware runtime services sunmuyorsa mount ENODEV döner.
- **A/B ve rollback**: politika kullanıcı alanında, Linux'taki gibi, çekirdekte değil.
  - Test kurulumu (`tests/m08/ab`) efibootmgr gibi boş Boot#### numaraları seçiyor ve tüm slotları BootOrder'a ekliyor.
  - Deneme BootNext ile yapılıyor; firmware BootNext'i tek kullanımlık siliyor. Sağlıklı açılan slot kendini BootOrder'ın başına yazıyor (onay).
  - Kernel tarafına `panic=N` eklendi (Linux semantiği; N<0 hemen reset). Gerçek `reboot(2) RESTART` desteği de eklendi: PSCI SYSTEM_RESET. Ayrıca `/proc/cmdline` eklendi.
  - Bozuk bir deneme reset ile biter; firmware BootNext olmadan BootOrder'daki onaylı slotu açar.

### 6.3 Bu dilimde bulunup düzeltilen hatalar

| Hata | Etki | Düzeltme |
|---|---|---|
| `sendfile` çıktısı sysctl gibi `set` kancalı dosyalara verilince kanca atlanıyor, veri açık dosyanın kopyasına yazılıp başarı dönüyordu (önceden var olan hata) | busybox `cat > /proc/sys/...` ve efivarfs yazmaları sessizce kayboluyordu | sysctl: parça tek yazma olarak `set`'e gidiyor; efivarfs: EINVAL (Linux'ta efivarfs'ın `write_iter`'ı yok, busybox write'a geri düşüyor) |
| ext4 dizin yükleme hatası sessizce yutulup dizin boş görünüyordu | Kök "boş" görünüyor, `init` bulunamıyordu, log yoktu | `[linux] EXT4-fs error: directory inode N: …` logu |
| Stub en alçak boş aralığı seçiyordu | Boot manager diskten imaj yükledikten sonra kernel 98 MiB RAM aldı → ENOSPC | En büyük boş aralık seçiliyor: 896 MiB |
| `EFICall` yığını TTBR0 geçişinden önce değiştiriyordu | İlk firmware çağrısında veri hatası | Önce TTBR0, sonra SP |
| Shim FDT boyutunu 1 MiB ile sınırlıyordu | EDK2'nin dolgulu FDT'si "FDT invalid" | Sınır FDT'nin kendi `totalsize` değeri, en fazla 16 MiB |

### 6.4 Kısıtlar ve etiketler

- Eski `/sys/firmware/efi/vars` arayüzü ve efivarfs `uid=`/`gid=` mount seçenekleri yok. (Bu dilimde yazılan "statfs boyutları sıfır" ve "Linux diferansiyeli yok" kısıtları §7'de kapandı. "Silinen değişken ENOENT yerine boş okunuyor" maddesi yanlıştı: Linux da dosya sonu döndürüyor.)
- EDK2'ye özgü gözlemler (test bunlara göre yazıldı): firmware her boot'ta kendi otomatik girdilerini BootOrder'ın sonuna ekliyor. Boş numarayı BootOrder'a bakarak seçtiği için BootOrder'da olmayan Boot#### girdilerinin üzerine yazabiliyor; efibootmgr de bu yüzden her girdiyi BootOrder'a ekliyor.
- Fiziksel donanım ve Secure Boot test edilmedi; imaj imzasız bir EFI uygulaması.

## 7. Dilim 3: vfat, efivarfs'ın Linux karşılaştırması, `panic=`

```text
Tarih / temel:  2026-12-24, b361fe5 üstüne
İstek:          proje sahibi: "kalan işleri tamamlayalım" (§6.4'teki açıklar)
Referans:       Linux 6.12.107 (Debian cloud arm64), aynı QEMU + EDK2, aynı BusyBox
Kanıt:          docs/m08/slice3/evidence/
```

### 7.1 Sonuç

| Kalem | Durum | Kanıt |
|---|---|---|
| vfat (FAT12/16/32, uzun adlar) okuma ve yazma | **PASS**: host testleri; hacimleri `newfs_msdos` yapıyor, `fsck_msdos` denetliyor | `TestVfat*` |
| vfat ve efivarfs = Linux 6.12 | **PASS**: aynı betik iki çekirdekte, 397 + 167 satır birebir aynı. Çekirdekler birbirinin yazdığı hacmi okuyor | `fsdiff.txt`, `linux-*.txt`, `cookie-*.txt` |
| Çökme güvenliği (vfat) | **PASS**: 19 yazma noktasının her birinde, flush'tan beri olan yazmaların hepsi veya yalnız sonuncusu diskteyken: dokunulmayan dosya sağlam, rename ile değiştirilen slot ya eski ya yeni | `TestVfatCrash` |
| Bozuk imajlar | **PASS**: döngülü zincir → EIO ve salt okunur; 400 rastgele bozulmada kernel çökmüyor | `TestVfatBadImages` |
| A/B: slot imajlarını Cookie yazıyor | **PASS**: boş ESP bölümüne üç slot; EDK2 bunları boot ediyor; çalışan sistem A slotunu güncelliyor; `fsck_msdos` temiz | `ab-*.txt`, `esp.fsck` |
| `panic=N`: Go panic ve shim FATAL | **PASS** | test-m00 `panic-reset`, `fatal-reset` |
| Kapı | **PASS**: `make gate` m00–m08, 0 fail (m08 10/10) | `gate.txt` |

### 7.2 Önemli: ext4'te veri kaybı hatası bulundu ve düzeltildi

İçeriği henüz okunmamış bir dizin boş sanılıyordu. **0.1.0 bu hatayı taşıyor.**

- Dolu bir dizinde `rmdir`, dizin o oturumda hiç listelenmemişse başarılı oluyordu (beklenen: ENOTEMPTY).
- Böyle bir dizini `mv` ile taşımak, diske boş bir liste yazıyordu: içindeki dosyalar kayboluyordu.
- Böyle bir dizinin üzerine `rename` da başarılı oluyordu.

`TestExt4UnloadedDirectory` düzeltmeden önce kırmızıydı (e2fsck sahipsiz inode'lar raporladı), şimdi yeşil. Okunamayan (bozuk) bir dizin de artık değiştirilemiyor; hata döndürüyor.

### 7.3 Tasarım

- **Ortak katman** (`kernel/linux/volume.go`): ext2/3/4'ün sayfa önbelleği, read-ahead ve yazma yolu biçimden ayrıldı. ext4 ve vfat bu katmanı `volumeOps` arayüzüyle kullanıyor. 1-2 KiB bloklu ext4 de artık bitişik blokları tek istekte okuyor.
- **vfat** (`vfat.go`, `vfatname.go`; Microsoft FAT belirtiminden yazıldı, Linux kodu alınmadı). FAT'te günlük yok; tek koruma yazma sırası, adımlar arasında aygıt flush'ı var:
  1. veri ve yeni dizin kümeleri
  2. FAT'te yeni ayırmalar
  3. eklenen ve değişen dizin girdileri
  4. silinen girdiler
  5. FAT'te serbest bırakmalar ve FSINFO

  Serbest bırakılan küme, eski sahibi diskten silinmeden yeniden kullanılmıyor.
- Linux gibi: ad arama ASCII büyük/küçük harf duyarsız, 8.3 takma adlar çalışıyor, sondaki noktalar atılıyor. chmod yalnız yazma iznini saklıyor, chown EPERM, link türleri EPERM. Zamanlar 2 saniye, erişim zamanı gün çözünürlüklü. Hata görülünce hacim salt okunur oluyor.

### 7.4 Bu dilimde düzeltilen diğer hatalar

| Hata | Nasıl bulundu |
|---|---|
| efivarfs: silinebilir listesi dışında yeni bir değişken oluşturulamıyordu (EPERM). Linux, dosyayı oluşturan açılışın yazmasına izin veriyor | Linux karşılaştırması |
| efivarfs: açık bir dosyadan okuma, açılış anındaki kopyayı veriyordu | Linux karşılaştırması |
| `statx` aygıt numarası her dosya sistemi için tmpfs'inkiydi | kod okuması |
| `RENAME_EXCHANGE` dizinleri diske yazılmak üzere işaretlemiyordu | kod okuması |

### 7.5 Kısıtlar ve etiketler

- vfat: FAT en fazla 16 MiB (4 Mi küme; bellekte tutuluyor), daha büyüğü mount edilmiyor. Seçenekler: uid, gid, umask, fmask, dmask, errors; `utf8`, `codepage=437`, `shortname=mixed` sabit. `msdos` türü ve FAT ioctl'leri yok.
- vfat: yer yetmeyen bir uzatma ENOSPC ile hiç büyütmeden dönüyor; Linux dosyayı disk dolana kadar büyümüş bırakıyor.
- efivarfs karşılaştırması EDK2'nin değişken deposuyla yapıldı; fiziksel firmware ve Secure Boot test edilmedi.
- `statx` aygıt numarası düzeltmesinin ayrı testi yok (`RENAME_EXCHANGE`: `TestRenameExchangeOnDisk`).
- `panic=N` testleri QEMU'nun reset ile çıktığını doğruluyor; firmware'e dönüş A/B rollback testinde kanıtlı.
- CI: b361fe5'in önceki üç koşusu hiç başlamadı (GitHub macOS runner atayamadı: "The job was not acquired by Runner"). Bunlar test hatası değil.
