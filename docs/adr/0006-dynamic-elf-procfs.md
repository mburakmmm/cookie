# ADR-0006: Dynamic ELF, file mappings, mount, procfs/sysfs (M05)

- Durum: Kabul edildi (M05 uygulaması; proje sahibi M05'i başlattı, 2026-12-19)
- İlgili: ADR-0004, ADR-0005, LINUX_ABI.md L3

## Karar

1. **PT_INTERP.**
   - Çekirdek yalnız iki şeyi yükler: programı (ET_EXEC ya da PIE ET_DYN) ve VFS'teki yorumlayıcıyı (ET_DYN, kendisi PT_INTERP içermez). Her şey `binfmt_elf` gibi auxv'ye yazılır: AT_BASE yorumlayıcının bias'ı, AT_ENTRY programın girişi, AT_PHDR programın başlıkları. Yürütme yorumlayıcının girişinden başlar.
   - Relocation, sembol çözümü, TLS ve paylaşılan kütüphanelerin yüklenmesi kullanıcı alanındaki musl `ld.so`'nun işidir (LINUX_ABI §2).
   - **ASLR yok** (dev image). PIE bias'ı `0x5555_5555_0000`, yorumlayıcı bias'ı `0x7fff_b7f0_0000`; ikisi de sabittir.
2. **Dosya destekli mmap.**
   - MAP_PRIVATE düzenli dosya eşlemesi: VMA, inode'u ve dosya ofsetini taşır. Sayfa ilk erişimde dosyadan kopyalanır. EOF'u geçen kısım sıfırla dolar; tamamen EOF ötesindeki sayfa SIGBUS (BUS_ADRERR) verir.
   - fork, mprotect, munmap ve mremap ofseti korur; DONTNEED sonrası sayfa dosyadan yeniden okunur.
   - **Sapma:** sayfa ilk erişimde kopyalandığı için, Linux'tan farklı olarak dosyaya sonradan yapılan yazılar henüz yazılmamış private sayfalara yansımaz. Linux'ta sayfa önbelleği ilk private yazıya kadar paylaşılır. Sayfa önbelleği M06'da geliyor.
   - **MAP_SHARED dosya eşlemesi** (sayfa paylaşımı gerektirir) ENODEV ile reddedilir; M06'ya kadar.
3. **mount / umount2.**
   - Dosya sistemi türleri: `proc`, `sysfs`, `tmpfs`, `devtmpfs`. Bağlama noktaları VFS yol çözümünde aşılır; `..` bağlama kökünden üst dizine çıkar.
   - Yalnız root. MS_RDONLY, MS_NOSUID, MS_NODEV, MS_NOEXEC ve MS_REMOUNT uygulanır; bind mount ve propagation yok.
4. **procfs.** Okunduğu anda üretilir.
   - Süreç dizinleri: `/proc/self` ve `/proc/<pid>/{stat,status,cmdline,comm,exe,cwd,fd/,maps,environ}` (son dördü sahip veya root içindir).
   - Sistem dosyaları: `/proc/{meminfo,cpuinfo,uptime,loadavg,version,stat,mounts,filesystems,sys/kernel/{hostname,ostype,osrelease}}`.
   - Biçimler Linux 6.12 ile aynıdır, böylece BusyBox ps/free/uptime/top çalışır.
5. **sysfs.** Salt okunur bir alt küme: `/sys/devices/system/cpu/{online,possible}` ve `/sys/kernel/mm/transparent_hugepage/enabled` (`never` döner).

## Sonuçlar

- Değiştirilmemiş dinamik Alpine binary'leri (busybox, musl ld.so) çalışır.
- Diferansiyel testler procfs'ten yalnız deterministik alanları karşılaştırır: PID, süre ve bellek miktarları karşılaştırılmaz.
