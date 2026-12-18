# ADR-0002: Shim'de kesme modeli, M preemption ve SMP kilitleme

- **Durum:** Kabul edildi (M01 kanıtıyla, 2026-12-18)
- **Kapsam:** SHIM.md §4, §6, §9 M01; ROADMAP M01

## Bağlam

M00'da runtime alanı kesmeler maskeli çalışıyordu. Thread'ler arası geçiş yalnızca bloklayan syscall'larda oluyordu ve tek CPU vardı. Bu yüzden syscall yapmayan bir M diğer M'leri (sysmon dahil) süresiz aç bırakabiliyordu. M01, SHIM.md §6'daki "fiziksel CPU sahipliği tek arbitration layer'dadır" ilkesini 1/2/4 CPU'da gerçeklemeyi istiyor.

## Karar

1. **IRQ'lar runtime alanında açık.** Runtime `SPSR=0x344` ile (EL1t; D, A, F maskeli; I açık) çalışır. IRQ, SVC ile aynı "current EL, SP0" yolundan trap stack'e girer ve tam context kaydedilir. Handler maskeli çalışır; iç içe IRQ yoktur. Hard-IRQ kısmı yalnızca GIC ack/EOI yapar ve olayı kaydeder. Uyandırma ve zamanlama trap çıkışındaki ortak noktada yapılır (SHIM.md §4 "bounded queue/flag → deferred work").
2. **Tek atımlık timer.** Periyodik tick yoktur. Her trap çıkışında EL1 sanal timer'ı (CNTV, FDT'den PPI) en erken olaya kurulur: zamanlı bekleyen bir thread'in deadline'ı ya da başka bir runnable thread varsa 4 ms'lik zaman diliminin sonu. Dilim dolduğunda M preempt edilir. Bu, OS seviyesinde M preemption'dır; Go'nun goroutine async preemption'ının (sinyal teslimi, M02) yerine geçmez.
3. **Idle = WFI.** Maskeli bekleyen bir kesme WFI'yı uyandırır. Idle CPU, büyük kilidi WFI süresince bırakır. PL011 RX kesmesi yalnızca bir okuyucu beklerken açılır; seviye tetiklemeli hat okunmamış veriyle sürekli açık kalmasın diye.
4. **SMP: tek büyük shim kilidi.** Bütün shim kodu trap girişinde alınan, çıkışta bırakılan bir spinlock altında çalışır (`LDAXR/STXR` + `STLR`, beklerken WFE). CPU başına değişkenler (`cur`, `sliceEnd`, `runStart`) kilit alınırken `cpus[]`'tan yüklenir, bırakılırken geri yazılır. Böylece tek CPU kod yolları aynen geçerli kalır. Runtime kodu CPU'larda gerçekten paralel koşar; yalnızca shim çağrıları serileşir.
5. **IPI.** Kilidi bırakan CPU, runnable thread sayısı kadar idle CPU'ya SGI 0 gönderir. Böylece uyandırma kaybolmaz: idle bayrağı WFI'dan önce kilit altında set edilir.
6. **TLB.** Sayfa tablosu değişiklikleri inner-shareable yayın (`TLBI VAAE1IS` / `VMALLE1IS` + `DSB ISH`) ile kilit bırakılmadan önce tüm CPU'larda görünür olur. Boşalan tablolar önce bağlantıdan çıkarılır, sonra TLB invalidate edilir ve ancak ondan sonra serbest bırakılır.
7. **Secondary bring-up.** PSCI `CPU_ON` ikincil CPU'yu stub'daki `secondary_entry`'ye (fiziksel adres, MMU kapalı) gönderir. CPU önce gerekiyorsa EL2→EL1 iner, birincil CPU'nun TCR/MAIR/SCTLR/TTBR değerleriyle MMU'yu identity map üzerinden açar ve kendi trap stack'iyle shim'e girer. Identity map ancak tüm ikincil CPU'lar shim'e ulaştıktan sonra kaldırılır.

## Sonuçlar

- (+) M00'da deadlock olan "syscall yapmayan döngü + başka M" senaryosu çalışıyor. Ölçülen 4 CPU paralel hızlanması 3.3–3.7x (TCG/MTTCG). TLB shootdown testinde bayat okuma yok.
- (+) Kilit sırası derdi yok: tek kilit, iç içe alım yok. Kilit tutulurken runtime'a hiç girilmiyor (shimcheck).
- (−) Shim çağrıları serileşiyor. Syscall yoğun ve çok CPU'lu iş yüklerinde kilit çekişmesi ölçülmeli (M02 metrikleri). İnce taneli kilitleme ancak ölçümle ve ayrı bir ADR ile gelecek.
- (−) SPx emergency stack ve nested context CPU'lar arasında paylaşılıyor. İki CPU'da aynı anda iç içe fault yalnızca tanı çıktısını bozar, ikisi de fatal stop ile biter. Per-CPU yapılması M02'ye bırakıldı.
- (−) Gerçek zaman garantisi yok. Timer gecikmesi TCG'de ortalama ~0.4 ms; bu bir eşik değil, temel ölçüm.
