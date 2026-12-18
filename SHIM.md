# Cookie Shim — Stock Go runtime host sözleşmesi (v0.1)

**Durum:** Tasarım ve deney planı, doğrulanmış port değil. İlk uygulama ARM64/QEMU virt. Runtime fork'u yapmadan native Go kernel çalıştırmak projenin en önemli fizibilite kapısıdır.

## 1. Hedef ve sınır

Cookie Shim, upstream Go `linux/arm64` runtime'ının beklediği alt seviye Linux OS hizmetlerini kernel'in kendi güvenilir execution context'i için sağlar. Uygulama seviyesinde Linux ABI adapter ayrı bileşendir. Shim, tam bir ikinci Linux kernel geliştirme bahanesi değildir; gerçek Go runtime gereksinimleriyle sınırlı, küçük ve denetlenebilir host contract'tır.

Host Go toolchain resmi dağıtımından alınır; version, archive checksum, target `GOOS=linux`, `GOARCH=arm64`, `GOARM64` baseline (uygun stock varsayılan ARMv8-A), `CGO_ENABLED=0`, linker/build flags ve ELF hash kaydedilir. `GOROOT` salt okunur kabul edilir. Desteklenen stock flags/image assembly serbest; runtime source veya binary patch, özel GOOS, custom compiler, replacement runtime ve gizli `go:linkname` workaround'ları yasaktır. Runtime internal ABI'ye gerekli Assembly köprüsü gerekiyorsa ADR ve exact-version test ile çok dar tutulur.

TamaGo bir özel GOOS dağıtımı kullanır; Biscuit deneyinde bazı runtime değişiklikleri vardır. Cookie bu projeleri referans alır, bunların değişikliklerini runtime'a taşımayı kabul etmez.

## 2. A/B fizibilite stratejisi

**A — Tercih edilen EL1 Go kernel:** Assembly boot wrapper resmi statik Linux Go ELF'i privileged address-space içinde yükler; EL1 SVC current-EL vektöründe runtime shim tarafından servis edilir. EL0 SVC ayrı vektörde Linux user ABI'ye gider. Go runtime Linux process benzeri, ancak kernel yetkili bir host context görür. Shim threading ve scheduler services, Linux user tasks'tan ayrı identity space'e sahiptir. High/low VA, permissions, entry, stack ve signal semantiği test ile çözülür.

**B — Onay gerektiren fallback:** EL1 minimal supervisor, ayrı korumalı EL0 Go kernel/service domain'i. Stock Go binary normal userspace-like ABI görür, supervisor CPU/memory/IRQ/protection yönetir, Linux uygulamaları ayrı EL0 address-space'lerde kendi syscall mediation'ına sahiptir. Bu bir hibrit tasarım araştırmasıdır; güvenlik, IPC, performans ve scheduler etkileri için ADR ile kullanıcı onayı gerekir. Runtime fork'una dönüş değildir.

A'da başarısızlık halinde sebebi min reproducible test, ELF/map, trap trace, runtime logs ve çözülmeyen contract ile raporla. B planına otomatik geçilmez. Dördüncü bir özel backend veya patched runtime sessizce eklenmez.

## 3. Bootstrap: runtime'dan önce

1. QEMU machine/DTB bilgisi, boot EL ve CPU özellikleri, RAM, reserved memory, UART/GIC/timer tespit edilir. Bootstrap'ın hangi boot protokolünü kullandığını belirt. Linux Image tipinde DTB adresi x0, QEMU bare-metal ELF tipinde farklı handoff olabilir; QEMU'nun seçilen profile'ındaki gerçek kontratı test et.
2. Stack, vector table (VBAR_EL1), MMU mappings, exception stacks, stack guards, doğru cache/TLB/barrier durumları, FP/SIMD erişimi ve interrupt state kurulur. EL2 varsa uygun handoff ile EL1'e geç; EL2 zorunlu değildir.
3. Boot allocator / fiziksel page allocator, VA rezervasyon yönetimi, per-core trap storage, UART logger ve kritik lock/queue'lar GC, heap allocation ve goroutine olmadan kullanılabilir. Mantıklı minimal Assembly ile uygula; pre-runtime Go fonksiyonlarını güvenli kabul etme. Go assembly'sinin stack ve ABI beklentileri de dikkate alınır.
4. Stock Go ELF parse: ELF64 little-endian EM_AARCH64, program headers, bounds/alignment/overlap, PT_LOAD file ranges, BSS zero-fill, permissions, entry VA. Linux user ELF'i doğrudan raw bare-metal image olarak kabul etme. Stock linker VA, TTBR layout ve supervisor/user permissions arasında doğrulanmış mapping oluştur; ELF'teki code byte'ları patch edilmez.
5. Runtime process-like initial stack: ABI uyumlu SP, argc/argv/envp, auxv, null terminators. `AT_PAGESZ`, `AT_PHDR`, `AT_PHNUM`, `AT_ENTRY`, gerçek CPU features (`AT_HWCAP/HWCAP2`), `AT_RANDOM` gibi gerekli değerler exact Go tag ve ABI'den türetilir. Uydurma CPU capability/entropy yasaktır. vDSO hazır değilse auxv'de sahte `AT_SYSINFO_EHDR` sunma; syscall fallback gerçekten çalışmalı.
6. Resmi ELF entry'ye uygun register/stack koşullarında geç; kendi runtime init'ini yazma. Pre-runtime path ve post-runtime kernel main sınırı log ve test ile görünür olsun.

## 4. Trap ve syscall entry

Linux/arm64 SVC çağrısında syscall number x8, args x0–x5, raw return x0 (Linux negative errno). Trap stub gerekli GP/FP/SIMD regs, SP, ELR_EL1, SPSR_EL1, fault metadata ve thread-local context'i korur. Return assembly doğru state'i restore eder; user controlled return address/register değerlerine ayrı doğrulama gerekir.

```text
EL1 SVC (stock Go runtime) → current-EL vector → trusted shim context/check → shim syscall
EL0 SVC (app)               → lower-EL vector   → task credentials/check    → Linux ABI
IRQ                         → hard-IRQ entry   → bounded queue/flag        → deferred work
Fault                       → exception class → domain-specific recovery or controlled fatal
```

Current-EL exception'ın Go `g` register, goroutine stack veya runtime'ın geçici register state'ini bozmasına izin verme. ARM64 VBAR vector/SP0/SPx davranışını exact hardware profile'da doğrula; exception entry sırasında her durumda otomatik yeni stack'e geçildiğini varsayma. Önceden ayrılmış, per-core emergency/trap stack'e güvenli geçiş ve nested-exception politikası gerekir. Exception nesting, mask ve lock ownership açık olmalı. SVC shim call Go heap/scheduler'a reentrant giremez. EL0'da user thread TLS/register state ile kernel M TLS/register state ayrı saklanır; `TPIDR_EL0` ve Go ARM64 `g` register/TLS sözleşmesi exact runtime kaynaklarından doğrulanır.

## 5. Runtime contract manifest

Runtime ihtiyaçlarının kesin listesi doğru Go patch tag'inin `src/runtime`, `src/internal/runtime`, target standard library yolları ve ELF disassembly'sinden çıkarılır. Aşağıdaki tablo başlangıç backlog'udur, eksiksiz syscall listesi değildir. Her satır actual invocation, expected semantics, implementation, tests, status alanlarına bağlanır.

| Aile | Başlangıç gereksinimleri | Doğrulama |
|---|---|---|
| VM | mmap, munmap, madvise, mincore/benzer probe, reservation, guard, zeroed pages | VA reserve/commit/unmap, protection ve reuse tests |
| Thread | clone ve exact flags/TLS/parent-child return, gettid/getpid, exit/exit_group | parent/child stack, join, TLS isolation, thread exit race |
| Futex | wait/wake, expected-value atomicity, timeout, interruption, private/shared key semantics gerekli olduğu ölçüde | lost wakeup, concurrent wait/wake, value mismatch, timeout |
| Scheduler | affinity, yield, timer, futex block, per-core execution | 1/2/4 vCPU, blocked M/P progress, fairness |
| Signals | rt_sigaction, rt_sigprocmask, sigaltstack, tgkill, rt_sigreturn; runtime-used variants | doğru AArch64 sigcontext/ucontext, altstack, mask, register restore, nested fault |
| Clock | realtime/monotonic clock, nanosleep, timer creation/profiling (gerekli subset) | süre monotonikliği, deadline, timeout, migration |
| Bootstrap I/O | write/read/openat/close ve runtime'ın gerçekten kullandığı proc/affinity/random fallback'leri | doğru error/partial results, crash/serial log |
| Random/context | gerçek hardware/QEMU entropy, auxv; getrandom ve fallback ihtiyaca göre | deterministic test sadece test profilinde; release'de güvenli randomness |
| Optional | vDSO, perf/profiling hooks, Go tag'inin yeni runtime syscalls | ENOSYS/fallback doğruysa test; aksi halde semantic impl |

Linux output struct layout ve flags'i tag'den doğrula. Başarı döndürüp işi yapmamak yasaktır; `ENOSYS`, `EINVAL`, `EAGAIN` vb. ancak Linux ve runtime fallback koşullarına uygunsa kullanılabilir. Özellikle `mmap`, `futex`, signal mask, clone ve clock için sahte stub'un erken hello-world'ü çalıştırması geçerli kanıt değildir.

## 6. Scheduler ve threading implementation

Shim'in düşük seviye scheduler'ı Go `M` execution context'lerini ve ileride userspace task'larını fiziksel core'lara arbitrate eder. Go G/M/P scheduler'ı olduğu gibi kalır; Cookie içinden G yapısı manipüle edilmez. Clone başlatılan M, gerçek stack, TLS, TID, register context, signal mask ve lifecycle ile planlanır. Blocking shim call scheduler-safe şekilde M'yi park edebilmeli. SMP'de lock ordering, atomic memory ordering, wakeup no-lost-event, cross-core reschedule, TLB shootdown test edilir.

Her CPU için pre-runtime-safe context owner, IRQ nesting state, deferred work queue ve emergency stack yönetilir. Thread context switch register/FP state saklama ve TLS/return correctness ile gerçek yapılır, sadece bir fonksiyon çağrısı değildir. Go async preemption, GC safepoint ve OS-level execution context scheduling birbirinin yerine geçmez. User task scheduler ayrı modeldir, fakat fiziksel CPU sahipliği tek arbitration layer'dadır.

## 7. GC ve async preemption

Default GC aktif olmalıdır. Go arena rezervasyonu/commit, büyüyen stack'ler, `madvise` ile memory reclamation, guard pages ve concurrent allocation test edilir. Reserve edilmiş kernel memory'nin OOM davranışı ve mixed long-lived objects/churn ölçülür. Shim syscall handler GC'nin tekrar kendisini çağırmasına neden olacak allocation ve lock bağımlılığı taşımamalı.

Modern Go Linux runtime async preemption için M'ye sinyal gönderir. `tgkill` doğru thread identity'ye erişmeli; sinyal teslimatı doğru saved PC/SP/register context, mask/altstack ve AArch64 uyumlu signal frame/restorer ile gerçekleştirilmelidir. Runtime'ın kendi isAsyncSafePoint/handler kararını atlama; rastgele PC'yi değiştirme. Async signal injection ve hardware IRQ farklı olaydır. `rt_sigreturn` güvenli context'i geri yükler; runtime-domain signal frames user erişimine açılmaz.

`GODEBUG=asyncpreemptoff=1`, `GOMAXPROCS=1` veya diagnostic `GOGC=off` yalnızca bisect için açıkça etiketlenebilir, M02 başarı profili değildir. Doğal preemption ve GC varsayılan ayarlarda test edilir. Hard real-time iddiası yoktur. Timer/IRQ yanıtı için ayrı bounded hard-IRQ ve deferred workers; GC sırasında bile temel donanım event bookkeeping canlı olmalıdır.

## 8. Runtime-safe Go kullanımı

Normal kernel worker: goroutine, channel, mutex, defer, generics, typed memory, controlled allocation. Early boot/hard IRQ/trap and shim critical path: bounded code, preallocated memory, explicit atomics/barriers, no normal Go allocation/channel/blocking scheduler entry. `unsafe` sadece açık boundary/invariant ile. Kernel iş mantığında standard library kullanımı bağımlılık analizine tabi; `os`, `net`, `os/exec` veya runtime'a syscall yapan library'ler kendini çağıran kernel döngüsü kuramaz. Kernel özel adapters; EL0 Go uygulamalarında standard library uyumluluğu Linux ABI ile sağlanır.

## 9. Yeterlilik kapıları

### M00: Fizibilite

- Resmi Go ELF, kaynak/toolchain checksum ve bootstrap artifact tekrar üretilebilir; QEMU TCG serial boot; doğru ELF entry/initial stack/auxv; eksik handler'lar loglanır.
- En küçük Go main, typed allocation, synchronous function çağrıları, panic/crash tanılama, gerçek `write`/VM gibi startup contract. En az birkaç goroutine ve blocking/wakeup smoke testi, desteklenmeyen yol varsa açık fail. İlk EL1 SVC dispatch testleri; EL0/EL1 ayrım prototipi varsa hostile lower-EL testleri, production EL0 gate M03'te.
- En az 10 ardışık clean boot; test timeout, gerçek serial PASS ve controlled shutdown. Debug ayarları/eksik SMP, signal veya GC durumu ayrı etiketlenir.
- Exit: stock toolchain değişmemiş ve A yaklaşımı ileri çalışmaya değer kanıtlanmış olmalı. A çalışmazsa ADR/fallback; runtime fork yok. M00 geçişi tam runtime desteği demek değildir.

### M01: Shim foundations

- TCG reference, 1/2/4 CPU bring-up; MMU, PMM/VMM mappings, interrupt vectors, GIC/timer, PSCI veya uygun platform CPU initialization.
- Runtime contract'ta erişilen syscall'ların semantic tests; actual M lifecycle, futex/mmap/time semantics, TLS isolation, fault diagnostics ve no recursive shim.
- SMP smoke, blocked thread progress; clean init/stop; test profile'da allocation failure/timeout kontrollü gösterilir.

### M02: Full Go kernel-runtime acceptance

- Default GC ve async preemption ile 1/2/4 vCPU; goroutine spawn/join, channels/select, mutex/RWMutex, atomic, cancellation/timer, stack growth, çok sayıda GC cycle, allocation churn; free page/VA behavior ve bounded growth.
- CPU-bound loop + rakip goroutine (function call olmadan preemption), signal mask/altstack/restore, blocking M ve futex yarış testi; SMP migration ve FP/SIMD state correctness.
- IRQ burst ve deferred work sırasında GC/scheduler stress, watchdog, timer drift/latency, no lost event, user-domain erişim sınırı için hazırlanmış trap tests.
- Önerilen minimum: her CPU profili için 10 dakika stress, 25 clean boot, explicit timeout ve failures=0; GC pause histogram, peak RSS/page count, throughput, allocation ve scheduler metrics kaydı. Threshold ilk gerçek baseline'da raporlanır, keyfî performans sonucu uydurulmaz. HVF mümkünse ek doğrulama; TCG'de başarısızlığı maskelemez.
- GOROOT/checksum ve ELF provenance tekrar doğrulanır. M02 başarısız ise M03 geniş ABI işine başlama.

## 10. Go güncelleme politikası

İlk patch sürümü resmi release history'den seçilir. Sonraki Go patch veya minor sürümünde runtime syscall manifest, bootstrap ABI, arm64 assembly, signal/preemption, GC değişiklikleri ve linker layout diff'i incelenir; aynı M00–M02 testleri tekrar koşar. Upgrade yalnızca CI geçerse yapılır. Kernel kaynaklarındaki arch/shim değişikliği normaldir; GOROOT değişikliği yasaktır.

## Referanslar

- Go arm64 Linux syscalls: https://go.dev/src/runtime/sys_linux_arm64.s
- Go Linux runtime bootstrap: https://go.dev/src/runtime/rt0_linux_arm64.s ve https://go.dev/src/runtime/os_linux.go
- Go preemption: https://go.dev/src/runtime/preempt.go ve https://go.dev/src/runtime/signal_unix.go
- Go release history: https://go.dev/doc/devel/release — implementasyonda seçilen immutable tag esas alınır, canlı kaynaklar sürekli değişebilir.
- ARM exception model: https://developer.arm.com/documentation/102412/latest/
- QEMU virt boot/DTB: https://www.qemu.org/docs/master/system/arm/virt.html
- Biscuit paper: https://pdos.csail.mit.edu/6.828/2021/readings/biscuit.pdf
- TamaGo internals: https://github.com/usbarmory/tamago/wiki/Internals
