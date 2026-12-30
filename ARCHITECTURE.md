# Cookie Kernel — Mimari tasarım (v0.1)

## 1. Sistem sınırı

İlk tercih modüler monolitik EL1 kernel'dir. Onaylanmış hedef Linux uygulama binary'lerinin EL0'da çalışması; Cookie kernel Go runtime'ının stock `linux/arm64` biçiminde shim üzerinde çalışmasıdır. Bu tasarım M00–M02 ile kanıtlanmalı; doğrulanmış implementasyon gibi sunulamaz.

```text
Cookie OS / Alpine / other compatible userlands
         Linux ARM64 ELF applications (EL0)
                         │ SVC
                         ▼
     Linux ABI adapter & syscall dispatcher (EL1)
       Process / VM / VFS / IPC / Net / Security
                         │
           Standard upstream Go runtime
                         │ SVC (current EL)
                         ▼
       Cookie Shim / platform / arch bootstrap
          MMU / GIC / timer / SMP / device
```

EL0 callers shim'in özel, güvenilir runtime ortamına erişemez. SVC ile gelen iki yol exception vector, kaydedilmiş execution context ve privilege doğrulamasıyla ayrılır. Runtime shim, normal EL0 Linux syscall dispatcher'ına recursion ile dönmez. IRQ/exception entry Assembly'dedir; Go worker'a geçiş güvenli runtime context'inde yapılır.

## 2. Platform profili

| | Primary | Secondary |
|---|---|---|
| Architecture | ARM64/AArch64, little endian, ARMv8-A | x86-64, little endian |
| Host | Apple Silicon macOS | Windows WSL2 (ve native Linux CI) |
| Virtual board | QEMU virt | QEMU q35 |
| Emulator | TCG baseline; HVF uygun olduğunda | TCG baseline, uygun acceleration opsiyonel |
| CPU | 1/2/4 vCPU testleri | 1/2/4 vCPU testleri |
| MMU | Stage-1, 4 KiB pages | x86-64 paging, 4 KiB |
| Interrupt | GICv3 + architectural timer | APIC + timer |
| Boot | QEMU bootstrap/DTB, daha sonra UEFI | UEFI |
| I/O | PL011 serial; VirtIO block/net/rng/gpu | UART; VirtIO block/net/rng/gpu |

QEMU'nun sürümünü ve `virt` machine/CPU profilini kilitle. DTB'den device adresleri, IRQ, RAM ve CPU verisini al; sabit MMIO varsayımı yapma. PSCI üzerinden ikincil CPU başlatma uygun platformda doğrulanmalıdır. Apple Silicon üzerinde QEMU virt çalışması fiziksel Mac desteği değildir. x86-64 portu için arch katmanını ilk günden ayır ama M00'ı iki mimariye bölme.

## 3. Kod organizasyonu (önerilen)

```text
cookie-kernel/
  arch/arm64/         # vectors, entry, traps, context, MMU, atomics
  arch/amd64/         # x86-64 karşılıkları (M12, ADR-0009); ortak kodda mimari sorusu yok
  platform/qemuvirt/  # DTB, PSCI, GIC, UART, timer, virtio bus
  boot/              # bootstrap ve boot handoff
  shim/              # upstream runtime host contract, low-level scheduling
  kernel/            # lifecycle, task, mm, vfs, ipc, net, device, security
  abi/linux/         # arch syscall table, uapi types, semantic adapter
  fs/                # tmpfs, initramfs, procfs, sysfs, ext2/4
  drivers/           # arch-neutral device interfaces ve transport
  tests/             # host unit, guest harness, differential Linux tests
  cmd/               # host-side image builder ve developer tools
```

İlk aşamada tek Go module ve dar paket arayüzleri yeterlidir. Paketler yalnızca ihtiyaç duyduklarında oluşur; boş klasör/stub üretmek başarı değildir. Linux ABI tipi ile kernel internal state ayrı tutulur. Common core arch import etmeye bağımlı hale getirilmez; dar arch/platform arayüzlerini kullanır. Hardware register, page-table descriptor, endian ve memory barrier davranışları arch/platform altında kalır.

## 4. Boot ve image

Assembly bootstrap exception level, stack, MMU, interrupt state, CPU özellikleri ve DTB handoff'u hazırlar. Resmi Go ELF `PT_LOAD` segmentleri, BSS/zero-fill, permissions ve entry point güvenle yüklenir. Go runtime Linux initial stack/auxv kontratı oluşturulur (SHIM.md). QEMU'ya doğrudan stock ELF verip hazır bare-metal kernel olduğunu varsayma; reproducible boot wrapper gerekli olabilir. UEFI dağıtım boot'u sonraki fazda standart GPT/FAT ESP ve versioned kernel image ile gelir. Image packaging stock Go ELF/runtime machine code'unu değiştirmez.

Kernel placement, GO linker'ın gerçek ELF VA/segment gereksinimleri ve MMU haritası birlikte doğrulanmalı. İlk prototipte geçici privileged mappings kullanılabilir; EL0 açılmadan supervisor-only mappings, W^X, guard pages ve user izolasyon testi şarttır. ELF layout'a ilişkin kanıt olmadan stock linker high-half uyumluluğu varsayılmaz.

**Son sözler (0.1.13):** çekirdek olağan dışı durunca konsolun son metni UEFI değişkenlerine yazılır (`shim/crash.go`; kilit, ayırma ve Go runtime'ı kullanılmaz; yazılım arızası makinenin kapanmasını engellemez). Sonraki açılışta Cookie OS bunları `/var/log/crash` altına taşır ve değişkenleri siler.

## 5. Memory model

| Katman | Sahiplik ve kurallar |
|---|---|
| PMM | Fiziksel frame allocator, reserved ranges, refcounts, DMA-safe frames. GC dışı explicit ömür. |
| VMM | Kernel mappings, per-process user address spaces, map/unmap, protection, COW, demand allocation, TLB invalidation/shootdown. |
| Shim runtime memory | Go arena/stack için gerçek VA reservation, commit ve permission semantics; runtime heap allocator bunu yönetir. |
| Go object heap | GC nesneleri, goroutine stack'leri, typed pointers; unsafe kullanım yerelleştirilir. |
| Device buffers | Explicit pin/ref/ownership; MMIO normal RAM sanılmaz, uygun memory attributes/barrier. |

Fiziksel adres/off-heap buffer GC root olarak değerlendirilmez. DMA için hareket edebilen/grow eden goroutine stack'i verilmez; Go object'i üzerinde DMA yapılacaksa pinning, yaşam süresi ve coherence açıkça garanti edilmelidir, ilk tercih GC dışı DMA buffer'dır. GC finalizer'ı dosya/sayfa/lock gibi kaynakların tek yaşam döngüsü mekanizması değildir. OOM, kernel reserve, allocation pressure, bounded queues ve resource accounting açık tasarlanır. Unmodified runtime ile per-goroutine heap attribution tam garanti değildir; başlangıçta açık ownership accounting uygulanır.

**Takas alanı (M18.1).** Uzun süredir dokunulmayan özel sayfalar iki adımda gider: önce süreçten alınır ve sıraya girer (çerçevesi durur; dokunulursa diske gitmeden geri verilir), sırası gelince 32'şerli kümelerle yazılır. Sıfır dolu sayfa yazılmaz. Diskteki her sayfa AES-256-GCM ile, `swapon` başına yeni bir anahtarla ve yerine bağlı olarak şifrelenir; değişmiş sayfa `SIGBUS` verir. Boş çerçeve azalınca bir goroutine çalışır; bellek yine de biterse isteyen bekler, takas da dolarsa eski davranış (sürecin sonlandırılması) geçerlidir. Sayfaların yeri `addrSpace.swap` tablosundadır; sayfa tablolarına Linux'taki gibi takas girişi yazılmaz. Kod: `kernel/linux/swap.go`, `shim/swap.go`.

## 6. Scheduling ve context

Üç farklı kavram:

1. Donanım CPU ve Shim'in low-level execution contexts (Go M thread'leri dahil).
2. Go runtime G/M/P scheduler: kernel goroutine, GC, stack ve async preemption yönetimi.
3. Cookie userspace task/thread scheduler: Linux PID/TID, runnable/blocked, timer, signal ve process isolation semantiği.

Tek bir CPU arbitration katmanı bu execution context'lerin CPU sahipliğini koordine eder; iki bağımsız scheduler aynı core'u aynı anda sahiplenemez. Handler goroutine'leri user thread'in durumuyla açıkça ilişkilendirilir, user task bekler ve sonuç geldiğinde yeniden runnable olur. Uzun bloklama bütün M/P'leri kilitlemez. Kernel interrupt entry'sinden Go scheduler'ın iç fonksiyonlarını rastgele çağırmak ve kullanıcı context'i ile Go M'yi karıştırmak yasak.

User syscall: trap frame kaydet → doğrula (ABI/credentials/pointers) → güvenli work context'e dispatch → gerekirse goroutine ile block I/O → lifecycle sonucu ile user thread wakeup → doğru address space/context ile return. Handler goroutine başka CPU'ya geçebilir; user memory access CPU'daki örtük current task'a değil explicit task/mm referansına bağlıdır. Return path signal, cancellation ve thread exit yarışlarını ele alır.

IRQ top-half bounded/nonallocating, normal Go runtime'a reentrant girmez. Preallocated queue/flags ve scheduler-safe wakeup mekanizmasıyla deferred handler goroutine çalıştırılır. Page fault synchronous exception olarak ayrı ele alınır; kernel fault, user fault ve için izinli fault-recovery yolları ayrıdır.

## 7. VFS, device, network

Linux fd table, file descriptions/refcounts, inode/dentry ve mount namespace'e uygun internal modeller. Initramfs/tmpfs, devfs/procfs/sysfs önce; kalıcı disk için ext2 (journaling yok; üretim dayanıklılığı sayılmaz) ve ext4 (jbd2 günlüğü, data=ordered). ext4, önbelleğinden rastgele yazma kaybeden bir diskle her yazmada güç kesilerek sınanır (`TestExt4PowerCut`); sonuç her seferinde gerçek `e2fsck` ile denetlenir. Block I/O, page cache ve writeback ayrı sözleşmelere sahip.

VirtIO transport ve device core; block/net/rng ilk, GPU sonra. MMIO/PCI ve device features doğru negotiation, bounded descriptor validation, memory ordering, timeout/reset. Ağ: Ethernet/ARP, IPv4, ICMP, UDP, TCP; DNS userspace, IPv6 ve gelişmiş netlink/socket özellikleri uyumlulukla artırılır. TLS kullanıcı alanında, crypto/rng kaynakları güvenli seed gerektirir.

Ses (`kernel/hda`, `kernel/linux`): sürücü yalnız donanım tamponunu besler; karıştırma çekirdekte, normal goroutine'dedir ve Linux'un ALSA arayüzünden başka bir arayüz sunulmaz. ACPI (`kernel/aml`, `kernel/acpi`, x86-64): firmware'in bayt kodu güvenilmeyen girdidir; yorumlayıcı adım, derinlik ve bellek sınırıyla çalışır, donanıma yalnız ilan edilen bölgeler üzerinden erişir. Pil, şarj ve kapak standart `/sys/class/power_supply` ve evdev ile görünür.

Bluetooth (`kernel/usb/bluetooth.go`, `kernel/linux/bluetooth.go`): çekirdek denetleyiciyi açar, Intel'inkine donanım yazılımını yükler ve paketleri taşır; anlamlarını bilmez. Denetleyiciyi tek program Linux'un HCI kullanıcı kanalıyla (`AF_BLUETOOTH`, `CAP_NET_ADMIN`) bütünüyle alır. Bağlantı, eşleştirme ve profiller oradadır; böylece havadan gelen güvenilmeyen veriyi çekirdek değil, ayrı bir süreç çözer. Klavye ve fare raporları `/dev/uhid` ile geri gelir, kulaklığın sesi kartın ikinci kayıt aygıtından (`pcmC0D1c`) alınır.

Uyku (`kernel/linux/sleep.go`): Linux'un "s2idle" türü. Diskler yazılır, bütün programlar durdurulur, ışık söner; uyandıran olay gelene kadar işlemciler HLT/WFI ile bekler. Aygıtlar güçlerini korur; bu yüzden hiçbir sürücünün yeniden kurulması gerekmez. S3 ve S4 yoktur. `CLOCK_MONOTONIC` uykuda ilerler (Linux'ta durur).

Yalıtım (`kernel/linux`: `ns.go`, `mntns.go`, `mountapi.go`, `cgroup.go`, `seccomp.go`, `landlock.go`, `mqueue.go`): bir iş parçacığının gördüğü dünya, değişmeyen bir ad alanı kümesidir; `unshare` ve `setns` yeni bir küme takar. Ad alanı kimin olduğunu bilir ve yetki hep o kullanıcı ad alanına göre sorulur. Nesne tutan ad alanları (mount, net, ipc) son kullananla birlikte bırakılır. seccomp filtreleri ve Landlock kuralları kullanıcı alanından gelir: yüklenirken denetlenir, sınırlı adımla yorumlanır ve yalnız daraltabilir. Uygulama izinleri (M16) yeni bir çağrı değil, bu standart parçalar üzerine kurulur.

Programların sunduğu dosya sistemleri (`kernel/linux/fuse.go`): standart `/dev/fuse`. Sunan program güvenilmez: yanıtların boyu ve türü denetlenir, yanıt vermeyen program yalnız onu bekleyen isteği tutar, bağlantı kopunca bekleyenler hatayla döner. Okunan içerik saklanmaz.

## 8. Security ve hata modeli

EL0→EL1: untrusted syscall arguments, arithmetic overflow, buffer ranges, user copy, pointer race, use-after-close, credentials, fd rights, signal authorization, resource limits. MMU ve supervisor permissions ile kernel/user izolasyonu; kernel code W^X, NX, guard pages, kontrollü riski olan unsafe/Assembly. Kernel crash bütün sistem hatası olabilir; modüler monolitik tasarım driver izolasyonunu mikroçekirdek gibi garanti etmez. Hard real-time/GC-free iddiası yok. User process hatası başka process/kernel'i çökertmemeli; fuzz/adversarial guest testleri zorunlu.

## 9. ABI ve dağıtım

Linux application ABI = Linux/arm64, referans Linux 6.12. Linux internal modules ABI hedeflenmez; ilk sürücüler statik derlenir. UAPI uyumluluğu belgeli; kernel API'leri, internal struct ve Go paketleri gelişimsel olup stable external ABI sözü verilmez. Cookie uzantıları standart userspace mekanizmaları üzerinden sağlanır.

Cookie Kernel ayrı versioned binary/image, config, changelog, ABI manifest, debug symbols, checksums ve signature dağıtır. Boot için copkg/desktop şart değildir. Cookie OS base kullanıcı alanı ayrı projedir. Kernel upgrade reboot ile, önceki çalışan boot girişi korunarak yapılır; boot-health doğrulaması ve rollback. Live patching yok.

### copkg servis sınırı (ilerisi)

Mac mini M4 + OrbStack: Go API/registry, PostgreSQL metadata, erişim kontrollü isolated build workers ve external SSD (source/artifact/cache/backup). Artifact repository ile signing key ayrılır; imzalar ve manifest hash'i update client tarafından doğrulanır. Publish/CI kontrolleri, untrusted source build izolasyonu, CPU/arch etiketleri, dependency metadata, atomic package transaction ve rollback. ARM64 native builder; x86-64 cross-build/emülasyon veya ayrı native worker ve gerçek x86 testleri. Paket kaynakları/artifact saklama lisans ve provenance ile. Build sunucusu desktop ve kernel'den bağımsızdır.

## 10. Referanslar (tasarım kaynakları)

- Biscuit: https://github.com/mit-pdos/biscuit ve https://pdos.csail.mit.edu/6.828/2021/readings/biscuit.pdf
- TamaGo: https://github.com/usbarmory/tamago/wiki/Internals (özel GOOS/toolchain kullandığından birebir benimsenmez).
- gVisor: https://gvisor.dev/docs/architecture_guide/intro/ (Go tabanlı userspace application kernel; bare-metal kernel değildir).
- QEMU virt: https://www.qemu.org/docs/master/system/arm/virt.html
- Sürücü modeli: https://www.qemu.org/docs/master/system/devices/virtio/
