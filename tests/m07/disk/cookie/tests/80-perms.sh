#!/bin/sh
# Accounts and permissions on the Alpine root.
grep -q '^cookie:' /etc/passwd || adduser -D -s /bin/sh -u 1000 cookie 2>&1
id cookie
su -s /bin/sh cookie -c 'id -un; echo x > /etc/forbidden' 2>&1 | sed 's/^.*: /su-child: /'
su -s /bin/sh cookie -c 'cat /etc/shadow' >/dev/null 2>&1; echo "shadow-as-user=$?"
su -s /bin/sh cookie -c 'echo mine > ~/f && cat ~/f && stat -c %U ~/f'
ls -ld /home/cookie | awk '{print $1, $3, $4}'
