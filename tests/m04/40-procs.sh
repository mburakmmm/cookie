#!/bin/sh
# Processes and signals from the shell: background jobs, wait, kill, trap,
# exit statuses, timeout, subshell pipelines.
sleep 0.2 & pid=$!
wait $pid; echo "wait=$?"
sleep 5 & pid=$!
{ kill $pid; wait $pid; } 2>/dev/null; echo "killed=$?" # job notices are asynchronous: not compared
sh -c 'exit 7'; echo "exit=$?"
sh -c 'kill -9 $$' 2>/dev/null; echo "self-kill=$?"
trap 'echo trapped USR1' USR1
kill -USR1 $$
trap - USR1
timeout 1 sh -c 'while :; do :; done'; echo "timeout=$?"
( echo a; echo b ) | while read x; do echo "got $x"; done
x=$(sh -c 'echo $PPID' >/dev/null; echo ok); echo "nested=$x"
( for i in 1 2 3; do (sleep 0.0$i; echo "job $i") & done; wait ) | sort
echo "nproc>0: $(test "$(nproc)" -gt 0 && echo yes)"
