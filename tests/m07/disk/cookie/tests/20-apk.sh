#!/bin/sh
# Package installation with apk from a local copy of the official Alpine
# repository: apk resolves the dependencies and checks the signed index and
# every package against the keys in /etc/apk/keys (no --allow-untrusted).
if [ "$1" = 1 ]; then
	echo /cookie/repo/main > /etc/apk/repositories
	apk add --no-progress bash python3 curl openssl openrc 2>&1 | sed -E 's/^\([0-9]+\/[0-9]+\) //' | sort
	echo "apk add status=$?"
	# For the separate OpenRC boot profile (scripts/test-m07.sh): the local
	# service runs the check and powers off; the VT gettys are commented
	# out, as for any serial-only Alpine machine.
	rc-update add local default 2>&1
	echo 'rc_verbose=yes' >> /etc/conf.d/local # show local.d output (OpenRC hides it by default)
	cp /cookie/openrc-check.sh /etc/local.d/cookie.start && chmod 755 /etc/local.d/cookie.start
	sed -i 's/^tty\([1-6]\)::/#tty\1::/' /etc/inittab
fi
for p in bash python3 curl openssl openrc; do apk info -e $p >/dev/null && echo "installed: $p" || echo "MISSING: $p"; done
apk info -v 2>/dev/null | sort | tr '\n' ' '; echo
apk info -L bash 2>/dev/null | grep -c '^usr/bin/bash$'
apk audit --system 2>&1 | head -5
apk fix --no-progress 2>&1 | tail -1
