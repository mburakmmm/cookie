# Cookie M05: Linux/arm64 ABI durumu (L3 kısmi: dinamik musl, procfs, PID 1)

Bu tablo [M04 tablosunun](../m04/ABI_STATUS.md) üzerine yalnız M05'te eklenen veya değişen davranışları listeler. Referans aynı: Linux 6.12.107, aynı QEMU profili, aynı initramfs (`rdinit=/sbin/init`). Kanıt: `COOKIE-M05 syscalls served` histogramı ve diferansiyel.

| Alan | Durum | Not |
|---|---|---|
| PT_INTERP | tested (diff) | Program (ET_EXEC veya PIE) ve yorumlayıcı (ET_DYN, kendisi PT_INTERP içermez) VFS'ten yüklenir. AT_BASE, AT_ENTRY, AT_PHDR doldurulur. Yorumlayıcı yoksa execve ENOENT (`badinterp=127`, Linux'la aynı); yorumlayıcı ELF değilse ELIBBAD. PT_INTERP sınırları host testinde. |
| musl ld.so | tested (diff) | Değiştirilmemiş Alpine `ld-musl-aarch64.so.1` ve dinamik `busybox`. DT_NEEDED, sembol ve TLS relocation'ı, constructor, pthread, `dlopen`/`dlsym`, `LD_LIBRARY_PATH`, eksik kütüphane hatası (127). |
| Dinamik Go (cgo) | tested (diff) | Stock Go 1.27.5 `CGO_ENABLED=1`, musl'e karşı bağlı (`scripts/musl-cc`); goroutine'ler C çağırıyor. |
| mmap dosya, MAP_PRIVATE | tested (diff) | İçerik, EOF ötesi sıfır, son sayfanın ötesi SIGBUS BUS_ADRERR, ofset, private yazı dosyaya geçmez, fork korur. O_WRONLY → EACCES; dizin/pipe/aygıt → ENODEV; hizasız ofset → EINVAL. |
| mmap MAP_SHARED | refused | ENODEV. Sayfa önbelleği M06'da. **Sapma:** private sayfa ilk erişimde kopyalanır; dosyaya sonradan yapılan yazılar henüz dokunulmamış sayfalara yansımaz (Linux'ta yansır). |
| vfork / CLONE_VM | tested (diff) | Çocuk ebeveynin adres alanını paylaşır; ebeveyn çocuk exec edene ya da çıkana kadar bekler. M04'te kopyaydı; `mount` hatasında çıkış kodu Linux'la bu değişiklikten sonra eşleşti. |
| 40 / 39 | mount / umount2: tested (diff) | proc, sysfs, tmpfs, devtmpfs. Yalnız root (EPERM); bilinmeyen tür ENODEV; meşgul EBUSY; MNT_DETACH; MS_REMOUNT; bağlama noktası `..` geçişi; yığılmış bağlamalar. Bind mount EINVAL. |
| procfs | tested (diff, deterministik alanlar) | Süreç dizinleri: `/proc/self`, `/proc/<pid>/{stat,status,cmdline,comm,environ,maps,mounts,exe,cwd,root,fd/}`. Sistem dosyaları: `/proc/{meminfo,cpuinfo,uptime,loadavg,version,stat,mounts,filesystems,sys/kernel/{hostname,ostype,osrelease,pid_max}}`. BusyBox `ps`, `free`, `uptime` çalışıyor. Kimlik değişince "dumpable" düşer ve `/proc/<pid>` girdileri root'a geçer (environ, fd: EACCES). Oluşturma ENOENT, yazma EACCES. **Kısıt:** CPU istatistikleri, sayfa hatası sayaçları ve yük ortalaması 0; `/proc/<pid>/task`, `smaps`, `limits` yok. |
| sysfs | partial | `devices/system/cpu/{online,possible}`, `kernel/mm/transparent_hugepage/enabled`. Gerisi yok. |
| PID 1 | tested (diff) | BusyBox init PID 1: inittab, sysinit/shutdown, `poweroff` (SIGUSR2 → `reboot`). Öksüz süreçler init'e geçer (diff'te ppid 1). init'e varsayılan işleyicili sinyaller düşürülür (`kill -9 1` başarılı döner ama etkisizdir). |
| 137 | rt_sigtimedwait: tested (BusyBox init) | Zaman aşımı EAGAIN, işleyicili başka sinyal EINTR, siginfo. |
| 161 | sethostname: tested (diff) | Yalnız root; uname ve `/proc/sys/kernel/hostname` görür. |
| 198 / 206 / 283 | socket / sendto / membarrier | ENOSYS (syslog ve musl çağırıyor; Linux'ta socket başarılı olur, ama BusyBox çıktısı aynı kalıyor). Ağ M06'da. |
