# ADR-0008: Alpine ARM64 base userland on a disk root (M07)

- Durum: Kabul edildi (M07 uygulaması; proje sahibi M07'yi başlattı, 2026-12-21)
- İlgili: ADR-0005/0006/0007, ROADMAP M07, LINUX_ABI.md L3

## Karar

1. **Kaynak:** resmi `alpine-minirootfs-3.21.10-aarch64.tar.gz`, sha256 sabitli.
   - Ek paketler (bash, python3, curl, openssl ve bağımlılıkları) Alpine 3.21 `main` deposundan alınır; bağımlılık kapanışı APKINDEX'ten hesaplanır.
   - Kesin dosya adları ve sha256'lar `tests/m07/packages.lock`'ta tutulur: ilk indirmede kaydedilir, sonra her indirmede doğrulanır.
   - libc fork'u ve yeniden derleme yoktur; dağıtım binary'leri değiştirilmeden kullanılır.
2. **Kurulum:** guest içinde `apk add --no-network` ile, imajdaki `/cookie/pkgs/*.apk` dosyalarından.
   - İmzayı apk, minirootfs'teki Alpine anahtarlarıyla kendisi doğrular; `--allow-untrusted` kullanılmaz.
   - apk çalışmazsa rootfs "apk-complete" diye sunulmaz; başarısızlık raporda yazılır.
3. **Disk:** minirootfs tarball'ı ve test dosyaları birleştirilip `mke2fs -d <tar>` ile ext2 imajına yazılır; sahip ve izinler tar'dan korunur, sabit UUID ve zaman kullanılır. Kök `/dev/vda`'dadır.
4. **Açılış (iki çekirdekte aynı):** initramfs'teki aşama-1 `/init` (BusyBox) proc, sys ve devtmpfs'i bağlar; Linux'ta virtio modüllerini yükler; `/dev/vda`'yı `/newroot`'a bağlar ve `switch_root /newroot <program>` çalıştırır.
   - `switch_root` için çekirdek `mount(MS_MOVE)` ve `chroot` sağlar; initramfs içeriği silinir.
   - Program iki seçenekten biridir:
     - test koşucusu `/cookie/stage2`;
     - Alpine'in kendi `/sbin/init`'i (BusyBox init + OpenRC). Bu deneme ayrı raporlanır; çalışmayan servisler listelenir.
5. **Kapsam:** BusyBox, dinamik musl, bash (etkileşimli, job control), python3 (stdlib, sqlite, ssl, socket, subprocess), curl (yerel HTTP/HTTPS ve host eşi), Go (stock statik ve cgo), openssl (TLS istemci/sunucu), apk sorguları, kalıcı dosya, yerel ağ ve izinler.

## Sonuçlar

- Linux 6.12 diferansiyeli aynı imaj, initramfs ve ağ ile koşulur.
- Paket boyutu (python3 ~ 50 MiB) disk imajını büyütür (256 MiB).
- Paket dosyalarının lisansları (GPL, MIT, PSF, curl, OpenSSL Apache-2.0...) NOTICE'a eklenir. Paketler repoya girmez, yalnız yerel build çıktısında bulunur.
