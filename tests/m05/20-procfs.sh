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
# What runs is counted: for the machine and for the process.
sh -c 'while :; do :; done' & p=$!
cpu() { awk '/^cpu /{print $2}' /proc/stat; }; own() { awk '{print $14}' /proc/$p/stat; }
a=$(cpu) b=$(own)
# (up to 12 s: on a busy host an emulated machine runs only now and then)
for i in 1 2 3 4 5 6; do sleep 2; [ $(($(cpu) - a)) -ge 60 ] && [ $(($(own) - b)) -ge 60 ] && break; done
[ $(($(cpu) - a)) -ge 60 ] && echo "cpu-time-counted"; [ $(($(own) - b)) -ge 60 ] && echo "process-time-counted"
[ "$(awk '/^procs_running/{print($2 >= 1)}' /proc/stat)" = 1 ] && echo "running-counted"
kill $p; wait $p 2>/dev/null
a=$(awk '/^cpu /{print $5}' /proc/stat); sleep 1; [ $(($(awk '/^cpu /{print $5}' /proc/stat) - a)) -ge 40 ] && echo "idle-counted"
[ "$(grep -c '^cpu[0-9]' /proc/stat)" = "$(nproc)" ] && echo "each-cpu"
