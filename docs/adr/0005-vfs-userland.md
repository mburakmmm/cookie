# ADR-0005: VFS, initramfs, TTY and the static musl userland (M04)

- Durum: Kabul edildi (M04 uygulaması; proje sahibi M04'ü başlattı, 2026-12-19)
- İlgili: ADR-0004 (EL0 süreçleri), ARCHITECTURE.md §7, LINUX_ABI.md L2

## Karar

1. **VFS `kernel/linux` içinde, normal Go ile.**
   - **Inode modeli:** dosya, dizin, sembolik bağ, karakter aygıtı ve FIFO. Sahip, grup, mode, nlink, zaman damgaları ve `rdev` tutulur.
   - **Dosya tablosu:** açık dosya tanımları offset ve durum bayraklarını taşır; dup/fork bunları paylaşır, kapanış referans sayımıyla olur.
   - **Yol çözümü:** `dirfd`, `AT_FDCWD`, `..`, sembolik bağ (40 adım, sonra ELOOP), ENAMETOOLONG ve sondaki `/` kuralları uygulanır.
   - **İzinler:** Linux `generic_permission`: sahip/grup/diğer bitleri. root DAC'yi aşar, ama çalıştırma için en az bir x biti gerekir. Ayrıca sticky dizin, umask ve chown/chmod kuralları.
2. **Dosya sistemleri.**
   - Tek kök: **tmpfs**. Açılışta gömülü **initramfs**'ten (cpio newc) doldurulur.
   - **devfs düğümleri** initramfs'te karakter aygıtı olarak gelir: console, tty, null, zero, full, random, urandom. Sürücüler `rdev` numarasıyla bağlanır.
   - **procfs ve kalıcı disk M05'tedir:** `/proc` yoksa ENOENT döner, sahtesi yapılmaz.
3. **execve.**
   - VFS'ten statik ELF okunur (M03 yükleyicisi); `#!` betikleri bir yorumlayıcı düzeyiyle desteklenir.
   - Linux kuralları: diğer thread'ler sonlanır, yeni adres alanı kurulur, O_CLOEXEC fd'ler kapanır, yakalanan sinyaller varsayılana döner (ignore korunur), alt stack temizlenir.
   - setuid/setgid bitleri uygulanır.
4. **Pipe.**
   - 64 KiB tampon; PIPE_BUF (4096) atomik yazma.
   - EOF, EPIPE+SIGPIPE ve O_NONBLOCK desteklenir.
   - Hazırlık bilgisi poll, ppoll, pselect6 ve epoll'a verilir.
5. **TTY.** Konsol (PL011) Linux tty satır disiplininin bir alt kümesiyle sürülür:
   - termios (TCGETS/TCSETS*, Linux varsayılanları), ICANON satır düzenleme (ERASE, KILL, EOF), ECHO, ISIG (^C → SIGINT, ^\ → SIGQUIT, ^Z → SIGTSTP) ön plan süreç grubuna gider; ICRNL, OPOST/ONLCR; TIOCGWINSZ/TIOCSWINSZ; denetleyen tty, setsid, TIOCSCTTY, tcsetpgrp.
   - Girdiyi tek bir okuyucu tamponlar; M03'teki "kesilen okumada girdi kaybı" kısıtı böylece kalkar.
6. **Kullanıcı alanı paketleri.** Alpine 3.21 aarch64 resmi paketleri sha256 ile sabitlenir ve build sırasında indirilir:
   - **musl-dev 1.2.5:** sysroot (libc.a, crt, başlıklar).
   - **compiler-rt 19.1.4:** builtins.
   - **busybox-static 1.37.0:** **değiştirilmemiş** dağıtım binary'si.
   - C test programları macOS'ta Homebrew clang + lld ile `aarch64-linux-musl` hedefine statik derlenir; CI'da da aynısı yapılır, Docker gerekmez.
   - **Lisans:** BusyBox GPLv2'dir; repoya girmez, yalnız build çıktısındaki initramfs'te bulunur ve dağıtılmaz. musl MIT, compiler-rt Apache-2.0 + LLVM istisnası.
7. **Diferansiyel test.** Aynı initramfs hem Cookie'de hem Linux 6.12'de (M03 referans çekirdeği, aynı QEMU profili) `/init` olarak çalışır. Senaryo çıktısı ve çıkış kodları satır satır karşılaştırılır.

## Sonuçlar

- Konsol artık bir TTY. ONLCR yüzünden çıktı `\r\n` içerir; Linux'ta da öyledir ve karşılaştırma `\r`'yi atar.
- Linux'ta PID 1 olan `/init`, Cookie'de PID 2'dir (Cookie'de PID 1 runtime alanıdır). Senaryolar PID yazdırmaz.
- Kısıtlar M04 raporunda listelenir: procfs yok, mount yok, dosya kilitleri yok, mmap ile dosya eşleme yok (M05).
