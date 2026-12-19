#!/bin/sh
# mount / umount behaviour.
mkdir -p /mnt/t && mount -t tmpfs tmpfs /mnt/t && echo data > /mnt/t/f && cat /mnt/t/f
grep ' /mnt/t ' /proc/mounts | cut -d' ' -f1-3
cd /mnt/t && umount /mnt/t; echo "umount-busy=$?"; cd /
umount /mnt/t; echo "umount=$?"; test -e /mnt/t/f || echo "gone-after-umount"
/tests/bin/runas 1000 1000 mount -t tmpfs tmpfs /mnt/t; echo "user-mount=$?"
mount -t nosuchfs none /mnt/t; echo "unknown-fs=$?"
mkdir -p /mnt/p && mount -t proc proc /mnt/p && test -d /mnt/p/1 && echo "second-proc" && umount /mnt/p
