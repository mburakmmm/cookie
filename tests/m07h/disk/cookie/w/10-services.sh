#!/bin/sh
# Alpine's own boot: PID 1, runlevel, services and the DHCP network.
echo "pid1: $(cat /proc/1/comm)"
echo "runlevel: $(rc-status -r)"
for s in devfs sysfs hostname bootmisc syslog networking crond sshd nginx; do
	rc-service $s status >/dev/null 2>&1 && echo "$s: started" || echo "$s: NOT started"
done
for p in syslogd crond sshd nginx udhcpc; do pidof $p >/dev/null && echo "$p: running" || echo "$p: not running"; done
hostname
ip -4 addr show eth0 | grep -o 'inet [0-9./]*'
ip route | grep '^default' | cut -d' ' -f1-3
