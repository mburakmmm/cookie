# ADR-0004: EL0 Linux processes, VA split and the kernel upcall path (M03)

- Durum: Kabul edildi (M03 uygulaması; proje sahibi M03'ü başlattı, 2026-12-19)
- İlgili: ADR-0001 (EL1t runtime alanı), ADR-0002 (IRQ/SMP/kilit), ADR-0003 (sinyaller), ARCHITECTURE.md §1, §6, §8; SHIM.md §2 (A planı)

## Bağlam

ADR-0001'de stock Go kernel ELF'i TTBR0'ın alt bölgesinde (0x10000) EL1t'de çalışıyordu. Linux kullanıcı programları da aynı bölgeyi istiyor: statik non-PIE ELF'ler 0x10000/0x400000'a bağlanır. Yanıt verilmesi gereken sorular:

1. Çekirdek ve süreçler aynı TTBR0 alanını nasıl paylaşır?
2. EL0'dan gelen bir syscall shim'in nosplit dünyasına değil normal Go çekirdek koduna nasıl ulaşır? (ARCHITECTURE §6: "güvenli work context'e dispatch, gerekirse goroutine ile block")
3. Çekirdek kullanıcı belleğine yanlışlıkla doğrudan erişemiyor olmalı ("No privileged user memory access"). Bu nasıl garanti edilir?

## Karar

**1. VA bölmesi.** TTBR0 48 bittir (T0SZ=16).

- **Üst yarı `[0x8000_0000_0000, 2^48)`:** runtime alanına ayrıldı.
  - Kernel ELF'i stock linker'ın belgelenmiş `-T 0x800000011000` seçeneğiyle oraya bağlanır; runtime veya linker'a patch yoktur.
  - Runtime'ın mmap'leri, Go heap'i ve stack'i de bu yarıdadır. Runtime'ın alt yarıya düşen arena ipuçları Linux'taki gibi yok sayılır; Go kendi fallback yolunu kullanır.
  - Eşlemeler EL1-only (AP[1]=0) ve globaldir (nG=0).
- **Alt yarı `[0, 0x8000_0000_0000)`:** Linux süreçlerine aittir (47 bit kullanıcı alanı, x86-64 Linux gibi). Programlar 48 bit varsayamaz; Linux da 39 veya 48 bit verebilir.
- **Tablo paylaşımı:** her süreç kökü, runtime kökünün üst yarı L0 girdilerini (256..511) paylaşır, böylece vektörler ve shim her TTBR0 altında erişilebilir. Runtime kökünde yeni L0 girdisi bütün süreç köklerine yayılır. Üst yarı L1 tabloları budanmaz.
- **ASID'ler:** süreç eşlemeleri nG=1 ve ASID etiketlidir (8 bit; 0 = runtime). TTBR0 her thread geçişinde yeniden yazılır.

**2. EL0 task'ları ve upcall.** Kullanıcı thread'leri shim thread tablosunda `user` işaretli girdilerdir. CPU sahipliği tek arbitration katmanında, shim scheduler'ında kalır (ARCHITECTURE §6). EL0 senkron istisnası (SVC, abort, tanımsız komut…) lower-EL vektörüne gelir:

- Shim bağlamı kaydeder ve task'ı `tsUpcall` durumuna alır.
- Task kimliği bir upcall halkasına yazılır, halka sayacı artırılır ve bu sayaçta bekleyen runtime thread'i futex ile uyandırılır. Bu mevcut runtime sözleşmesidir; yeni özel syscall yoktur.
- Çekirdekteki normal Go dispatcher goroutine'i olayları alır ve task başına goroutine'lere kanal ile dağıtır.
- Syscall'ı Go kodu yürütür, gerekirse goroutine olarak bloklanır (M bloklanmaz).
- Sonuç, kaydedilmiş bağlama yazılır ve `Resume` ile task yeniden runnable olur.
- EL0 SVC'leri hiçbir zaman shim'in runtime syscall dispatcher'ına ulaşmaz. EL0'da HVC/SMC tanımsızdır ve SIGILL'e dönüşür.

**3. Kullanıcı belleği erişimi.**

- FEAT_PAN varsa runtime alanı ve trap yolu PAN=1 ile çalışır: SCTLR.SPAN=0, runtime SPSR'ında PAN biti açık. Çekirdeğin EL0 erişimli sayfaya doğrudan erişimi fault eder.
- Kopyalama yalnız `LDTR/STTR` (kullanıcı yetkisiyle erişim) yapan asm rutinleriyle olur. Rutin, çağıran runtime thread'inin `copyMM` alanını hedef süreç alanına ayarlar; böylece bu süre içinde context switch veya göç olursa TTBR0 doğru kalır.
- Kopyalama sırasında oluşan fault bir fixup adresine yönlendirilir ve `EFAULT` döner.
- Süreç sayfaları her zaman PXN'dir: çekirdek kullanıcı kodu çalıştıramaz.

**4. Sınırlar.** Shim yalnız MMU/ASID/task/upcall ilkellerini sağlar. VMA'lar, ELF yükleme, syscall semantiği, sinyaller, kimlik bilgileri ve fd tablosu `kernel/linux` (normal Go) içindedir ve host'ta test edilebilir.

## Sonuçlar

- Runtime alanının VA'sı değişti. M00–M02 regresyonu bu düzende yeniden koşulur ve kanıt yenilenir.
- Kullanıcı sayfa hatası her seferinde bir upcall'dır. Bu yavaş ama doğrudur; demand paging çekirdekteki VMA bilgisiyle yapılır. Hızlandırma M05+ işidir.
- 15 eşzamanlı süreç alanı (8 bit ASID, tablo boyutu) M03 sınırıdır.
- FEAT_PAN olmayan CPU profilinde (cortex-a72) yanlışlıkla doğrudan erişim donanımca yakalanmaz. M03 izolasyon kanıtı PAN'lı profillerde (`-cpu max`, HVF) alınır.
