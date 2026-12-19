# M05: Dinamik ELF, musl yükleyicisi, procfs, PID 1: mühendislik raporu

```text
Milestone / date: M05 / 2026-12-19 (temel: M04 commit'leri; m04-pass tag'i CI full yeşilini bekliyor)
Toolchain:        go1.27.5 resmi arşiv, GOROOT byte-identical; runtime fork/patch yok
                  dinamik Go: stock toolchain CGO_ENABLED=1, CC=scripts/musl-cc (Alpine musl sysroot)
Userland inputs:  Alpine 3.21 aarch64, sha256 sabitli: busybox 1.37.0-r15 (dinamik, değiştirilmemiş),
                  musl 1.2.5-r12 (ld-musl-aarch64.so.1), compiler-rt 19.1.4
QEMU / profiles:  11.1.4; -M virt,gic-version=3 -cpu max -accel tcg -m 1G, -smp 1/2/4; serileştirilmiş TCG; HVF
Linux reference:  6.12.107 (M03'teki sabitli paket), aynı initramfs, rdinit=/sbin/init
Exit condition:   PASS (scripts/test-m05.sh 17/17; M00–M04 regresyon yeşil) — M06 proje sahibi onayıyla
```

## 1. Mimari (ADR-0006)

- **PT_INTERP:** Çekirdek programı ve VFS'teki yorumlayıcıyı yükler, auxv'yi (AT_BASE/ENTRY/PHDR) Linux `binfmt_elf` gibi doldurur. Relocation, TLS, sembol çözümü ve `dlopen` değiştirilmemiş musl `ld.so`'nun işidir. Yorumlayıcı exec'in dönüşsüz noktasından önce doğrulanır (ENOENT, EACCES, ELIBBAD). ASLR yok: sabit bias'lar ADR'de.
- **Dosya destekli MAP_PRIVATE:** VMA inode ve ofset taşır; sayfa ilk erişimde dosyadan kopyalanır, EOF ötesi sıfırla dolar, son sayfanın ötesi SIGBUS (BUS_ADRERR) verir. VMA bölünmeleri (munmap, mprotect, mremap, fork) ofseti korur. MAP_SHARED reddedilir (M06, sayfa önbelleği).
- **vfork:** artık gerçek (CLONE_VM): çocuk ebeveynin adres alanını paylaşır, adres alanı referans sayımlı. M04'teki kopya semantiği BusyBox'ta Linux'tan farklı bir çıkış kodu üretiyordu.
- **mount/umount2:** proc, sysfs, tmpfs, devtmpfs. Bağlama noktaları yol çözümünde aşılır; `..`, getcwd ve `/proc/mounts` bağlamaları tanır.
- **procfs/sysfs:** dizinler okunduğu anda, dosya içerikleri açılışta üretilir (seq_file gibi tek seferlik görüntü). Biçimler Linux 6.12'yle aynı; "dumpable" kuralı uygulanır (kimlik değişince `/proc/<pid>` root'a geçer).
- **PID 1:** kullanıcı init'i PID 1'dir: SIGNAL_UNKILLABLE, öksüzleri evlat edinir, BusyBox init için `rt_sigtimedwait`. Kullanıcı init'i yoksa PID 1 eskisi gibi runtime alanıdır.

## 2. Senaryolar (`tests/m05/`, BusyBox init → rcS → run.sh)

| Senaryo | İçerik |
|---|---|
| 10-dynamic | Dinamik busybox; `dynhello` (PIE, DT_NEEDED libcookie.so, kütüphaneler arası data ve TLS, constructor, pthread, dlopen/dlsym); `gocgo` (dinamik cgo Go, goroutine'ler C çağırıyor); eksik kütüphane (127); olmayan yorumlayıcı (ENOENT, 127); LD_LIBRARY_PATH; `/proc/self/maps`'te yükleyici |
| 20-procfs | comm, cmdline, status, `/proc/1/exe`, `/proc/self`, fd, mounts, cpuinfo, sysfs cpu, ostype; BusyBox `free`/`ps`/`uptime`; procfs'te oluşturma ENOENT |
| 30-mount | tmpfs mount/umount, EBUSY, kullanıcı EPERM, bilinmeyen tür ENODEV, ikinci proc bağlaması |
| 40-init | Öksüz → ppid 1, `kill -9 1` init'i öldürmez, sethostname |
| 50-isolation | `fmap`: dosya eşlemeleri (14 test), procfs gizliliği (dumpable), salt okunur procfs |

## 3. Test sonuçları

| Profil | Sonuç |
|---|---|
| M05 tam gate: 1/2/4 CPU × 5, serileştirilmiş TCG (550 s), HVF 2/4 CPU (2.6 s) | **17/17 PASS** |
| Linux 6.12 diferansiyeli (aynı initramfs, BusyBox init PID 1) | **5 senaryo, 69 satır, 0 fark** |
| M00–M03 tam gate (make full) ve M04 tam gate, shim düzeltmesinden sonra | M00 13/13, M01 32/32, M02 33/33, M03 17/17, M04 17/17 |
| Ham kanıt | yerelde `artifacts/logs/m05-20261219T143739Z/`; seçili log'lar `docs/m05/evidence/` |

## 4. Bulunan ve düzeltilen hatalar

| Hata | Bulgu | Düzeltme |
|---|---|---|
| vfork kopyası BusyBox `mount` hatasında farklı çıkış kodu veriyordu (111/255) | Diferansiyel | Gerçek CLONE_VM, adres alanı referans sayımı |
| vfork çocuğu exec edince paylaşılan adres alanının futex beklemeleri siliniyordu | M04 4 CPU'da seyrek takılma (yaklaşık 60 boot'ta 2); düzeltmeden sonra 84 boot'ta 0 | Futex beklemeleri yalnız adres alanı gerçekten serbest kalınca düşürülüyor. Teşhis için çekirdek, 60 s içinde poweroff gelmezse süreç tablosunu döküyor (`DumpProcs`). |
| **Boştaki CPU'nun TTBR0'ı bitmiş sürecin serbest bırakılmış kök tablosunu gösteriyordu** (M03'ten beri) | Kanıt koşusu: HVF'de QEMU "unhandled exception ec=0x20" (stage-2 abort, çekirdek metninde), takılmalar; serileştirilmiş M04 55 dakikada bitmedi. Düzeltmesiz 10 HVF boot'undan 6'sı başarısız, düzeltmeli 20/20 geçti; serileştirilmiş M04 8 dk 50 s | Shim boşa geçerken ve bir adres alanını serbest bırakırken TTBR0'ı çekirdek köküne çeviriyor |
| Engellenmiş sinyal PID 1'de yanlışlıkla düşürülüyordu | BusyBox init `poweroff`'u görmedi | Engellenmiş sinyal hiçbir zaman üretimde atılmaz (sigtimedwait alır) |
| `/proc/1/exe` sembolik bağ adını gösteriyordu | Diferansiyel (`/sbin/init` / `/bin/busybox`) | realpath ile gerçek dosya |
| setuid sonrası `/proc/self/environ` okunabiliyordu | Diferansiyel | Linux dumpable kuralı |
| procfs'te oluşturma EACCES dönüyordu | Diferansiyel | ENOENT |
| M04 senaryolarında zamanlamaya bağlı satır sırası (paralel işler, ash iş bildirimleri) | Gate ve CI | Çıktı sıralandı / asenkron bildirimler karşılaştırılmıyor |
| CI serileştirilmiş profilleri | CI full | M01'de `serial` argümanı: paralellik oranları ölçüm, ilerleme hâlâ şart; besleyici ve init beklemeleri uzatıldı |

## 5. Kısıtlar

Ayrıntılar `ABI_STATUS.md`'de.

- **Bellek eşleme:** MAP_SHARED yok; private dosya sayfaları dosyadaki sonraki yazıları görmez (sayfa önbelleği M06).
- **procfs ve sysfs:** procfs'te task/smaps/limits yok; CPU ve yük sayaçları 0. sysfs çok küçük bir alt küme.
- **Ağ:** socket ENOSYS; syslog ve BusyBox bundan etkilenmiyor (M06).
- **ASLR yok:** dev image.
- **Kalıcı disk yok:** M06.

## 6. Sonraki adım

M06 (kalıcı I/O ve ağ: VirtIO blk/net, ext2, sayfa önbelleği ve MAP_SHARED, soketler) proje sahibi onayıyla.
