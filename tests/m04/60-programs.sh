#!/bin/sh
# Static musl C programs and an unmodified static Go program.
/tests/bin/fsops
/tests/bin/ttytest
/tests/bin/chello -v
/tests/bin/cxxhello
/tests/bin/gohello from-busybox
echo "gohello=$?"
printf '#!/bin/sh -e\necho "shebang args: $0 $*"\n' > /tmp/she.sh && chmod +x /tmp/she.sh && /tmp/she.sh one two
mkdir -p /tmp/suid && cp /bin/busybox /tmp/suid/busybox && chmod 4755 /tmp/suid/busybox && /tests/bin/runas 1000 1000 /tmp/suid/busybox id -u
