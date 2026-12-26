#!/bin/sh
# The Alpine base system as booted: release, libc, busybox, apk database.
. /etc/os-release; echo "$PRETTY_NAME ($VERSION_ID)"
cat /etc/alpine-release
ls -l /lib/ld-musl-$(uname -m).so.1 | awk '{print $1, $NF}'
/lib/ld-musl-$(uname -m).so.1 2>&1 | head -1
busybox | head -1 | cut -d' ' -f1-2
apk --version | cut -d, -f1
apk info 2>/dev/null | sort | head -30 | tr '\n' ' '; echo
apk info -W /bin/busybox /lib/ld-musl-$(uname -m).so.1
grep -c . /lib/apk/db/installed >/dev/null && echo "apk db readable"
cat /proc/1/comm; readlink /proc/self/exe
mount | awk '$3 == "/" {print $1, $3, $5}'
