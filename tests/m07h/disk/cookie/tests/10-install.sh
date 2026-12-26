#!/bin/sh
# M07H boot 1 (test runner as PID 1): install the wider package set from
# the local copy of the official signed repository, configure Alpine's
# own services, and make the next boot start through /sbin/init + OpenRC.
set -o pipefail
echo /cookie/repo/main > /etc/apk/repositories
apk add --no-progress bash python3 curl openssl openrc busybox-openrc gcc make musl-dev binutils git nginx \
	sqlite tmux vim openssh 2>&1 | grep -E '^(ERROR|WARNING|OK)'

echo "apk add status=$?"
for p in busybox-openrc gcc make musl-dev git nginx sqlite tmux vim openssh; do apk info -e $p >/dev/null && echo "installed: $p" || echo "MISSING: $p"; done
# Network through ifupdown + udhcpc (QEMU user networking's DHCP server).
printf 'auto lo\niface lo inet loopback\n\nauto eth0\niface eth0 inet dhcp\n' > /etc/network/interfaces
echo cookie-h > /etc/hostname
# sysinit as Alpine's setup-alpine enables it (devfs: /dev/shm, /dev/pts).
for s in devfs dmesg sysfs; do rc-update add $s sysinit 2>&1; done
for s in hostname bootmisc syslog networking; do rc-update add $s boot 2>&1; done
for s in crond sshd nginx local; do rc-update add $s default 2>&1; done
# sshd: host keys now (not at first start: same work on both kernels),
# root logs in with a key only (Alpine's default PermitRootLogin).
ssh-keygen -A >/dev/null 2>&1; echo "ssh host keys status=$?"
mkdir -p /root/.ssh && chmod 700 /root/.ssh
ssh-keygen -q -t ed25519 -N '' -f /root/.ssh/id_ed25519; echo "user key status=$?"
cp /root/.ssh/id_ed25519.pub /root/.ssh/authorized_keys && chmod 600 /root/.ssh/authorized_keys
# nginx: a static site with a 2 MB file (sendfile path).
mkdir -p /srv/www && echo "hello from nginx" > /srv/www/index.html
head -c 2000000 /cookie/repo/main/$(uname -m)/gcc-*.apk > /srv/www/big.bin
cat > /etc/nginx/http.d/default.conf <<'C'
server {
	listen 80 default_server;
	root /srv/www;
	location / { try_files $uri =404; }
}
C
nginx -t 2>&1 | sed 's/^nginx: //'
# OpenRC's local service runs the workloads and powers off; the VT gettys
# are commented out (serial-only machine).
echo 'rc_verbose=yes' >> /etc/conf.d/local
cp /cookie/openrc-run.sh /etc/local.d/cookie.start && chmod 755 /etc/local.d/cookie.start
sed -i 's/^tty\([1-6]\)::/#tty\1::/' /etc/inittab
: > /cookie/use-openrc
echo "configured"
