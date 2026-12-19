#!/bin/sh
# Files and directories with BusyBox utilities (no timestamps or inode numbers).
cd /tmp && mkdir -p w/a/b/c && cd w
echo one > f1; echo two >> f1; printf 'x\ny\n' > f2
cat f1 f2
cp f1 a/b/copy && mv f2 a/moved && ln -s a/b/copy link && ln f1 hard
readlink link; cat link
stat -c '%A %U %G %s %h %n' f1 hard a a/b/copy link 2>&1
ls a a/b | cat
find . -type f | sort
cp -r a a2 && find a2 | sort
rm -r a2 && ls
chmod 600 f1 && stat -c '%a %n' f1
touch -d '2001-02-03 04:05:06' f1 && stat -c '%Y' f1
wc -c f1 hard; ls -1 | wc -l
mkdir e && rmdir e && test ! -e e && echo rmdir-ok
rm f1 && cat hard
rm -r /tmp/w && test ! -d /tmp/w && echo cleanup-ok
