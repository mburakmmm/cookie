# M01: Shim foundations (memory, interrupts, timer, SMP): mühendislik raporu

```text
Milestone / date: M01 / 2026-12-18 (temel: m00-pass)
Toolchain:        go1.27.5 resmi darwin-arm64 arşivi (sha256 fc3e42ad…d2b0), GOROOT byte-identical (verify-goroot PASS)
Target:           GOOS=linux GOARCH=arm64 GOARM64=v8.0 CGO_ENABLED=0; runtime fork/patch yok
QEMU / profiles:  11.1.4; -M virt,gic-version=3 -cpu max -accel tcg -m 1G, -smp 1/2/4 (MTTCG)
                  ek: virtualization=on (EL2 giriş), -cpu cortex-a72 + virtio-rng, HVF -cpu host + virtio-rng
Exit condition:   PASS (scripts/test-m01.sh 32/32) — M02 proje sahibi onayıyla
```

## 1. Uygulanan davranışlar

| Alan | Uygulama | Kanıt |
|---|---|---|
| GICv3 | Distributor (ARE, Group 1), redistributor wake (`GICR_WAKER`), sistem-register CPU arayüzü, PPI/SPI/SGI yapılandırma; adresler FDT'den (`platform/gicv3`) | tüm profiller |
| Timer ve M preemption | CNTV tek atımlık timer, trap çıkışında en erken olaya kurulur; 4 ms dilim; dilim sonunda M preempt (ADR-0002) | `m-preemption`: M00'da deadlock olan senaryo 22 ms'de serbest; `m-fairness` 42.4M/42.7M |
| Idle | WFI; kilit WFI süresince bırakılıyor; timer, PL011 RX ve SGI ile uyanma | `idle_wfi`, `console-rx-irq` (`uart_irqs=2`) |
| SMP | PSCI CPU_ON, stub `secondary_entry` (EL2 inişi dahil), CPU başına trap stack + guard, büyük shim kilidi, CPU başına durum, SGI ile idle uyandırma, IS TLB yayını | 1/2/4 CPU; `smp-parallel` (OS thread'lerine kilitli n işçi birlikte başlıyor; değişmezler: her işçinin kendi aralığındaki CPU payı > 0.6 ve toplam CPU süresi / birleşik aralık > 1.2; hızlanma ölçüm olarak raporlanır); tek iş parçacıklı TCG profili; `smp-mutex-atomic`; `smp-tlb-shootdown` stale=0 |
| Thread durumu | Preemption ve CPU göçü altında TPIDR_EL0 ve V8–V31 korunuyor; `CLREX` restore yolunda | `tls-isolation`, `fpsimd-preserved` (1 ve 4 CPU) |
| Bellek | Boşalan L3/L2/L1 tabloları geri kazanılıyor (break-before-make: önce bağlantı kesme, sonra TLBI, sonra free); firmware rezervasyonlarının (`/memreserve/`, `/reserved-memory`, DTB) frame allocator ile çakışması boot hatası | `pt-reclaim`: 21→53→21 tablo frame'i |
| Saatler | `CLOCK_PROCESS/THREAD_CPUTIME_ID` gerçek muhasebe | `thread-cputime` (CPU süresi ≤ onu kapsayan monotonic aralık) |
| Entropi | FEAT_RNG yoksa virtio-rng (virtio-mmio v2, polling); hiçbiri yoksa boot reddedilir | `virtio-rng-entropy`, `no-entropy-refused`, HVF |
| EL2 giriş | Birincil ve ikincil CPU EL2→EL1 (M00'da hiç test edilmemişti) | `el2-entry` (boot EL=2, 2 CPU) |
| Semantik testler | mmap/munmap/madvise, futex (EAGAIN/ETIMEDOUT/EINVAL/EFAULT/çapraz thread), clock, nanosleep, eventfd, epoll, close, sched_getaffinity, getrandom; errno'lar Linux 6.12 davranışına göre | `m01` modu, 38 test |
| Kontrollü hata | OOM'da (256 MiB) shim fatal + PSCI kapanış; panic ve fault tanılama; futex/epoll timeout | `oom-controlled`, `panic-diagnostics`, `fault-diagnostics` |

## 2. Test sonuçları

Ham kanıt: `artifacts/logs/m01-20261218T211629Z/` (yerel). Özet ve seçili serial log'lar `docs/m01/evidence/` altında.

| Gate (`scripts/test-m01.sh`) | Sonuç |
|---|---|
| m01 suite × 5 boot × {1, 2, 4} CPU | 15/15 PASS |
| M00 smoke × 3 × {1, 2, 4} CPU | 9/9 PASS |
| Serileştirilmiş vCPU (tek iş parçacıklı TCG, 4 CPU), EL2 giriş, virtio-rng, entropisiz red, console RX, OOM, panic, fault | 8/8 PASS |
| HVF ikincil profili (ayrı raporlanır, TCG sonucunu maskelemez) | PASS (2 CPU, speedup 1.96x) |
| M00 gate regresyonu (`test-m00.sh`, 10 boot + 3 profil) | 13/13 PASS |
| Host testleri (`make test-host`) | PASS (FDT: rezervasyon/çocuk/virtio/GIC/timer sorguları eklendi) |
| `shimcheck` | PASS. Geliştirme sırasında iki gerçek ihlal yakaladı: per-CPU dizisinde bounds-check panic yolu ve global string atamasındaki write barrier. İkisi de düzeltildi. |
| CI (GitHub Actions, macOS arm64) | M00 yeşil. İlk M01 CI çalıştırması 30/31 ile düştü: yüklü runner'da bir boot'ta 2 CPU hızlanması 0.94x ölçüldü. Bu, guest hatası değil, host paralelliğine bağımlı bir test kriteriydi. Kriter guest tarafı CPU meşguliyetine çevrildi ve tek iş parçacıklı TCG profili eklendi. İkinci çalıştırmada aynı türden bir sorun `timer-latency`'de çıktı: serileştirilmiş vCPU'larda en kötü gecikme 798 ms. Bu testin doğruluk kriteri artık "erken yok, kayıp yok (< 5 s)"; gecikme ölçüm olarak raporlanıyor. Üçüncü çalıştırmada iki kriter daha düzeltildi: `thread-cputime` artık CPU süresini onu kapsayan monotonic aralıkla karşılaştırıyor (önceki karşılaştırmada aralık kapsamıyordu), `smp-parallel` ise yukarıdaki katılım/toplam kriterine geçti. Dördüncü çalıştırmada bir CPU'nun payı 0.05 çıktı. Kök neden testin goroutine dağılımını Go'nun iş çalma zamanlamasına bırakmasıydı. Test, n işçiyi OS thread'lerine kilitleyip birlikte başlatacak şekilde yeniden kuruldu. Beşinci çalıştırma (ve yerel HVF) bir ölçüm hatasını ortaya çıkardı: CPU başına meşgul süre yalnızca trap sınırlarında kesinleşiyor ve n thread n CPU'dayken hiç trap olmuyor; paylar 0.00 ile 4.27 arasında çıkıyordu. Ölçüm, her işçinin kendi thread CPU saatini ve monotonic saatini syscall ile okumasına çevrildi. Değişmezler: kendi CPU payı > 0.6 ve toplam CPU / birleşik aralık > 1.2. Yerelde MTTCG, serileştirilmiş TCG ve HVF 4 CPU'da paylar 0.99–1.00, eşzamanlılık 3.55–3.99. `m-fairness` de aynı ilkeyle thread CPU süresine geçti. Bu düzeltmelerin hiçbiri shim'in bir hatasını örtmüyor: düşen her koşu host zamanlamasını ölçüyordu. |

## 3. Ölçümler (TCG temel değerleri, eşik değil)

- m01 boot süresi (host wall): 0.83–0.95 s. Guest uptime 0.74–0.87 s.
- `time.Sleep(1ms)` gecikme fazlası (yerel MTTCG): ortalama 0.37–0.47 ms, en kötü 1.55 ms (4 CPU). HVF'de ortalama 0.28 ms. GitHub runner'ında, tek iş parçacıklı TCG ve 4 vCPU ile: ortalama 44 ms, en kötü 798 ms (emülatör zamanlaması).
- Paralel hızlanma (yerel, MTTCG): 2 CPU 1.86–2.09x, 4 CPU 3.29–3.51x; CPU meşgul payı 0.91–1.00. Tek iş parçacıklı TCG'de ~0.97x, ama meşgul payı ≥ 0.76. Hızlanma host'a bağlı bir ölçüm; geçme koşulu değil.
- 4 CPU m01 boot'u başına: ~1.1 k IRQ (timer 536, SGI 556), 76 preemption.

## 4. Kalan riskler ve eksikler

1. **Sinyal teslimi yok (M02).** sysmon artık çalıştığı için runtime async preemption için `tgkill` gönderiyor; bu çağrı ENOSYS döndürüyor ve sayılıyor (`signals_requested`). Goroutine düzeyinde preemption hâlâ yalnızca senkron safepoint'lerde oluyor.
2. **Büyük shim kilidi** syscall yoğun SMP iş yüklerinde darboğaz olabilir; çekişme ölçümü M02'de.
3. **Paylaşılan SPx emergency stack.** İki CPU'da eşzamanlı iç içe fault yalnızca tanıyı bozar; per-CPU yapılması M02'de.
4. **Reserved-memory carve-out yok.** Çakışma algılanıp boot reddediliyor; QEMU virt'te çakışma olmuyor.
5. **virtio-rng tek kuyruk, polling.** Genel VirtIO çekirdeği M06'da.
6. 4 CPU'dan fazlası (`maxCPUs = 8`) ve 16'dan büyük Aff0 değerleri test edilmedi.
7. **HVF:** yalnız 2 CPU ve tek boot ile koşuldu. M02'de tam profil olarak koşulacak.

## 5. Token ekonomisi

- **Graphify:** M01 sonunda `graphify update .` çalıştırıldı (yerel, LLM kullanılmadı). Assembly dosyaları doğrudan kaynaktan doğrulandı.
- **RTK:** proje kapsamında 135 komut, ~8.9 K token tasarruf (%22.0). M00'da %11.6 idi. Gate çıktıları RTK filtresi olmadan dosyaya yazıldı.

## 6. Sonraki faz

M02 (Go runtime maturity): sinyal teslimi (AArch64 sigframe, `rt_sigreturn`, altstack) ve async preemption; 25 temiz boot; her CPU profili için 10 dakikalık stres; GC pause, RSS ve throughput metrikleri; HVF'nin tam ikincil profil olması; kilit çekişmesi ölçümü; per-CPU emergency stack.
