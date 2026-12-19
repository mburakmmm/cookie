#!/bin/sh
# Negative permissions (C program and shell) for an unprivileged user.
/tests/bin/perms
R=/tests/bin/runas
$R 1000 1000 sh -c 'echo x > /root/f'; echo "redirect-into-root=$?"
$R 1000 1000 cat /root/secret; echo "cat-secret=$?"
$R 1000 1000 rm -f /tests/run.sh; echo "rm-foreign=$?"
$R 1000 1000 sh -c 'echo ok > /home/user/f && cat /home/user/f'
$R 1000 1000 id -u
$R 1000 1000 /tests/noexec.sh; echo "noexec=$?"
