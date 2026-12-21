#!/bin/sh
# Run by OpenRC's "local" service (/etc/local.d/cookie.start) in the
# OpenRC boot profile: report what Alpine's own boot brought up, then
# power off through init (::shutdown runs "openrc shutdown").
{
echo "== OPENRC BOOT"
cat /proc/1/comm
echo "runlevel: $(rc-status -r)"
echo "started: $(ls /run/openrc/started | sort | tr '\n' ' ')"
grep -E ' (/|/proc|/sys|/dev|/run|/tmp) ' /proc/mounts | awk '{print $2, $3}' | sort
hostname
echo "== OPENRC END"
echo "== END"
} 2>&1
poweroff
