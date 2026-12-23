#!/bin/sh
# Bind mounts: a tree seen at a second place, ".."/getcwd through the
# bind, private submounts vs --rbind, read-only bind over a writable
# source, nosuid/noexec/nodev per mount, EXDEV between two mounts of one
# file system, EBUSY for busy and mounted-on paths, file bind mounts,
# statfs flags, /proc/mounts lines, lazy umount.
set -u
B=/tmp/bind; rm -rf $B; mkdir -p $B/src/d $B/src/sub $B/x $B/y $B/z && cd $B || exit 1
echo hello > src/d/f
r() { "$@" >/dev/null 2>&1 && echo "$*: ok" || echo "$*: failed"; }
show() { grep " $B" /proc/mounts | sed "s|$B|B|" | awk '{print "mounts:", $2, $3, $4}'; }
mount --bind src x && echo "bind: ok"
cat x/d/f
(cd x/d && pwd && cd ../.. && pwd)
[ "$(stat -c %i src/d/f)" = "$(stat -c %i x/d/f)" ] && echo "same inode through the bind: yes"
show
# A submount made after a non-recursive bind stays private to its place.
mount -t tmpfs t src/sub && echo s > src/sub/in
[ -e x/sub/in ] && echo "submount seen in the bind: yes" || echo "submount seen in the bind: no"
mount --rbind src y && echo "rbind: ok"
[ -e y/sub/in ] && echo "submount seen in the rbind: yes" || echo "submount seen in the rbind: no"
# Two mounts of one file system: rename and link across them fail.
# (BusyBox mv copies on EXDEV, so the calls are made directly.)
python3 -c "
import os
for name, f in (('rename', os.rename), ('link', os.link)):
    try:
        f('x/d/f', 'y/d/g'); print(name, 'across mounts: ok')
    except OSError as e:
        print(name, 'across mounts:', os.strerror(e.errno))
os.rename('x/d/f', 'x/d/f2'); os.rename('x/d/f2', 'x/d/f'); print('rename inside one mount: ok')"
# Read-only bind over the writable source.
mount -o remount,bind,ro x && echo "remount bind ro: ok"
touch x/d/new 2>&1 | sed 's/.*: //' | sed 's/^/create through ro bind: /'
echo more >> x/d/f 2>&1 | sed 's/.*: //' | sed 's/^/write through ro bind: /'
chmod 600 x/d/f 2>&1 | sed 's/.*: //' | sed 's/^/chmod through ro bind: /'
touch src/d/new && echo "create through the source: ok"
python3 -c "
import os
for p in ('$B/x', '$B/src'):
    print('statfs', p.replace('$B', 'B'), 'ro' if os.statvfs(p).f_flag & 1 else 'rw')"
show
# Busy and mounted-on paths.
umount y 2>&1 | sed 's/.*: //' | sed 's/^/umount with a submount: /'
rmdir src/sub 2>&1 | sed 's/.*: //' | sed 's/^/rmdir a mount point: /'
(cd x/d && umount $B/x 2>&1 | sed 's/.*: //' | sed 's/^/umount busy: /')
umount -l y && echo "lazy umount of the rbind: ok"
[ -e y/sub ] && [ ! -e y/sub/in ] && echo "rbind tree gone: yes"
# noexec / nosuid / nodev on a bind.
cp /bin/busybox src/bb && mkdir -p src/dev && mknod src/dev/null c 1 3
mount --bind src z && mount -o remount,bind,noexec,nodev z
z/bb true 2>&1 | sed 's/.*: //' | sed 's/^/exec on noexec: /'
src/bb true && echo "exec through the source: ok"
cat z/dev/null 2>&1 | sed 's/.*: //' | sed 's/^/open device on nodev: /'
cat src/dev/null && echo "device through the source: ok"
mount -o remount,bind,nosuid z && echo "remount nosuid: ok"
show
# A file bind mount.
echo other > other; touch target
mount --bind other target && cat target
umount target && echo "umount file bind: ok"
umount z && umount x && umount src/sub && echo "umounts: ok"
grep -c " $B" /proc/mounts | sed 's/^/mounts left: /'
cd / && rm -rf $B
