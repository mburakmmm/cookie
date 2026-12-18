# M00 — Stock Go ARM64 runtime fizibilitesi: mühendislik raporu

```text
Milestone / commit / date: M00 / commit yok (git init yapıldı, commit kullanıcı onayı bekliyor) / 2026-12-18
Toolchain + SHA:  go1.27.5 resmi darwin-arm64 arşivi, sha256 fc3e42ad253316ca380b8c79650e5949a2070035240bcba14020400eef19d2b0
                  GOROOT = arşivle byte-identical (scripts/verify-goroot.sh PASS), salt-okunur
                  Hedef GOOS=linux GOARCH=arm64 GOARM64=v8.0 CGO_ENABLED=0, -trimpath -buildvcs=false -ldflags=-buildid=
QEMU + profile:   QEMU 11.1.4, -M virt,gic-version=3 -cpu max -accel tcg -m 1G -smp 1 (Linux arm64 Image boot, EL1 giriş)
Host:             macOS 27.2.1, Apple Silicon (arm64); Homebrew clang + lld 23.1.7 (yalnız boot stub)
Exit condition:   PASS (A yaklaşımı ileri çalışmaya değer) — proje sahibi onayı ile M01
```

## 1. Uygulanan bileşenler

| Bileşen | Dosya | Not |
|---|---|---|
| Boot stub (ARM64 asm) | `arch/arm64/boot/boot.S`, `link.ld`, `bootinfo.h` | Linux Image header, EL2→EL1 (test edilmedi), FP/SIMD, erken vektörler, FDT yürüyüşü (memory + pl011, kök hücre 2/2 kontrolü), bump frame allocator, 4 KiB/48-bit tablolar (TTBR1 physmap, TTBR0 identity + ELF), ELF64 doğrulama (bounds, congruence, overlap, W^X, PT_INTERP/PT_TLS red), D-cache invalidate, MMU on |
| Shim giriş (Go asm) | `shim/entry_arm64.s`, `ctx_arm64.h` | 2 KiB hizalı vektör tablosu, EL1t/SP_EL1 trap stack, tam context save/restore (GPR+Q0–31+FPSR/FPCR+TPIDR_EL0), nested→emergency stack, `bootEntry`, `finalSwitch` |
| Shim çekirdek (nosplit Go) | `shim/*.go` | trap dispatch, demand paging, PMM (bump+free list), sayfa tabloları, VMA yöneticisi, thread/zamanlayıcı (tek CPU, blok noktalarında geçiş), futex, clone/exit, zaman, sinyal durumu, fd tablosu, eventfd, epoll, getrandom (RNDR), PSCI kapanış, istatistik |
| Arch / platform | `arch/arm64`, `platform/fdt`, `platform/qemuvirt` | sysreg/barrier/TLBI, HWCAP türetme; allocation'sız FDT okuyucu; PL011, PL031, PSCI (adresler FDT'den) |
| Host araçları | `cmd/mkimage`, `cmd/shimcheck` | İmaj + provenance manifest (ELF byte'ları değişmez, buildinfo doğrulama); trap/boot yolu makine doğrulaması |
| Test kernel | `kernel/m00` | Sıradan Go programı: smoke / panic / fault profilleri |
| Otomasyon | `scripts/*.sh`, `Makefile`, `.github/workflows/m00.yml` | toolchain pin+verify, build, run, gate, env kaydı; CI dosyası **henüz CI'da koşmadı** |

Kararlar: `docs/adr/0001-el1t-runtime-domain.md` (onay bekliyor). Runtime sözleşmesi: `docs/m00/RUNTIME_CONTRACT.md`.

## 2. Gerçek test sonuçları

Ham kanıt: `artifacts/logs/m00-20261218T201922Z/` (yerel, commit edilmez; özet + seçili serial log kopyası `docs/m00/evidence/`) (serial log'lar, `summary.txt`, `timing.txt`, `sha256.txt`, `env.txt`, manifest). İmaj sha256 `ec5a64cc…3fd45f`, kernel ELF `5956a1bf…cb4b8a`, stub `f98f05dc…77829c`.

| Test | Sonuç |
|---|---|
| `scripts/test-m00.sh` — 10 ardışık smoke boot (TCG, 1 vCPU) | **10/10 PASS**, her boot 16/16 M00 TEST PASS, `EXIT code=0`, PSCI POWEROFF |
| panic profili (Go runtime traceback + exit 2) | PASS |
| fault profili (0x10'a yazma → shim fatal, ESR/ELR/FAR + register dökümü, exit 255) | PASS |
| syscall trace profili (`shim.trace=1`) | PASS (1994 çağrı kaydı) |
| `-smp 2` (ikincil CPU açılmadan) | PASS (ad-hoc, gate dışında) |
| HVF (`-accel hvf`) | **FAIL (kontrollü)**: host CPU FEAT_RNG sunmuyor → AT_RANDOM için gerçek entropi yok; shim sahte değer üretmeyi reddedip PSCI ile kapandı |
| Host birim testleri (`make test-host`) | PASS: FDT (gerçek QEMU DTB + 3000 rastgele bozulma), HWCAP, bootinfo/ctx layout, VMA/mmap/munmap/madvise semantiği; `go vet` temiz (`unsafeptr` ve entry asm için `framepointer` gerekçeli kapalı) |
| `shimcheck` | PASS: 122 trap/boot fonksiyonu; runtime girişi, morestack, write barrier, `g` kullanımı yok. Geliştirme sırasında gerçek bir ihlali (FDT'de `runtime.panicBounds`) yakaladı |
| Tekrarlanabilirlik | Temiz `go clean -cache` sonrası imaj ve ELF SHA-256 aynı |

Smoke kapsamı: typed allocation (ağaç/slice/map/string), senkron çağrılar, stack growth (copystack), interface dispatch, 8 worker channel, 16 goroutine mutex, ping-pong, `time.Sleep`/Timer/select/`time.After` (netpoll üzerinden), walltime (PL031), 3 zorlanmış GC (numgc=15), `LockOSThread` ile çoklu M (clone=6, peak 7 thread).

## 3. Ölçümler (TCG, 10 boot; tahmin değil)

- Host wall süresi / boot: ort. 0.251 s, maks 0.255 s. Guest uptime (shim → exit): 172.6–176.5 ms.
- Fiziksel bellek: handoff'ta 228 606 boş frame; tepe 4 441–4 657 frame (≈17–18 MiB); çıkışta 1 697 (madvise DONTNEED geri kazanımı çalışıyor). Sayfa tablosu frame'i: 31.
- Smoke boot başına: ~7.3 k trap, ~2.77 k syscall (1.7 k `clock_gettime`: vDSO yok), 28 context switch, 4.6 k demand fault, 227 madvise. tgkill çağrısı: 0.
- Boot stub 32 KiB; imaj 2.64 MB.

## 4. Teknik riskler ve eksikler (açıkça etiketli)

1. **Sinyal teslimi yok** (tgkill/kill → ENOSYS, rt_sigreturn fatal). Async preemption ve SIGSEGV→panic çevrimi çalışmaz; bu iş yükünde runtime tgkill'e ihtiyaç duymadı. M02 kapısının ana riski: AArch64 sigframe/ucontext, altstack, restorer.
2. **M (thread) preemption yok**: tek CPU, geçiş yalnız bloklayan syscall/yield/exit'te; IRQ/timer yok (DAIF maskeli, idle = polling). Sistem çağrısı yapmayan sıkı döngü diğer M'leri aç bırakır. M01: GICv3 + timer + deferred work.
3. **SMP yok** (online maske = boot CPU). Futex atomikliği tek-CPU+maskeli exception varsayımına dayanır.
4. **Go iç ABI köprüsü** (ADR-0001): Go yükseltmesinde `shimcheck` + gate zorunlu. nosplit 792 B sınırı yapısal kısıt.
5. **Adres alanı**: runtime TTBR0 alt yarısında; M03'te EL0 süreçleriyle paylaşım tasarımı gerekiyor.
6. **Entropi**: yalnız FEAT_RNG; HVF/çoğu Apple Silicon host'ta yok → virtio-rng gerekli (ikincil platform şu an bloklu).
7. Diğer: `mprotect`, `prlimit64` unsupported; CPU-time saatleri EINVAL; epoll iç içe değil, fd tablosu 64; eventfd bloklayan taşma yazımı raporlanıyor (emüle edilmiyor); sayfa tablosu frame'leri geri kazanılmıyor; EL2→EL1 yolu test edilmedi; pre-MMU cache bakımı TCG'de doğrulandı, gerçek donanımda değil; `-race` kullanılmadı (bare-metal iddiası yok).

## 5. Token ekonomisi

- Graphify: `GRAPHIFY_BACKEND=none graphify extract . --code-only` → 291 düğüm, 851 kenar, 17 topluluk (hosted model kullanılmadı). Assembly (`.S`/`.s`) ve `.h` sembolleri grafikte yok — bu dosyalar doğrudan kaynaktan doğrulandı. Grafik M00 sonunda `graphify update .` ile güncellendi.
- RTK: proje kapsamı `rtk gain -p`: 47 komut, ~2.9 K token tasarruf (%11.6). `rtk discover`: oturumdaki 124 Bash komutunun %18.5'i RTK üzerinden; ~1.9 K token kaçırılmış fırsat (çoğu `GOOS=… go build`, `ls`). **Kural sapması**: kod henüz yokken (oturumun ilk yarısı) Graphify sorgusu yapılamadı; bazı komutlar RTK'sız çalıştı — sonraki milestone'da `rtk go build` ve wrapper script'ler RTK ile çağrılmalı. Ham kanıtlar RTK filtresiz dosyalara yazıldı.

## 6. Sonraki faza geçiş

M00 çıkış kriterleri (SHIM.md §9 M00, ROADMAP M00) sağlandı: stock toolchain değişmedi, tekrar üretilebilir artifact + checksum, TCG serial boot, doğru ELF entry/initial stack/auxv, eksik handler'lar loglanıyor, minimal Go main + allocation + çağrılar + panic/crash tanılama + goroutine/blocking-wakeup, ≥10 ardışık temiz boot ve kontrollü kapanış. **A yaklaşımı için B fallback'ine gerek görülmedi.**

Karar gerektirenler: (1) ADR-0001 onayı, (2) M01'in başlatılması (öncelik: GICv3+timer IRQ ve M preemption, PSCI ile SMP 1/2/4, sinyal teslimi tasarımı, virtio-rng), (3) git commit.
