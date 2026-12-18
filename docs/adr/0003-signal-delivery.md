# ADR-0003: Runtime-domain signal delivery (M02)

- Durum: Kabul edildi (M02 uygulaması; proje sahibi M02'yi başlattı, 2026-12-19)
- İlgili: SHIM.md §7 (GC ve async preemption), ADR-0001 (EL1t runtime alanı), ADR-0002 (IRQ/SMP/kilit)

## Bağlam

Stock Go 1.27 linux/arm64 runtime'ı sinyallere üç yerde dayanır: goroutine async preemption (sysmon, `tgkill(pid, tid, SIGURG)`), bellek hatalarının panic'e dönüşmesi (SIGSEGV/SIGBUS → `sigpanic`) ve kendi çıkış yolları (`dieFromSignal`). M01 sonunda `tgkill` ENOSYS dönüyordu. Bu yüzden call içermeyen döngüler goroutine düzeyinde preempt edilemiyordu, nil dereference da recover edilebilir panic yerine shim fatal'ı oluyordu.

## Karar

Shim, runtime alanı için Linux 6.12 arm64 sinyal semantiğini uygular (`shim/signal.go`):

1. **Üretim:** thread'e yönelik (tgkill, hatalar) ve sürece yönelik (kill) bekleyen kümeler. Standart sinyaller birleşir. RT sinyalleri hedef başına bir kez bekler, ikincisi EAGAIN alır (RLIMIT_SIGPENDING hatası); sessizce birleştirilmez. Hedef engellemişse sinyal üretimde atılmaz.
2. **Bildirim:** başka CPU'da çalışan hedefe SGI 0 gönderilir, teslim o CPU'nun trap çıkışında olur. Bloklu hedefin syscall'u kesilir. Thread, teslim edilebilir bekleyen sinyalle hiç uyumaz: `block()` uyumadan önce kontrol eder (lost-wakeup sınıfı yarışı kapatır).
3. **Teslim:** runtime alanına dönüşte (trap çıkışı, `deliverPending`), en düşük numara önce, her dönüşte bir frame. Frame Linux `rt_sigframe`'idir: siginfo, ucontext/sigcontext, `fpsimd_context`, hatalarda `esr_context`, terminator ve üstte AArch64 frame record. Handler girişinde x0=sig, x1=&info, x2=&uc, x29=frame record, x30=restorer olur. SA_RESTORER yoksa x30 shim'in `sigreturnTramp`'idir (vDSO yerine).
4. **`rt_sigreturn`:** frame yeniden doğrulanır. Mod/DAIF zorla runtime değerine alınır; runtime yalnız NZCV'yi değiştirebilir, böylece EL veya maske yükseltemez. Kayıtlar, FP/SIMD, maske ve alt stack geri yüklenir. Bozuk frame SIGSEGV'e (SI_KERNEL) dönüşür.
5. **Syscall kesme:** ERESTARTSYS sınıfındakiler (zaman aşımsız futex, konsol/eventfd okuma) SA_RESTART ile yeniden başlar: ELR−4, x0 = orijinal ilk argüman. ERESTART_RESTARTBLOCK/NOHAND sınıfındakiler (nanosleep `*rem` ile, zamanlı futex, epoll_pwait) EINTR döner. epoll_pwait'in geçici maskesi uygulanır; orijinal maske dönüşte ya da handler sonrasında `uc_sigmask` ile geri gelir.
6. **Senkron hatalar:** EL1t'den gelen data/instruction abort, PC/SP hizalama, BRK ve tanımsız komut sırasıyla SIGSEGV (MAPERR, VMA varsa ACCERR), SIGBUS (ADRALN), SIGTRAP veya SIGILL olarak zorla teslim edilir. Sinyal engellenmişse, yok sayılıyorsa veya SIG_DFL ise runtime alanı "signal ile öldürüldü" olarak durur: `[shim] KILLED signal=N`, register dökümü, `EXIT code=128+N`.
7. **PID 1:** runtime alanı TGID 1'dir. Linux init kuralı (SIGNAL_UNKILLABLE) uygulanır: SIG_DFL eylemli zorlanmamış sinyaller düşürülür. Örneğin `dieFromSignal(SIGTERM)` sonrası runtime kendi `exit`'ine düşer, container içindeki Go PID 1 ile aynı davranır.

Aynı değişiklikle iki dayanıklılık açığı kapandı (dış inceleme ve M01 raporu):

- **Kilitsiz nested fatal yol:** `trapDispatch` SPx/lower-EL türlerini kilit almadan fatal yola gönderir. Hatayı alan CPU büyük kilidi zaten tutuyor olabilir ve eski yol deadlock'a gidiyordu.
- **CPU başına kaynaklar:** emergency stack ve nested context artık CPU başına; MPIDR Aff0 ile indekslenir (QEMU virt GICv3'te ≤ 8 CPU için tekil).
- **`Snapshot()`:** IRQ maskeli ve büyük kilit altında kopyalar. Hedef bellek önceden yazılır, böylece kilit tutulurken demand-fault olmaz.

## Sonuçlar

- Go async preemption doğal olarak çalışır (`asyncpreemptoff` yok). STW GC call içermeyen döngüleri durdurabilir.
- nil/geçersiz adres erişimi recover edilebilir `runtime.Error` olur ve `Addr()` doğru si_addr'i verir.
- M00/M01 `fault` profilinin beklentisi değişti: artık Go panic'i ve exit 2 bekleniyor, Linux'taki gibi. Shim'in işlenmemiş-hata dökümü `fault-dfl` profilinde test edilir.
- Uygulanmayanlar (ENOSYS, etiketli): rt_sigsuspend, rt_sigtimedwait, rt_sigqueueinfo, rt_sigpending, signalfd, iş kontrolü durdurmaları (süreç düzeyi stop durumu M03'ten önce yok). Stock runtime bunları çağırmaz.
- Büyük kilit korunur. Çekişme artık ölçülüyor (`lock_*` istatistikleri): 4 CPU'da 10 dk stres sırasında alımların %34'ü çekişmeli, bekleme toplam CPU süresinin ~%10'u (docs/m02/REPORT.md §3). İnce taneli kilit bir M03+ kararıdır ve bu ölçümlerle verilecek.
