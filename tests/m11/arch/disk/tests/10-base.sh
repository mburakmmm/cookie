# The usual programs, as they come.
uname -s; cat /etc/os-release | head -3; getconf GNU_LIBC_VERSION
for p in bash coreutils grep sed gawk tar gzip xz zstd file findutils python git sqlite3 perl openssl curl; do
	case $p in coreutils) p=ls ;; gawk) p=awk ;; findutils) p=find ;; esac
	$p --version 2>/dev/null | head -1 || $p version | head -1
done
seq 100000 | sha256sum; seq 100000 | sort -R | sort -n | md5sum
mkdir d; seq 5000 > d/a; cp -a d e; ln -s a d/l; ln d/a d/h; mkfifo d/f; truncate -s 10M d/sparse
for z in gzip bzip2 xz zstd; do tar -c --$z -f t.$z d; mkdir x-$z; tar -xpf t.$z -C x-$z; diff -r --no-dereference d x-$z/d 2>&1 | grep -v 'fifo'; stat -c '%n %A %h %s %F' x-$z/d/* | sort | md5sum; done
file d/* /usr/bin/bash | sed 's/BuildID.*//'
find /usr/share/zoneinfo -name 'E*' | sort | wc -l
awk 'BEGIN { for (i = 0; i < 100000; i++) s += i * i; print s; printf "%.10f\n", exp(1) }'
echo 'int main' | grep -c main; printf 'b\na\nc\n' | sort | paste -sd, ; date -u -d @86400 +%F
(ulimit -n 50; ulimit -n); id; whoami; getent passwd alpm | cut -d: -f1; getent group wheel | cut -d: -f1
timeout 0.2 sleep 5; echo "timeout $?"; nice -n 5 nice; stdbuf -oL echo line; env -i A=1 env
ps -o pid=,comm= -p 1 | tr -s ' '; ps ax | wc -l | awk '{ print ($1 > 3) }'; pgrep -c bash | awk '{ print ($1 > 0) }'; free | awk 'NR == 2 { print ($2 > 0) }'
lsblk -no NAME,TYPE | head -2; findmnt -no FSTYPE / /proc /sys/fs/cgroup; df --output=fstype / | tail -1
echo "1/3" | python -c 'import sys, fractions, decimal; print(fractions.Fraction(sys.stdin.read().strip()) + 1)'
openssl version | cut -d' ' -f1; echo abc | openssl dgst -sha3-256; openssl speed -seconds 1 sha256 2>/dev/null | wc -l
perl -e 'use POSIX; print strftime("%Y", gmtime(0)), " ", join(",", map { $_ ** 2 } 1..5), "\n"'
