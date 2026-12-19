# ADR-0001 — Stock Go runtime'ı EL1t'de barındırma ve Go-ABI köprüsü

> **Güncelleme (M03, ADR-0004):** Runtime alanı artık TTBR0'ın üst yarısında (`0x8000_0000_0000`–`2^48`) çalışıyor. Kernel ELF'i stock linker'ın `-T 0x800000011000` seçeneğiyle bağlanıyor; FEAT_PAN varsa PAN açık. Bu ADR'deki EL1t / SP_EL0 / trap stack kararları aynen geçerli; alt yarı EL0 süreçlerine ayrıldı.

- **Durum:** Kabul edildi: proje sahibi M00 sonucunu kabul edip M01'i başlattı (2026-12-18)
- **Tarih:** 2026-12-18
- **Kapsam:** SHIM.md §2 A planı, §3–§4, §8; ARCHITECTURE.md §1, §4

## Bağlam

SHIM.md A planı stock `linux/arm64` Go ELF'inin EL1'de, SVC'lerinin current-EL vektöründe shim tarafından servis edilmesini ister. Üç somut sorun var:

1. Go arm64 frame'leri SP'nin **altına** yazar (`MOVD R29, -8(RSP)`); exception girişinin goroutine stack'ine dokunmaması gerekir.
2. Shim işlevleri (mmap/VMM, futex, clone, zamanlayıcı) Assembly'de yazılırsa büyük ve denetlenmesi zor olur; normal Go'da yazılırsa runtime'a reentrant girer.
3. Go linker'ı nosplit zincirlerini 792 bayt ile sınırlar.

## Karar

1. **EL1t çalışma modu.** Runtime EL1'de `SPSel=0` (SP_EL0) ile çalışır. Exception girişi donanım gereği `SPSel=1`'e geçer; trap'ler "current EL, SP0" vektör grubuna gelir ve TTBR1'deki, altında eşlenmemiş guard sayfası olan per-CPU **trap stack**'inde (SP_EL1) çalışır. Goroutine stack'ine hiç yazılmaz. "Current EL, SPx" grubu = shim içinde iç içe fault → emergency stack + kontrollü fatal. "Lower EL" grubu M03'e kadar fatal.
2. **Thread bağlamı TPIDR_EL1'de.** Giriş asm'i tüm GPR, SP_EL0, ELR, SPSR, TPIDR_EL0, FPSR/FPCR, Q0–Q31 ve ESR/FAR'ı mevcut thread'in context'ine kaydeder; dispatcher başka thread'e geçebilir, ortak restore yolu `ERET` yapar. `g` (R28) yalnız bu asm'de kaydedilir/geri yüklenir.
3. **Trap/boot bağlamında Go kodu, dar kurallarla.** Shim mantığı `//go:nosplit`, allocation'sız, pointer-store'suz (write barrier yok), bounds-check panic yolu olmayan Go'dur. Bu, Go'nun iç ABI'sine (ABI0→ABIInternal wrapper, R28=g, nosplit) bağımlı **tek** köprüdür ve `cmd/shimcheck` tarafından her build'de final ELF üzerinde doğrulanır: kökler `vectors` ve `bootEntry`; ulaşılabilir her fonksiyon shim/arch/platform paketinde veya `runtime.memmove`/`memclrNoHeapPointers`/`duff*` leaf allowlist'indedir; `morestack`, write barrier, panic, `g` kullanımı ve (izinli tek istisna dışında) dolaylı çağrı yoktur.
4. **Derin zincir yok.** Bloklayan syscall'lar yalnız durum işaretler; zamanlayıcı ve uyandırmalar `trapDispatch` sonunda tek noktadan çalışır. Fatal/shutdown, işaretçisiz global'lere istek yazıp `finalSwitch` ile ayrı bir final stack'e geçer (yığın gerçekten sıfırlanır; tek izinli dolaylı çağrı budur).
5. **Boot stub ayrı ve linksiz-PIC.** clang+lld ile derlenen Assembly stub (Linux arm64 Image protokolü) FDT'yi yürür, sayfa tablolarını kurar, stock ELF'i byte-exact yükler; entry sembolleri `mkimage` tarafından ELF sembol tablosundan çözülüp yalnız stub'ın parametre bloğuna yazılır. Go makine kodu patch'lenmez.

## Sonuçlar

- (+) GOROOT, compiler, linker ve runtime değişmeden kalır (`scripts/verify-goroot.sh`: resmi arşivle byte-identical).
- (+) Shim mantığı Go'da, test edilebilir (host testleri) ve makine kontrollü güvenlik özellikleri var.
- (−) Köprü Go iç ABI'sine bağlı; her Go patch/minor yükseltmesinde `shimcheck` + M00 gate zorunlu (SHIM.md §10).
- (−) Runtime alanı TTBR0'ın alt yarısında (heap 48-bit altı gerekir: Go `taggedPointer`). M03'te EL0 süreçleriyle aynı yarıyı paylaşacak: kernel bölgesi her kullanıcı tablosunda paylaşılan üst seviye girdiler + EL0 erişimsiz AP ile korunmalı; ASID/PAN tasarımı M03 ADR'si gerektirir.
- (−) nosplit 792 B sınırı shim karmaşıklığını sınırlar; derinleşen yollar `finalSwitch` benzeri açık stack geçişleri veya trap-dışı worker'lara (M01 deferred work) taşınmalı.

## Değerlendirilen alternatifler

- **Saf Assembly shim:** güvenli ama VMM/futex/epoll için denetlenemez boyut. Reddedildi.
- **Normal (split'li) Go handler'lar:** trap stack'inde `g.stackguard` karşılaştırması anlamsız → morestack bozulması. Reddedildi.
- **B planı (EL0 Go domain):** gerek görülmedi; A, M00 kanıtıyla ileri çalışmaya değer.
