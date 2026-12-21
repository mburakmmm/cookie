#!/bin/sh
# Persistence of the root file system across boots.
f=/var/lib/cookie/journal
mkdir -p /var/lib/cookie
echo "boot $1 $(apk info -e python3 >/dev/null && echo with-python)" >> $f
cat $f
md5sum /bin/bash | cut -c1-8
stat -c '%a %U %G' /etc/shadow /usr/bin/python3.12 2>/dev/null
