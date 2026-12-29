#!/bin/sh
# mount / umount behaviour.
mkdir -p /mnt/t && mount -t tmpfs tmpfs /mnt/t && echo data > /mnt/t/f && cat /mnt/t/f
grep ' /mnt/t ' /proc/mounts | cut -d' ' -f1-3
cd /mnt/t && umount /mnt/t; echo "umount-busy=$?"; cd /
umount /mnt/t; echo "umount=$?"; test -e /mnt/t/f || echo "gone-after-umount"
/tests/bin/runas 1000 1000 mount -t tmpfs tmpfs /mnt/t; echo "user-mount=$?"
mount -t nosuchfs none /mnt/t; echo "unknown-fs=$?"
mkdir -p /mnt/p && mount -t proc proc /mnt/p && test -d /mnt/p/1 && echo "second-proc" && umount /mnt/p
# Names with a space, a tab, a backslash or a # do not break the tables.
d="$(printf '/mnt/a b\tc\\d#e')"; mkdir -p "$d" && mount -t tmpfs 'my src' "$d" && mkdir -p "/mnt/t/in side" /mnt/bound && mount --bind "/mnt/t/in side" /mnt/bound
grep '/mnt/a\|/mnt/bound' /proc/mounts | cut -d' ' -f1-3
grep '/mnt/a\|/mnt/bound' /proc/self/mountinfo | cut -d' ' -f4,5
umount /mnt/bound && umount "$d" && echo "unmounted"
