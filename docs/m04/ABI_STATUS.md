# Cookie M04: Linux/arm64 ABI durumu (L2: statik musl ve BusyBox)

Bu tablo [M03 tablosunun](../m03/ABI_STATUS.md) üzerine yalnız M04'te eklenen veya değişen davranışları listeler. Referans aynı: Linux 6.12.107, aynı QEMU `virt` profilinde, aynı initramfs ve aynı konsol girdisiyle. Karşılaştırmayı `scripts/linux-ref.sh m04` + `scripts/diff-linux.py` yapar.

Kanıt: M04 gate'inde çekirdeğin syscall histogramı (`COOKIE-M04 syscalls served`, `docs/m04/evidence`). Bir satır yalnız orada sayılan çağrılar için "tested" der.

Durumlar:
- `tested (diff)`: guest'te çağrıldı ve davranışı Linux diferansiyeliyle doğrulandı.
- `tested`: guest'te ya da host'ta test edildi, diferansiyel yok.
- `partial`: çalışıyor, kısıtı yazılı.
- `refused`: Linux'un kullandığı dürüst bir hata kodunu döner.
- `ENOSYS`: yok.

| nr | syscall | durum | not |
|---|---|---|---|
| 56 | openat | tested (diff) | O_CREAT/EXCL/TRUNC/APPEND/DIRECTORY/NOFOLLOW/CLOEXEC/NONBLOCK/PATH/NOCTTY, dirfd, umask, setgid dizinler (BSD grubu). Hatalar: EEXIST, EISDIR, ENOTDIR, ELOOP, ENAMETOOLONG, EACCES, ENXIO. O_TMPFILE → EOPNOTSUPP. |
| 63 / 64 / 65 / 66 / 67 / 68 | read / write / readv / writev / pread64 / pwrite64 | tested (diff) | Dosya, dizin (EISDIR), pipe/FIFO, tty, mem aygıtları. pread/pwrite pipe ve tty'de ESPIPE. O_APPEND. Delik sıfırla dolar. tmpfs sınırı 256 MiB, aşılırsa ENOSPC/EFBIG. |
| 62 | lseek | tested (diff) | SET/CUR/END/DATA/HOLE; negatif EINVAL; pipe ESPIPE; dizinde getdents imleci. |
| 61 | getdents64 | tested (diff) | `.` ve `..` dahil, oluşturma sırasıyla (6.12 tmpfs offset dizinleri gibi); d_type; küçük tamponda EINVAL. |
| 79 / 80 / 291 | newfstatat / fstat / statx | newfstatat, fstat tested (diff); statx implemented, untested | AT_SYMLINK_NOFOLLOW, AT_EMPTY_PATH. statx BASIC_STATS, btime yok. Pipe/eventfd/epoll için anonim inode. |
| 48 / 439 | faccessat / faccessat2 | faccessat tested (diff); faccessat2 implemented, untested | Gerçek uid/gid ile; AT_EACCESS. |
| 34 / 33 | mkdirat / mknodat | tested (diff) | FIFO, karakter/blok aygıtı (yalnız root, değilse EPERM); soket → EOPNOTSUPP. |
| 35 | unlinkat | tested (diff) | AT_REMOVEDIR; ENOTEMPTY/EISDIR/ENOTDIR/EINVAL/EBUSY; sticky dizin EPERM. Açık dosya bağlantısız kalsa da okunabilir (nlink 0). |
| 36 / 37 / 78 | symlinkat / linkat / readlinkat | tested (diff) | 40 bağdan sonra ELOOP; dizine hard link EPERM; protected_hardlinks kuralı. |
| 38 / 276 | renameat / renameat2 | renameat tested (diff); renameat2 bayrakları implemented, untested | NOREPLACE/EXCHANGE; kendi altına taşıma EINVAL; ENOTEMPTY, EISDIR, ENOTDIR. WHITEOUT → EINVAL. |
| 52 / 53 / 54 / 55 | fchmod / fchmodat / fchownat / fchown | tested (diff) | Sahip veya root kuralı; grup dışı setgid temizlenir; chown setuid/setgid bitlerini düşürür; ek gruplar hesaba katılır. |
| 88 | utimensat | tested (diff) | UTIME_NOW/OMIT; açık zaman damgası yalnız sahip veya root (EPERM); NULL için yazma izni gerekir. |
| 45 / 46 | truncate / ftruncate | ftruncate tested (diff); truncate implemented, untested | |
| 82 / 83 / 81 / 267 | fsync / fdatasync / sync / syncfs | sync tested; diğerleri implemented, untested | tmpfs'te yazılacak bir şey yok; pipe'ta EINVAL. |
| 49 / 50 / 51 / 17 / 166 | chdir / fchdir / chroot / getcwd / umask | tested (diff), fchdir untested | Bağlantısız cwd için getcwd ENOENT; chroot yalnız root (EPERM yolu test edildi). |
| 43 / 44 | statfs / fstatfs | implemented, untested | tmpfs magic, 4 KiB blok, 256 MiB sınırı. |
| 71 | sendfile | tested (BusyBox: 22 çağrı, diff) | Düzenli dosyadan herhangi bir yazılabilir fd'ye. |
| 59 | pipe2 | tested (diff) | 64 KiB tampon, PIPE_BUF atomik, EOF, EPIPE+SIGPIPE, O_NONBLOCK/O_CLOEXEC. O_DIRECT (paket modu) EINVAL. |
| — | FIFO | tested (diff) | mkfifo; engelleyici açılış; O_WRONLY\|O_NONBLOCK okuyucu yoksa ENXIO; O_RDWR. |
| 73 / 72 | ppoll / pselect6 | ppoll tested (diff); pselect6 implemented, untested | Bütün fd türleri; zaman aşımı; kalan süre güncellenir; geçici sinyal maskesi; POLLNVAL; EBADF. |
| 29 | ioctl | tested (diff) | TTY: TCGETS/TCSETS(W/F), TIOCGWINSZ/TIOCSWINSZ, TIOCSCTTY, TIOCNOTTY, TIOCGPGRP/TIOCSPGRP, TIOCGSID, FIONREAD, TCFLSH, TCSBRK, TCXONC. Genel: FIONBIO, FIOCLEX/FIONCLEX. Diğerleri ENOTTY. |
| — | TTY satır disiplini | tested (diff, gerçek konsol girdisiyle) | ICANON (ERASE, WERASE, KILL, EOF, EOL), ECHO/ECHOE/ECHOCTL, ICRNL/INLCR/IGNCR, OPOST/ONLCR, ISIG (^C/^\/^Z → ön plan grubu), VMIN/VTIME, arka plan okuma SIGTTIN / TOSTOP yazma SIGTTOU. **Kısıt:** IXON akış denetimi ve satır hızı yok. |
| 221 | execve | tested (diff) | VFS'ten statik ELF; `#!` (4 seviye); de_thread; O_CLOEXEC; işleyiciler sıfırlanır; setuid/setgid ve AT_SECURE. E2BIG sınırı 128 KiB (Linux'ta stack sınırına bağlı, genelde daha büyük). PT_INTERP → ENOEXEC (M05). |
| 157 / 156 / 154 / 155 | setsid / getsid / setpgid / getpgid | setsid tested (diff); diğerleri implemented, untested | Linux izin kuralları: aynı oturum, exec etmiş çocuk EACCES, oturum lideri EPERM. |
| 147–150 / 143 / 145 / 158 / 159 | set/getres[ug]id, setre[ug]id, get/setgroups | setgroups tested (runas); diğerleri implemented, untested | Ek gruplar izin kontrolüne girer (host testi). |
| 179 | sysinfo | partial, untested | uptime, totalram/freeram (PMM), procs. Yük ortalamaları 0. |
| 153 / 165 | times / getrusage | partial, untested | utime = task'ların EL0 süresi. Süreç için çekirdekte yapılan iş runtime thread'lerinde koşar ve stime'a yazılmaz (0). maxrss = yerleşik sayfalar. |
| 142 | reboot | tested | Yalnız root; magic doğrulanır; POWER_OFF/RESTART/HALT çekirdeği durdurur. |
| 216 | mremap | implemented, untested | Yerinde büyütme/küçültme, MAYMOVE, FIXED; DONTUNMAP EINVAL. musl realloc'u bu gate'te mremap'e başvurmadı. |
| 115 | clock_nanosleep | implemented, untested | TIMER_ABSTIME; CPU saatleri EINVAL. BusyBox `sleep` nanosleep kullanıyor (180 çağrı, diff). |
| 133 / 136 | rt_sigsuspend / rt_sigpending | rt_sigsuspend tested (BusyBox ash `wait`, diff); rt_sigpending untested | |
| diğerleri | | ENOSYS | socket, mount, inotify, timerfd/signalfd, setitimer, flock/fcntl kilitleri, mmap ile dosya eşleme (M05), procfs. |
