#!/bin/sh
# M07H boot 2: run by OpenRC's local service after Alpine's own boot
# (BusyBox init as PID 1, OpenRC sysinit/boot/default with syslog,
# networking, crond, sshd and nginx). Runs the workloads, then powers off
# through init.
export PATH=/usr/sbin:/usr/bin:/sbin:/bin HOME=/root TERM=linux LANG=C.UTF-8 PAGER=cat GIT_PAGER=cat
echo "== BOOT openrc"
for t in /cookie/w/[0-9][0-9]-*.sh; do
	read -r t0 _ < /proc/uptime
	echo "== RUN ${t##*/}"
	sh "$t" 2>&1 < /dev/null
	echo "== STATUS ${t##*/} status=$?"
	read -r t1 _ < /proc/uptime
	echo "== TIME ${t##*/} start=$t0 end=$t1"
done
echo "== WORKLOADS END"
echo "== END"
poweroff
