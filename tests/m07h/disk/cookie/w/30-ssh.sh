#!/bin/sh
# OpenSSH: key login over TCP, privilege separation (fork, setuid, chroot
# to /var/empty), a remote pty, and scp.
o="-o BatchMode=yes -o StrictHostKeyChecking=accept-new -o UserKnownHostsFile=/root/.ssh/known_hosts -i /root/.ssh/id_ed25519"
ssh $o root@127.0.0.1 'echo "remote: $(id -un) $(hostname)"'; echo "ssh status=$?"
ssh -tt $o root@127.0.0.1 'echo pty-ok' 2>&1 | tr -d '\r'; echo "ssh -tt echo status=$?"
ssh -tt $o root@127.0.0.1 'tty | sed "s/[0-9]*$/N/"' 2>&1 | tr -d '\r' | grep -v '^Connection to'; echo "ssh -tt status=$?"
head -c 300000 /cookie/repo/main/$(uname -m)/git-*.apk > /tmp/scp.src
scp -q $o /tmp/scp.src root@127.0.0.1:/tmp/scp.dst; echo "scp status=$?"
cmp /tmp/scp.src /tmp/scp.dst && echo "scp: identical"
