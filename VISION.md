# Cookie — Vizyon ve ürün sınırları (v0.1)

## 1. Vizyon

**Cookie, Go-native bir iç mimariyi Linux uygulama ekosistemiyle birleştiren bağımsız işletim sistemi çekirdeğidir.** Kullanıcı, Cookie için ayrı bir toolchain veya özel libc öğrenmek zorunda kalmadan normal Linux ELF uygulamalarını çalıştırabilmelidir. Cookie OS çekirdeğin resmi ama zorunlu olmayan dağıtımıdır.

Önceki Cookie OS, syscall arayüzünün kendine özgü olması ve mevcut libc/runtime ekosisteminden kopukluğu nedeniyle uygulama taşıma maliyeti yaratmıştı. Yeni Cookie projesi bu sorunu ABI uyumluluğunu ilk sıraya koyarak çözecek.

## 2. Dört mühendislik ilkesi

1. **Upstream runtime:** Resmi Go runtime/toolchain kaynaklarında değişiklik yok. Cookie Shim, Go'nun Linux/arm64 yürütme ortamına ilişkin gerçek beklentilerini bare-metal'de karşılamayı hedefler.
2. **Linux application ABI:** Linux syscall, ELF ve kullanıcı arayüzlerinin semantik uyumu. Kernel iç mimarisi bağımsızdır; Linux kaynak kodunun kopyası değildir.
3. **Go-native kernel:** Goroutine, GC, channel, sync, generic ve yüksek seviyeli paket modülerliği, güvenli olduğu kernel bağlamlarında birinci sınıf araçlardır.
4. **Distribution independence:** Kernel kendi boot artifact'ı, konfigürasyonu, sürüm döngüsü ve dokümanıyla dağıtılır. Cookie Desktop, copkg ya da Cookie Base boot için zorunlu değildir.

## 3. Ekosistem

| Bileşen | Sorumluluk |
|---|---|
| Cookie Kernel | Process, VM, syscall, VFS, IPC, networking, device ve güvenlik |
| Cookie Shim (kernel parçası) | Doğal Go runtime bootstrap, OS-service contract ve mimari geçişler |
| Cookie OS / Base | Kernel, standard libc, rootfs, init, servis yönetimi ve temel araçlar |
| Cookie Desktop | Go ile özgün grafik ortamı, compositor ve uygulamalar |
| copkg | Paket çözümleme, indirme, kurma, upgrade, rollback, repository işlemleri |
| copkg Server | Mac mini OrbStack ortamındaki registry, metadata, build/publish hizmetleri |
| Cookie SDK | Paketleme/derleme, portable APIs, geliştirici dokümantasyonu |

Kernel, dağıtım ve araç sürümleri bağımsızdır. Cookie OS defaults: BSD-3-Clause (Cookie tarafından yazılan kod), rolling release; nightly, testing ve stable kanalları. Üçüncü taraf yazılımlar kendi lisanslarıyla dağıtılır.

## 4. Başarı profili

Başarı, boot ekranının görünmesi veya syscall tablosunun dolması değildir. İlk büyük uygulama uyumluluğu MVP'si seçilmiş ARM64 Linux binary'lerini kaynak kodu/runtime değişikliği olmadan çalıştırmak ve temel kullanım senaryolarını test etmektir:

- BusyBox: shell, file utility, pipe ve process davranışları.
- Bash: script, job/process yönetimi ve terminal etkileşimi.
- Python: interpreter, import, standard library, file/network örnekleri.
- Go: standart `linux/arm64` binary'leri, concurrency, net/http; ardından native Go toolchain üzerinde build.
- curl: DNS, HTTPS, TLS ve bağlantı yönetimi.
- Git: local repository ve güvenilir ağ üzerinden clone/fetch.
- SQLite: disk üzerinde transaction ve kalıcılık.

Paketler sürüm, mimari, libc, hash ve test edilen senaryolarla kaydedilir. Statik çalıştırma dinamik ELF desteği, temel bir komut tüm uygulama uyumu veya Go programı native derleme yeterliliği sayılmaz.

İlk dağıtım hedefi Alpine ARM64 tabanlı test rootfs; ardından glibc ve Arch Linux ARM rootfs. Cookie OS kendi paketleri ve masaüstü kimliğiyle ayrıca oluşturulur. x86-64 tamamlandığında standart Arch Linux kullanıcı alanı da hedeflenir. Tam systemd, container veya modern GPU uyumluluğu uzun vadeli ve ayrıca doğrulanan hedeflerdir.

## 5. Non-goals (ilk sürümler)

- Linux kernel ABI ile Linux kernel *iç* ABI'sini eşitlemek; `.ko` modüllerini çalıştırmak.
- Linux source tree, scheduler veya driver modelini birebir kopyalamak.
- Go compiler/runtime fork'u, yeni libc veya özel uygulama ABI'si yazmak.
- İlk aşamada gerçek Apple Silicon, tüm ARM SoC'leri, ARMv7, tüm PC donanımları. (2026-12-27: seçilmiş x86-64 bilgisayarlar M14 ve M18 ile kapsama girdi; gerçek Apple Silicon dışarıda kalır.)
- Hard real-time garantileri, live kernel patching, tam POSIX/Linux yüzeyi, güvenlik sertifikasyonu.
- Yeni disk filesystem icat etmek, geniş desktop özelliklerini kernel yeterliliğinden önce yapmak.

## 6. Dengelenmesi gereken değerler

Uyumluluk > demo sayısı; güvenlik ve doğruluk > erken optimizasyon. Kernel içindeki GC ve scheduling farklı tasarımlara göre trade-off yaratır; tail latency, bellek basıncı ve CPU kullanımı ölçülür, kanıt olmadan Linux seviyesinde performans iddia edilmez. Başarısız fizibiliteyi dürüstçe raporlama, runtime fork'u ile başarı taklidi yapmaktan daha değerlidir.
