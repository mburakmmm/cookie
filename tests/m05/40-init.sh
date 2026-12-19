#!/bin/sh
# PID 1 semantics: orphans are adopted by init, init ignores SIGKILL from
# user space, hostname via sethostname.
( sleep 1 & echo $! > /tmp/orphan )
sleep 0.3
cut -d' ' -f4 /proc/$(cat /tmp/orphan)/stat
kill -9 1; echo "kill-init=$?"; test -d /proc/1 && echo "init-alive"
hostname cookie-m05 && hostname && uname -n
