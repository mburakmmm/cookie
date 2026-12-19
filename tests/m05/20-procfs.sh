#!/bin/sh
# procfs and sysfs: only fields that are the same on every boot.
cat /proc/self/comm
cat /proc/self/cmdline | tr '\0' ' '; echo
grep -E '^(Name|State|Uid|Gid):' /proc/self/status | tr '\t' ' '
cat /proc/1/comm
readlink /proc/1/exe
test "$(readlink /proc/self)" = "$$" && echo "self-is-pid"
ls /proc/self/fd | sort -n | head -3
grep -E ' (/proc|/sys|/tmp) ' /proc/mounts | cut -d' ' -f1-3
grep -c '^processor' /proc/cpuinfo
cat /sys/devices/system/cpu/online
cat /proc/sys/kernel/ostype
free | head -1 | tr -s ' '
ps -o user,comm | grep -v '\[' | grep -E 'init|ps' | sort
uptime >/dev/null && echo "uptime-ok"
echo x > /proc/nope 2>/dev/null; echo "create-in-proc=$?"
