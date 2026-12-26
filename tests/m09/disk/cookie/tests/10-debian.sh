# The installed system: Debian's identity, glibc, dpkg's database and files.
. /etc/os-release; echo "$PRETTY_NAME"; getconf GNU_LIBC_VERSION; dpkg --print-architecture
dpkg-query -W -f '${db:Status-Abbrev} ${Package} ${Version}\n' bash python3 git curl sqlite3 gcc golang-go libc6
dpkg --audit; echo "audit=$?"
dpkg -V libc6 bash coreutils python3-minimal; echo "verify=$?"
ld=/lib/ld-linux-aarch64.so.1; [ -x $ld ] || ld=/lib64/ld-linux-x86-64.so.2
$ld --list-diagnostics | grep -E '^(version|rtld)' | head -5
ldd /usr/bin/python3 | sed 's/ (0x.*//'
LD_DEBUG=statistics /bin/true 2>&1 | grep -c relocations
id; getent passwd root nobody; getent hosts localhost; getent services https
locale -a | sort | head; date -u -d @1797000000
nproc >/dev/null && echo nproc ok; su nobody -s /bin/sh -c id
