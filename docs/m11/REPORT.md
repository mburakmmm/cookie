# M11 raporu — yalıtım ve Arch Linux

## Sonuç

Cookie, değiştirilmemiş Arch Linux paketlerini (x86-64: resmi arşiv, 2026-12-01; arm64: Arch Linux ARM) bir ext4 diskten açıyor. Aynı disk Linux 6.12 ile de açılıyor ve iki çıktı satır satır karşılaştırılıyor. Dağıtımın kendi `systemd` 263 sürümü PID 1 olarak çalışıyor: servisler, zamanlayıcılar, soketle başlatma, kaynak sınırları, `DynamicUser`, `PrivateNetwork`, `SystemCallFilter` ve `loginctl`, `journalctl`, `udevadm` denendi. `pacman` paket kurup kaldırıyor; `bubblewrap` ve `crun` yalıtılmış programlar çalıştırıyor.

Bu, Arch Linux'un **bütününün** çalıştığı anlamına gelmez: aşağıdaki "yok" listesi geçerlidir, masaüstü paketleri denenmedi.

## Ne eklendi

| Alan | Ne var |
|---|---|
| Yetkiler | Linux capabilities kümeleri, `securebits`, `no_new_privs`, iş parçacığı başına kimlik |
| Ad alanları | mount (yayılma, `pivot_root`), uts, ipc, user, pid, net, cgroup; `unshare`, `setns`, `clone3`, pidfd |
| cgroup v2 | `cpu`, `memory`, `pids`; dondurma, `cgroup.kill`, devretme, `CLONE_INTO_CGROUP` |
| seccomp | strict, filtreler ve bütün yanıtları, TSYNC, dinleyici |
| Landlock | ABI 6: dosya, ağ, kapsam kuralları (M16'daki uygulama izinlerinin temeli) |
| Bağlama arayüzü | `openat2`, `open_tree`, `move_mount`, `fsopen` ailesi, `mount_setattr` |
| İletişim | inotify, unix soketlerinin eksikleri, POSIX ileti sıraları (`mqueue`), iç içe epoll, netlink seçenekleri ve filtreleri |
| Bilgi dosyaları | `/sys/class/tty`, `/sys/class/mem`, CPU topolojisi, `oom_score_adj`, `poll` ile izlenen `mountinfo` |
| Teşhis | `linux.trace=AD`: adı AD içeren programların sistem çağrılarını kaydeder |

## Testler

`scripts/test-m11.sh` (gate'in parçası). Her satır iki mimaride ve Linux 6.12'ye karşı koşar:

| Bölüm | Satır |
|---|---|
| caps, ns, cgroup, seccomp | 150, 449, 184, 121 |
| notify, unix, landlock, mount, mq | 251, 323, 461, 318, 102 |
| Arch: temel, pacman, bubblewrap, crun, git, Python | `tests/m11/arch/disk/tests` |
| Arch: systemd PID 1 | `tests/m11/arch/disk/systemd.sh` |

Son gate sonucu: aşağıda, "Kapanış".

**Bir düzeltme:** ara koşularda 40 ve 50 numaralı Arch senaryoları "farksız" görünüyordu, ama iki sistemde de hiç çalışmamıştı (30 numaralı senaryonun temizliği, bağlı kalan `/usr`'ı test diskinden silmişti). Araç artık sıfırdan farklı biten ya da hiç koşmayan senaryoyu hata sayıyor. Gerçek koşu `mqueue`, CPU topolojisi ve ayrılmış yerde ikinci `umount` hatalarını ortaya çıkardı; üçü de giderildi.

## Olmayanlar ve sapmalar

Tam liste: [LINUX_ABI.md](../../LINUX_ABI.md), "Yalıtım (M11)". En görünür olanlar: sanal konsollar (`getty@tty1` başlamaz, seri konsoldaki `serial-getty` başlar), `ptrace`, `bpf`, `io_uring`, `keyctl`, System V IPC, `veth` ve köprüler (kapsayıcıların kendi ağı yalnız `lo`), cgroup'un `io` ve `cpuset` denetleyicileri, dosya yetkileri (xattr). CPU'nun hangi çekirdeklerinin iş parçacığı olduğu araştırılmaz: her CPU ayrı çekirdek olarak bildirilir.

Gerçek makinede denenmedi; yalnız QEMU (arm64: TCG ve HVF, x86-64: TCG).

## İndirilen test girdileri

Depoda değiller; yalnız adları, kaynakları ve hash'leri var. Paketlerin kendileri: `tests/m11/arch/packages.lock` (arm64), `packages.amd64.lock`; ikisinin de `pacman` imzası denetlenir.

| Ne | Kaynak | Boyut | SHA-256 |
|---|---|---|---|
| x86-64 `core.db` | archive.archlinux.org/repos/2026/12/01 | iki dosya 9,2 MB | `30044192a40e5a3151d280cd51ead1a1f861f7a4d8a0f332bd32f85db73da4f5` |
| x86-64 `extra.db` | aynı | | `9a2dd08eb66aac05916cc3ec54ababbfe445d01be31436d058ebe0b119075c91` |
| arm64 `core.db` | mirror.archlinuxarm.org/aarch64 | iki dosya 11,1 MB | `2d3e430fac56328f2aff9849986b7746176e6559624956f553ea5313d776b5f7` |
| arm64 `extra.db` | aynı | | `32d25ca4889434b3d10d8ce487b01ba7a89341e3835f6f2489e34e8d94c09ab2` |
| Paketler | aynı yerler | x86-64 186 MB, arm64 167 MB | kilit dosyalarında |

Arch Linux ARM'ın hazır arşivi (829 MB) dosya sınırını (500 MB) aştığı için indirilmedi; disk paketlerden, `pacman`'in kendisiyle kuruluyor.

## Kapanış

**Gate (2026-12-29/30, yerel, TCG).** Tek seferde bütünüyle yeşil bir koşu yoktur; her takım en az bir kez temiz geçti:

| Takım | arm64 | x86-64 |
|---|---|---|
| M00–M10, M14 | hepsi PASS | M06 ve M14 (ses, 1 işlemci) dışında PASS |
| M06 yeniden | gerekmedi | 8/0 (ilk koşuda paniğe giren, karşılaştırılan Linux'un kendisiydi) |
| M14 ses, 1 işlemci, yeniden | gerekmedi | geçti (ilk koşuda karıştırıcı dört kez 649 ms'ye kadar gecikti; aynı anda başka sanal makineler koşuyordu) |
| M11, takım olarak | 29 denemenin 3'ü kaldı | 29 denemenin 5'i kaldı |
| M11, kalanlar tek başına | cgroup, Arch (258 satır), systemd (72): 0 fark | cgroup, mount, Arch (240), systemd (71): 0 fark |

Takımda kalanların nedeni süre: `cgroup` denemesi bir programın işlemci payını ölçer, Arch denemelerinin adım başına süre sınırı vardır ve makinede o sırada başka derleme ve sanal makineler vardı. Karşılaştırılan Linux da aynı koşularda aynı ölçümden kaldı. `mount` denemesindeki tek fark, Linux'un çekirdek iletisinin çıktının ortasına düşmesiydi.

Kanıt: `artifacts/logs/m11-*`, `artifacts/logs/m11-alone-*` (yerel). CI'ın tam katmanı koşmadı; bu yüzden `m11-pass` etiketi yoktur.
