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
| UEFI/FAT ESP boot, A/B kernel girdileri, boot health marker, rollback | sonraki dilim. arm64 `Image`'a EFI stub veya ayrı bir yükleyici gerekiyor |
| Cookie OS ayrı repo, Cookie Base (Go init/servis yönetimi) | sonraki dilim. Yeni GitHub reposu proje sahibinin onayını gerektiriyor |
| copkg istemci/sunucu, registry, transactional install/rollback | sonraki dilimler |
| Üretim imzalama anahtarı | Secure Enclave anahtarı kuruldu ve gerçek imza doğrulandı (`keys/cookie-release.pub`); yedek anahtar ve rotasyon yok, anahtar tek Mac'e bağlı |
| MBR bölüm tabloları | okunmuyor (belgelenmiş); release diski GPT |
| CI tam katman: m02 tcg-single-smp4 (a4cb155) | yerelde 4/4 tekrar edilemedi; CI ham log artifact'ı indirilmedi |
