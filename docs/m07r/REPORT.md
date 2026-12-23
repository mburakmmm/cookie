# M07R: Release öncesi tamamlama: mühendislik raporu

```text
Milestone / date: M07R / 2026-12-23 (temel: M07H, a4cb155)
Toolchain:        go1.27.5 resmi arşiv, GOROOT byte-identical; runtime fork/patch yok
QEMU / profile:   11.2.0; virt, gic-version=3, -cpu max, TCG -smp 2, virtio-blk + virtio-net
Linux reference:  6.12.107, aynı disk imajı (artık ext4), aynı paket seti, aynı ağ, aynı QEMU profili
Karar:            proje sahibi: "m08 den önce linux aio hariç hepsini yapalım"; geliştirme
                  sırasında doğruluk testleri, kapılar (make gate, CI tam katman) faz sonunda
Exit condition:   ROADMAP M07R
```

## 1. Sonuç

| Çıkış koşulu | Durum | Kanıt |
|---|---|---|
| Her kalem Linux 6.12 davranışıyla doğrulanmış | **PASS** (ince taneli kilitler: **kısmi**, §3.8) | §3, `evidence/hosttests.txt`, `evidence/diff-b2.txt` |
| M07H denemesi 0 fark ve sızıntısız | **PASS**: ext4 kökte 2. boot 17/17 senaryo status=0; Linux diferansiyeli 1. boot 29 / 2. boot 229 satır, 0 fark; her boot sonrası e2fsck temiz | `evidence/summary.txt`, `evidence/fsck.txt` |
| ext4 çökme tutarlılığı | **PASS**: Cookie→Cookie, Cookie→Linux, Linux→Cookie; üçünde de e2fsck temiz, senkronlanmış dosyalar sağlam, yabancı/bayat bayt 0 | `evidence/ext4crash.txt` |
| M00–M07H kapıları yeşil | **PASS**: `make gate` 866 s, m00–m07 PASS, 0 fail | `evidence/gate.txt` |
| CI tam katman | push sonrası koşturulur; sonuç bu raporun commit'inde değil, CI çalıştırmasında | GitHub Actions `m00.yml`, tier=full |

M07H envanterinden geriye yalnızca Linux AIO (`io_setup` ENOSYS, nginx geri çekiliyor) kaldı; kapsam dışı olduğu ROADMAP'te kayıtlı. `settimeofday` ENOSYS, `socket(AF_INET6)` EAFNOSUPPORT, `membarrier` ENOSYS ve `mount(MS_BIND)` EINVAL envanterden çıktı (`evidence/abi.txt`; kalan EINVAL/ENODEV kayıtları iş yüklerinin Linux'la birebir karşılaştırılan bilinçli hata denemeleri).

## 2. Test düzeni

- Host: `go test ./kernel/linux ./kernel/net ./shim`: 45 üst düzey test, 0 fail. ext4 testleri gerçek `mke2fs`/`e2fsck`/`debugfs` (e2fsprogs 1.47.4) ile çalışır; araç yoksa atlanır, sahte geçmez.
- Guest: `scripts/test-m07h.sh` (her kalem kendi iş yükü betiğiyle: `86-aslr` … `92-ipv6`), `scripts/test-ext4-crash.sh` (yeni).
- Kapılar faz sonunda bir kez: `make gate`; CI tam katmanı push sonrası.

## 3. Kalemler

### 3.1 ASLR
Yığın, mmap tabanı, brk ve PIE yükleme adresi her execve'de rastgele (Linux arm64 entropi genişlikleri); `/proc/sys/kernel/randomize_va_space` 0/1/2 ve `personality(ADDR_NO_RANDOMIZE)`; set-id imajda bayrak temizlenir. Kanıt: `TestLayoutRandomization`, `TestPersonality`, `86-aslr` (Linux ile aynı).

### 3.2 RTC + settimeofday/clock_settime
QEMU virt PL031 sürücüsü (platform katmanı), açılışta duvar saati RTC'den; `settimeofday`, `clock_settime(CLOCK_REALTIME)`, `adjtimex`/`clock_adjtime` (ADJ_OFFSET kaydırma, frekans) yetki denetimiyle; vDSO verisi aynı anda güncellenir; `/dev/rtc0` ioctl'leri. Kanıt: `TestWallStep`, `TestWallSlewAndFrequency`, `TestVDSOClock`, `87-clock`; OpenRC `hwclock` servisi artık hatasız.

### 3.3 membarrier
`QUERY`, `GLOBAL`, `PRIVATE_EXPEDITED` (+ `REGISTER_*`), shim'de gerçek çapraz-CPU bariyer: hedef CPU'ların trap girişi sayaçları beklenir, sahte başarı yok. Kayıtlar fork'ta korunur, exec'te sıfırlanır (Linux gibi). Kanıt: `88-membarrier` (musl pthread programı, Linux ile aynı).

### 3.4 Bind mount
VFS yol modeli (mount, inode) çiftine geçti; `MS_BIND`, `MS_REC`, `MS_MOVE`, bind üzerinde `remount,ro`, nosuid/nodev/noexec bağlama başına; `umount` bağlama ağacına göre. Kanıt: `TestBindMount`, `89-bind`; OpenRC bootmisc uyarısı kalktı.

### 3.5 Sayfa önbelleği geri kazanımı
Serbest çerçeve düşük eşiğin altına inince temiz, paylaşımlı eşlenmemiş önbellek sayfaları LRU halkasından boşaltılır; çerçeve bulamayan sayfa hatası bir kez geri kazanım sonrası yeniden denenir (yalnız sonra OOM). `MemAvailable` geri kazanılabilir önbelleği sayar. Kanıt: `TestPageCacheReclaim`, `91-reclaim` (önbellek bellek baskısında yer açıyor; Linux ile aynı çıktı).

### 3.6 IPv6
Ağ yığını çift aileli (opak 16 baytlık adres): link-local EUI-64 + DAD, RS/RA, SLAAC (RFC 4862 ömür kuralı), NS/NA komşu önbelleği, ICMPv6 echo; TCP/UDP v6 ve dual-stack, `IPV6_V6ONLY`, kapsam kimliği denetimi; netlink AF_INET6 adres/rota dökümü, `/proc/net/if_inet6`. Parçalanmış paketler düşürülür (belgelenmiş). Kanıt: `TestIPv6`, `TestSLAAC`, `92-ipv6` (adres sırası, bayraklar, rotalar ve soket hataları Linux ile aynı).

### 3.7 ext4 (journal dahil)
Aynı sürücü ext2/ext3/ext4 bağlar. Desteklenen: extents (ağaç, unwritten), 64bit, flex_bg, metadata_csum (+csum_seed; süperblok, grup, bitmap, inode, extent, dizin kuyruğu), BLOCK/INODE_UNINIT, huge_file, dir_nlink, extra_isize, ns zaman damgaları, orphan listesi ve orphan dosyası (`orphan_present`). Bilinmeyen incompat özelliği bağlamayı reddeder; bilinmeyen ro_compat salt-okunur bağlar (Linux gibi).

jbd2 (ordered mod): önce veri, sonra tanımlayıcılar + kopyalar, flush, commit bloğu, flush, ev bloklarına checkpoint. Checkpoint tembel (jbd2 gibi): son işlem bir sonraki commit'e kadar günlükte kalır, böylece her an çökme yeniden oynatılabilir bir günlük bırakır. Revoke kaydı gerekmez: bir işlemde serbest bırakılan blok, ancak o işlem commit olduktan sonra ayrılabilir ve o commit önceki işlemi zaten emekliye ayırmıştır. CSUM_V3 / 64BIT etiketleri; mount'ta kurtarma (escape, etiket ve commit sağlama toplamları, revoke).

Kanıt:
- `TestExt4RoundTrip` (4096/1024 blok), `TestExt4JournalReplay`, `TestExt4LazyLogCrash` (serbest bırakılıp yeniden kullanılan bloklar replay'de ezilmiyor), `TestExt4OrphanFile`, `TestExt4StaleSuperblock`: her biri sonunda `e2fsck -fn` temiz.
- `TestExt4JournalInterop`: e2fsck, Cookie'nin günlüğünü oynatıyor; Cookie, debugfs'in yazdığı işlemi oynatıyor.
- Guest çökme matrisi (`scripts/test-ext4-crash.sh`): yük altında VM öldürülüyor. Cookie→Cookie 23 blok, Linux→Cookie 381 blok oynatıldı; Cookie→Linux Linux'un kendi kurtarmasıyla; üçünde de e2fsck temiz, `sync` edilmiş dosyalar sağlam, kalan dosyalarda yabancı veya bayat bayt yok.
- M07H kök diski artık ext4 (`mke2fs -t ext4` varsayılanları); 0 fark.

Kısıtlar (belgelenmiş, sahte başarı yok): 2^32'den büyük blok sayısı reddedilir; inline_data, encrypt, casefold, bigalloc, meta_bg gibi incompat özellikler bağlamayı reddeder; journal yalnızca iç (inode 8); htree dizinleri doğrusal okunur ve yazılırken indeks bayrağı temizlenir (e2fsck kabul ediyor).

### 3.8 İnce taneli kilitler: kısmi
İlk ayrıştırma yapıldı: özel anonim sayfaların talep hataları (yığın, heap, anonim mmap) büyük çekirdek kilidi `k.mu` olmadan, adres alanının kendi kilidiyle (`addrSpace.mu`) servis ediliyor (`kernel/linux/fastfault.go`). VMA'yı veya sayfa tablolarını değiştiren her işlem (mmap, munmap, mprotect, mremap, madvise, brk, fork kopyası, serbest bırakma) `k.mu`'dan sonra bu kilidi alıyor; hızlı yolda gelen sinyal/çıkış bildirimi görev yeniden başlatıldıktan sonra kendisi tarafından tetikleniyor (bekleyen görevde `Kick` etkisiz olduğu için).

Ölçüm (2. boot): 287.450 hatanın 267.043'ü (%93) hızlı yol, ortalama ~6,4 µs; `k.mu`'ya giden hata 20.407 (dosya sayfası, paylaşımlı bellek, kota/OOM, izin hatası). `k.mu` bekleme toplamı ise anlamlı düşmedi (önce 23,7 s, sonra 26,9 s; host'ta Spotlight dizinleyicisinin ~%350 CPU yükü altında ölçüldü, fark gürültü içinde). Anonim hatalar zaten kısaydı; asıl uzun tutucular disk G/Ç'sini kilit altında bekleyen execve (ort. ~22 ms) ve okuma yolları. Bunları kilitten çıkarmak dosya sistemi başına kilit ve VFS kilit hiyerarşisi ister; release öncesi bu ölçekte bir mimari değişiklik proje sahibi kararına bırakıldı. (Sonra: proje sahibi faz 2'yi release'e aldı; sayfa önbelleği disk okumaları kilit dışında, `docs/m08/REPORT.md` §2.)

## 4. Değişen dosyalar (özet)

Yeni: `kernel/linux/{aslr,clock,rtc,membarrier,pagecache,ext4,ext4csum,jbd2,netlink6,fastfault}.go`, `kernel/net/{addr,ipv6}.go`, ilgili testler, `scripts/test-ext4-crash.sh`, `tests/ext4crash/`, `tests/m07h/disk/cookie/w/86..92-*.sh`. Değişen: ext2 sürücüsü, VFS/mount, mm/fork/exec, soket katmanı ve netlink, ağ yığını (TCP/UDP), shim (RTC, membarrier, SMP sayaçları), M07H disk betikleri (ext4 kök).

## 5. Kalan riskler ve açıklar

| Konu | Durum |
|---|---|
| Linux AIO | kapsam dışı, ENOSYS |
| `k.mu` büyük kilidi | disk G/Ç'si hâlâ kilit altında; §3.8 |
| ext4 htree, büyük hacimler, inline_data | desteklenmiyor (reddediliyor veya doğrusal); §3.7 |
| IPv6 parçalama, uzantı başlıkları (hop-by-hop dışında) | düşürülüyor |
| Performans ölçümleri | host yükünden etkilendi (Spotlight); oran karşılaştırması M08 öncesi sessiz host'ta yeniden alınmalı |

## 6. Sonraki adım

M08 (Cookie OS/Base + copkg, kernel release) proje sahibi onayıyla. İnce taneli kilitlerin ikinci aşamasının (dosya sistemi kilidi, kilit dışında blok G/Ç'si) release'e girip girmeyeceği proje sahibi kararıdır.
