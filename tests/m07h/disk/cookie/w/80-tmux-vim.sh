#!/bin/sh
# tmux (a server on an AF_UNIX socket, ptys) and vim in ex mode.
printf 'alpha\nbeta\n' > /tmp/v.txt
vim -N -u NONE -i NONE -es -c '%s/beta/gamma/' -c 'wq' /tmp/v.txt; echo "vim status=$?"
cat /tmp/v.txt
export TERM=xterm
tmux -f /dev/null new-session -d -s m 'echo "inside tmux: $(tty | sed "s/[0-9]*$/N/")" > /tmp/tm.out; tmux wait-for -S done'
tmux wait-for done; echo "tmux status=$?"
cat /tmp/tm.out
tmux kill-server 2>/dev/null; true
