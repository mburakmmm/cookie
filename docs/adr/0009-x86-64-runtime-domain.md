# ADR-0009: x86-64'te runtime alanı, sayfalama ve kesmeler (M12)

- Durum: Kabul edildi (M12, proje sahibi kararı: M12, M11'den önce; 2026-12-26)
- İlgili: ADR-0001 (ARM64 runtime alanı), ADR-0002 (kesme, SMP, shim kilidi), ADR-0003 (sinyaller), ADR-0004 (kullanıcı süreçleri), SHIM.md

## Karar

1. **Stok Go runtime'ı ring 0'da koşar** (`GOOS=linux GOARCH=amd64 CGO_ENABLED=0`, Go 1.27.5, değişiklik yok). ELF yüksek yarıya bağlanır: stok linker seçeneği `-T -2130706432` (0xffffffff81000000).
   - Runtime'ın `SYSCALL` komutu LSTAR'dan shim'e girer. Çağıranın ring'i RCX'teki dönüş adresinin en üst bitinden anlaşılır: yüksek yarıdaki kod yalnızca çekirdektir.
   - Dönüş her zaman `IRETQ` iledir; `SYSRET` ring 0'a dönemez ve kanonik olmayan adres sorunu vardır.
2. **Adres düzeni.** Süreçler alt yarıda (0–0x7ffffffff000), geri kalan her şey üst yarıdadır: runtime'ın mmap penceresi, fiziksel bellek eşlemesi, trap yığınları, vDSO, çekirdek ELF'i. Tek kök tablo vardır; süreç kökleri üst yarının 256 girdisini kopyalar. SMEP, SMAP (varsa) ve NX açıktır.
3. **CPU bloğu ve TLS.** Ring 0'da GS tabanı her zaman CPU bloğudur; `SWAPGS` yalnızca ring 3 sınırında çalışır. FS, runtime thread'inin TLS'idir. FSGSBASE kapalıdır: bir programın FS/GS tabanını yalnızca `arch_prctl` ve `clone` değiştirir, bu yüzden kayıtlı bağlam hep doğrudur.
4. **Kesme ve istisnalar.** Bütün kapılar IST yığınına girer (runtime goroutine yığınında trap çerçevesi oluşmaz, red zone ve yığın sınırı korunur). NMI, #MC ve #DF ayrı yığın kullanır. Shim çalışırken gelen kesme yoktur (IF=0); boşta beklerken gelen kesme yalnızca bir bit işaretler. EOI ve işleme shim'in ortak kesme yolundadır.
5. **Bağlam.** Genel yazmaçlar, FS/GS tabanı ve XSAVE alanı (x87, SSE, AVX). XSAVE zorunludur; yoksa açılış anlaşılır bir hatayla durur. AVX-512 açılmaz ve XCR0/CPUID üzerinden programlara da sunulmaz.
6. **Zaman ve kesme donanımı.** TSC, ACPI PM zamanlayıcısına göre ölçülür; zamanlayıcı LAPIC'tir (varsa TSC-deadline, yoksa tek atış). x2APIC varsa o, yoksa xAPIC kullanılır. Seri port IOAPIC'ten, VirtIO aygıtları MSI-X'ten kesme alır.
7. **Açılış yalnızca UEFI iledir.** Kendi EFI stub'ımız ARM64 ile aynı aktarım bloğunu doldurur (`arch/boot/bootinfo.h`); aygıtlar ACPI'den bulunur (RSDP, MADT, FADT, MCFG). İkincil CPU'lar INIT–SIPI–SIPI ile başlar.
8. **TLB.** PCID kullanılmaz. Uzak CPU'lar, tamamı Assembly olan bir IPI kapısıyla temizlenir; boşta olan CPU uyanırken temizler.
9. **Kod ayrımı.** Mimariye özgü kod `_arm64`/`_amd64` dosyalarındadır; ortak kodda mimari sorusu sorulmaz. x86-64'e özgü eski sistem çağrıları `kernel/linux/compat_amd64.go` içinde yeni biçimlerine çevrilir, ikinci bir uygulama yoktur.

## Bilinen sınırlar

- Meltdown'a karşı ayrı tablo (KPTI) ve diğer spekülasyon önlemleri yoktur. Etkilenen eski işlemcilerde bir program çekirdek belleğini yan kanaldan okuyabilir. Çekirdek bunu açılışta yazmaz; gerçek donanım kapsama girerse ilk iş budur.
- TSC'nin sabit hızda ve CPU'lar arasında eşit olduğu varsayılır (QEMU'da öyledir).
- 5 düzeyli sayfalama ile açan firmware reddedilir; çekirdek RAM'i tek ve bitişik bir bölgedir.
- Donanım kesme noktaları (debug yazmaçları) programlara verilmez; `MOV SS` sonrası #DB açığı bu yüzden kullanılamaz.
- 32 bit (i386, x32) programlar çalışmaz: ELF yükleyici ENOEXEC döner.
- QEMU TCG, SSE istisnası (#XM) üretmez; bu yol yalnızca KVM'de sınanır.
