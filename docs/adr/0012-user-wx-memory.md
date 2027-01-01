# ADR-0012 — Programların hem yazılabilir hem çalıştırılabilir belleği

- **Durum:** Uygulandı (M20), iki mimaride Linux 6.12 ile karşılaştırıldı.
- **Tarih:** 2027-01-01
- **Bağlam:** Çekirdek, M03'ten beri `PROT_WRITE|PROT_EXEC` isteyen `mmap` ve `mprotect` çağrılarını `EACCES` ile geri çeviriyordu; arm64'te `SCTLR_EL1.WXN` açıktı. Linux bu çağrıları kabul eder. Tarayıcıların JavaScript motorları (Firefox'ta SpiderMonkey, Chromium'da V8) çalışırken derledikleri kodu böyle bir belleğe yazar. Firefox'un sayfa süreçleri bu yüzden açılışta çöküyordu.

## Karar

1. Bir **program** kendi adres alanında yazılabilir ve çalıştırılabilir bellek isteyebilir; yazılabilir ve çalıştırılabilir ELF parçası da yüklenir. Davranış Linux'unkidir.
2. **Çekirdeğin kendi belleği için kural değişmez:** hiçbir çekirdek sayfası aynı anda yazılabilir ve çalıştırılabilir olamaz.
3. arm64'te `WXN` kapatılır, çünkü bu bit EL0 sayfalarını da kapsar; yalnız EL1 için açılamaz. Yerine geçen denetimler:
   - Eşleme kuran tek yol olan `mapPage`, çekirdek için W+X eşlemeyi reddeder.
   - Açılışta, ilk programdan önce, `wxCheck` bütün çekirdek sayfa tablolarını gezer. W+X bir sayfa bulursa makine durur.
   - `PAN`/`PXN` (arm64) ve `SMEP`/`SMAP` (x86-64) aynen durur: çekirdek programın sayfasından kod çalıştıramaz.
4. Bu izin `fork`tan sonra da durur: yazınca kopyalanan (copy-on-write) sayfa, aslının çalıştırma iznini alır. İlk uygulama onu düşürüyordu; GIMP'in derlenmiş kodu bu yüzden çöktü. Sınaması `tests/m11/swap/rwx.go` içinde ("forked").
5. İstisna eskisi gibi yalnız UEFI çalışma zamanı hizmetleridir: üretici yazılımının sayfaları yalnız o hizmetler çağrılırken geçerli olan ayrı bir tablodadır.

## Sonuçlar

- Bir programdaki bellek hatası, o programın içinde kod çalıştırmaya Linux'taki kadar yakındır. Bu korumayı programın kendisi (W^X'li JIT) ya da sandbox'ı sağlar.
- Çekirdek ile program arasındaki sınır değişmez; bu yüzden temel mimari değişikliği sayılmadı.

## Seçilmeyenler

- **Aynı belleği iki kez, bir yazılabilir bir çalıştırılabilir eşlemek:** değiştirilmemiş programlar bunu bizim için yapmaz.
- **İzni uygulama başına vermek:** Linux ABI'sinden sapardı ve hangi programın JIT kullandığını bilmek gerekirdi.
