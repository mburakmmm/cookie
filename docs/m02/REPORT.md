# M02: Go runtime maturity (signals, async preemption, stress): mühendislik raporu

```text
Milestone / date: M02 / 2026-12-19 (temel: m01-pass)
Toolchain:        go1.27.5 resmi darwin-arm64 arşivi, GOROOT byte-identical (verify-goroot PASS); runtime fork/patch yok
Target:           GOOS=linux GOARCH=arm64 CGO_ENABLED=0; default GC, async preemption açık (asyncpreemptoff/GOGC=off yok)
QEMU / profiles:  11.1.4; -M virt,gic-version=3 -cpu max -accel tcg -m 1G, -smp 1/2/4 (MTTCG); tek iş parçacıklı TCG 4 vCPU;
                  ikincil: HVF -cpu host + virtio-rng (2/4 vCPU, 120 s stres)
Exit condition:   PASS (scripts/test-m02.sh 33/33; M00 13/13 ve M01 32/32 regresyon) — M03 proje sahibi onayıyla
```

## 1. Uygulanan davranışlar

| Alan | Uygulama | Kanıt |
|---|---|---|
| Sinyal üretimi | tgkill (thread), kill (süreç; hedef 1 veya 0, -1 → ESRCH), standart sinyaller birleşir, RT sinyali hedef başına bir kez (ikincisi EAGAIN), engellenmiş sinyal üretimde atılmaz, PID 1 (init) kuralı | `kill-tgkill-notify`, `kill-errors`, `rt-signal-queue`, `sigterm-pid1` |
| Teslim | Trap çıkışında Linux `rt_sigframe` (siginfo, ucontext/sigcontext, fpsimd_context, hatalarda esr_context, terminator, frame record); sa_mask/NODEFER/RESETHAND/ONSTACK/RESTART/SIGINFO/RESTORER; alt stack ve SS_AUTODISARM; başka CPU'daki hedefe SGI | `async-preempt`, `sigaltstack-query`, `sigmask-pending` |
| `rt_sigreturn` | Frame doğrulama (sabit kısım + kayıtlar tek tek); PSTATE'te yalnız NZCV değiştirilebilir (mod/DAIF zorla runtime değeri); x0–x30, sp, pc, V0–V31, FPSR/FPCR, maske, alt stack geri yükleme; bozuk frame → SIGSEGV | `gpr-across-signals`, `fpsimd-across-signals`, `tls-across-signals` (0 uyumsuzluk, binlerce frame) |
| Kesilen syscall'lar | ERESTARTSYS sınıfı (zaman aşımsız futex, konsol/eventfd okuma) SA_RESTART ile yeniden başlar; nanosleep (`*rem`), zamanlı futex, epoll_pwait EINTR; epoll_pwait geçici maskesi; bloklamadan önce bekleyen sinyal kontrolü | `nanosleep-eintr`, `futex-sa-restart`, `futex-timed-eintr`, `epoll-pwait-sigmask` |
| Senkron hatalar | Data/instruction abort → SIGSEGV (MAPERR; VMA varsa ACCERR), hizalama → SIGBUS (ADRALN), BRK → SIGTRAP, tanımsız komut → SIGILL; işlenemiyorsa "signal ile öldürüldü" (KILLED, dump, 128+N) | `sigsegv-nil-panic`, `sigsegv-maperr-addr`, `sigsegv-accerr-addr`, `sigbus-align-addr`, `fault-sigsegv-panic`, `fault-sig-dfl-killed`, `sigill-crash` |
| Async preemption | Stock runtime'ın sysmon → tgkill(SIGURG) → `asyncPreempt` yolu değiştirilmeden çalışıyor | call içermeyen döngüler varken 20×1 ms sleep ve STW GC (~30 ms) tamamlanıyor; `goroutine-fairness` (P başına 4 döngü; hepsi 30 s liveness sınırı içinde ilerliyor, süre ölçüm) |
| Bellek | madvise/munmap toplu TLB invalidation (≤32 sayfa VA başına, üstü tek VMALLE1IS; frame'ler invalidation'dan sonra serbest); runtime'ın geri verdiği bellek PMM'ye dönüyor | `memory-returned` (64 MiB → 16384+ frame geri) |
| Dayanıklılık | Kilitsiz nested fatal yolu; CPU başına emergency stack ve nested context; `Snapshot()` IRQ maskeli ve kilit altında; run.sh timeout'u 124 olarak raporluyor, gate'ler QEMU çıkış durumunu kontrol ediyor | ADR-0003, `scripts/run.sh` |
| Ölçüm | Büyük kilit: alım, çekişme, spin, bekleme süresi; TLBI sayaçları; sinyal sayaçları | `[shim] STATS` satırları |

## 2. Test sonuçları

`artifacts/logs/m02-20261219T000723Z/` (yerel). Özet ve seçili serial log'lar `docs/m02/evidence/` altında.

| Profil | Sonuç |
|---|---|
| m02 suite, 25 temiz boot (1 CPU ×9, 2 CPU ×8, 4 CPU ×8), her biri 22 test | 25/25 PASS |
| Stres 600 s, 1 / 2 / 4 CPU (bütünlük, liveness, sinyaller, bellek sınırı) | PASS / PASS / PASS |
| Tek iş parçacıklı TCG, 4 vCPU, m02 suite | PASS (36.7 s) |
| fault (SIGSEGV → Go panic, exit 2) / fault-dfl (KILLED signal=11, exit 139) / sigill / sigterm (PID 1) | PASS ×4 |
| HVF ikincil: m02 2 ve 4 CPU, stres 120 s 4 CPU (ayrı raporlanır) | PASS ×3 |
| Regresyon: M00 gate / M01 gate | 13/13, 32/32 |
| Host: `go test ./shim/... ./platform/... ./cmd/...` (yeni: `TestSigframeLayout`) | PASS |

Stres her pencerede (10 s) her işçinin ilerlediğini kontrol eder. İşçiler: tahsis churn, kanal hattı, Mutex/RWMutex/atomic, spawn/join + context iptali, stack büyümesi, call içermeyen döngüler, timer probu, kilitli thread'lerde GPR/FP/TLS kontrolü, sinyal fırtınası, açık GC. Hiçbir pencerede takılan işçi olmadı ve bütünlük ihlali sıfır.

### CI (GitHub Actions, macOS arm64, 3 vCPU, TCG)

İlk M02 CI çalıştırmasında (`bdf027e`) M00 13/13, M01 32/32 ve M02'de 3 × 600 s stres ile 25 boot geçti. Düşen tek test, serileştirilmiş TCG profilindeki `goroutine-fairness` oldu: sabit 1 s pencerede 16 goroutine'den biri hiç çalışmadı (en az 0, en çok 598 burst). Kriter host zamanlamasına bağlıydı. Test 30 s liveness sınırlı değişmeze çevrildi: preemption yoksa bekleyen goroutine'ler hiç ilerlemez, yani hata yine yakalanır. CI'daki 4 CPU stres baseline'ı yüklü runner'ı yansıtıyor: GC pause p99 ≤ 58.7 ms, kilit bekleme 17 dk (3 host çekirdeğinde 4 vCPU). İkinci çalıştırmada (`b8c4d51`) M01'in serileştirilmiş profilinde `smp-parallel` düştü: işçilerden birinin kendi CPU payı 0.50, eşzamanlılık 1.78. M02 ile runtime artık kilitli işçileri async-preempt ediyor; bu sırada kilitli M bekliyor ve P başka bir M'ye geçiyor (`stoplockedm`). Yani M01'deki "her işçiye kendi CPU'su" (> 0.6) değişmezi stock runtime davranışıyla artık geçerli değil. Alt sınır "aç kalmadı" (> 0.25) oldu; paralellik kanıtı eşzamanlılık (> 1.2) ölçütünde kalıyor. Üçüncü çalıştırmada (`936d1de`) gerçek bir shim hatası çıktı. 1 CPU'daki bir m02 boot'unda `rt_sigreturn` geçerli bir frame'i reddetti (§4). Düzeltmeden sonra yerel tam gate yeniden koşuldu; bu rapordaki kanıt ve baseline'lar o koşudan. Nihai CI sonucu (`7f83b26`, `m02-pass`): **yeşil**; M00 13/13, M01 32/32, M02 33/33 (3 × 600 s stres dahil; HVF runner'da yok, SKIP).

## 3. Baseline ölçümleri (eşik değil; MTTCG, yerel host)

| Ölçüm | 1 CPU | 2 CPU | 4 CPU | HVF 4 CPU (120 s) |
|---|---|---|---|---|
| GC döngüsü / 10 dk | 9 302 | 19 447 | 28 308 | 55 561 (2 dk) |
| GC pause p50 / p99 / max | ≤164 µs / ≤393 µs / ≤1.6 ms | ≤393 µs / ≤2.1 ms / ≤10.5 ms | ≤918 µs / ≤2.6 ms / ≤12.6 ms | ≤66 µs / ≤164 µs / ≤393 µs |
| 1 ms sleep gecikme fazlası p50 / p99 / max | 95 µs / 28 ms / 132 ms | 126 µs / 45 ms / 149 ms | 395 µs / 25 ms / 96 ms | — |
| Toplam tahsis | 19.7 GiB | 40.4 GiB | 54.8 GiB | — |
| heap_sys tepe / frame tepe | 14 MiB / 3238 | 18 MiB / 3879 | 22 MiB / 4520 | — |
| Teslim edilen sinyal (= sigreturn) | 67 968 | 169 994 | 784 985 | 1 237 914 |
| Büyük kilit: çekişmeli alım / bekleme | %0 / 0 s | %10.2 / 24.3 s | %33.7 / 3 dk 57 s | %24.5 / 24.1 s |

Yorum:

- **Büyük kilit:** 4 CPU'da toplam CPU süresinin (~2400 CPU-saniye) ~%10'u kilit beklemesine gidiyor. Ana kaynak sinyal fırtınası ile syscall/fault yoğunluğu. İnce taneli kilit henüz gerekmiyor, ama M03'te syscall yolunun bölünmesi için ölçüm tabanı bu tablo.
- **Timer p99 (27–45 ms):** TCG altında vCPU'ların host tarafından zamanlanmasını yansıtıyor. HVF'de bu değerler (M01) alt-milisaniye.
- **Bellek:** ikinci yarı tepe frame sayısı ilk yarının %25 + 8 MiB sınırının altında (sızıntı yok).

## 4. Bulunan ve düzeltilen hatalar

| Hata | Bulgu | Düzeltme |
|---|---|---|
| Kilit tutulurken nested exception → aynı CPU'da deadlock (dış inceleme) | Kod incelemesi | Fatal yol kilit almıyor; CPU başına emergency stack/context |
| `Snapshot()` SMP'de tutarsız okuma (dış inceleme) | Kod incelemesi | IRQ maskeli, kilit altında, önceden dokunulmuş hedef |
| Timeout'ların gözden kaçması (dış inceleme) | Gate'te tek iş parçacıklı TCG profili 600 s'de takıldı ama QEMU SIGTERM'de 0 döndüğü için "missing POWEROFF" olarak görüldü | run.sh watchdog işareti → status 124; gate'ler QEMU çıkış durumunu kontrol ediyor |
| `rt_sigreturn` alt stack'in tepesindeki geçerli frame'i "okunamaz" sayıp runtime alanını SIGSEGV ile öldürüyordu (sabit 4688 B okunabilirlik şartı; frame ~1.1 KB) | CI, 1 CPU, 25 boot'tan biri (bellek yerleşimine bağlı) | Kayıtlar Linux gibi tek tek doğrulanıyor; deterministik regresyon testi `sigframe-at-stack-top` (eski kodda her seferinde KILLED) |
| 64 MiB madvise kilit altında dakikalar sürdü | Monitor ile vCPU PC'leri: 1 CPU TLBIVA döngüsünde, 3 CPU SpinLock'ta | Toplu TLB invalidation (break-before-make korunarak) |
| Bloklamadan hemen önce gelen sinyal kaybolabilirdi | Tasarım incelemesi | `block()` bekleyen teslim edilebilir sinyali kontrol ediyor |
| Kilitli asm döngüsü tek P'yi tutup testi aç bırakıyordu | 1 CPU'da test takıldı (test hatası: Go asm'i async-preempt etmez) | Testte `Gosched` |

## 5. Sapmalar, kısmi ve uygulanmayanlar

- **Uygulanmayanlar (ENOSYS, etiketli):** rt_sigsuspend, rt_sigtimedwait, rt_sigqueueinfo, rt_sigpending, signalfd, iş kontrolü durdurmaları. Stock runtime bunları çağırmaz; M03'te EL0 Linux ABI'si için gerekecekler.
- **RT sinyal kuyruğu:** derinlik 1, ikinci gönderim EAGAIN. Linux'ta derinlik RLIMIT_SIGPENDING kadardır; hata kodu Linux'un aynısı, kapasite daha küçük.
- **Yeniden sınıflandırılan beklenti:** M00 ve M01 `fault` profilinin beklentisi M02'de değişti (shim fatal yerine Go panic, exit 2). Bu Linux davranışıdır; shim'in işlenmemiş-hata dökümü `fault-dfl` ile test ediliyor.
- **Ölçüm sınırı:** CPU başına emergency stack MPIDR Aff0 ile indeksleniyor. QEMU virt GICv3'te ≤ 8 CPU için tekil; daha fazla CPU veya farklı topoloji M03+ işi.
- **Doğrulanmayan:** 4'ten fazla CPU; HVF'de 10 dk stres (yalnız 120 s, ikincil); fiziksel donanım (kapsam dışı).
- **Süre:** gate stres süresi `STRESS_SECS` (varsayılan 600). CI de 600 s koşar.

## 6. Kalan riskler

1. Büyük kilit 4 CPU'da %34 çekişmeli. Daha fazla CPU veya EL0 syscall yükünde darboğaz olacak.
2. Async preemption sinyalleri yük altında yoğun (4 CPU'da ~1300/s). Teslim maliyeti ölçüldü ama optimize edilmedi.
3. TCG zamanlama değerleri host'a bağlı; gecikme ve throughput eşikleri yalnız ölçüm.

## 7. Token ekonomisi

- **Graphify:** `GRAPHIFY_BACKEND=none graphify update .` ile yerel güncellendi. Assembly (vektörler, sigreturn trampolini, IRQ maskeleme) kaynak üzerinden doğrulandı.
- **RTK:** proje kapsamında 230 komut, ~15.8 K token tasarruf (%26.3). `rtk discover`: bu oturumda Bash komutlarının %23.9'u RTK ile.

## 8. Sonraki adım

M03 (EL0 ve Linux süreç modeli) proje sahibi onayıyla.
